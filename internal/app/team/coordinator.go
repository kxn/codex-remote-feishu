package team

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type CarrierLaunchRequest struct {
	InstanceID           string
	ProjectID            string
	RoleID               string
	TaskID               string
	TaskIsolated         bool
	RunID                string
	NodeID               string
	ModelSource          string
	LocalProfileName     string
	HubProviderID        string
	PreviousSessionNode  string
	WorkspaceIdentity    string
	PreviousWorktreePath string
	Backend              agentproto.Backend
	ModelProfile         string
	WorktreePath         string
	GitBranch            string
	SessionID            string
	IsFreshSession       bool
	AttachmentsJSON      string
	ToolBaseURL          string
	ToolToken            string
	TokenFilePath        string
	TeamctlPath          string
	TeamBinDir           string
	TeamHomeDir          string
	RoleHomeDir          string
	IsDirectChat         bool
	RecycleReason        string
	StandingPrompt       string
	Prompt               string
}

type CarrierRuntime interface {
	Launch(ctx context.Context, req CarrierLaunchRequest) (pid int, err error)
	SendPrompt(ctx context.Context, instanceID, sessionID, cwd, prompt string) (turnID string, err error)
	Interrupt(ctx context.Context, instanceID, sessionID, turnID string) error
	Stop(ctx context.Context, instanceID string, pid int, grace time.Duration) error
}

type CoordinatorConfig struct {
	StateDir            string
	ToolBaseURL         string
	TeamctlPath         string
	StopTimeout         time.Duration
	RunTimeout          time.Duration
	StallTimeout        time.Duration
	StallPollInterval   time.Duration
	SteerConsumeTimeout time.Duration
	SteerDebounceWindow time.Duration
	PollInterval        time.Duration
	Now                 func() time.Time
	DocDeliverer        DocDeliverer
	ReactionClient      ReactionClient
	StatusCardClient    FeishuOutboxClient
	SurfaceClient       ProjectChatSurfaceClient
	AnnouncementClient  ProjectAnnouncementClient
	MemberInviter       ChatMemberInviter
	StatusCard          StatusCardConfig
	SideAskExecutor     SideAskExecutor
	RecyclePolicy       SessionRecyclePolicy
	Guards              GuardConfig
	LiveStall           LiveStallConfig
	Cleaner             MemoryCleanerConfig
	CrashBreaker        CrashBreakerConfig
	IdleGapBriefing     time.Duration
	WorktreeGCAge       time.Duration
	WorktreeGCInterval  time.Duration
}

type Coordinator struct {
	store        *Store
	outbox       *OutboxWorker
	workspaces   *WorkspaceManager
	tokens       *TokenRegistry
	ledger       *VisibleDeliveryLedger
	guards       *GuardTracker
	liveStall    *LiveStallTracker
	reminders    *ReminderStore
	cleaner      *MemoryCleaner
	crashBreaker *WakeCrashLoopBreaker
	sendIntents  *SendIntentTracker
	statusCard   *statusCardController
	handbook     *handbookController
	steerSched   *steerScheduler
	runtime      CarrierRuntime
	cfg          CoordinatorConfig

	mu                     sync.Mutex
	activeRuns             map[string]*activeRunHandle
	projectMus             map[string]*sync.Mutex
	controlEpoch           map[string]uint64
	wg                     sync.WaitGroup
	wakeCh                 chan struct{}
	lastStallCheck         time.Time
	lastWorktreeGC         time.Time
	stallSeq               int64
	workspaceNoticeAt      map[string]time.Time
	escalationBlockNotices map[string]time.Time
	exchangeBackend        ExchangeBackend
	nodeOnlineFn           func(string) bool
	remoteProviderFn       func(string) NodeProvider
	workspaceBinderFn      WorkspaceBinder
	workspaceGitEnabler    WorkspaceGitEnabler
}

func NewCoordinator(
	store *Store,
	outbox *OutboxWorker,
	workspaces *WorkspaceManager,
	tokens *TokenRegistry,
	runtime CarrierRuntime,
	cfg CoordinatorConfig,
) *Coordinator {
	if tokens == nil {
		tokens = NewTokenRegistry()
	}
	if cfg.StopTimeout <= 0 {
		cfg.StopTimeout = 5 * time.Second
	}
	if cfg.RunTimeout < 0 {
		cfg.RunTimeout = 0
	}
	if cfg.StallTimeout <= 0 {
		cfg.StallTimeout = defaultRunStallTimeout
	}
	if cfg.StallPollInterval <= 0 {
		cfg.StallPollInterval = defaultStallPollInterval
	}
	if cfg.SteerConsumeTimeout <= 0 {
		cfg.SteerConsumeTimeout = defaultSteerConsumeTimeout
	}
	if cfg.SteerDebounceWindow <= 0 {
		cfg.SteerDebounceWindow = defaultSteerDebounceWindow
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 250 * time.Millisecond
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	if cfg.CrashBreaker.Now == nil {
		cfg.CrashBreaker.Now = cfg.Now
	}
	if cfg.RecyclePolicy.MaxTurns <= 0 && cfg.RecyclePolicy.MaxAge <= 0 && cfg.RecyclePolicy.MaxContextPct <= 0 &&
		cfg.RecyclePolicy.ColdCacheGap <= 0 && cfg.RecyclePolicy.ColdMinTokens <= 0 {
		cfg.RecyclePolicy = DefaultSessionRecyclePolicy()
	}
	if cfg.IdleGapBriefing <= 0 {
		cfg.IdleGapBriefing = 15 * time.Minute
	}
	stateDir := strings.TrimSpace(cfg.StateDir)
	if stateDir == "" && workspaces != nil {
		stateDir = strings.TrimSpace(workspaces.StateDir())
	}
	coord := &Coordinator{
		store:        store,
		outbox:       outbox,
		workspaces:   workspaces,
		tokens:       tokens,
		ledger:       NewVisibleDeliveryLedger(cfg.Now),
		guards:       NewGuardTracker(cfg.Guards),
		liveStall:    NewLiveStallTracker(),
		reminders:    NewReminderStore(stateDir, cfg.Now),
		cleaner:      NewMemoryCleaner(cfg.Cleaner),
		crashBreaker: NewWakeCrashLoopBreaker(cfg.CrashBreaker),
		sendIntents:  NewSendIntentTracker(cfg.ReactionClient),
		handbook:     newHandbookController(cfg.AnnouncementClient),
		runtime:      runtime,
		cfg:          cfg,
		activeRuns:   map[string]*activeRunHandle{},
		projectMus:   map[string]*sync.Mutex{},
		controlEpoch: map[string]uint64{},
		wakeCh:       make(chan struct{}, 1),
	}
	coord.statusCard = newStatusCardController(coord, cfg.StatusCardClient, cfg.SurfaceClient, cfg.StatusCard)
	coord.steerSched = newSteerScheduler(coord, cfg.SteerDebounceWindow)
	return coord
}

func (c *Coordinator) Store() *Store                  { return c.store }
func (c *Coordinator) Outbox() *OutboxWorker          { return c.outbox }
func (c *Coordinator) Workspaces() *WorkspaceManager  { return c.workspaces }
func (c *Coordinator) Tokens() *TokenRegistry         { return c.tokens }
func (c *Coordinator) Ledger() *VisibleDeliveryLedger { return c.ledger }

func (c *Coordinator) SetToolBaseURL(url string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.cfg.ToolBaseURL = strings.TrimSpace(url)
	c.mu.Unlock()
}

func (c *Coordinator) toolBaseURL() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.ToolBaseURL
}

func (c *Coordinator) docDeliverer() DocDeliverer {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.DocDeliverer
}

func (c *Coordinator) Wake() {
	if c == nil {
		return
	}
	select {
	case c.wakeCh <- struct{}{}:
	default:
	}
}

func (c *Coordinator) Start(ctx context.Context) (RecoveryReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	report, err := c.store.RecoverOnStartup(ctx, c.cfg.Now().UTC())
	if err != nil {
		return report, err
	}
	if c.outbox != nil {
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			if err := c.outbox.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("team outbox stopped: %v", err)
			}
		}()
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.runLoop(ctx)
	}()
	return report, nil
}

func (c *Coordinator) runLoop(ctx context.Context) {
	defer c.CloseStatusCard()
	ticker := time.NewTicker(c.cfg.PollInterval)
	defer ticker.Stop()

	if _, err := c.DispatchOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("team initial dispatch failed: %v", err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.wakeCh:
		case <-ticker.C:
			c.checkDueReminders(ctx)
			c.checkStalledWork(ctx)
		}
		if _, err := c.DispatchOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("team dispatch failed: %v", err)
		}
	}
}

func (c *Coordinator) DispatchOnce(ctx context.Context) (int, error) {
	if c == nil || c.store == nil || c.runtime == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var deferredIDs []string
	defer func() {
		for _, id := range deferredIDs {
			_ = c.store.RequeueInbox(context.Background(), id)
		}
	}()
	filter := InboxClaimFilter{}
	if c.crashBreaker != nil {
		filter.SkipRolePairs = append(filter.SkipRolePairs, c.crashBreaker.BlockedPairs(c.cfg.Now().UTC())...)
	}
	dispatched := 0
	for scans := 0; dispatched < 16 && scans < 256; scans++ {
		now := c.cfg.Now().UTC()
		msg, err := c.store.ClaimNextInboxFiltered(ctx, now, filter)
		if err != nil {
			return dispatched, err
		}
		if msg == nil {
			break
		}
		if role, rErr := c.store.GetRole(ctx, msg.TargetRoleID); rErr == nil {
			backend, ok := agentproto.ParseBackend(agentproto.Backend(role.Backend))
			if !ok {
				backend = agentproto.BackendCodex
			}
			if NormalizeNodeID(role.NodeID) == LocalNodeID && c.isBackendUpgradeActive(backend) {
				deferredIDs = append(deferredIDs, msg.ID)
				filter.SkipRolePairs = append(filter.SkipRolePairs, [2]string{msg.ProjectID, msg.TargetRoleID})
				continue
			}
			if !c.isNodeOnline(role.NodeID) {
				deferredIDs = append(deferredIDs, msg.ID)
				c.deferTaskForOfflineNode(ctx, *msg, role.NodeID)
				filter.SkipRolePairs = append(filter.SkipRolePairs, [2]string{msg.ProjectID, msg.TargetRoleID})
				continue
			}
		}
		if allowed, _ := c.guards.IsMessageDispatchAllowed(msg.ProjectID, msg.TargetRoleID, InboxMsgGuardKey(*msg), now); !allowed {
			deferredIDs = append(deferredIDs, msg.ID)
			filter.SkipInboxIDs = append(filter.SkipInboxIDs, msg.ID)
			continue
		}
		if blocked, _ := c.crashBreaker.IsBlockedAt(msg.ProjectID, msg.TargetRoleID, now); blocked {
			deferredIDs = append(deferredIDs, msg.ID)
			filter.SkipRolePairs = append(filter.SkipRolePairs, [2]string{msg.ProjectID, msg.TargetRoleID})
			continue
		}
		_, _ = CoalesceClaimedInbox(ctx, c.store, msg, now)
		if err := c.launchForInbox(ctx, *msg); err != nil {
			if errors.Is(err, ErrBackendUpgradeInProgress) || errors.Is(err, ErrNodeOffline) || errors.Is(err, ErrWorkspaceChanged) {
				filter.SkipRolePairs = append(filter.SkipRolePairs, [2]string{msg.ProjectID, msg.TargetRoleID})
				continue
			}
			return dispatched, err
		}
		dispatched++
	}
	return dispatched, nil
}

func (c *Coordinator) launchForInbox(ctx context.Context, msg InboxMessage) error {
	project, err := c.store.GetProject(ctx, msg.ProjectID)
	if err != nil {
		if errors.Is(err, ErrConflict) {
			_ = c.store.RequeueInbox(ctx, msg.ID)
		} else {
			_ = c.store.MarkInboxDone(ctx, msg.ID)
		}
		return err
	}
	role, err := c.store.GetRole(ctx, msg.TargetRoleID)
	if err != nil {
		if errors.Is(err, ErrConflict) {
			_ = c.store.RequeueInbox(ctx, msg.ID)
		} else {
			_ = c.store.MarkInboxDone(ctx, msg.ID)
		}
		return err
	}
	member, err := c.store.GetProjectMember(ctx, project.ID, role.ID)
	if err != nil {
		if errors.Is(err, ErrConflict) {
			_ = c.store.RequeueInbox(ctx, msg.ID)
		} else {
			_ = c.store.MarkInboxDone(ctx, msg.ID)
		}
		return err
	}
	var taskPtr *Task
	specVersion := 0
	if msg.TaskID != "" {
		task, err := c.store.GetTask(ctx, msg.TaskID)
		if err != nil {
			_ = c.store.MarkInboxDone(ctx, msg.ID)
			return err
		}
		specVersion = task.SpecVersion
		taskPtr = &task
	}
	now := c.cfg.Now().UTC()
	execCtx, err := c.prepareRunExecutionContext(ctx, project, role, member, taskPtr, now)
	if err != nil {
		if errors.Is(err, ErrConflict) {
			_ = c.store.RequeueInbox(ctx, msg.ID)
		} else {
			_ = c.store.MarkInboxDone(ctx, msg.ID)
			if errors.Is(err, ErrWorkspaceUnavailable) {
				c.postWorkspaceUnavailableNotice(ctx, project, role.ID, err)
				c.NotifyStatusCard(project.ID, true)
			}
		}
		return err
	}
	worktreePath := execCtx.worktreePath
	sessionID := execCtx.sessionID
	isFreshSession := execCtx.isFreshSession
	recycleReason := execCtx.recycleReason

	backend, ok := agentproto.ParseBackend(agentproto.Backend(role.Backend))
	if !ok {
		backend = agentproto.BackendCodex
	}

	runID := NewID("run")
	targetNodeID := NormalizeNodeID(role.NodeID)
	instanceID := fmt.Sprintf("team-%s-%s-%s", sanitizePathToken(project.ID, "proj"), sanitizePathToken(role.ID, "role"), sanitizePathToken(runID, "r"))
	run, err := c.store.CreateRun(ctx, AgentRun{
		ID:                runID,
		ProjectID:         project.ID,
		RoleID:            role.ID,
		TaskID:            msg.TaskID,
		NodeID:            targetNodeID,
		CarrierInstanceID: instanceID,
		NativeSessionID:   sessionID,
		WorktreePath:      worktreePath,
		SpecVersion:       specVersion,
		Status:            RunStarting,
	})
	if err != nil {
		if errors.Is(err, ErrConflict) {
			_ = c.store.RequeueInbox(ctx, msg.ID)
		} else {
			_ = c.store.MarkInboxDone(ctx, msg.ID)
		}
		return err
	}

	var stateDir, teamBinDir, teamHomeDir, roleHomeDir, localRoleHome string
	stateDir = c.resolveStateDir()
	if targetNodeID == LocalNodeID {
		teamBinDir, _ = EnsureTeamctlWrapper(stateDir, c.cfg.TeamctlPath)
		if stateDir != "" {
			teamHomeDir, _ = EnsureProjectRoleHome(stateDir, project.ID, role.ID)
			roleHomeDir, _ = EnsureRoleKitDirs(stateDir, role.ID)
			localRoleHome = roleHomeDir
		}
	} else if stateDir != "" {
		roleHomeDir = RoleHomeDir(stateDir, role.ID)
	}
	roster := c.buildProjectRoster(ctx, project.ID)
	var candidates []Role
	if role.IsLeader {
		candidates = c.buildCandidateRoles(ctx, project.ID)
	}
	if syncedProj, _, syncErr := c.SyncProjectHandbook(ctx, project.ID, false); syncErr == nil && syncedProj.ID != "" {
		project = syncedProj
	}
	standingDigest := BuildStandingPromptDigest(project, role, roster, candidates, teamHomeDir, roleHomeDir)
	standingPrompt := standingDigest.CorePrompt
	var standingRefreshPrompt string
	if teamHomeDir != "" && !isFreshSession && strings.TrimSpace(sessionID) != "" {
		if delta, changed := ComputeStandingRefreshDelta(teamHomeDir, sessionID, standingDigest); changed {
			standingRefreshPrompt = delta
		}
	}
	var startupDynamicSections string
	if isFreshSession {
		startupDynamicSections = standingDigest.DynamicSections()
	}
	ledgerScopeTaskID := ""
	if execCtx.taskIsolated {
		ledgerScopeTaskID = msg.TaskID
	}
	var startupMemory string
	if isFreshSession {
		c.ledger.ResetSessionForScope(project.ID, role.ID, ledgerScopeTaskID)
		var memBlocks []string
		if roleMem := strings.TrimSpace(ReadRoleStartupMemoryIndex(localRoleHome)); roleMem != "" {
			memBlocks = append(memBlocks, roleMem)
		}
		if projMem := strings.TrimSpace(ReadStartupMemoryIndex(teamHomeDir)); projMem != "" {
			memBlocks = append(memBlocks, projMem)
		}
		startupMemory = strings.Join(memBlocks, "\n\n")
	}
	var wakeBriefing string
	idleGapExceeded := !execCtx.taskIsolated && !member.LastActiveAt.IsZero() && now.Sub(member.LastActiveAt.UTC()) >= c.effectiveIdleGapBriefing()
	if isFreshSession || idleGapExceeded {
		reason := "fresh_session"
		if recycleReason != "" {
			reason = "recycle:" + recycleReason
		} else if !isFreshSession {
			reason = "idle_resume"
		}
		wakeBriefing = BuildWakeBriefingPanel(ctx, c.store, project.ID, role.ID, reason)
	}
	workroomMsgs := c.collectWakeWorkroomMessages(ctx, project.ID, role, taskPtr)
	c.recordWakeSourceSeen(ctx, project.ID, role.ID, ledgerScopeTaskID, msg, workroomMsgs)

	prompt, err := BuildRunPromptWithOptions(ctx, c.store, project, role, taskPtr, msg, RunPromptOptions{
		StandingPrompt:          standingPrompt,
		StandingRefreshPrompt:   standingRefreshPrompt,
		StartupDynamicSections:  startupDynamicSections,
		IncludeStandingInPrompt: backend == agentproto.BackendOpenCode && isFreshSession,
		IsResumedSession:        !isFreshSession,
		Roster:                  roster,
		TeamHomeDir:             teamHomeDir,
		StartupMemory:           startupMemory,
		WakeBriefing:            wakeBriefing,
		WorkroomMessages:        workroomMsgs,
		WorktreePath:            worktreePath,
		GitBranch:               execCtx.gitBranch,
	})
	if err != nil {
		_ = c.store.FinishRun(ctx, run.ID, RunFailed, "", err.Error())
		_ = c.store.RequeueInbox(ctx, msg.ID)
		if c.crashBreaker != nil {
			if tripped, tripReason := c.crashBreaker.RecordStartFailure(project.ID, role.ID, "build_prompt_failed: "+err.Error(), c.cfg.Now().UTC()); tripped {
				c.postCrashBreakerNotice(ctx, project.ID, role.ID, tripReason)
			}
		}
		return err
	}
	token := c.tokens.Issue(RunAuth{
		RunID:       run.ID,
		ProjectID:   project.ID,
		RoleID:      role.ID,
		TaskID:      msg.TaskID,
		SpecVersion: specVersion,
	})
	var tokenFilePath string
	if teamHomeDir != "" {
		if execCtx.taskIsolated {
			tokenFilePath = WriteTaskTokenFile(teamHomeDir, msg.TaskID, token)
		} else {
			tokenFilePath = WriteRoleTokenFile(teamHomeDir, token)
		}
	}

	triggerKind := ""
	if strings.HasPrefix(msg.FromActor, "user:") || msg.FromActor == "user" {
		triggerKind = "human"
	} else if msg.FromActor == "system:anti-silence" {
		triggerKind = "anti-silence"
	}
	c.guards.StartRun(RunTelemetry{
		RunID:       run.ID,
		ProjectID:   project.ID,
		RoleID:      role.ID,
		TaskID:      msg.TaskID,
		MsgKey:      InboxMsgGuardKey(msg),
		TriggerKind: triggerKind,
		ReplyTarget: c.findAntiSilenceReplyTarget(taskPtr),
		SourceMsgID: msg.SourceMsgID,
	})

	var (
		mainDirtyBaseline     map[string]string
		mainDirtyGuardEnabled bool
	)
	if targetNodeID == LocalNodeID && NormalizeNodeID(project.PrimaryWorkspaceNodeID) == LocalNodeID && !role.IsLeader && isIsolatedFromMainWorkspace(project.WorkspaceRoot, worktreePath) {
		mainDirtyBaseline, mainDirtyGuardEnabled = CaptureGitStatusSnapshot(ctx, project.WorkspaceRoot)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	handle := &activeRunHandle{
		run:                   run,
		backend:               backend,
		isLeader:              role.IsLeader,
		inboxID:               msg.ID,
		token:                 token,
		teamHomeDir:           teamHomeDir,
		standingDigest:        standingDigest,
		tokenFilePath:         tokenFilePath,
		taskIsolated:          execCtx.taskIsolated,
		mainWorkspaceRoot:     strings.TrimSpace(project.WorkspaceRoot),
		workspaceIdentity:     ProjectWorkspaceIdentity(project),
		mainDirtyBaseline:     mainDirtyBaseline,
		mainDirtyGuardEnabled: mainDirtyGuardEnabled,
		sourceMsgID:           msg.SourceMsgID,
		chatID:                project.ChatID,
		gatewayID:             role.GatewayID,
		startedAt:             now,
		lastEventAt:           now,
		openTools:             map[string]struct{}{},
		cancel:                runCancel,
		doneCh:                make(chan struct{}),
	}
	c.mu.Lock()
	c.activeRuns[run.ID] = handle
	c.mu.Unlock()
	if triggerKind == "human" && strings.HasPrefix(strings.TrimSpace(msg.SourceMsgID), "om_") {
		c.sendIntents.MarkPickedUpAsync(run.ID, role.GatewayID, project.ChatID, msg.SourceMsgID)
	}
	c.NotifyStatusCard(project.ID, true)

	prevSessionNode := previousRunSessionNode(member, taskPtr, execCtx.taskIsolated)
	pid, err := c.runtime.Launch(ctx, CarrierLaunchRequest{
		InstanceID:           instanceID,
		ProjectID:            project.ID,
		RoleID:               role.ID,
		TaskID:               msg.TaskID,
		TaskIsolated:         execCtx.taskIsolated,
		RunID:                run.ID,
		NodeID:               targetNodeID,
		ModelSource:          NormalizeModelSource(role.ModelSource),
		LocalProfileName:     role.LocalProfileName,
		HubProviderID:        role.HubProviderID,
		PreviousSessionNode:  prevSessionNode,
		WorkspaceIdentity:    ProjectWorkspaceIdentity(project),
		PreviousWorktreePath: previousRunWorkspace(member, taskPtr, execCtx.taskIsolated, targetNodeID),
		Backend:              backend,
		ModelProfile:         role.ModelProfile,
		WorktreePath:         worktreePath,
		GitBranch:            execCtx.gitBranch,
		SessionID:            sessionID,
		IsFreshSession:       isFreshSession,
		AttachmentsJSON:      msg.AttachmentsJSON,
		ToolBaseURL:          c.toolBaseURL(),
		ToolToken:            token,
		TokenFilePath:        tokenFilePath,
		TeamctlPath:          c.cfg.TeamctlPath,
		TeamBinDir:           teamBinDir,
		TeamHomeDir:          teamHomeDir,
		RoleHomeDir:          roleHomeDir,
		RecycleReason:        recycleReason,
		StandingPrompt:       standingPrompt,
		Prompt:               prompt,
	})
	if err != nil {
		if errors.Is(err, ErrWorkspaceChanged) {
			c.deferPreparedLaunch(ctx, handle, pid, "deferred_workspace_changed")
			return err
		}
		if errors.Is(err, ErrNodeOffline) {
			c.deferLaunchForOfflineNode(ctx, handle, pid, targetNodeID)
			return err
		}
		if errors.Is(err, ErrBackendUpgradeInProgress) {
			c.deferPreparedLaunch(ctx, handle, pid, "deferred_backend_upgrade: "+err.Error())
			return err
		}
		c.failLaunch(ctx, handle, pid, "launch_failed: "+err.Error())
		return err
	}
	c.mu.Lock()
	stoppedAfterLaunch := handle.stopped || handle.finalized || runCtx.Err() != nil
	stopStatus := handle.stopFinalStatus
	stopReason := handle.stopReason
	stopRequeue := handle.stopRequeueInbox
	runSnap := handle.run
	if !stoppedAfterLaunch {
		handle.pid = pid
	}
	c.mu.Unlock()
	if stoppedAfterLaunch {
		c.stopPreparedCarrier(context.Background(), runSnap, pid, time.Second)
		c.finalizeActiveRun(context.Background(), runSnap, handle, runFinalizeOptions{
			Status:           firstNonEmptyRunStatus(stopStatus, RunCanceled),
			Reason:           firstNonEmpty(stopReason, "stopped_during_launch"),
			RequeueInbox:     stopRequeue,
			ReleaseWarm:      true,
			ForceStopped:     true,
			SkipCrashBreaker: true,
			SkipGuards:       true,
		})
		return context.Canceled
	}

	turnID, err := c.runtime.SendPrompt(ctx, instanceID, sessionID, worktreePath, prompt)
	if err != nil {
		if errors.Is(err, ErrNodeOffline) {
			c.deferLaunchForOfflineNode(ctx, handle, pid, targetNodeID)
			return err
		}
		if errors.Is(err, ErrBackendUpgradeInProgress) {
			c.deferPreparedLaunch(ctx, handle, pid, "deferred_backend_upgrade: "+err.Error())
			return err
		}
		c.mu.Lock()
		wasStopped := handle.stopped || handle.finalized
		runSnap2 := handle.run
		stopReason2 := handle.stopReason
		stopRequeue2 := handle.stopRequeueInbox
		c.mu.Unlock()
		if wasStopped {
			c.stopPreparedCarrier(context.Background(), runSnap2, pid, time.Second)
			c.finalizeActiveRun(context.Background(), runSnap2, handle, runFinalizeOptions{
				Status:           RunCanceled,
				Reason:           firstNonEmpty(stopReason2, "stopped_during_send_prompt"),
				RequeueInbox:     stopRequeue2,
				ReleaseWarm:      true,
				ForceStopped:     true,
				SkipCrashBreaker: true,
				SkipGuards:       true,
			})
			return err
		}
		c.failLaunch(ctx, handle, pid, "send_prompt_failed: "+err.Error())
		return err
	}
	c.mu.Lock()
	handle.run.NativeTurnID = turnID
	handle.run.Status = RunRunning
	handle.lastEventAt = c.cfg.Now().UTC()
	c.mu.Unlock()
	if teamHomeDir != "" && strings.TrimSpace(sessionID) != "" {
		CommitStandingPromptDigest(teamHomeDir, sessionID, standingDigest, c.cfg.Now().UTC())
	}
	if err := c.store.MarkRunRunning(ctx, run.ID, sessionID, turnID); err != nil {
		c.failLaunch(ctx, handle, pid, "mark_run_running_failed: "+err.Error())
		return err
	}
	if turnID != "" && c.steerSched != nil {
		c.steerSched.flushHeldForStartup(project.ID, role.ID, msg.TaskID)
	}
	go c.watchRunProgress(runCtx, handle)
	return nil
}

func firstNonEmptyRunStatus(cur, fallback RunStatus) RunStatus {
	if IsTerminalRunStatus(cur) {
		return cur
	}
	return fallback
}

func (c *Coordinator) HandleCarrierDisconnect(ctx context.Context, instanceID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	runs, err := c.store.ListActiveRuns(ctx, "")
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.CarrierInstanceID == instanceID {
			_ = c.HandleCarrierTurnCompleted(ctx, run.ID, "", RunFailed, "carrier_disconnected")
		}
	}
	return nil
}

func (c *Coordinator) UpdateTaskSpec(ctx context.Context, req UpdateTaskSpecRequest) (Task, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	updated, activeRuns, canceledDecisions, err := c.store.updateTaskSpecWithDecisions(ctx, req)
	if err != nil {
		return Task{}, err
	}
	if len(canceledDecisions) > 0 {
		if proj, pErr := c.store.GetProject(ctx, updated.ProjectID); pErr == nil {
			enqueueCanceledDecisionCardPatches(ctx, c.store, c.outbox, proj.ChatID, "", canceledDecisions)
		}
	}
	if req.Restart {
		for _, run := range activeRuns {
			c.stopRun(ctx, run, RunCanceled, "superseded_by_spec_change", false)
		}
	} else if len(activeRuns) > 0 {
		c.deliverSpecUpdateToActiveRuns(ctx, updated, activeRuns, req.FromActor, req.SourceMsgID)
	}
	c.NotifyStatusCard(updated.ProjectID, true)
	c.Wake()
	return updated, nil
}

func (c *Coordinator) nextProjectControlEpoch(projectID string) uint64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.controlEpoch == nil {
		c.controlEpoch = map[string]uint64{}
	}
	c.controlEpoch[projectID]++
	return c.controlEpoch[projectID]
}

func (c *Coordinator) isProjectControlEpochCurrent(projectID string, epoch uint64) bool {
	if c == nil || epoch == 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.controlEpoch[projectID] == epoch
}

func (c *Coordinator) BeginPauseProject(ctx context.Context, projectID string) (uint64, error) {
	if c == nil || c.store == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	epoch := c.nextProjectControlEpoch(projectID)
	if err := c.store.UpdateProjectStatus(ctx, projectID, ProjectPaused); err != nil {
		return epoch, err
	}
	return epoch, nil
}

func (c *Coordinator) DrainPausedProject(ctx context.Context, projectID string, epoch uint64) error {
	if c == nil || c.store == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pmu := c.projectMu(projectID)
	pmu.Lock()
	defer pmu.Unlock()
	if !c.isProjectControlEpochCurrent(projectID, epoch) {
		return nil
	}
	runs, err := c.store.ListActiveRuns(ctx, projectID)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if !c.isProjectControlEpochCurrent(projectID, epoch) {
			return nil
		}
		c.stopRun(ctx, run, RunCanceled, "project_paused", true)
	}
	if !c.isProjectControlEpochCurrent(projectID, epoch) {
		return nil
	}
	if members, mErr := c.store.ListProjectMembers(ctx, projectID); mErr == nil {
		for _, m := range members {
			c.releaseWarmRole(projectID, m.RoleID)
		}
	}
	c.NotifyStatusCard(projectID, true)
	return nil
}

func (c *Coordinator) PauseProject(ctx context.Context, projectID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	epoch, err := c.BeginPauseProject(ctx, projectID)
	if err != nil {
		return err
	}
	return c.DrainPausedProject(ctx, projectID, epoch)
}

func (c *Coordinator) ResumeProject(ctx context.Context, projectID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	c.nextProjectControlEpoch(projectID)
	pmu := c.projectMu(projectID)
	pmu.Lock()
	defer pmu.Unlock()
	if err := c.store.UpdateProjectStatus(ctx, projectID, ProjectActive); err != nil {
		return err
	}
	c.ClearProjectParks(ctx, projectID)
	c.ClearWorkspaceUnavailableNotice(projectID)
	c.NotifyStatusCard(projectID, true)
	c.Wake()
	return nil
}

func (c *Coordinator) CancelTask(ctx context.Context, taskID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	canceledTask, canceledDecisions, err := c.store.updateTaskStatusWithCanceledDecisions(ctx, taskID, TaskCanceled, "canceled")
	if err != nil {
		return err
	}
	if proj, pErr := c.store.GetProject(ctx, canceledTask.ProjectID); pErr == nil {
		enqueueCanceledDecisionCardPatches(ctx, c.store, c.outbox, proj.ChatID, "", canceledDecisions)
		c.recordCancelSystemNotice(ctx, proj, &canceledTask, 1)
	}
	if err := c.StopTaskRuns(ctx, canceledTask.ProjectID, taskID, "", "task_canceled"); err != nil {
		return err
	}
	c.NotifyStatusCard(canceledTask.ProjectID, true)
	return nil
}

// StopRoleRuns stops any active runs owned by roleID within projectID.
func (c *Coordinator) StopRoleRuns(ctx context.Context, projectID, roleID, reason string) error {
	if c == nil || c.store == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runs, err := c.store.ListActiveRuns(ctx, projectID)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.RoleID == roleID {
			c.stopRun(ctx, run, RunCanceled, reason, false)
		}
	}
	c.releaseWarmRole(projectID, roleID)
	return nil
}

func (c *Coordinator) ResolveDecision(ctx context.Context, decisionID, decisionText, decidedBy string) (HumanDecision, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	dec, err := c.store.ResolveDecision(ctx, decisionID, decisionText, decidedBy)
	if err != nil {
		return HumanDecision{}, err
	}
	c.NotifyStatusCard(dec.ProjectID, true)
	c.Wake()
	return dec, nil
}

func (c *Coordinator) CancelProjectActiveTasks(ctx context.Context, projectID string) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	pmu := c.projectMu(projectID)
	pmu.Lock()
	defer pmu.Unlock()
	tasks, err := c.store.ListTasks(ctx, projectID)
	if err != nil {
		return 0, err
	}
	proj, _ := c.store.GetProject(ctx, projectID)
	_, _ = c.store.CancelPendingProjectInbox(ctx, projectID)
	canceled := 0
	for _, task := range tasks {
		if IsTerminalTaskStatus(task.Status) {
			continue
		}
		canceledDecisions, _ := c.store.CancelPendingTaskDecisions(ctx, task.ID, "任务已被用户停止", "system:canceled")
		if updated, err := c.store.UpdateTaskStatus(ctx, task.ID, TaskCanceled, "stopped_by_user"); err == nil {
			canceled++
			enqueueCanceledDecisionCardPatches(ctx, c.store, c.outbox, proj.ChatID, "", canceledDecisions)
			if strings.TrimSpace(updated.WorkroomCardMsgID) != "" {
				enqueueTaskAnchorSync(ctx, c, "", proj, updated)
			}
		}
	}
	runs, err := c.store.ListActiveRuns(ctx, projectID)
	if err == nil {
		for _, run := range runs {
			c.stopRun(ctx, run, RunCanceled, "stopped_by_user", false)
		}
	}
	_, _ = c.store.CancelPendingProjectInbox(ctx, projectID)
	c.recordCancelSystemNotice(ctx, proj, nil, canceled)
	c.NotifyStatusCard(projectID, true)
	return canceled, nil
}

func (c *Coordinator) StopAllActiveRuns(ctx context.Context, reason string) {
	if c == nil || c.store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(reason) == "" {
		reason = "daemon_shutdown"
	}
	runs, err := c.store.ListActiveRuns(ctx, "")
	if err != nil {
		return
	}
	for _, run := range runs {
		c.stopRun(ctx, run, RunCanceled, reason, true)
	}
	c.releaseAllWarm()
}

func (c *Coordinator) getActiveRun(runID string) *activeRunHandle {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeRuns[runID]
}

func (c *Coordinator) removeActiveRun(runID string) *activeRunHandle {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.activeRuns[runID]
	delete(c.activeRuns, runID)
	return h
}
