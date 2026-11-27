package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/externalaccess"
)

type blockingShutdownExternalAccessProvider struct {
	startOnce    sync.Once
	unblockOnce  sync.Once
	closeStarted chan struct{}
	unblockClose chan struct{}
}

type staticAddrListener struct {
	addr   net.Addr
	closed chan struct{}
	once   sync.Once
}

func (l *staticAddrListener) Accept() (net.Conn, error) {
	<-l.closed
	return nil, net.ErrClosed
}

func (l *staticAddrListener) Close() error {
	l.once.Do(func() {
		close(l.closed)
	})
	return nil
}

func (l *staticAddrListener) Addr() net.Addr { return l.addr }

func (p *blockingShutdownExternalAccessProvider) Kind() string { return "fake" }

func (p *blockingShutdownExternalAccessProvider) EnsurePublicBase(context.Context, string) (externalaccess.PublicBase, error) {
	return externalaccess.PublicBase{
		BaseURL:   "https://example.trycloudflare.com",
		StartedAt: time.Unix(1, 0).UTC(),
	}, nil
}

func (p *blockingShutdownExternalAccessProvider) Snapshot() externalaccess.ProviderStatus {
	return externalaccess.ProviderStatus{Kind: p.Kind(), Ready: true}
}

func (p *blockingShutdownExternalAccessProvider) Close() error {
	p.startOnce.Do(func() {
		close(p.closeStarted)
	})
	<-p.unblockClose
	return nil
}

func (p *blockingShutdownExternalAccessProvider) unblock() {
	p.unblockOnce.Do(func() {
		close(p.unblockClose)
	})
}

func reserveExternalAccessPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestAdminExternalAccessStatusAndLink(t *testing.T) {
	cfg := config.DefaultAppConfig()
	services := config.ServicesConfig{
		RelayHost:    "127.0.0.1",
		RelayPort:    "9500",
		RelayAPIHost: "127.0.0.1",
		RelayAPIPort: "9501",
	}
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.ConfigureAdmin(AdminRuntimeOptions{
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadedAppConfig{Path: "/tmp/config.json", Config: cfg}, nil
		},
		Services:        services,
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://127.0.0.1:9501/admin/",
		SetupURL:        "http://127.0.0.1:9501/setup",
	})
	app.SetExternalAccess(ExternalAccessRuntimeConfig{
		Settings: externalAccessSettingsView{
			ListenHost:        "127.0.0.1",
			ListenPort:        0,
			DefaultLinkTTL:    10 * time.Second,
			DefaultSessionTTL: 30 * time.Second,
			ProviderKind:      "disabled",
		},
	})
	defer app.Shutdown(context.Background())

	req := httptest.NewRequest(http.MethodGet, "/api/admin/external-access/status", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	var status externalAccessStatusResponse
	if err := json.NewDecoder(rec.Body).Decode(&status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Status.IdleTTL != 12*time.Hour {
		t.Fatalf("idle ttl = %v, want %v", status.Status.IdleTTL, 12*time.Hour)
	}

	body := map[string]any{
		"purpose":   "debug",
		"targetURL": "http://127.0.0.1:9501/admin/",
	}
	raw, _ := json.Marshal(body)
	req = httptest.NewRequest(http.MethodPost, "/api/admin/external-access/link", bytes.NewReader(raw))
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 body=%s", rec.Code, rec.Body.String())
	}
	var payload externalAccessLinkResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if !strings.Contains(payload.URL.ExternalURL, "/g/") {
		t.Fatalf("external url = %q, want /g/ path", payload.URL.ExternalURL)
	}
}

func TestExternalAccessNetworkModeRuntimeSelection(t *testing.T) {
	base := externalAccessSettingsView{
		ListenHost:     "127.0.0.1",
		ListenPort:     9512,
		ProviderKind:   "trycloudflare",
		NetworkMode:    "wan",
		DefaultLinkTTL: time.Minute,
	}
	tests := []struct {
		name         string
		networkMode  string
		wantHost     string
		wantProvider string
		wantHostErr  bool
	}{
		{name: "wan uses localhost listener and configured provider", networkMode: "wan", wantHost: "127.0.0.1", wantProvider: "trycloudflare"},
		{name: "lan uses selected ip and local provider", networkMode: "lan:192.168.1.50", wantHost: "192.168.1.50", wantProvider: "disabled"},
		{name: "local disables external listener and provider", networkMode: "local", wantHost: "", wantProvider: "disabled"},
		{name: "invalid lan host disables listener", networkMode: "lan:0.0.0.0", wantHost: "", wantProvider: "disabled", wantHostErr: true},
		{name: "unknown mode disables listener and provider", networkMode: "bogus", wantHost: "", wantProvider: "disabled", wantHostErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := base
			settings.NetworkMode = tt.networkMode
			got, err := externalAccessListenHostForMode(settings)
			if (err != nil) != tt.wantHostErr {
				t.Fatalf("listen host err = %v, want err=%v", err, tt.wantHostErr)
			}
			if got != tt.wantHost {
				t.Fatalf("listen host = %q, want %q", got, tt.wantHost)
			}
			if got := externalAccessProviderKindForMode(settings); got != tt.wantProvider {
				t.Fatalf("provider = %q, want %q", got, tt.wantProvider)
			}
		})
	}
}

func TestApplyExternalAccessNetworkModePersistsAndRebuildsRuntime(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	cfg := config.DefaultAppConfig()
	cfg.ExternalAccess.NetworkMode = "wan"
	cfg.ExternalAccess.Provider.Kind = "trycloudflare"
	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath:      configPath,
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://127.0.0.1:9501/admin/",
		SetupURL:        "http://127.0.0.1:9501/setup",
	})
	provider := &blockingShutdownExternalAccessProvider{
		closeStarted: make(chan struct{}),
		unblockClose: make(chan struct{}),
	}
	app.externalAccessRuntime = ExternalAccessRuntimeConfig{
		Settings: externalAccessSettingsView{
			ListenHost:        "127.0.0.1",
			ListenPort:        0,
			NetworkMode:       "wan",
			DefaultLinkTTL:    10 * time.Second,
			DefaultSessionTTL: 30 * time.Second,
			ProviderKind:      "trycloudflare",
		},
	}
	app.externalAccess = externalaccess.NewService(externalaccess.Options{
		Provider:          provider,
		DefaultLinkTTL:    10 * time.Second,
		DefaultSessionTTL: 30 * time.Second,
	})
	defer app.Shutdown(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- app.applyExternalAccessNetworkMode("local")
	}()

	select {
	case <-provider.closeStarted:
	case <-time.After(time.Second):
		t.Fatal("expected old external access provider shutdown to start")
	}
	provider.unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("applyExternalAccessNetworkMode: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("applyExternalAccessNetworkMode did not finish")
	}

	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("ReadFile config: %v", err)
	}
	if !strings.Contains(string(raw), `"networkMode": "local"`) {
		t.Fatalf("config did not persist local network mode: %s", raw)
	}
	if got := app.externalAccessRuntime.Settings.NetworkMode; got != "local" {
		t.Fatalf("runtime network mode = %q, want local", got)
	}
	if _, err := app.ensureExternalAccessListenerLocked(); err != externalaccess.ErrDisabled {
		t.Fatalf("local mode listener error = %v, want ErrDisabled", err)
	}
}

func TestApplyExternalAccessNetworkModeRejectsUnavailableLANIP(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	cfg := config.DefaultAppConfig()
	cfg.ExternalAccess.NetworkMode = "wan"
	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.ConfigureAdmin(AdminRuntimeOptions{ConfigPath: configPath})
	app.SetExternalAccess(ExternalAccessRuntimeConfig{
		Settings: externalAccessSettingsView{
			NetworkMode:  "wan",
			ProviderKind: "disabled",
		},
	})
	defer app.Shutdown(context.Background())

	oldLocalLANHosts := externalAccessLocalLANHosts
	externalAccessLocalLANHosts = func() ([]string, error) {
		return []string{"192.168.1.10"}, nil
	}
	defer func() {
		externalAccessLocalLANHosts = oldLocalLANHosts
	}()

	if err := app.applyExternalAccessNetworkMode("lan:192.168.1.50"); err == nil {
		t.Fatal("expected unavailable LAN IP to be rejected")
	}
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if got := loaded.Config.ExternalAccess.NetworkMode; got != "wan" {
		t.Fatalf("persisted network mode = %q, want wan", got)
	}
	if got := app.externalAccessRuntime.Settings.NetworkMode; got != "wan" {
		t.Fatalf("runtime network mode = %q, want wan", got)
	}
}

func TestApplyExternalAccessNetworkModeSelectsAvailableLANIP(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	cfg := config.DefaultAppConfig()
	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.ConfigureAdmin(AdminRuntimeOptions{ConfigPath: configPath})
	app.SetExternalAccess(ExternalAccessRuntimeConfig{
		Settings: externalAccessSettingsView{
			NetworkMode:  "wan",
			ProviderKind: "disabled",
		},
	})
	defer app.Shutdown(context.Background())

	oldLocalLANHosts := externalAccessLocalLANHosts
	externalAccessLocalLANHosts = func() ([]string, error) {
		return []string{"192.168.1.10"}, nil
	}
	defer func() {
		externalAccessLocalLANHosts = oldLocalLANHosts
	}()

	if err := app.applyExternalAccessNetworkMode("lan"); err != nil {
		t.Fatalf("applyExternalAccessNetworkMode: %v", err)
	}
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if got := loaded.Config.ExternalAccess.NetworkMode; got != "lan:192.168.1.10" {
		t.Fatalf("persisted network mode = %q, want lan:192.168.1.10", got)
	}
	if got := app.externalAccessRuntime.Settings.NetworkMode; got != "lan:192.168.1.10" {
		t.Fatalf("runtime network mode = %q, want lan:192.168.1.10", got)
	}
}

func TestIssueExternalAccessURLInLANModeUsesGrantProxyOnLANHost(t *testing.T) {
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.ConfigureAdmin(AdminRuntimeOptions{
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://127.0.0.1:9501/admin/",
		SetupURL:        "http://127.0.0.1:9501/setup",
	})
	app.SetExternalAccess(ExternalAccessRuntimeConfig{
		Settings: externalAccessSettingsView{
			ListenPort:        0,
			NetworkMode:       "lan:192.168.1.10",
			DefaultLinkTTL:    10 * time.Second,
			DefaultSessionTTL: 30 * time.Second,
			ProviderKind:      "trycloudflare",
		},
	})
	defer app.Shutdown(context.Background())

	oldListen := externalAccessListen
	var listenNetwork, listenAddress string
	externalAccessListen = func(network, address string) (net.Listener, error) {
		listenNetwork = network
		listenAddress = address
		return &staticAddrListener{
			addr:   &net.TCPAddr{IP: net.ParseIP("192.168.1.10"), Port: 34567},
			closed: make(chan struct{}),
		}, nil
	}
	defer func() {
		externalAccessListen = oldListen
	}()

	issued, err := app.IssueExternalAccessURL(context.Background(), debugAdminIssueRequest("http://127.0.0.1:9501/admin/"))
	if err != nil {
		t.Fatalf("IssueExternalAccessURL: %v", err)
	}
	if listenNetwork != "tcp" || listenAddress != "192.168.1.10:0" {
		t.Fatalf("listener bind = %s %s, want tcp 192.168.1.10:0", listenNetwork, listenAddress)
	}
	if !strings.HasPrefix(issued.ExternalURL, "http://192.168.1.10:34567/g/") {
		t.Fatalf("external URL = %q, want LAN grant proxy URL", issued.ExternalURL)
	}
	if strings.Contains(issued.ExternalURL, "/admin/") {
		t.Fatalf("external URL should not expose bare admin path: %q", issued.ExternalURL)
	}
	if issued.ProviderKind != "local" {
		t.Fatalf("provider kind = %q, want local", issued.ProviderKind)
	}
	snapshot := app.externalAccess.Snapshot()
	if snapshot.Provider.Kind != "local" || snapshot.Provider.BaseURL != "http://192.168.1.10:34567" {
		t.Fatalf("provider snapshot = %#v, want local LAN base", snapshot.Provider)
	}
	if len(snapshot.ActiveGrants) != 1 {
		t.Fatalf("active grants = %#v, want one", snapshot.ActiveGrants)
	}
	if got := snapshot.ActiveGrants[0].TargetURL; got != "http://127.0.0.1:9501/admin/" {
		t.Fatalf("grant target = %q, want localhost admin URL", got)
	}
}

func TestExternalAccessIdleTimeoutShutsDownListener(t *testing.T) {
	cfg := config.DefaultAppConfig()
	services := config.ServicesConfig{
		RelayHost:    "127.0.0.1",
		RelayPort:    "9500",
		RelayAPIHost: "127.0.0.1",
		RelayAPIPort: "9501",
	}
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.ConfigureAdmin(AdminRuntimeOptions{
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadedAppConfig{Path: "/tmp/config.json", Config: cfg}, nil
		},
		Services:        services,
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://127.0.0.1:9501/admin/",
		SetupURL:        "http://127.0.0.1:9501/setup",
	})
	base := time.Date(2026, 4, 10, 20, 0, 0, 0, time.UTC)
	app.externalAccessRuntime = ExternalAccessRuntimeConfig{
		Settings: externalAccessSettingsView{
			ListenHost:        "127.0.0.1",
			ListenPort:        0,
			DefaultLinkTTL:    10 * time.Second,
			DefaultSessionTTL: 30 * time.Second,
			ProviderKind:      "disabled",
		},
	}
	app.externalAccess = externalaccess.NewService(externalaccess.Options{
		Now:               func() time.Time { return base },
		DefaultLinkTTL:    10 * time.Second,
		DefaultSessionTTL: 30 * time.Second,
		IdleTTL:           5 * time.Minute,
	})
	defer app.Shutdown(context.Background())

	issued, err := app.IssueExternalAccessURL(context.Background(), externalaccess.IssueRequest{
		Purpose:   externalaccess.PurposeDebug,
		TargetURL: "http://127.0.0.1:9501/admin/",
	})
	if err != nil {
		t.Fatalf("IssueExternalAccessURL: %v", err)
	}
	if app.externalAccessListener == nil {
		t.Fatal("expected listener to be started")
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	client := &http.Client{
		Jar: jar,
		Transport: &http.Transport{
			Proxy: nil,
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(issued.ExternalURL)
	if err != nil {
		t.Fatalf("exchange request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}

	app.onTick(context.Background(), base.Add(6*time.Minute))
	if app.externalAccessListener != nil {
		t.Fatal("expected idle timeout to stop listener")
	}
	if snapshot := app.externalAccess.Snapshot(); snapshot.ListenerActive {
		t.Fatalf("expected external access runtime inactive after idle timeout, got %#v", snapshot)
	}
}

func TestIssueExternalAccessURLWaitsForShutdownInFlight(t *testing.T) {
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.externalAccessRuntime = ExternalAccessRuntimeConfig{
		Settings: externalAccessSettingsView{
			ListenHost:        "127.0.0.1",
			ListenPort:        0,
			DefaultLinkTTL:    10 * time.Second,
			DefaultSessionTTL: 30 * time.Second,
			ProviderKind:      "trycloudflare",
		},
	}
	provider := &blockingShutdownExternalAccessProvider{
		closeStarted: make(chan struct{}),
		unblockClose: make(chan struct{}),
	}
	app.externalAccess = externalaccess.NewService(externalaccess.Options{
		Provider:          provider,
		DefaultLinkTTL:    10 * time.Second,
		DefaultSessionTTL: 30 * time.Second,
		IdleTTL:           5 * time.Minute,
	})
	defer func() {
		provider.unblock()
		_ = app.Shutdown(context.Background())
	}()

	_, err := app.IssueExternalAccessURL(context.Background(), externalaccess.IssueRequest{
		Purpose:   externalaccess.PurposeDebug,
		TargetURL: "http://127.0.0.1:9501/admin/",
	})
	if err != nil {
		t.Fatalf("initial IssueExternalAccessURL: %v", err)
	}
	if app.externalAccessListener == nil {
		t.Fatal("expected listener to be started")
	}

	shutdownDone := make(chan struct{})
	go func() {
		app.mu.Lock()
		app.shutdownExternalAccessLocked("test")
		app.mu.Unlock()
		close(shutdownDone)
	}()

	select {
	case <-provider.closeStarted:
	case <-time.After(time.Second):
		t.Fatal("external access shutdown did not reach provider.Close")
	}

	issueDone := make(chan struct{})
	var issued externalaccess.IssuedURL
	var issueErr error
	go func() {
		issued, issueErr = app.IssueExternalAccessURL(context.Background(), externalaccess.IssueRequest{
			Purpose:   externalaccess.PurposeDebug,
			TargetURL: "http://127.0.0.1:9501/admin/",
		})
		close(issueDone)
	}()

	select {
	case <-issueDone:
		t.Fatal("IssueExternalAccessURL returned before shutdown finished")
	case <-time.After(25 * time.Millisecond):
	}

	provider.unblock()

	select {
	case <-shutdownDone:
	case <-time.After(time.Second):
		t.Fatal("shutdownExternalAccessLocked did not finish")
	}

	select {
	case <-issueDone:
	case <-time.After(time.Second):
		t.Fatal("IssueExternalAccessURL did not resume after shutdown finished")
	}

	if issueErr != nil {
		t.Fatalf("IssueExternalAccessURL after shutdown: %v", issueErr)
	}
	if issued.ExternalURL == "" {
		t.Fatal("expected issued external URL after shutdown")
	}
}

func TestExternalAccessIdleTimeoutDeactivatesListenerButKeepsWarmProvider(t *testing.T) {
	base := time.Date(2026, 4, 16, 12, 0, 0, 0, time.UTC)
	listenPort := reserveExternalAccessPort(t)

	var factoryCalls atomic.Int32
	var readyCalls atomic.Int32
	provider := externalaccess.NewTryCloudflareProvider(externalaccess.TryCloudflareOptions{
		BinaryPath:  "cloudflared",
		MetricsPort: reserveExternalAccessPort(t),
		WaitReady: func(context.Context, int) error {
			readyCalls.Add(1)
			return nil
		},
		CommandFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			factoryCalls.Add(1)
			return exec.CommandContext(ctx, "bash", "-lc", "printf 'https://example.trycloudflare.com\\n'; sleep 60")
		},
	})

	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.externalAccessRuntime = ExternalAccessRuntimeConfig{
		Settings: externalAccessSettingsView{
			ListenHost:        "127.0.0.1",
			ListenPort:        listenPort,
			DefaultLinkTTL:    10 * time.Second,
			DefaultSessionTTL: 30 * time.Second,
			ProviderKind:      "trycloudflare",
		},
	}
	app.externalAccess = externalaccess.NewService(externalaccess.Options{
		Now:               func() time.Time { return base },
		Provider:          provider,
		DefaultLinkTTL:    10 * time.Second,
		DefaultSessionTTL: 30 * time.Second,
		IdleTTL:           5 * time.Minute,
	})
	defer app.Shutdown(context.Background())

	first, err := app.IssueExternalAccessURL(context.Background(), externalaccess.IssueRequest{
		Purpose:   externalaccess.PurposeDebug,
		TargetURL: "http://127.0.0.1:9501/admin/",
	})
	if err != nil {
		t.Fatalf("first IssueExternalAccessURL: %v", err)
	}
	if got := factoryCalls.Load(); got != 1 {
		t.Fatalf("factoryCalls after first issue = %d, want 1", got)
	}

	parsed, err := url.Parse(first.ExternalURL)
	if err != nil {
		t.Fatalf("parse first external url: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, parsed.Path+"?"+parsed.RawQuery, nil)
	rec := httptest.NewRecorder()
	app.externalAccess.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("exchange status = %d, want 302 body=%s", rec.Code, rec.Body.String())
	}

	app.onTick(context.Background(), base.Add(6*time.Minute))
	if app.externalAccessListener != nil {
		t.Fatal("expected idle timeout to stop listener")
	}
	snapshot := app.externalAccess.Snapshot()
	if snapshot.ListenerActive {
		t.Fatalf("expected listener inactive after idle timeout, got %#v", snapshot)
	}
	if snapshot.GrantCount != 0 || snapshot.SessionCount != 0 {
		t.Fatalf("expected idle deactivate to clear grants/sessions, got %#v", snapshot)
	}
	if !snapshot.Provider.Ready {
		t.Fatalf("expected provider to stay ready after idle deactivate, got %#v", snapshot)
	}

	second, err := app.IssueExternalAccessURL(context.Background(), externalaccess.IssueRequest{
		Purpose:   externalaccess.PurposeDebug,
		TargetURL: "http://127.0.0.1:9501/admin/",
	})
	if err != nil {
		t.Fatalf("second IssueExternalAccessURL: %v", err)
	}
	if second.ExternalURL == first.ExternalURL {
		t.Fatalf("expected new grant after idle deactivate, got same external URL %q", second.ExternalURL)
	}
	if got := factoryCalls.Load(); got != 1 {
		t.Fatalf("factoryCalls after second issue = %d, want 1", got)
	}
	if got := readyCalls.Load(); got != 2 {
		t.Fatalf("readyCalls = %d, want 2", got)
	}
}
