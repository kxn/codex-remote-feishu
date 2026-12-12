package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/app/adminauth"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/adminui"
	"github.com/kxn/codex-remote-feishu/internal/branding"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type AdminRuntimeOptions struct {
	ConfigPath           string
	LoadConfig           func() (config.LoadedAppConfig, error)
	Services             config.ServicesConfig
	AdminListenHost      string
	AdminListenPort      string
	AdminURL             string
	SetupURL             string
	SSHSession           bool
	SetupRequired        bool
	EnvOverrideActive    bool
	EnvOverrideGatewayID string
}

type adminRuntimeState struct {
	loadConfig             func() (config.LoadedAppConfig, error)
	services               config.ServicesConfig
	adminListenHost        string
	adminListenPort        string
	adminURL               string
	setupURL               string
	sshSession             bool
	setupRequired          bool
	envOverrideActive      bool
	envOverrideGatewayID   string
	probeAntigravityModels func(context.Context, string) (antigravityModelsResponse, error)
}

type requestAuthState struct {
	Authenticated   bool
	TrustedLoopback bool
	Scope           adminauth.Scope
	ExpiresAt       time.Time
}

type apiErrorPayload struct {
	Error apiError `json:"error"`
}

type apiError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
	Details   any    `json:"details,omitempty"`
}

type bootstrapStatePayload struct {
	Phase          string                         `json:"phase"`
	SetupRequired  bool                           `json:"setupRequired"`
	SSHSession     bool                           `json:"sshSession"`
	Product        bootstrapProductPayload        `json:"product"`
	Session        bootstrapSessionPayload        `json:"session"`
	Config         bootstrapConfigPayload         `json:"config"`
	Relay          bootstrapRelayPayload          `json:"relay"`
	Admin          bootstrapAdminPayload          `json:"admin"`
	ExternalAccess bootstrapExternalAccessPayload `json:"externalAccess"`
	Feishu         bootstrapFeishuPayload         `json:"feishu"`
	Gateways       []feishu.GatewayStatus         `json:"gateways,omitempty"`
}

type bootstrapProductPayload struct {
	Name             string `json:"name"`
	Version          string `json:"version,omitempty"`
	BuildFingerprint string `json:"buildFingerprint,omitempty"`
}

type bootstrapSessionPayload struct {
	Authenticated   bool       `json:"authenticated"`
	TrustedLoopback bool       `json:"trustedLoopback"`
	Scope           string     `json:"scope,omitempty"`
	ExpiresAt       *time.Time `json:"expiresAt,omitempty"`
}

type bootstrapConfigPayload struct {
	Path    string `json:"path"`
	Version int    `json:"version"`
}

type bootstrapRelayPayload struct {
	ListenHost string `json:"listenHost"`
	ListenPort string `json:"listenPort"`
	ServerURL  string `json:"serverURL"`
}

type bootstrapAdminPayload struct {
	ListenHost          string     `json:"listenHost"`
	ListenPort          string     `json:"listenPort"`
	URL                 string     `json:"url"`
	SetupURL            string     `json:"setupURL,omitempty"`
	SetupTokenRequired  bool       `json:"setupTokenRequired"`
	SetupTokenExpiresAt *time.Time `json:"setupTokenExpiresAt,omitempty"`
}

type bootstrapExternalAccessPayload struct {
	NetworkMode string `json:"networkMode"`
}

type bootstrapFeishuPayload struct {
	AppCount              int `json:"appCount"`
	EnabledAppCount       int `json:"enabledAppCount"`
	ConfiguredAppCount    int `json:"configuredAppCount"`
	RuntimeConfiguredApps int `json:"runtimeConfiguredApps"`
}

type setupCompleteResponse struct {
	SetupRequired bool   `json:"setupRequired"`
	AdminURL      string `json:"adminURL"`
	Message       string `json:"message"`
}

type adminConfigResponse struct {
	Path   string          `json:"path"`
	Config adminConfigView `json:"config"`
}

type adminConfigView struct {
	Version        int                      `json:"version"`
	Relay          config.RelaySettings     `json:"relay"`
	Admin          config.AdminSettings     `json:"admin"`
	Tool           config.ToolSettings      `json:"tool,omitempty"`
	Wrapper        config.WrapperSettings   `json:"wrapper"`
	ModelProviders []adminModelProviderView `json:"modelProviders,omitempty"`
	Codex          adminCodexSettingsView   `json:"codex,omitempty"`
	Claude         adminClaudeSettingsView  `json:"claude,omitempty"`
	Feishu         adminFeishuSettingsView  `json:"feishu"`
	Debug          config.DebugSettings     `json:"debug"`
	Storage        config.StorageSettings   `json:"storage,omitempty"`
}

type adminFeishuSettingsView struct {
	UseSystemProxy bool                 `json:"useSystemProxy"`
	Apps           []adminFeishuAppView `json:"apps,omitempty"`
}

type adminFeishuAppView struct {
	ID         string     `json:"id,omitempty"`
	Name       string     `json:"name,omitempty"`
	AppID      string     `json:"appId,omitempty"`
	HasSecret  bool       `json:"hasSecret"`
	Enabled    bool       `json:"enabled"`
	VerifiedAt *time.Time `json:"verifiedAt,omitempty"`
}

type runtimeStatusPayload struct {
	Instances          []*state.InstanceRecord         `json:"instances"`
	Surfaces           []*state.SurfaceConsoleRecord   `json:"surfaces"`
	SurfaceStatuses    []adminSurfaceStatusSummary     `json:"surfaceStatuses,omitempty"`
	Gateways           []feishu.GatewayStatus          `json:"gateways,omitempty"`
	PendingRemoteTurns []orchestrator.RemoteTurnStatus `json:"pendingRemoteTurns"`
	ActiveRemoteTurns  []orchestrator.RemoteTurnStatus `json:"activeRemoteTurns"`
}

func (a *App) registerAPIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})

	mux.HandleFunc("GET "+branding.LogoSVGPath, handleBrandLogoSVG)
	mux.Handle("GET /assets/", http.FileServerFS(adminui.FS()))
	mux.HandleFunc("GET /", a.handleRootPage)
	mux.HandleFunc("GET /setup", a.handleSetupPage)
	mux.HandleFunc("GET /preview/s/{scope}/{$}", a.handlePreviewScopeRoot)
	mux.HandleFunc("GET /preview/s/{scope}/{preview}", a.handlePreviewPage)
	mux.HandleFunc("GET /preview/s/{scope}/{preview}/download", a.handlePreviewDownload)
	mux.HandleFunc("GET /api/setup/bootstrap-state", a.requireSetup(a.handleBootstrapState))
	mux.HandleFunc("POST /api/setup/complete", a.requireSetup(a.handleSetupComplete))
	mux.HandleFunc("GET /api/setup/onboarding/workflow", a.requireSetup(a.handleOnboardingWorkflow))
	mux.HandleFunc("GET /api/setup/feishu/manifest", a.requireSetup(a.handleFeishuManifest))
	mux.HandleFunc("GET /api/setup/feishu/apps", a.requireSetup(a.handleFeishuAppsList))
	mux.HandleFunc("POST /api/setup/feishu/apps", a.requireSetup(a.handleFeishuAppCreate))
	mux.HandleFunc("POST /api/setup/feishu/onboarding/sessions", a.requireSetup(a.handleFeishuOnboardingSessionCreate))
	mux.HandleFunc("GET /api/setup/feishu/onboarding/sessions/{id}", a.requireSetup(a.handleFeishuOnboardingSessionGet))
	mux.HandleFunc("POST /api/setup/feishu/onboarding/sessions/{id}/complete", a.requireSetup(a.handleFeishuOnboardingSessionComplete))
	mux.HandleFunc("PUT /api/setup/feishu/apps/{id}", a.requireSetup(a.handleFeishuAppUpdate))
	mux.HandleFunc("DELETE /api/setup/feishu/apps/{id}", a.requireSetup(a.handleFeishuAppDelete))
	mux.HandleFunc("POST /api/setup/feishu/apps/{id}/verify", a.requireSetup(a.handleFeishuAppVerify))
	mux.HandleFunc("POST /api/setup/feishu/apps/{id}/onboarding-auto-config/defer", a.requireSetup(a.handleFeishuAppAutoConfigDefer))
	mux.HandleFunc("POST /api/setup/feishu/apps/{id}/onboarding-auto-config/reset", a.requireSetup(a.handleFeishuAppAutoConfigReset))
	mux.HandleFunc("POST /api/setup/feishu/apps/{id}/onboarding-menu/confirm", a.requireSetup(a.handleFeishuAppMenuConfirm))
	mux.HandleFunc("POST /api/setup/feishu/apps/{id}/onboarding-menu/reset", a.requireSetup(a.handleFeishuAppMenuReset))
	mux.HandleFunc("POST /api/setup/onboarding/machine-integration/complete", a.requireSetup(a.handleOnboardingMachineIntegrationComplete))
	mux.HandleFunc("GET /api/setup/feishu/apps/{id}/auto-config/plan", a.requireSetup(a.handleFeishuAppAutoConfigPlan))
	mux.HandleFunc("POST /api/setup/feishu/apps/{id}/reconnect", a.requireSetup(a.handleFeishuAppReconnect))
	mux.HandleFunc("POST /api/setup/feishu/apps/{id}/enable", a.requireSetup(a.handleFeishuAppEnable))
	mux.HandleFunc("POST /api/setup/feishu/apps/{id}/disable", a.requireSetup(a.handleFeishuAppDisable))
	mux.HandleFunc("GET /api/setup/runtime-requirements/detect", a.requireSetup(a.handleRuntimeRequirementsDetect))
	mux.HandleFunc("GET /api/setup/autostart/detect", a.requireSetup(a.handleAutostartDetect))
	mux.HandleFunc("POST /api/setup/autostart/apply", a.requireSetup(a.handleAutostartApply))
	mux.HandleFunc("POST /api/setup/autostart/disable", a.requireSetup(a.handleAutostartDisable))

	mux.HandleFunc("GET /api/admin/bootstrap-state", a.requireAdmin(a.handleBootstrapState))
	mux.HandleFunc("GET /api/admin/keepalive", a.requireAdmin(a.handleKeepalive))
	mux.HandleFunc("GET /api/admin/onboarding/workflow", a.requireAdmin(a.handleOnboardingWorkflow))
	mux.HandleFunc("GET /api/admin/desktop-session/status", a.requireAdmin(a.handleDesktopSessionStatus))
	mux.HandleFunc("POST /api/admin/desktop-session/quit", a.requireAdmin(a.handleDesktopSessionQuit))
	mux.HandleFunc("GET /api/admin/runtime-status", a.requireAdmin(a.handleRuntimeStatus))
	mux.HandleFunc("GET /api/admin/config", a.requireAdmin(a.handleAdminConfig))
	mux.HandleFunc("GET /api/admin/model-providers", a.requireAdmin(a.handleModelProvidersList))
	mux.HandleFunc("POST /api/admin/model-providers", a.requireAdmin(a.handleModelProviderCreate))
	mux.HandleFunc("POST /api/admin/model-providers/discover-models", a.requireAdmin(a.handleModelProviderDiscoverModels))
	mux.HandleFunc("PUT /api/admin/model-providers/{id}", a.requireAdmin(a.handleModelProviderUpdate))
	mux.HandleFunc("DELETE /api/admin/model-providers/{id}", a.requireAdmin(a.handleModelProviderDelete))
	mux.HandleFunc("GET /api/admin/model-providers/{id}/references", a.requireAdmin(a.handleModelProviderReferences))
	mux.HandleFunc("GET /api/admin/codex/profiles", a.requireAdmin(a.handleCodexProfilesList))
	mux.HandleFunc("POST /api/admin/codex/profiles", a.requireAdmin(a.handleCodexProfileCreate))
	mux.HandleFunc("PUT /api/admin/codex/profiles/{id}", a.requireAdmin(a.handleCodexProfileUpdate))
	mux.HandleFunc("DELETE /api/admin/codex/profiles/{id}", a.requireAdmin(a.handleCodexProfileDelete))
	mux.HandleFunc("GET /api/admin/codex/profiles/{id}/references", a.requireAdmin(a.handleCodexProfileReferences))
	mux.HandleFunc("PUT /api/admin/codex/profiles/{id}/context-preference", a.requireAdmin(a.handleCodexContextPreferenceUpdate))
	mux.HandleFunc("GET /api/admin/claude/profiles", a.requireAdmin(a.handleClaudeProfilesList))
	mux.HandleFunc("POST /api/admin/claude/profiles", a.requireAdmin(a.handleClaudeProfileCreate))
	mux.HandleFunc("PUT /api/admin/claude/profiles/{id}", a.requireAdmin(a.handleClaudeProfileUpdate))
	mux.HandleFunc("DELETE /api/admin/claude/profiles/{id}", a.requireAdmin(a.handleClaudeProfileDelete))
	mux.HandleFunc("PUT /api/admin/claude/profiles/{id}/context-preference", a.requireAdmin(a.handleClaudeContextPreferenceUpdate))
	mux.HandleFunc("GET /api/admin/opencode/profiles", a.requireAdmin(a.handleOpenCodeProfilesList))
	mux.HandleFunc("POST /api/admin/opencode/profiles", a.requireAdmin(a.handleOpenCodeProfileCreate))
	mux.HandleFunc("PUT /api/admin/opencode/profiles/{id}", a.requireAdmin(a.handleOpenCodeProfileUpdate))
	mux.HandleFunc("DELETE /api/admin/opencode/profiles/{id}", a.requireAdmin(a.handleOpenCodeProfileDelete))
	mux.HandleFunc("GET /api/admin/opencode/profiles/{id}/references", a.requireAdmin(a.handleOpenCodeProfileReferences))
	mux.HandleFunc("GET /api/admin/antigravity/models", a.requireAdmin(a.handleAntigravityModelsList))
	mux.HandleFunc("GET /api/admin/antigravity/profiles", a.requireAdmin(a.handleAntigravityProfilesList))
	mux.HandleFunc("POST /api/admin/antigravity/profiles", a.requireAdmin(a.handleAntigravityProfileCreate))
	mux.HandleFunc("PUT /api/admin/antigravity/profiles/{id}", a.requireAdmin(a.handleAntigravityProfileUpdate))
	mux.HandleFunc("DELETE /api/admin/antigravity/profiles/{id}", a.requireAdmin(a.handleAntigravityProfileDelete))
	mux.HandleFunc("GET /api/admin/antigravity/profiles/{id}/references", a.requireAdmin(a.handleAntigravityProfileReferences))
	mux.HandleFunc("GET /api/admin/antigravity/settings", a.requireAdmin(a.handleAntigravitySettingsGet))
	mux.HandleFunc("PUT /api/admin/antigravity/settings", a.requireAdmin(a.handleAntigravitySettingsPut))
	mux.HandleFunc("GET /api/admin/deepseek/settings", a.requireAdmin(a.handleDeepSeekSettingsGet))
	mux.HandleFunc("PUT /api/admin/deepseek/settings", a.requireAdmin(a.handleDeepSeekSettingsPut))
	mux.HandleFunc("GET /api/admin/deepseek/profiles", a.requireAdmin(a.handleDeepSeekProfilesList))
	mux.HandleFunc("POST /api/admin/deepseek/profiles", a.requireAdmin(a.handleDeepSeekProfileCreate))
	mux.HandleFunc("PUT /api/admin/deepseek/profiles/{id}", a.requireAdmin(a.handleDeepSeekProfileUpdate))
	mux.HandleFunc("DELETE /api/admin/deepseek/profiles/{id}", a.requireAdmin(a.handleDeepSeekProfileDelete))
	mux.HandleFunc("GET /api/admin/deepseek/profiles/{id}/references", a.requireAdmin(a.handleDeepSeekProfileReferences))
	mux.HandleFunc("GET /api/admin/modelcards", a.requireAdmin(a.handleModelCardsGet))
	mux.HandleFunc("POST /api/admin/modelcards/refresh", a.requireAdmin(a.handleModelCardsRefresh))
	mux.HandleFunc("POST /api/admin/models/discover", a.requireAdmin(a.handleModelsDiscover))
	mux.HandleFunc("GET /api/admin/vision-assist", a.requireAdmin(a.handleVisionAssistGet))
	mux.HandleFunc("PUT /api/admin/vision-assist", a.requireAdmin(a.handleVisionAssistPut))
	mux.HandleFunc("GET /api/admin/external-access/status", a.requireAdmin(a.handleAdminExternalAccessStatus))
	mux.HandleFunc("POST /api/admin/external-access/link", a.requireAdmin(a.handleAdminExternalAccessLink))
	mux.HandleFunc("GET /api/admin/single-chat-defaults", a.requireAdmin(a.handleAdminSingleChatDefaultsGet))
	mux.HandleFunc("PUT /api/admin/single-chat-defaults", a.requireAdmin(a.handleAdminSingleChatDefaultsPut))
	mux.HandleFunc("GET /api/admin/feishu/manifest", a.requireAdmin(a.handleFeishuManifest))
	mux.HandleFunc("GET /api/admin/feishu/apps", a.requireAdmin(a.handleFeishuAppsList))
	mux.HandleFunc("POST /api/admin/feishu/apps", a.requireAdmin(a.handleFeishuAppCreate))
	mux.HandleFunc("POST /api/admin/feishu/onboarding/sessions", a.requireAdmin(a.handleFeishuOnboardingSessionCreate))
	mux.HandleFunc("GET /api/admin/feishu/onboarding/sessions/{id}", a.requireAdmin(a.handleFeishuOnboardingSessionGet))
	mux.HandleFunc("POST /api/admin/feishu/onboarding/sessions/{id}/complete", a.requireAdmin(a.handleFeishuOnboardingSessionComplete))
	mux.HandleFunc("PUT /api/admin/feishu/apps/{id}", a.requireAdmin(a.handleFeishuAppUpdate))
	mux.HandleFunc("DELETE /api/admin/feishu/apps/{id}", a.requireAdmin(a.handleFeishuAppDelete))
	mux.HandleFunc("POST /api/admin/feishu/apps/{id}/verify", a.requireAdmin(a.handleFeishuAppVerify))
	mux.HandleFunc("POST /api/admin/feishu/apps/{id}/onboarding-auto-config/defer", a.requireAdmin(a.handleFeishuAppAutoConfigDefer))
	mux.HandleFunc("POST /api/admin/feishu/apps/{id}/onboarding-auto-config/reset", a.requireAdmin(a.handleFeishuAppAutoConfigReset))
	mux.HandleFunc("POST /api/admin/feishu/apps/{id}/onboarding-menu/confirm", a.requireAdmin(a.handleFeishuAppMenuConfirm))
	mux.HandleFunc("POST /api/admin/feishu/apps/{id}/onboarding-menu/reset", a.requireAdmin(a.handleFeishuAppMenuReset))
	mux.HandleFunc("GET /api/admin/feishu/apps/{id}/auto-config/plan", a.requireAdmin(a.handleFeishuAppAutoConfigPlan))
	mux.HandleFunc("GET /api/admin/feishu/apps/{id}/facts", a.requireAdmin(a.handleFeishuAppFactsGet))
	mux.HandleFunc("POST /api/admin/feishu/apps/{id}/facts/refresh", a.requireAdmin(a.handleFeishuAppFactsRefresh))
	mux.HandleFunc("POST /api/admin/feishu/apps/{id}/reconnect", a.requireAdmin(a.handleFeishuAppReconnect))
	mux.HandleFunc("POST /api/admin/feishu/apps/{id}/retry-apply", a.requireAdmin(a.handleFeishuAppRetryApply))
	mux.HandleFunc("POST /api/admin/feishu/apps/{id}/enable", a.requireAdmin(a.handleFeishuAppEnable))
	mux.HandleFunc("POST /api/admin/feishu/apps/{id}/disable", a.requireAdmin(a.handleFeishuAppDisable))
	mux.HandleFunc("GET /api/admin/feishu/apps/{id}/single-chat-config", a.requireAdmin(a.handleAdminFeishuAppSingleChatConfigGet))
	mux.HandleFunc("PUT /api/admin/feishu/apps/{id}/single-chat-config", a.requireAdmin(a.handleAdminFeishuAppSingleChatConfigPut))
	mux.HandleFunc("GET /api/admin/storage/image-staging", a.requireAdmin(a.handleImageStagingStatus))
	mux.HandleFunc("POST /api/admin/storage/image-staging/cleanup", a.requireAdmin(a.handleImageStagingCleanup))
	mux.HandleFunc("GET /api/admin/storage/logs", a.requireAdmin(a.handleLogsStorageStatus))
	mux.HandleFunc("POST /api/admin/storage/logs/cleanup", a.requireAdmin(a.handleLogsStorageCleanup))
	mux.HandleFunc("GET /api/admin/storage/preview-drive/{id}", a.requireAdmin(a.handlePreviewDriveStatus))
	mux.HandleFunc("POST /api/admin/storage/preview-drive/{id}/cleanup", a.requireAdmin(a.handlePreviewDriveCleanup))
	mux.HandleFunc("GET /api/admin/storage/web-preview", a.requireAdmin(a.handleWebPreviewCacheStatus))
	mux.HandleFunc("POST /api/admin/storage/web-preview/cleanup", a.requireAdmin(a.handleWebPreviewCacheCleanup))
	mux.HandleFunc("GET /api/admin/runtime-requirements/detect", a.requireAdmin(a.handleRuntimeRequirementsDetect))
	mux.HandleFunc("PUT /api/admin/runtime-requirements/backends/{backend}", a.requireAdmin(a.handleRuntimeRequirementsBackendUpdate))
	mux.HandleFunc("POST /api/admin/runtime-requirements/reload", a.requireAdmin(a.handleRuntimeRequirementsReload))
	mux.HandleFunc("GET /api/admin/autostart/detect", a.requireAdmin(a.handleAutostartDetect))
	mux.HandleFunc("POST /api/admin/autostart/apply", a.requireAdmin(a.handleAutostartApply))
	mux.HandleFunc("POST /api/admin/autostart/disable", a.requireAdmin(a.handleAutostartDisable))
	mux.HandleFunc("GET /api/admin/team/overview", a.requireAdmin(a.handleAdminTeamOverview))
	mux.HandleFunc("POST /api/admin/team/roles", a.requireAdmin(a.handleAdminTeamRoleCreate))
	mux.HandleFunc("PUT /api/admin/team/roles/{id}", a.requireAdmin(a.handleAdminTeamRoleUpdate))
	mux.HandleFunc("DELETE /api/admin/team/roles/{id}", a.requireAdmin(a.handleAdminTeamRoleDelete))
	mux.HandleFunc("GET /api/admin/nodes", a.requireAdmin(a.handleAdminNodesList))
	mux.HandleFunc("GET /api/admin/node-hub", a.requireAdmin(a.handleAdminNodeHubGet))
	mux.HandleFunc("PUT /api/admin/node-hub", a.requireAdmin(a.handleAdminNodeHubPut))
	mux.HandleFunc("POST /api/admin/nodes/pairing-token", a.requireAdmin(a.handleAdminNodesPairingToken))
	mux.HandleFunc("POST /api/admin/nodes/onboarding", a.requireAdmin(a.handleAdminNodesOnboardingCreate))
	mux.HandleFunc("POST /api/admin/nodes/{id}/probe", a.requireAdmin(a.handleAdminNodeProbe))
	mux.HandleFunc("POST /api/admin/nodes/{id}/self-upgrade", a.requireAdmin(a.handleAdminNodeSelfUpgrade))
	mux.HandleFunc("DELETE /api/admin/nodes/{id}", a.requireAdmin(a.handleAdminNodeDelete))
	mux.HandleFunc("GET /api/admin/nodes/{id}/{action}", a.requireAdmin(a.handleAdminNodeOrOnboardingActionGet))
	mux.HandleFunc("POST /api/admin/nodes/{id}/bundle", a.requireAdmin(a.handleAdminNodeBundle))
	mux.HandleFunc("GET /api/admin/exchange/stats", a.requireAdmin(a.handleAdminExchangeStats))
	mux.HandleFunc("POST /api/admin/exchange/gc", a.requireAdmin(a.handleAdminExchangeGC))
	mux.HandleFunc("GET /api/admin/team/roles/{id}/kit", a.requireAdmin(a.handleAdminTeamRoleKitGet))
	mux.HandleFunc("DELETE /api/admin/team/roles/{id}/kit/skills/{name}", a.requireAdmin(a.handleAdminTeamRoleKitDeleteSkill))
	mux.HandleFunc("DELETE /api/admin/team/roles/{id}/kit/tools/{name}", a.requireAdmin(a.handleAdminTeamRoleKitDeleteTool))
	mux.HandleFunc("POST /api/admin/team/projects/{id}/pause", a.requireAdmin(a.handleAdminTeamProjectPause))
	mux.HandleFunc("POST /api/admin/team/projects/{id}/resume", a.requireAdmin(a.handleAdminTeamProjectResume))
	mux.HandleFunc("PUT /api/admin/team/projects/{id}/workspace", a.requireAdmin(a.handleAdminTeamProjectWorkspaceUpdate))
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		mux.HandleFunc(method+" /api/admin/nodes/{id}/proxy/{port}/{rest...}", a.requireAdmin(a.handleAdminNodePortProxy))
		mux.HandleFunc(method+" /api/team/v1/", a.serveTeamToolHTTP)
		mux.HandleFunc(method+" /api/", handleUnknownAPIPath)
	}
	mux.HandleFunc("GET /v1/status", a.requireAdmin(a.handleStatus))
}

func (a *App) ConfigureAdmin(opts AdminRuntimeOptions) {
	loadConfig := opts.LoadConfig
	if loadConfig == nil {
		configPath := strings.TrimSpace(opts.ConfigPath)
		if configPath != "" {
			loadConfig = func() (config.LoadedAppConfig, error) {
				return config.LoadAppConfigAtPath(configPath)
			}
		} else {
			loadConfig = config.LoadAppConfig
		}
	}

	a.mu.Lock()
	a.antigravityModels.invalidate()
	a.admin = adminRuntimeState{
		loadConfig:           loadConfig,
		services:             opts.Services,
		adminListenHost:      opts.AdminListenHost,
		adminListenPort:      opts.AdminListenPort,
		adminURL:             opts.AdminURL,
		setupURL:             opts.SetupURL,
		sshSession:           opts.SSHSession,
		setupRequired:        opts.SetupRequired,
		envOverrideActive:    opts.EnvOverrideActive,
		envOverrideGatewayID: opts.EnvOverrideGatewayID,
	}
	a.mu.Unlock()
	a.syncSingleChatDefaultsFromConfig()
	a.reconcileProfileCatalogMigration()
}

func (a *App) adminPrefixMux(base http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin":
			http.Redirect(w, r, "/admin/", http.StatusFound)
			return
		case "/admin/":
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			a.handleAdminPage(w, r)
			return
		}

		if !strings.HasPrefix(r.URL.Path, "/admin/") {
			http.NotFound(w, r)
			return
		}

		rewritten := r.Clone(r.Context())
		rewritten.URL.Path = strings.TrimPrefix(r.URL.Path, "/admin")
		if rewritten.URL.Path == "" {
			rewritten.URL.Path = "/"
		}
		if rawPath := strings.TrimPrefix(r.URL.RawPath, "/admin"); rawPath != "" {
			rewritten.URL.RawPath = rawPath
		}
		rewritten.RequestURI = ""
		base.ServeHTTP(w, rewritten)
	})
}

func (a *App) EnableSetupAccess(ttl time.Duration) (string, time.Time, error) {
	token, expiresAt, err := a.adminAuth.EnableSetupToken(ttl)
	if err != nil {
		return "", time.Time{}, err
	}
	return token, expiresAt, nil
}

func (a *App) DisableSetupAccess() {
	a.adminAuth.DisableSetupToken()
}

func (a *App) handleRootPage(w http.ResponseWriter, r *http.Request) {
	if token := strings.TrimSpace(r.URL.Query().Get("token")); token != "" {
		http.Redirect(w, r, "/setup?token="+url.QueryEscape(token), http.StatusSeeOther)
		return
	}
	writeRootHelpPage(w)
}

func handleUnknownAPIPath(w http.ResponseWriter, _ *http.Request) {
	writeAPIError(w, http.StatusNotFound, apiError{
		Code:    "api_not_found",
		Message: "api endpoint not found",
	})
}

func (a *App) handleAdminPage(w http.ResponseWriter, r *http.Request) {
	if token := strings.TrimSpace(r.URL.Query().Get("token")); token != "" {
		http.Redirect(w, r, "/setup?token="+url.QueryEscape(token), http.StatusSeeOther)
		return
	}

	auth := a.requestAuth(r)
	if !a.authAllowsAdmin(auth) {
		writePageUnauthorized(w, "admin access is limited to localhost in this stage")
		return
	}
	writeAdminAppShell(w)
}

func (a *App) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	if token := strings.TrimSpace(r.URL.Query().Get("token")); token != "" {
		value, expiresAt, err := a.adminAuth.ExchangeSetupToken(token)
		if err != nil {
			http.SetCookie(w, adminauth.ExpiredSessionCookie())
			writePageError(w, http.StatusUnauthorized, "exchange setup token", err)
			return
		}
		http.SetCookie(w, adminauth.SessionCookie(value, expiresAt))
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}

	auth := a.requestAuth(r)
	if !a.authAllowsSetup(auth) {
		writePageUnauthorized(w, "setup access requires the startup token link or localhost access")
		return
	}
	writeAdminAppShell(w)
}

func (a *App) handleKeepalive(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":  true,
		"now": time.Now().UTC().Format(time.RFC3339),
	})
}

func (a *App) handleBootstrapState(w http.ResponseWriter, r *http.Request) {
	payload, err := a.bootstrapState(a.requestAuth(r))
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "bootstrap_state_unavailable",
			Message: "failed to load bootstrap state",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (a *App) handleSetupComplete(w http.ResponseWriter, r *http.Request) {
	state, err := a.bootstrapState(a.requestAuth(r))
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "bootstrap_state_unavailable",
			Message: "failed to load bootstrap state",
			Details: err.Error(),
		})
		return
	}
	if state.SetupRequired {
		workflow, workflowErr := a.buildOnboardingWorkflow("")
		if workflowErr != nil {
			writeAPIError(w, http.StatusConflict, apiError{
				Code:    "setup_incomplete",
				Message: "setup is not ready to complete yet",
			})
			return
		}
		writeAPIError(w, http.StatusConflict, apiError{
			Code:    "setup_incomplete",
			Message: "setup is not ready to complete yet",
			Details: workflow.Completion.BlockingReason,
		})
		return
	}

	a.DisableSetupAccess()
	http.SetCookie(w, adminauth.ExpiredSessionCookie())

	message := "setup access disabled; continue in the local admin page"
	if state.SSHSession {
		message = "setup access disabled; remote admin remains limited to localhost in this stage"
	}
	writeJSON(w, http.StatusOK, setupCompleteResponse{
		SetupRequired: false,
		AdminURL:      state.Admin.URL,
		Message:       message,
	})
}

func (a *App) handleRuntimeStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.runtimeStatusPayload())
}

func (a *App) handleAdminConfig(w http.ResponseWriter, _ *http.Request) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, adminConfigResponse{
		Path:   loaded.Path,
		Config: redactAdminConfig(loaded.Config),
	})
}

func (a *App) requireSetup(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := a.requestAuth(r)
		if !a.authAllowsSetup(auth) {
			writeAPIError(w, http.StatusUnauthorized, apiError{
				Code:    "setup_auth_required",
				Message: "setup access requires localhost or a valid setup session",
			})
			return
		}
		next(w, r)
	}
}

func (a *App) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := a.requestAuth(r)
		if !a.authAllowsAdmin(auth) {
			writeAPIError(w, http.StatusUnauthorized, apiError{
				Code:    "admin_auth_required",
				Message: "admin access is currently limited to localhost",
			})
			return
		}
		next(w, r)
	}
}

func (a *App) requestAuth(r *http.Request) requestAuthState {
	if adminauth.IsLoopbackRequest(r) {
		return requestAuthState{
			Authenticated:   true,
			TrustedLoopback: true,
			Scope:           adminauth.ScopeAdmin,
		}
	}

	cookie, err := r.Cookie(adminauth.CookieName)
	if err != nil {
		return requestAuthState{}
	}
	session, err := a.adminAuth.ParseSession(cookie.Value)
	if err != nil {
		return requestAuthState{}
	}
	return requestAuthState{
		Authenticated: true,
		Scope:         session.Scope,
		ExpiresAt:     session.ExpiresAt,
	}
}

func (a *App) authAllowsSetup(auth requestAuthState) bool {
	return auth.TrustedLoopback || auth.Scope == adminauth.ScopeSetup || auth.Scope == adminauth.ScopeAdmin
}

func (a *App) authAllowsAdmin(auth requestAuthState) bool {
	return auth.TrustedLoopback || auth.Scope == adminauth.ScopeAdmin
}

func (a *App) bootstrapState(auth requestAuthState) (bootstrapStatePayload, error) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return bootstrapStatePayload{}, err
	}

	a.mu.Lock()
	admin := a.admin
	headlessBin := a.headlessRuntime.BinaryPath
	a.mu.Unlock()

	setupRequired := requiresSetup(loaded.Config, admin.services, headlessBin)
	if auth.Scope == adminauth.ScopeSetup {
		workflow, err := a.buildOnboardingWorkflow("")
		if err != nil {
			return bootstrapStatePayload{}, err
		}
		// An active setup session should stay inside setup until the full onboarding workflow is resolved.
		setupRequired = workflow.Completion.SetupRequired
	}
	setupEnabled, setupExpiresAt := a.adminAuth.SetupStatus()
	gateways := gatewayStatuses(a.gateway)
	enabledCount := 0
	configuredCount := 0
	for _, app := range loaded.Config.Feishu.Apps {
		if app.Enabled == nil || *app.Enabled {
			enabledCount++
		}
		if strings.TrimSpace(app.AppID) != "" && strings.TrimSpace(app.AppSecret) != "" {
			configuredCount++
		}
	}

	var expiresAt *time.Time
	if auth.ExpiresAt.After(time.Time{}) {
		value := auth.ExpiresAt.UTC()
		expiresAt = &value
	}
	var setupTokenExpiresAt *time.Time
	if setupEnabled {
		value := setupExpiresAt.UTC()
		setupTokenExpiresAt = &value
	}

	return bootstrapStatePayload{
		Phase:         bootstrapPhase(setupRequired, gateways),
		SetupRequired: setupRequired,
		SSHSession:    admin.sshSession,
		Product: bootstrapProductPayload{
			Name:             "Codex Remote Feishu",
			Version:          strings.TrimSpace(a.serverIdentity.Version),
			BuildFingerprint: strings.TrimSpace(a.serverIdentity.BuildFingerprint),
		},
		Session: bootstrapSessionPayload{
			Authenticated:   auth.Authenticated,
			TrustedLoopback: auth.TrustedLoopback,
			Scope:           string(auth.Scope),
			ExpiresAt:       expiresAt,
		},
		Config: bootstrapConfigPayload{
			Path:    loaded.Path,
			Version: loaded.Config.Version,
		},
		Relay: bootstrapRelayPayload{
			ListenHost: admin.services.RelayHost,
			ListenPort: admin.services.RelayPort,
			ServerURL:  loaded.Config.Relay.ServerURL,
		},
		Admin: bootstrapAdminPayload{
			ListenHost:          admin.adminListenHost,
			ListenPort:          admin.adminListenPort,
			URL:                 admin.adminURL,
			SetupURL:            admin.setupURL,
			SetupTokenRequired:  setupRequired && !a.authAllowsSetup(auth),
			SetupTokenExpiresAt: setupTokenExpiresAt,
		},
		ExternalAccess: bootstrapExternalAccessPayload{
			NetworkMode: loaded.Config.ExternalAccess.NetworkMode,
		},
		Feishu: bootstrapFeishuPayload{
			AppCount:              len(loaded.Config.Feishu.Apps),
			EnabledAppCount:       enabledCount,
			ConfiguredAppCount:    configuredCount,
			RuntimeConfiguredApps: configuredRuntimeAppCount(loaded.Config, admin.services),
		},
		Gateways: gateways,
	}, nil
}

func (a *App) loadAdminConfig() (config.LoadedAppConfig, error) {
	loadConfig := a.admin.loadConfig
	if loadConfig == nil {
		return config.LoadAppConfig()
	}
	return loadConfig()
}

func gatewayStatuses(gateway feishu.Gateway) []feishu.GatewayStatus {
	statusSource, ok := gateway.(interface{ Status() []feishu.GatewayStatus })
	if !ok {
		return nil
	}
	return statusSource.Status()
}

func bootstrapPhase(setupRequired bool, gateways []feishu.GatewayStatus) string {
	if setupRequired {
		return "uninitialized"
	}
	hasConnected := false
	for _, gateway := range gateways {
		switch gateway.State {
		case feishu.GatewayStateConnected:
			hasConnected = true
		case feishu.GatewayStateDisabled:
		default:
			return "ready_degraded"
		}
	}
	if !hasConnected {
		return "ready_degraded"
	}
	return "ready"
}

func redactAdminConfig(cfg config.AppConfig) adminConfigView {
	view := adminConfigView{
		Version: cfg.Version,
		Relay:   cfg.Relay,
		Admin:   cfg.Admin,
		Tool:    cfg.Tool,
		Wrapper: cfg.Wrapper,
		Codex:   adminPersistedCodexSettingsView(cfg),
		Claude:  adminPersistedClaudeSettingsView(cfg),
		Debug:   cfg.Debug,
		Storage: cfg.Storage,
		Feishu: adminFeishuSettingsView{
			UseSystemProxy: cfg.Feishu.UseSystemProxy,
		},
	}
	for _, provider := range config.NormalizeModelProviders(cfg.ModelProviders) {
		view.ModelProviders = append(view.ModelProviders, adminModelProviderViewFromConfig(cfg, provider))
	}
	for _, app := range cfg.Feishu.Apps {
		view.Feishu.Apps = append(view.Feishu.Apps, adminFeishuAppView{
			ID:         app.ID,
			Name:       app.Name,
			AppID:      app.AppID,
			HasSecret:  strings.TrimSpace(app.AppSecret) != "",
			Enabled:    app.Enabled == nil || *app.Enabled,
			VerifiedAt: app.VerifiedAt,
		})
	}
	return view
}

func (a *App) runtimeStatusPayload() runtimeStatusPayload {
	a.mu.Lock()
	defer a.mu.Unlock()
	surfaces := a.service.Surfaces()
	return runtimeStatusPayload{
		Instances:          a.service.Instances(),
		Surfaces:           surfaces,
		SurfaceStatuses:    a.runtimeSurfaceStatusesLocked(surfaces),
		Gateways:           gatewayStatuses(a.gateway),
		PendingRemoteTurns: a.service.PendingRemoteTurns(),
		ActiveRemoteTurns:  a.service.ActiveRemoteTurns(),
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAPIError(w http.ResponseWriter, status int, apiErr apiError) {
	writeJSON(w, status, apiErrorPayload{Error: apiErr})
}

func writePageUnauthorized(w http.ResponseWriter, message string) {
	writePageError(w, http.StatusUnauthorized, "access denied", errors.New(message))
}

func writePageError(w http.ResponseWriter, status int, title string, err error) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<!doctype html><html><body style=\"font-family: sans-serif; padding: 32px;\"><h1>%s</h1><p>%s</p></body></html>", html.EscapeString(title), html.EscapeString(err.Error()))
}

func writeRootHelpPage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, `<!doctype html><html><body style="font-family: sans-serif; padding: 32px;">
<h1>Codex Remote</h1>
<p>Admin entry has moved to <a href="/admin/">/admin/</a>.</p>
<p>Setup remains available at <a href="/setup">/setup</a>.</p>
<p>This root page is intentionally lightweight so external access can keep separate module prefixes.</p>
</body></html>`)
}

func handleBrandLogoSVG(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(branding.LogoSVG())
}

func writeAdminAppShell(w http.ResponseWriter) {
	indexHTML, err := adminui.IndexHTML()
	if err != nil {
		writePageError(w, http.StatusInternalServerError, "admin ui unavailable", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(indexHTML)
}
