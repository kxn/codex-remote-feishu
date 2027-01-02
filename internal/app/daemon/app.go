package daemon

import (
	"context"
	"log"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/app/adminauth"
	"github.com/kxn/codex-remote-feishu/internal/app/backendquota"
	"github.com/kxn/codex-remote-feishu/internal/app/codexprofile"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/goalinterlockstore"
	headlessruntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	toolruntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/toolruntime"
	upgraderuntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/upgraderuntime"
	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/relayurl"
	"github.com/kxn/codex-remote-feishu/internal/core/renderer"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/externalaccess"
	"github.com/kxn/codex-remote-feishu/internal/modelcard"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

type HeadlessRuntimeConfig struct {
	BinaryPath         string
	CodexRealBinary    string
	ConfigPath         string
	InitialBasePATH    string
	InitialBasePATHSet bool
	BaseEnv            []string
	DynamicShellEnv    bool
	Paths              relayruntime.Paths
	LaunchArgs         []string
	IdleTTL            time.Duration
	KillGrace          time.Duration
	StartTTL           time.Duration

	IdleRefreshInterval time.Duration
	IdleRefreshTimeout  time.Duration
	MinIdle             int
}

type ExternalAccessRuntimeConfig struct {
	Settings      externalAccessSettingsView
	CurrentBinary string
}

type externalAccessSettingsView struct {
	ListenHost                 string
	ListenPort                 int
	NetworkMode                string
	DefaultLinkTTL             time.Duration
	DefaultSessionTTL          time.Duration
	ProviderKind               string
	ProviderLazyStart          bool
	TryCloudflareBinaryPath    string
	TryCloudflareLaunchTimeout time.Duration
	TryCloudflareMetricsPort   int
	TryCloudflareLogPath       string
}

type pendingThreadHistoryRead struct {
	SurfaceSessionID string
	InstanceID       string
	ThreadID         string
}

type pendingMCPOAuthLogin struct {
	SurfaceSessionID string
	InstanceID       string
	ThreadID         string
	ServerName       string
}

type App struct {
	service             *orchestrator.Service
	projector           *feishu.Projector
	gateway             feishu.Gateway
	finalBlockPreviewer previewpkg.FinalBlockPreviewService
	relay               *relayws.Server
	serverIdentity      agentproto.ServerIdentity
	debugRelayFlow      bool
	rawLogger           *debuglog.RawLogger
	conversationTrace   conversationTracer

	groupHandlerMu sync.RWMutex
	groupHandler   GroupActionHandler

	roleDMHandlerMu sync.RWMutex
	roleDMHandler   RoleDMActionHandler

	teamCarrierMu sync.RWMutex
	teamCarrier   TeamCarrierHandler

	teamToolMu sync.RWMutex
	teamTool   http.Handler

	teamRuntimeMu        sync.Mutex
	teamRuntime          *TeamRuntime
	teamPrimaryGatewayFn func(string) string

	nodeHubMu            sync.RWMutex
	nodeHub              *nodehub.Server
	nodeHubServeCtx      context.Context
	nodeStoreMu          sync.Mutex
	nodeStore            *team.Store
	localFingerprintOnce sync.Once
	localFingerprint     string
	remoteSessionsMu     sync.RWMutex
	remoteSessions       map[string]*remoteSingleChatSession
	remotePendingKills   map[string][]chan struct{}
	remoteIngress        *remoteSessionIngress
	singleChatExchangeMu sync.Mutex
	singleChatExchange   *exchange.LocalCASStore
	localCapCacheMu      sync.RWMutex
	localCapCache        *team.NodeCapabilitySummary
	localCapCachedAt     time.Time
	remoteDataCache      *remoteSingleChatDataCache

	relayServer *http.Server
	apiServer   *http.Server
	pprofServer *http.Server
	toolRuntime toolruntime.State

	daemonStartedAt   time.Time
	daemonLifecycleID string
	shutdownStarted   bool
	shuttingDown      bool

	commandSeq           uint64
	mu                   sync.Mutex
	shutdownMu           sync.Mutex
	adminConfigMu        sync.Mutex
	feishuApplyMu        sync.Mutex
	listenMu             sync.Mutex
	ingressRunMu         sync.Mutex
	relayConnMu          sync.Mutex
	upgradeStateIOMu     sync.Mutex
	workspaceSourceMu    sync.Mutex
	workspaceSourceLocks map[string]*sync.Mutex

	pendingGlobalRuntimeNotices   map[string][]eventcontract.Event
	runtimeNoticeFlushes          map[string]*runtimeNoticeFlush
	recentGlobalRuntimeNotices    map[string]map[string]time.Time
	headlessRuntime               HeadlessRuntimeConfig
	managedHeadlessRuntime        headlessruntime.State
	backendMaintenance            sync.WaitGroup
	pendingThreadHistoryReads     map[string]pendingThreadHistoryRead
	pendingMCPOAuthLogins         map[string]pendingMCPOAuthLogin
	finalSuggestionCards          map[string]*finalSuggestionCardSnapshot
	gitWorkspaceImports           map[string]*cancellablePickerRuntime
	gitWorkspaceWorktrees         map[string]*cancellablePickerRuntime
	startHeadless                 func(relayruntime.HeadlessLaunchOptions) (int, error)
	runCodexCapabilityPreflight   func(context.Context, codexprofile.CapabilityPreflightOptions) (codexprofile.CapabilityPreflightObservation, error)
	runCodexOAuthProbe            func(context.Context, codexprofile.OAuthProbeOptions) (codexprofile.OAuthProbeObservation, error)
	runCodexNativeConfigProbe     func(context.Context, codexprofile.NativeConfigProbeOptions) (codexprofile.NativeConfigObservation, error)
	probeClaudeNative             func([]string) (bool, string)
	probeCodexNative              func([]string, state.CodexNativeConnectionEvidence, []string, state.CodexOAuthProfileState, bool) (bool, string)
	probeOpenCodeNative           func([]string) (bool, string)
	probeDetachedModelCatalog     func(context.Context, agentproto.Backend, string) (*agentproto.ModelCatalogSnapshot, error)
	detachedModelProbeInFlight    map[string]bool
	detachedModelProbeFetchedAt   map[string]time.Time
	stopProcess                   func(int, time.Duration) error
	sendAgentCommand              func(string, agentproto.Command) error
	ingress                       *ingressPump
	ingressCancel                 context.CancelFunc
	ingressStarted                bool
	ingressWG                     sync.WaitGroup
	gatewayRunCancel              context.CancelFunc
	gatewayRunDone                chan struct{}
	relayConnections              map[string]*relayConnectionState
	feishuRuntime                 feishuRuntimeState
	daemonAsyncRuntime            daemonAsyncRuntimeState
	botCapabilitySettingsState    botCapabilitySettingsRuntimeState
	feishuBotIdentityState        feishuBotIdentityRuntimeState
	feishuFactsState              feishuFactsRuntimeState
	feishuRoomState               feishuRoomRuntimeState
	claudeWorkspaceProfileState   claudeWorkspaceProfileRuntimeState
	profileContextPreferenceState profileContextPreferenceRuntimeState
	codexRuntimeCapability        codexRuntimeCapabilityState
	codexOAuthProfileState        codexOAuthProfileRuntimeState
	codexNativeConnection         codexNativeConnectionRuntimeState
	accountQuota                  *backendquota.Manager
	accountQuotaCustom            bool
	goalInterlockRuntime          persistedStoreRuntimeState[*goalinterlockstore.Store]
	profileCatalogMigrationErr    error

	adminAuth                  *adminauth.Manager
	admin                      adminRuntimeState
	antigravityModels          antigravityModelsCache
	modelCardMu                sync.RWMutex
	modelCardStore             *modelcard.Store
	modelDiscoverClient        *http.Client
	persistedCatalog           *daemonPersistedThreadCatalog
	externalAccess             *externalaccess.Service
	externalAccessRuntime      ExternalAccessRuntimeConfig
	externalAccessShutdownWait chan struct{}
	desktopSession             desktopSessionRuntimeState
	webPreviewGrants           map[string]*previewGrantRecord
	surfaceResumeRuntime       surfaceResumeRuntimeState
	backendDriftRuntime        backendDriftRuntimeState
	upgradeRuntime             upgraderuntime.State

	relayListener          net.Listener
	apiListener            net.Listener
	pprofListener          net.Listener
	externalAccessListener net.Listener
	externalAccessServer   *http.Server

	shutdownGracePeriod        time.Duration
	shutdownNoticeTimeout      time.Duration
	gatewayStopTimeout         time.Duration
	shutdownDrainTimeout       time.Duration
	shutdownDrainPoll          time.Duration
	shutdownForceKillGrace     time.Duration
	gatewayApplyTimeout        time.Duration
	finalPreviewTimeout        time.Duration
	secondChancePreviewTimeout time.Duration
	commandAnchorRecallDelay   time.Duration

	lifecycleCtx    context.Context
	lifecycleCancel context.CancelFunc
}

func New(relayAddr, apiAddr string, gateway feishu.Gateway, serverIdentity agentproto.ServerIdentity) *App {
	if gateway == nil {
		gateway = feishu.NopGateway{}
	}
	daemonStartedAt := serverIdentity.StartedAt.UTC()
	if daemonStartedAt.IsZero() {
		daemonStartedAt = time.Now().UTC()
	}
	authManager, err := adminauth.NewManager(adminauth.ManagerOptions{})
	if err != nil {
		panic(err)
	}
	lifecycleCtx, lifecycleCancel := context.WithCancel(context.Background())
	app := &App{
		service: orchestrator.NewService(time.Now, orchestrator.Config{
			TurnHandoffWait: 800 * time.Millisecond,
			GitAvailable:    gitExecutableAvailable(),
		}, renderer.NewPlanner()),
		projector:                   feishu.NewProjector(),
		gateway:                     gateway,
		serverIdentity:              serverIdentity,
		daemonStartedAt:             daemonStartedAt,
		daemonLifecycleID:           daemonLifecycleID(serverIdentity, daemonStartedAt),
		pendingGlobalRuntimeNotices: map[string][]eventcontract.Event{},
		runtimeNoticeFlushes:        map[string]*runtimeNoticeFlush{},
		recentGlobalRuntimeNotices:  map[string]map[string]time.Time{},
		managedHeadlessRuntime:      headlessruntime.NewState(),
		claudeWorkspaceProfileState: claudeWorkspaceProfileRuntimeState{},
		surfaceResumeRuntime:        newSurfaceResumeRuntimeState(),
		backendDriftRuntime:         newBackendDriftRuntimeState(daemonStartedAt),
		upgradeRuntime:              upgraderuntime.NewState(),
		feishuRuntime:               newFeishuRuntimeState(),
		pendingThreadHistoryReads:   map[string]pendingThreadHistoryRead{},
		pendingMCPOAuthLogins:       map[string]pendingMCPOAuthLogin{},
		finalSuggestionCards:        map[string]*finalSuggestionCardSnapshot{},
		gitWorkspaceImports:         map[string]*cancellablePickerRuntime{},
		gitWorkspaceWorktrees:       map[string]*cancellablePickerRuntime{},
		startHeadless:               relayruntime.StartDetachedWrapper,
		runCodexCapabilityPreflight: codexprofile.RunCapabilityPreflight,
		runCodexOAuthProbe:          codexprofile.RunOAuthProbe,
		runCodexNativeConfigProbe:   codexprofile.RunNativeConfigProbe,
		probeClaudeNative:           probeClaudeNativeAvailability,
		probeCodexNative:            probeCodexNativeAvailability,
		probeOpenCodeNative:         probeOpenCodeNativeAvailability,
		detachedModelProbeInFlight:  map[string]bool{},
		detachedModelProbeFetchedAt: map[string]time.Time{},
		accountQuota:                backendquota.NewDefaultManager(),
		stopProcess:                 relayruntime.TerminateProcess,
		ingress:                     newIngressPump(),
		relayConnections:            map[string]*relayConnectionState{},
		remoteSessions:              map[string]*remoteSingleChatSession{},
		remotePendingKills:          map[string][]chan struct{}{},
		remoteDataCache:             newRemoteSingleChatDataCache(),
		adminAuth:                   authManager,
		webPreviewGrants:            map[string]*previewGrantRecord{},
		shutdownGracePeriod:         5 * time.Second,
		shutdownNoticeTimeout:       2 * time.Second,
		gatewayStopTimeout:          3 * time.Second,
		shutdownDrainTimeout:        3 * time.Second,
		shutdownDrainPoll:           50 * time.Millisecond,
		shutdownForceKillGrace:      0,
		gatewayApplyTimeout:         30 * time.Second,
		finalPreviewTimeout:         8 * time.Second,
		secondChancePreviewTimeout:  90 * time.Second,
		commandAnchorRecallDelay:    8 * time.Second,
		lifecycleCtx:                lifecycleCtx,
		lifecycleCancel:             lifecycleCancel,
	}
	app.service.SetPrimaryBotPermissionChecker(app)
	app.service.SetNodeCatalogProvider(daemonNodeCatalogProvider{app: app})
	app.service.SetRemoteDirectoryLister(daemonRemoteDirectoryLister{app: app})
	app.service.SetRemoteWorkspaceCatalogProvider(daemonRemoteWorkspaceCatalogProvider{app: app})
	app.projector.SetSnapshotBinary(formatStatusSnapshotBinary(serverIdentity))
	app.projector.SetMenuHomeVersion(serverIdentity.Version)
	app.upgradeRuntime.Lookup = app.defaultReleaseLookup
	app.upgradeRuntime.DevManifest = app.defaultDevManifestLookup
	app.feishuRuntime.registration = newLiveFeishuRegistrationRunner()
	app.relay = relayws.NewServer(relayws.ServerCallbacks{
		OnHello:      app.enqueueHello,
		OnEvents:     app.enqueueEvents,
		OnCommandAck: app.enqueueCommandAck,
		OnDisconnect: app.enqueueDisconnect,
	})
	app.sendAgentCommand = app.dispatchAgentCommand
	app.relay.SetServerIdentity(serverIdentity)

	relayMux := http.NewServeMux()
	relayMux.Handle("GET "+relayurl.AgentPath, app.relay)
	relayMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	app.relayServer = &http.Server{Addr: relayAddr, Handler: relayMux}

	apiMux := http.NewServeMux()
	app.registerAPIRoutes(apiMux)
	consoleMux := http.NewServeMux()
	app.registerConsoleRoutes(consoleMux)

	app.apiServer = &http.Server{
		Addr: apiAddr,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/admin":
				http.Redirect(w, r, "/admin/", http.StatusFound)
				return
			case strings.HasPrefix(r.URL.Path, "/admin/"):
				app.adminPrefixMux(apiMux).ServeHTTP(w, r)
				return
			case r.URL.Path == "/console":
				target := "/console/"
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			case strings.HasPrefix(r.URL.Path, "/console/"):
				app.consolePrefixMux(consoleMux).ServeHTTP(w, r)
				return
			default:
				apiMux.ServeHTTP(w, r)
			}
		}),
	}
	return app
}

func gitExecutableAvailable() bool {
	_, err := exec.LookPath("git")
	return err == nil
}

func (a *App) SetHeadlessRuntime(cfg HeadlessRuntimeConfig) {
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = 2 * time.Hour
	}
	if cfg.KillGrace <= 0 {
		cfg.KillGrace = 3 * time.Second
	}
	if cfg.StartTTL <= 0 {
		cfg.StartTTL = 45 * time.Second
	}
	if cfg.IdleRefreshInterval <= 0 {
		cfg.IdleRefreshInterval = 10 * time.Minute
	}
	if cfg.IdleRefreshTimeout <= 0 {
		cfg.IdleRefreshTimeout = 30 * time.Second
	}
	if cfg.MinIdle < 0 {
		cfg.MinIdle = 0
	}
	cfg.BaseEnv = append([]string{}, cfg.BaseEnv...)
	cfg.LaunchArgs = append([]string{}, cfg.LaunchArgs...)
	if !cfg.InitialBasePATHSet && strings.TrimSpace(cfg.InitialBasePATH) == "" && len(cfg.BaseEnv) > 0 {
		if runtime.GOOS == "windows" {
			cfg.InitialBasePATH = strings.TrimSpace(envutil.LookupFoldOrEmpty(cfg.BaseEnv, "PATH"))
		} else {
			cfg.InitialBasePATH = strings.TrimSpace(envutil.LookupOrEmpty(cfg.BaseEnv, "PATH"))
		}
		cfg.InitialBasePATHSet = true
	}
	a.mu.Lock()
	a.headlessRuntime = cfg
	a.syncCodexNativeDefaultsLocked()
	a.configureFeishuBotIdentityStateLocked(cfg.Paths.StateDir)
	a.configureFeishuFactsStateLocked(cfg.Paths.StateDir)
	a.configureBotCapabilitySettingsStateLocked(cfg.Paths.StateDir)
	a.configureFeishuRoomStateLocked(cfg.Paths.StateDir)
	a.configureClaudeWorkspaceProfileStateLocked(cfg.Paths.StateDir)
	a.configureProfileContextPreferenceStateLocked(cfg.Paths.StateDir)
	a.configureCodexOAuthProfileStateLocked(cfg.Paths.StateDir)
	a.configureSurfaceResumeStateLocked(cfg.Paths.StateDir)
	a.configureGoalInterlockStateLocked(cfg.Paths.StateDir)
	a.syncClaudeWorkspaceProfileStateLocked()
	a.syncBotCapabilitySettingsStateLocked()
	a.syncFeishuRoomStateLocked()
	a.syncSurfaceResumeStateLocked(nil)
	a.mu.Unlock()
	a.configureModelCardStore(cfg.Paths.StateDir)
	a.syncSingleChatDefaultsFromConfig()
	a.reconcileProfileCatalogMigration()
	if tr := a.activeTeamRuntime(); tr != nil && tr.Store != nil {
		if err := a.reconcileBoundTeamRoleGateways(context.Background(), tr.Store); err != nil {
			log.Printf("reconcile bound team role gateways after headless runtime config failed: %v", err)
		}
	}
}

func (a *App) snapshotHeadlessRuntime() HeadlessRuntimeConfig {
	if a == nil {
		return HeadlessRuntimeConfig{}
	}
	a.mu.Lock()
	cfg := a.headlessRuntime
	cfg.BaseEnv = append([]string(nil), cfg.BaseEnv...)
	cfg.LaunchArgs = append([]string(nil), cfg.LaunchArgs...)
	a.mu.Unlock()
	return cfg
}

func (a *App) SetToolRuntime(cfg toolruntime.Config) {
	a.toolRuntime.Configure(cfg, a.newToolRuntimeHandler())
}

func (a *App) SetFinalBlockPreviewer(previewer previewpkg.FinalBlockPreviewService) {
	a.finalBlockPreviewer = previewer
	if configurable, ok := previewer.(previewpkg.WebPreviewConfigurable); ok {
		configurable.SetWebPreviewPublisher(daemonWebPreviewPublisher{app: a})
	}
	a.configureExternalBlobOpener(previewer)
	a.configureRemotePreview(previewer)
}

func (a *App) uiDeliveryParentContext() context.Context {
	if a != nil && a.lifecycleCtx != nil {
		return a.lifecycleCtx
	}
	return context.Background()
}

func (a *App) SetDebugRelayFlow(enabled bool) {
	a.debugRelayFlow = enabled
}

func (a *App) SetRawLogger(logger *debuglog.RawLogger) {
	a.rawLogger = logger
	a.relay.SetRawLogger(logger)
}

func (a *App) SetConversationTrace(logger conversationTracer) {
	a.conversationTrace = logger
}

func (a *App) debugf(format string, args ...any) {
	if a.debugRelayFlow {
		log.Printf("relay flow daemon: "+format, args...)
	}
}

func (a *App) Bind() error {
	a.listenMu.Lock()
	defer a.listenMu.Unlock()

	var createdRelay bool
	if a.relayListener == nil {
		relayListener, err := net.Listen("tcp", a.relayServer.Addr)
		if err != nil {
			return err
		}
		a.relayListener = relayListener
		createdRelay = true
	}

	if a.apiListener == nil {
		apiListener, err := net.Listen("tcp", a.apiServer.Addr)
		if err != nil {
			if createdRelay {
				_ = a.relayListener.Close()
				a.relayListener = nil
			}
			return err
		}
		a.apiListener = apiListener
	}

	if err := a.toolRuntime.BindLocked(); err != nil {
		if createdRelay {
			_ = a.relayListener.Close()
			a.relayListener = nil
		}
		if a.apiListener != nil {
			_ = a.apiListener.Close()
			a.apiListener = nil
		}
		return err
	}

	a.bindPprofListenerLocked()
	if nh := a.activeNodeHub(); nh != nil {
		if err := nh.Bind(); err != nil {
			if createdRelay {
				_ = a.relayListener.Close()
				a.relayListener = nil
			}
			if a.apiListener != nil {
				_ = a.apiListener.Close()
				a.apiListener = nil
			}
			if a.toolRuntime.Listener != nil {
				_ = a.toolRuntime.Listener.Close()
				a.toolRuntime.Listener = nil
				a.toolRuntime.RemoveStateLocked()
			}
			return err
		}
	}
	return nil
}

func (a *App) Run(ctx context.Context) error {
	if err := a.Bind(); err != nil {
		return err
	}

	a.listenMu.Lock()
	relayListener := a.relayListener
	apiListener := a.apiListener
	pprofListener := a.pprofListener
	pprofServer := a.pprofServer
	toolListener := a.toolRuntime.Listener
	toolServer := a.toolRuntime.Server
	a.listenMu.Unlock()

	errCh := make(chan error, 5)
	// The setup page is opened before Run reaches this point. Start the API
	// server before startup probes so local setup does not wait for them.
	go func() {
		if err := a.apiServer.Serve(apiListener); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()
	managedUpdateCtx, cancelManagedUpdates := context.WithCancel(ctx)
	defer cancelManagedUpdates()
	go a.runModelCardUpdates(managedUpdateCtx)
	a.ensureCodexRuntimeCapability(ctx)
	a.ensureCodexNativeConnectionEvidence(ctx)
	a.startIngressPump(ctx, errCh)
	a.requestCodexOAuthProbe(ctx, false)

	go func() {
		if err := a.relayServer.Serve(relayListener); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()
	if err := a.startTeamRuntimeIfConfigured(ctx); err != nil {
		_ = a.Shutdown(context.Background())
		return err
	}
	if toolServer != nil && toolListener != nil {
		go func() {
			if err := toolServer.Serve(toolListener); err != nil && err != http.ErrServerClosed {
				errCh <- err
			}
		}()
	}
	if pprofServer != nil && pprofListener != nil {
		go func() {
			if err := pprofServer.Serve(pprofListener); err != nil && err != http.ErrServerClosed {
				log.Printf("pprof server stopped: %v", err)
			}
		}()
	}
	a.nodeHubMu.Lock()
	a.nodeHubServeCtx = ctx
	a.nodeHubMu.Unlock()
	defer func() {
		a.nodeHubMu.Lock()
		a.nodeHubServeCtx = nil
		a.nodeHubMu.Unlock()
	}()
	if nh := a.activeNodeHub(); nh != nil {
		go func() {
			if err := nh.Serve(ctx); err != nil && err != http.ErrServerClosed {
				errCh <- err
			}
		}()
	}
	gatewayCtx, gatewayCancel := context.WithCancel(context.Background())
	gatewayDone := make(chan struct{})
	a.setGatewayRuntime(gatewayCancel, gatewayDone)
	go func() {
		defer close(gatewayDone)
		if err := a.gateway.Start(gatewayCtx, a.HandleGatewayAction); err != nil && err != context.Canceled {
			errCh <- err
		}
	}()
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				a.onTick(ctx, now)
			}
		}
	}()

	select {
	case <-ctx.Done():
		_ = a.Shutdown(context.Background())
		return nil
	case err := <-errCh:
		_ = a.Shutdown(context.Background())
		return err
	}
}
