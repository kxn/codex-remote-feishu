package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/netutil"
	"github.com/kxn/codex-remote-feishu/internal/externalaccess"
)

type externalAccessStatusResponse struct {
	Status externalaccess.Status `json:"status"`
}

type externalAccessLinkRequest struct {
	Purpose           string `json:"purpose"`
	TargetURL         string `json:"targetURL"`
	TargetBasePath    string `json:"targetBasePath,omitempty"`
	LinkTTLSeconds    int    `json:"linkTTLSeconds,omitempty"`
	SessionTTLSeconds int    `json:"sessionTTLSeconds,omitempty"`
	AllowWebsocket    bool   `json:"allowWebsocket,omitempty"`
}

type externalAccessLinkResponse struct {
	URL externalaccess.IssuedURL `json:"url"`
}

type externalAccessShutdownPlan struct {
	reason        string
	service       *externalaccess.Service
	server        *http.Server
	listener      net.Listener
	waitCh        chan struct{}
	waitOnly      bool
	closeProvider bool
}

var externalAccessLocalLANHosts = listLocalLANHosts
var externalAccessListen = net.Listen

func externalAccessSettingsViewFromConfig(value config.ExternalAccessSettings) externalAccessSettingsView {
	value = config.ResolveExternalAccessSettings(value)
	lazyStart := value.Provider.LazyStart == nil || *value.Provider.LazyStart
	return externalAccessSettingsView{
		ListenHost:                 strings.TrimSpace(value.ListenHost),
		ListenPort:                 value.ListenPort,
		NetworkMode:                strings.TrimSpace(value.NetworkMode),
		DefaultLinkTTL:             time.Duration(value.DefaultLinkTTLSeconds) * time.Second,
		DefaultSessionTTL:          time.Duration(value.DefaultSessionTTLSeconds) * time.Second,
		ProviderKind:               strings.TrimSpace(value.Provider.Kind),
		ProviderLazyStart:          lazyStart,
		TryCloudflareBinaryPath:    strings.TrimSpace(value.Provider.TryCloudflare.BinaryPath),
		TryCloudflareLaunchTimeout: time.Duration(value.Provider.TryCloudflare.LaunchTimeoutSeconds) * time.Second,
		TryCloudflareMetricsPort:   value.Provider.TryCloudflare.MetricsPort,
		TryCloudflareLogPath:       strings.TrimSpace(value.Provider.TryCloudflare.LogPath),
	}
}

func (a *App) SetExternalAccess(cfg ExternalAccessRuntimeConfig) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.externalAccessRuntime = cfg
	a.externalAccess = newExternalAccessService(cfg)
}

func newExternalAccessService(cfg ExternalAccessRuntimeConfig) *externalaccess.Service {
	settings := cfg.Settings
	var provider externalaccess.Provider
	switch externalAccessProviderKindForMode(settings) {
	case "", "disabled":
		provider = nil
	case "trycloudflare":
		provider = externalaccess.NewTryCloudflareProvider(externalaccess.TryCloudflareOptions{
			BinaryPath:    settings.TryCloudflareBinaryPath,
			CurrentBinary: cfg.CurrentBinary,
			LaunchTimeout: settings.TryCloudflareLaunchTimeout,
			MetricsPort:   settings.TryCloudflareMetricsPort,
			LogPath:       settings.TryCloudflareLogPath,
		})
	default:
		provider = nil
	}
	return externalaccess.NewService(externalaccess.Options{
		Provider:          provider,
		DefaultLinkTTL:    settings.DefaultLinkTTL,
		DefaultSessionTTL: settings.DefaultSessionTTL,
		IdleTTL:           externalaccess.DefaultIdleTTL,
	})
}

func (a *App) handleAdminExternalAccessStatus(w http.ResponseWriter, _ *http.Request) {
	if a.externalAccess == nil {
		writeJSON(w, http.StatusOK, externalAccessStatusResponse{Status: externalaccess.Status{Enabled: false}})
		return
	}
	writeJSON(w, http.StatusOK, externalAccessStatusResponse{Status: a.externalAccess.Snapshot()})
}

func (a *App) handleAdminExternalAccessLink(w http.ResponseWriter, r *http.Request) {
	var payload externalAccessLinkRequest
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_json",
			Message: "request body must be valid JSON",
		})
		return
	}
	issued, err := a.IssueExternalAccessURL(r.Context(), externalaccess.IssueRequest{
		Purpose:        externalaccess.Purpose(strings.TrimSpace(payload.Purpose)),
		TargetURL:      strings.TrimSpace(payload.TargetURL),
		TargetBasePath: strings.TrimSpace(payload.TargetBasePath),
		LinkTTL:        time.Duration(payload.LinkTTLSeconds) * time.Second,
		SessionTTL:     time.Duration(payload.SessionTTLSeconds) * time.Second,
		AllowWebsocket: payload.AllowWebsocket,
	})
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case err == externalaccess.ErrDisabled:
			status = http.StatusConflict
		case err == externalaccess.ErrTargetNotLoopback:
			status = http.StatusBadRequest
		}
		writeAPIError(w, status, apiError{
			Code:    "external_access_issue_failed",
			Message: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusCreated, externalAccessLinkResponse{URL: issued})
}

func (a *App) IssueExternalAccessURL(ctx context.Context, req externalaccess.IssueRequest) (externalaccess.IssuedURL, error) {
	service, localURL, err := a.ensureExternalAccessIssueTarget()
	if err != nil {
		return externalaccess.IssuedURL{}, err
	}
	return service.IssueURL(ctx, req, localURL)
}

func (a *App) ensureExternalAccessIssueTarget() (*externalaccess.Service, string, error) {
	a.mu.Lock()
	service, localURL, err := a.ensureExternalAccessIssueTargetLocked()
	a.mu.Unlock()
	return service, localURL, err
}

func (a *App) ensureExternalAccessIssueTargetLocked() (*externalaccess.Service, string, error) {
	for {
		service := a.externalAccess
		if service == nil {
			return nil, "", externalaccess.ErrDisabled
		}
		if waitCh := a.externalAccessShutdownWait; waitCh != nil {
			a.mu.Unlock()
			<-waitCh
			a.mu.Lock()
			continue
		}
		localURL, err := a.ensureExternalAccessListenerLocked()
		if err != nil {
			return nil, "", err
		}
		return service, localURL, nil
	}
}

func externalAccessListenHostForMode(settings externalAccessSettingsView) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(settings.NetworkMode))
	if mode == "local" {
		return "", nil
	}
	if strings.HasPrefix(mode, "lan:") {
		host := strings.TrimSpace(strings.TrimPrefix(mode, "lan:"))
		if !netutil.IsLANHost(host) {
			return "", fmt.Errorf("invalid lan ip: %s", host)
		}
		return host, nil
	}
	if mode != "" && mode != "wan" {
		return "", fmt.Errorf("unsupported network mode: %s", mode)
	}
	host := strings.TrimSpace(settings.ListenHost)
	if host == "" {
		return "127.0.0.1", nil
	}
	return host, nil
}

func externalAccessProviderKindForMode(settings externalAccessSettingsView) string {
	mode := strings.ToLower(strings.TrimSpace(settings.NetworkMode))
	switch {
	case mode == "local", strings.HasPrefix(mode, "lan:"), mode != "" && mode != "wan":
		return "disabled"
	default:
		return strings.ToLower(strings.TrimSpace(settings.ProviderKind))
	}
}

func (a *App) applyExternalAccessNetworkMode(mode string) error {
	normalized, err := normalizeExternalAccessNetworkModeForRuntime(mode)
	if err != nil {
		return err
	}
	a.adminConfigMu.Lock()
	defer a.adminConfigMu.Unlock()

	loaded, err := a.loadAdminConfig()
	if err != nil {
		return err
	}
	updated := loaded.Config
	updated.ExternalAccess.NetworkMode = normalized
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return err
	}
	settings := externalAccessSettingsViewFromConfig(updated.ExternalAccess)

	a.mu.Lock()
	runtimeCfg := a.externalAccessRuntime
	runtimeCfg.Settings = settings
	plan := a.prepareExternalAccessShutdownLocked("network_mode_change", true)
	a.externalAccessRuntime = runtimeCfg
	a.externalAccess = newExternalAccessService(runtimeCfg)
	a.mu.Unlock()

	a.executeExternalAccessShutdownPlan(plan)
	return nil
}

func (a *App) applyExternalAccessNetworkModeLocked(mode string) error {
	a.mu.Unlock()
	err := a.applyExternalAccessNetworkMode(mode)
	a.mu.Lock()
	return err
}

func normalizeExternalAccessNetworkModeForRuntime(mode string) (string, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch {
	case mode == "", mode == "wan":
		return "wan", nil
	case mode == "local":
		return "local", nil
	case mode == "lan":
		hosts, err := externalAccessLocalLANHosts()
		if err != nil {
			return "", err
		}
		if len(hosts) == 0 {
			return "", fmt.Errorf("no lan ip found")
		}
		return "lan:" + hosts[0], nil
	case strings.HasPrefix(mode, "lan:"):
		host := strings.TrimSpace(strings.TrimPrefix(mode, "lan:"))
		if !netutil.IsLANHost(host) {
			return "", fmt.Errorf("invalid lan ip: %s", host)
		}
		hosts, err := externalAccessLocalLANHosts()
		if err != nil {
			return "", err
		}
		for _, candidate := range hosts {
			if candidate == host {
				return "lan:" + host, nil
			}
		}
		return "", fmt.Errorf("lan ip is not available on this machine: %s", host)
	default:
		return "", fmt.Errorf("unsupported network mode: %s", mode)
	}
}

func listLocalLANHosts() ([]string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var hosts []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			host, _, err := net.ParseCIDR(addr.String())
			if err != nil {
				continue
			}
			if netutil.IsLANHost(host.String()) {
				hosts = append(hosts, host.String())
			}
		}
	}
	return hosts, nil
}

func (a *App) ensureExternalAccessListenerLocked() (string, error) {
	if a.externalAccess == nil {
		return "", externalaccess.ErrDisabled
	}
	if a.externalAccessListener != nil {
		return "http://" + a.externalAccessListener.Addr().String(), nil
	}
	settings := a.externalAccessRuntime.Settings
	host, err := externalAccessListenHostForMode(settings)
	if err != nil {
		return "", err
	}
	if host == "" {
		return "", externalaccess.ErrDisabled
	}
	port := settings.ListenPort
	if port < 0 {
		port = 9512
	}
	listener, err := externalAccessListen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return "", err
	}
	server := &http.Server{Handler: a.externalAccess}
	a.externalAccessListener = listener
	a.externalAccessServer = server
	localURL := "http://" + listener.Addr().String()
	a.externalAccess.SetListenerState(localURL, true)
	go func(srv *http.Server, ln net.Listener) {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("external access listener failed: %v", err)
		}
	}(server, listener)
	return localURL, nil
}

func (a *App) prepareExternalAccessShutdownLocked(reason string, closeProvider bool) externalAccessShutdownPlan {
	if a.externalAccess == nil {
		return externalAccessShutdownPlan{}
	}
	if waitCh := a.externalAccessShutdownWait; waitCh != nil {
		return externalAccessShutdownPlan{
			reason:        reason,
			waitCh:        waitCh,
			waitOnly:      true,
			closeProvider: closeProvider,
		}
	}
	waitCh := make(chan struct{})
	server := a.externalAccessServer
	listener := a.externalAccessListener
	service := a.externalAccess
	a.externalAccessServer = nil
	a.externalAccessListener = nil
	a.externalAccessShutdownWait = waitCh
	if closeProvider || len(a.webPreviewGrants) != 0 {
		a.webPreviewGrants = map[string]*previewGrantRecord{}
	}
	return externalAccessShutdownPlan{
		reason:        reason,
		service:       service,
		server:        server,
		listener:      listener,
		waitCh:        waitCh,
		closeProvider: closeProvider,
	}
}

func (a *App) executeExternalAccessShutdownPlan(plan externalAccessShutdownPlan) {
	if plan.waitCh == nil {
		return
	}
	if plan.waitOnly {
		<-plan.waitCh
		return
	}
	defer func() {
		a.mu.Lock()
		if a.externalAccessShutdownWait == plan.waitCh {
			close(plan.waitCh)
			a.externalAccessShutdownWait = nil
		}
		a.mu.Unlock()
	}()
	if plan.server != nil {
		_ = plan.server.Close()
	}
	if plan.listener != nil {
		_ = plan.listener.Close()
	}
	if plan.service != nil {
		if plan.closeProvider {
			if err := plan.service.ShutdownRuntime(); err != nil {
				log.Printf("external access shutdown (%s) failed: %v", plan.reason, err)
			}
		} else {
			plan.service.DeactivateListener()
		}
	}
}

func (a *App) shutdownExternalAccessLocked(reason string) {
	plan := a.prepareExternalAccessShutdownLocked(reason, true)
	if plan.waitCh == nil {
		return
	}
	a.mu.Unlock()
	a.executeExternalAccessShutdownPlan(plan)
	a.mu.Lock()
}

func (a *App) deactivateExternalAccessListenerLocked(reason string) {
	plan := a.prepareExternalAccessShutdownLocked(reason, false)
	if plan.waitCh == nil {
		return
	}
	a.mu.Unlock()
	a.executeExternalAccessShutdownPlan(plan)
	a.mu.Lock()
}

func (a *App) maybeShutdownExternalAccessIdleLocked(now time.Time) {
	if a.externalAccess == nil || !a.externalAccess.IdleExpired(now) {
		return
	}
	log.Printf("external access idle timeout reached; deactivating listener and clearing grants")
	a.deactivateExternalAccessListenerLocked("idle_timeout")
}

func debugAdminIssueRequest(adminURL string) externalaccess.IssueRequest {
	return externalaccess.IssueRequest{
		Purpose:        externalaccess.PurposeDebug,
		TargetURL:      strings.TrimRight(strings.TrimSpace(adminURL), "/") + "/",
		TargetBasePath: "/",
		AllowWebsocket: true,
	}
}

func consoleIssueRequest(adminURL, projectID string) externalaccess.IssueRequest {
	base := strings.TrimRight(strings.TrimSpace(adminURL), "/")
	target := base + "/console/"
	if trimmed := strings.TrimSpace(projectID); trimmed != "" {
		target += "?project=" + url.QueryEscape(trimmed)
	}
	return externalaccess.IssueRequest{
		Purpose:        externalaccess.PurposeConsole,
		TargetURL:      target,
		TargetBasePath: "/console/",
		AllowWebsocket: false,
	}
}

type daemonConsoleLinkIssuer struct {
	app *App
}

func (a *App) newTeamConsoleLinkIssuer() team.ConsoleLinkIssuer {
	if a == nil {
		return nil
	}
	return &daemonConsoleLinkIssuer{app: a}
}

func (d *daemonConsoleLinkIssuer) NeedsAsyncPrepare() bool {
	if d == nil || d.app == nil {
		return false
	}
	d.app.mu.Lock()
	mode := d.app.externalAccessNetworkModeLocked()
	svc := d.app.externalAccess
	d.app.mu.Unlock()
	if mode != "wan" || svc == nil {
		return false
	}
	return !svc.Snapshot().Provider.Ready
}

func (d *daemonConsoleLinkIssuer) IssueConsoleLink(ctx context.Context, projectID string) (team.ConsoleLinkResult, error) {
	if d == nil || d.app == nil {
		return team.ConsoleLinkResult{}, externalaccess.ErrDisabled
	}
	d.app.mu.Lock()
	mode := d.app.externalAccessNetworkModeLocked()
	adminURL := d.app.admin.adminURL
	localConsoleURL := strings.TrimSuffix(d.app.localAdminURLLocked(), "/admin/") + "/console/"
	if trimmed := strings.TrimSpace(projectID); trimmed != "" {
		localConsoleURL += "?project=" + url.QueryEscape(trimmed)
	}
	if mode == "local" {
		d.app.mu.Unlock()
		return team.ConsoleLinkResult{
			URL:         localConsoleURL,
			LocalOnly:   true,
			NetworkMode: mode,
		}, nil
	}
	svc, localListenerURL, err := d.app.ensureExternalAccessIssueTargetLocked()
	d.app.mu.Unlock()
	if err != nil {
		return team.ConsoleLinkResult{}, err
	}
	issued, err := svc.IssueURL(ctx, consoleIssueRequest(adminURL, projectID), localListenerURL)
	if err != nil {
		return team.ConsoleLinkResult{}, err
	}
	return team.ConsoleLinkResult{
		URL:         issued.ExternalURL,
		ExpiresAt:   issued.ExpiresAt,
		NetworkMode: mode,
	}, nil
}
