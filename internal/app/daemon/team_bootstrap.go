package daemon

import (
	"context"
	"fmt"
	"log"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/relayurl"
)

type daemonTeamCardPreviewer struct {
	app *App
}

func (p daemonTeamCardPreviewer) RewriteFinalBlock(ctx context.Context, req previewpkg.FinalBlockPreviewRequest) (previewpkg.FinalBlockPreviewResult, error) {
	if p.app == nil {
		return previewpkg.FinalBlockPreviewResult{Block: req.Block}, nil
	}
	p.app.mu.Lock()
	previewer := p.app.finalBlockPreviewer
	shuttingDown := p.app.shuttingDown
	p.app.mu.Unlock()
	if previewer == nil || shuttingDown {
		return previewpkg.FinalBlockPreviewResult{Block: req.Block}, nil
	}
	return previewer.RewriteFinalBlock(ctx, req)
}

type TeamRuntimeOptions struct {
	StateDir      string
	DBPath        string
	ToolBaseURL   string
	TeamctlPath   string
	PollInterval  time.Duration
	StopTimeout   time.Duration
	RunTimeout    time.Duration
	RecyclePolicy team.SessionRecyclePolicy
}

type TeamRuntime struct {
	Store       *team.Store
	Workspaces  *team.WorkspaceManager
	Tokens      *team.TokenRegistry
	Outbox      *team.OutboxWorker
	Coordinator *team.Coordinator
	Ingress     *team.GroupIngress
	Carrier     *TeamCarrierRuntime
	Exchange    *exchange.LocalCASStore
	SideAsk     *ClaudeForkSideAskExecutor
	RoleDM      *RoleDMController

	mu        sync.Mutex
	cancel    context.CancelFunc
	done      chan struct{}
	closed    bool
	closeOnce sync.Once
}

func (a *App) EnableTeamRuntime(opts TeamRuntimeOptions) (*TeamRuntime, error) {
	if a == nil {
		return nil, fmt.Errorf("app is nil")
	}
	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		stateDir = strings.TrimSpace(a.snapshotHeadlessRuntime().Paths.StateDir)
	}
	if stateDir == "" {
		stateDir = "."
	}
	dbPath := strings.TrimSpace(opts.DBPath)
	if dbPath == "" {
		dbPath = filepath.Join(stateDir, "team.db")
	}

	a.closeNodeStore()
	store, err := team.OpenStore(dbPath)
	if err != nil {
		return nil, fmt.Errorf("open team store: %w", err)
	}
	workspaces := team.NewWorkspaceManager(stateDir)
	tokens := team.NewTokenRegistry()
	outboxSender := team.NewFeishuOutboxSender(a.gateway).ConfigureCardPreview(team.FeishuOutboxPreviewOptions{
		Previewer:               daemonTeamCardPreviewer{app: a},
		RemotePreviewStager:     a.makeRemotePreviewStager(),
		ExchangeMediaResolver:   a.makeExchangeMediaResolver(),
		ExchangePreviewResolver: a.makeExchangePreviewResolver(),
		Store:                   store,
		Workspaces:              workspaces,
	})
	a.mu.Lock()
	previewer := a.finalBlockPreviewer
	a.mu.Unlock()
	a.configureExternalBlobOpener(previewer)
	outboxWorker := team.NewOutboxWorker(store, outboxSender, team.OutboxConfig{
		SendTimeout: 25 * time.Second,
		OnSent:      team.NewTeamOutboxSentHook(store),
		OnFailed:    team.NewTeamOutboxFailedHook(store),
	})

	var docDeliverer team.DocDeliverer
	if docProvider, ok := a.gateway.(interface {
		ProjectDocumentAPI(gatewayID string) (*feishu.ProjectDocumentAPI, error)
	}); ok {
		docDeliverer = team.NewFeishuDocDeliverer(docProvider.ProjectDocumentAPI)
	}

	var surfaceClient feishuChatSurfaceAdapter
	var memberInviter team.ChatMemberInviter
	chatProvider, hasChatProvider := a.gateway.(interface {
		ProjectChatAPI(gatewayID string) (*feishu.ProjectChatAPI, error)
	})
	if hasChatProvider {
		surfaceClient = feishuChatSurfaceAdapter{lookup: chatProvider.ProjectChatAPI}
		memberInviter = feishuChatMemberInviter{lookup: chatProvider.ProjectChatAPI}
	}

	carrier := NewTeamCarrierRuntime(a, nil)
	sideAskExec := NewClaudeForkSideAskExecutor(a, nil)
	var statusSurface team.ProjectChatSurfaceClient
	var announcementClient team.ProjectAnnouncementClient
	if hasChatProvider {
		statusSurface = surfaceClient
		announcementClient = surfaceClient
	}
	coord := team.NewCoordinator(store, outboxWorker, workspaces, tokens, carrier, team.CoordinatorConfig{
		StateDir:           stateDir,
		ToolBaseURL:        opts.ToolBaseURL,
		TeamctlPath:        opts.TeamctlPath,
		StopTimeout:        opts.StopTimeout,
		RunTimeout:         opts.RunTimeout,
		PollInterval:       opts.PollInterval,
		DocDeliverer:       docDeliverer,
		ReactionClient:     a.gateway,
		StatusCardClient:   a.gateway,
		SurfaceClient:      statusSurface,
		AnnouncementClient: announcementClient,
		MemberInviter:      memberInviter,
		SideAskExecutor:    sideAskExec,
		RecyclePolicy:      opts.RecyclePolicy,
	})
	exchCfg := config.DefaultNodeHubSettings().Exchange
	if loaded, cfgErr := a.loadAdminConfig(); cfgErr == nil {
		exchCfg = loaded.Config.NodeHub.Exchange
	}
	exchStore, exchErr := exchange.NewLocalCASStore(store, filepath.Join(stateDir, "exchange"), exchCfg)
	if exchErr != nil {
		_ = store.Close()
		return nil, fmt.Errorf("init exchange store: %w", exchErr)
	}
	coord.SetExchangeBackend(exchangeStoreAdapter{store: exchStore})
	configureTeamWorkspaceSeed(workspaces, exchStore)
	workspaces.SetSeedResolver(a.recoverProjectSeed)
	carrier.SetCoordinator(coord)
	sideAskExec.coord = coord
	ingress := team.NewGroupIngress(coord)
	ingress.SetConsoleLinkIssuer(a.newTeamConsoleLinkIssuer())
	if hasChatProvider {
		ingress.SetMembershipChecker(feishuChatMembershipChecker{lookup: chatProvider.ProjectChatAPI})
	}
	roleDM := NewRoleDMController(a, store, carrier, stateDir, opts.RunTimeout)

	tr := &TeamRuntime{
		Store:       store,
		Workspaces:  workspaces,
		Tokens:      tokens,
		Outbox:      outboxWorker,
		Coordinator: coord,
		Ingress:     ingress,
		Carrier:     carrier,
		Exchange:    exchStore,
		SideAsk:     sideAskExec,
		RoleDM:      roleDM,
	}

	a.SetGroupActionHandler(ingress)
	a.SetRoleDMActionHandler(roleDM)
	a.SetTeamCarrierHandler(carrier)
	a.SetTeamToolHandler(team.NewToolHandler(coord))
	a.teamRuntimeMu.Lock()
	a.teamRuntime = tr
	a.teamPrimaryGatewayFn = ingress.PrimaryGatewayForChat
	a.teamRuntimeMu.Unlock()
	a.attachNodeHubToTeamRuntime(tr)
	if err := a.reconcileBoundTeamRoleGateways(context.Background(), store); err != nil {
		log.Printf("reconcile bound team role gateways failed: %v", err)
	}
	return tr, nil
}

func (a *App) startTeamRuntimeIfConfigured(parent context.Context) error {
	a.teamRuntimeMu.Lock()
	tr := a.teamRuntime
	a.teamRuntimeMu.Unlock()
	if tr == nil {
		return nil
	}

	if apiURL := a.localAPIBaseURL(); apiURL != "" {
		tr.Coordinator.SetToolBaseURL(apiURL)
	}
	if relayURL := a.localRelayAgentURL(); relayURL != "" {
		tr.Carrier.SetRelayURL(relayURL)
	}

	tr.mu.Lock()
	if tr.closed || tr.cancel != nil {
		tr.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	tr.cancel = cancel
	tr.done = done
	tr.mu.Unlock()

	if _, err := tr.Coordinator.Start(runCtx); err != nil {
		close(done)
		return err
	}
	if tr.Exchange != nil {
		go tr.Exchange.RunBackgroundGC(runCtx, 15*time.Minute)
	}
	a.backfillTeamRoleBotIdentities(runCtx, tr)
	go func() {
		defer close(done)
		<-runCtx.Done()
		tr.Coordinator.Wait()
		if tr.Outbox != nil {
			tr.Outbox.Wait()
		}
	}()
	return nil
}

func (a *App) syncTeamRoleBotIdentity(gatewayID, botAppID, botOpenID string) {
	tr := a.activeTeamRuntime()
	if tr == nil || tr.Store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = tr.Store.SyncRoleBotIdentity(ctx, gatewayID, botAppID, botOpenID)
}

func (a *App) backfillTeamRoleBotIdentities(ctx context.Context, tr *TeamRuntime) {
	if a == nil || tr == nil || tr.Store == nil {
		return
	}
	roles, err := tr.Store.ListRoles(ctx)
	if err != nil {
		return
	}
	for _, r := range roles {
		gwID := strings.TrimSpace(r.GatewayID)
		if gwID == "" {
			continue
		}
		botAppID, botOpenID := a.resolveTeamRoleBotIdentity(gwID)
		if botAppID != "" || botOpenID != "" {
			_ = tr.Store.SyncRoleBotIdentity(ctx, gwID, botAppID, botOpenID)
		}
	}
}

func (a *App) stopTeamCoordinator(ctx context.Context) {
	a.teamRuntimeMu.Lock()
	tr := a.teamRuntime
	a.teamRuntimeMu.Unlock()
	if tr == nil {
		return
	}

	stopCtx, cancelStop := context.WithTimeout(ctx, 2*time.Second)
	tr.Coordinator.StopAllActiveRuns(stopCtx, "daemon_shutdown")
	cancelStop()
	if tr.Carrier != nil {
		tr.Carrier.ReleaseAllWarm()
	}
	if tr.SideAsk != nil {
		tr.SideAsk.StopAll()
	}
	if tr.RoleDM != nil {
		tr.RoleDM.StopAll()
	}

	tr.mu.Lock()
	cancel := tr.cancel
	done := tr.done
	tr.cancel = nil
	tr.done = nil
	tr.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			log.Printf("daemon shutdown: team coordinator stop timed out")
		}
	}
}

func (a *App) closeTeamRuntime() {
	a.teamRuntimeMu.Lock()
	tr := a.teamRuntime
	a.teamRuntimeMu.Unlock()
	if tr == nil {
		return
	}
	tr.closeOnce.Do(func() {
		tr.mu.Lock()
		tr.closed = true
		cancel := tr.cancel
		tr.cancel = nil
		tr.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if tr.Carrier != nil {
			tr.Carrier.ReleaseAllWarm()
		}
		if tr.SideAsk != nil {
			tr.SideAsk.StopAll()
		}
		if tr.RoleDM != nil {
			tr.RoleDM.StopAll()
		}
		if tr.Store != nil {
			if err := tr.Store.Close(); err != nil {
				log.Printf("team store close failed: %v", err)
			}
		}
	})
}

func (a *App) localAPIBaseURL() string {
	a.listenMu.Lock()
	ln := a.apiListener
	a.listenMu.Unlock()
	if ln == nil {
		return ""
	}
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 {
		return fmt.Sprintf("http://127.0.0.1:%d", tcpAddr.Port)
	}
	return "http://" + ln.Addr().String()
}

func (a *App) localRelayAgentURL() string {
	a.listenMu.Lock()
	ln := a.relayListener
	a.listenMu.Unlock()
	if ln == nil {
		return ""
	}
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 {
		return fmt.Sprintf("ws://127.0.0.1:%d%s", tcpAddr.Port, relayurl.AgentPath)
	}
	return "ws://" + ln.Addr().String() + relayurl.AgentPath
}

func lookupProjectChatAPI(lookup func(gatewayID string) (*feishu.ProjectChatAPI, error), gatewayID string) (*feishu.ProjectChatAPI, error) {
	if lookup == nil {
		return nil, fmt.Errorf("chat api lookup is nil")
	}
	api, err := lookup(gatewayID)
	if err != nil {
		return nil, err
	}
	if api == nil {
		return nil, fmt.Errorf("chat api unavailable for gateway %s", gatewayID)
	}
	return api, nil
}

type feishuChatMembershipChecker struct {
	lookup func(gatewayID string) (*feishu.ProjectChatAPI, error)
}

func (c feishuChatMembershipChecker) IsBotInChat(ctx context.Context, gatewayID, chatID string) (bool, error) {
	api, err := lookupProjectChatAPI(c.lookup, gatewayID)
	if err != nil {
		return false, err
	}
	return api.IsCallerInChat(ctx, chatID)
}

type feishuChatSurfaceAdapter struct {
	lookup func(gatewayID string) (*feishu.ProjectChatAPI, error)
}

func (a feishuChatSurfaceAdapter) PutTopNotice(ctx context.Context, gatewayID, chatID, messageID string) error {
	api, err := lookupProjectChatAPI(a.lookup, gatewayID)
	if err != nil {
		return err
	}
	return api.PutTopNotice(ctx, chatID, messageID)
}

func (a feishuChatSurfaceAdapter) CreateDocChatTab(ctx context.Context, gatewayID, chatID, tabName, docURL string) (feishu.ProjectChatTab, error) {
	api, err := lookupProjectChatAPI(a.lookup, gatewayID)
	if err != nil {
		return feishu.ProjectChatTab{}, err
	}
	return api.CreateDocChatTab(ctx, chatID, tabName, docURL)
}

func (a feishuChatSurfaceAdapter) UpdateDocChatTab(ctx context.Context, gatewayID, chatID, tabID, tabName, docURL string) (feishu.ProjectChatTab, error) {
	api, err := lookupProjectChatAPI(a.lookup, gatewayID)
	if err != nil {
		return feishu.ProjectChatTab{}, err
	}
	return api.UpdateDocChatTab(ctx, chatID, tabID, tabName, docURL)
}

func (a feishuChatSurfaceAdapter) GetChatAnnouncement(ctx context.Context, gatewayID, chatID string) (feishu.ProjectChatAnnouncementMeta, error) {
	api, err := lookupProjectChatAPI(a.lookup, gatewayID)
	if err != nil {
		return feishu.ProjectChatAnnouncementMeta{}, err
	}
	return api.GetChatAnnouncement(ctx, chatID)
}

func (a feishuChatSurfaceAdapter) ReadChatAnnouncementText(ctx context.Context, gatewayID, chatID string) (feishu.ProjectChatAnnouncement, error) {
	api, err := lookupProjectChatAPI(a.lookup, gatewayID)
	if err != nil {
		return feishu.ProjectChatAnnouncement{}, err
	}
	return api.ReadChatAnnouncementText(ctx, chatID)
}

func (a feishuChatSurfaceAdapter) ReplaceChatAnnouncement(ctx context.Context, gatewayID, chatID, markdown string) (int, error) {
	api, err := lookupProjectChatAPI(a.lookup, gatewayID)
	if err != nil {
		return 0, err
	}
	return api.ReplaceChatAnnouncement(ctx, chatID, markdown)
}

type feishuChatMemberInviter struct {
	lookup func(gatewayID string) (*feishu.ProjectChatAPI, error)
}

func (a feishuChatMemberInviter) AddChatBots(ctx context.Context, gatewayID, chatID string, botAppIDs []string) (team.ChatInviteResult, error) {
	api, err := lookupProjectChatAPI(a.lookup, gatewayID)
	if err != nil {
		return team.ChatInviteResult{}, err
	}
	res, err := api.AddChatMembers(ctx, feishu.ProjectChatMembersRequest{
		ChatID:       chatID,
		MemberIDType: "app_id",
		IDs:          botAppIDs,
		SucceedType:  1,
	})
	if err != nil {
		return team.ChatInviteResult{}, err
	}
	return team.ChatInviteResult{
		InvalidIDs:         res.InvalidIDs,
		NotExistedIDs:      res.NotExistedIDs,
		PendingApprovalIDs: res.PendingApprovalIDs,
	}, nil
}
