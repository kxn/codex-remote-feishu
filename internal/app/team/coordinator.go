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
	InstanceID     string
	ProjectID      string
	RoleID         string
	TaskID         string
	TaskIsolated   bool
	RunID          string
	Backend        agentproto.Backend
	ModelProfile   string
	WorktreePath   string
	SessionID      string
	IsFreshSession bool
	ToolBaseURL    string
	ToolToken      string
	TokenFilePath  string
	TeamctlPath    string
	TeamBinDir     string
	TeamHomeDir    string
	RoleHomeDir    string
	IsDirectChat   bool
	RecycleReason  string
	StandingPrompt string
	Prompt         string
}

type CarrierRuntime interface {
	Launch(ctx context.Context, req CarrierLaunchRequest) (pid int, err error)
	SendPrompt(ctx context.Context, instanceID, sessionID, cwd, prompt string) (turnID string, err error)
	Interrupt(ctx context.Context, instanceID, sessionID, turnID string) error
	Stop(ctx context.Context, instanceID string, pid int, grace time.Duration) error
}

type CoordinatorConfig struct {
	StateDir         string
	ToolBaseURL      string
	TeamctlPath      string
	StopTimeout      time.Duration
	RunTimeout       time.Duration
	PollInterval     time.Duration
	Now              func() time.Time
	DocDeliverer     DocDeliverer
	ReactionClient   ReactionClient
	StatusCardClient FeishuOutboxClient
	SurfaceClient    ProjectChatSurfaceClient
	MemberInviter    ChatMemberInviter
	StatusCard       StatusCardConfig
	SideAskExecutor  SideAskExecutor
	RecyclePolicy    SessionRecyclePolicy
	Guards           GuardConfig
	LiveStall        LiveStallConfig
	Cleaner          MemoryCleanerConfig
	CrashBreaker     CrashBreakerConfig
	IdleGapBriefing  time.Duration
}

type activeRunHandle struct {
	run           AgentRun
	backend       agentproto.Backend
	inboxID       string
	teamHomeDir   string
	tokenFilePath string
	taskIsolated  bool
	sourceMsgID   string
	chatID        string
	gatewayID     string
	pid           int
	startedAt     time.Time
	lastEventAt   time.Time
	openTools     map[string]struct{}
	phase         string
	recovering    bool
	cancel        context.CancelFunc
	doneCh        chan struct{}
	once          sync.Once
}

func (h *activeRunHandle) closeDone() {
	if h == nil {
		return
	}
	h.once.Do(func() {
		if h.cancel != nil {
			h.cancel()
		}
		close(h.doneCh)
	})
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
	runtime      CarrierRuntime
	cfg          CoordinatorConfig

	mu             sync.Mutex
	activeRuns     map[string]*activeRunHandle
	wakeCh         chan struct{}
	lastStallCheck time.Time
	stallSeq       int64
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
	if cfg.RunTimeout <= 0 {
		cfg.RunTimeout = 30 * time.Minute
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 250 * time.Millisecond
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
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
		runtime:      runtime,
		cfg:          cfg,
		activeRuns:   map[string]*activeRunHandle{},
		wakeCh:       make(chan struct{}, 1),
	}
	coord.statusCard = newStatusCardController(coord, cfg.StatusCardClient, cfg.SurfaceClient, cfg.StatusCard)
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
		go func() {
			if err := c.outbox.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("team outbox stopped: %v", err)
			}
		}()
	}
	go c.runLoop(ctx)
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
	dispatched := 0
	for i := 0; i < 16; i++ {
		now := c.cfg.Now().UTC()
		msg, err := c.store.ClaimNextInbox(ctx, now)
		if err != nil {
			return dispatched, err
		}
		if msg == nil {
			break
		}
		if allowed, _ := c.guards.IsMessageDispatchAllowed(msg.ProjectID, msg.TargetRoleID, InboxMsgGuardKey(*msg), now); !allowed {
			deferredIDs = append(deferredIDs, msg.ID)
			continue
		}
		if blocked, _ := c.crashBreaker.IsBlocked(msg.ProjectID, msg.TargetRoleID); blocked {
			deferredIDs = append(deferredIDs, msg.ID)
			continue
		}
		_, _ = CoalesceClaimedInbox(ctx, c.store, msg, now)
		if err := c.launchForInbox(ctx, *msg); err != nil {
			if errors.Is(err, ErrBackendUpgradeInProgress) {
				deferredIDs = append(deferredIDs, msg.ID)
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
		_ = c.store.MarkInboxDone(ctx, msg.ID)
		return err
	}
	role, err := c.store.GetRole(ctx, msg.TargetRoleID)
	if err != nil {
		_ = c.store.MarkInboxDone(ctx, msg.ID)
		return err
	}
	member, err := c.store.GetProjectMember(ctx, project.ID, role.ID)
	if err != nil {
		_ = c.store.MarkInboxDone(ctx, msg.ID)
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
		_ = c.store.MarkInboxDone(ctx, msg.ID)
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
	instanceID := fmt.Sprintf("team-%s-%s-%s", sanitizePathToken(project.ID, "proj"), sanitizePathToken(role.ID, "role"), sanitizePathToken(runID, "r"))
	run, err := c.store.CreateRun(ctx, AgentRun{
		ID:                runID,
		ProjectID:         project.ID,
		RoleID:            role.ID,
		TaskID:            msg.TaskID,
		CarrierInstanceID: instanceID,
		NativeSessionID:   sessionID,
		WorktreePath:      worktreePath,
		SpecVersion:       specVersion,
		Status:            RunStarting,
	})
	if err != nil {
		_ = c.store.MarkInboxDone(ctx, msg.ID)
		return err
	}

	stateDir := c.resolveStateDir()
	teamBinDir, _ := EnsureTeamctlWrapper(stateDir, c.cfg.TeamctlPath)
	var teamHomeDir, roleHomeDir string
	if stateDir != "" {
		teamHomeDir, _ = EnsureProjectRoleHome(stateDir, project.ID, role.ID)
		roleHomeDir, _ = EnsureRoleKitDirs(stateDir, role.ID)
	}
	roster := c.buildProjectRoster(ctx, project.ID)
	var candidates []Role
	if role.IsLeader {
		candidates = c.buildCandidateRoles(ctx, project.ID)
	}
	standingPrompt, stableHash := BuildStableStandingPromptForRoleKit(project, role, roster, candidates, teamHomeDir, roleHomeDir)
	var standingRefreshPrompt string
	if !execCtx.taskIsolated && teamHomeDir != "" {
		if CheckStandingPromptRefresh(teamHomeDir, sessionID, stableHash, now) && !isFreshSession {
			standingRefreshPrompt = standingPrompt
		}
	}
	var startupMemory string
	if isFreshSession {
		if !execCtx.taskIsolated {
			c.ledger.ResetSession(project.ID, role.ID)
		}
		var memBlocks []string
		if roleMem := strings.TrimSpace(ReadRoleStartupMemoryIndex(roleHomeDir)); roleMem != "" {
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
	c.recordWakeSourceSeen(ctx, project.ID, role.ID, msg, workroomMsgs)

	prompt, err := BuildRunPromptWithOptions(ctx, c.store, project, role, taskPtr, msg, RunPromptOptions{
		StandingPrompt:          standingPrompt,
		StandingRefreshPrompt:   standingRefreshPrompt,
		IncludeStandingInPrompt: backend == agentproto.BackendOpenCode && isFreshSession,
		Roster:                  roster,
		TeamHomeDir:             teamHomeDir,
		StartupMemory:           startupMemory,
		WakeBriefing:            wakeBriefing,
		WorkroomMessages:        workroomMsgs,
	})
	if err != nil {
		_ = c.store.FinishRun(ctx, run.ID, RunFailed, "", err.Error())
		_ = c.store.MarkInboxDone(ctx, msg.ID)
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

	runCtx, runCancel := context.WithCancel(context.Background())
	handle := &activeRunHandle{
		run:           run,
		backend:       backend,
		inboxID:       msg.ID,
		teamHomeDir:   teamHomeDir,
		tokenFilePath: tokenFilePath,
		taskIsolated:  execCtx.taskIsolated,
		sourceMsgID:   msg.SourceMsgID,
		chatID:        project.ChatID,
		gatewayID:     role.GatewayID,
		startedAt:     now,
		lastEventAt:   now,
		openTools:     map[string]struct{}{},
		cancel:        runCancel,
		doneCh:        make(chan struct{}),
	}
	c.mu.Lock()
	c.activeRuns[run.ID] = handle
	c.mu.Unlock()
	if triggerKind == "human" && strings.HasPrefix(strings.TrimSpace(msg.SourceMsgID), "om_") {
		c.sendIntents.MarkPickedUpAsync(run.ID, role.GatewayID, project.ChatID, msg.SourceMsgID)
	}
	c.NotifyStatusCard(project.ID, true)

	pid, err := c.runtime.Launch(ctx, CarrierLaunchRequest{
		InstanceID:     instanceID,
		ProjectID:      project.ID,
		RoleID:         role.ID,
		TaskID:         msg.TaskID,
		TaskIsolated:   execCtx.taskIsolated,
		RunID:          run.ID,
		Backend:        backend,
		ModelProfile:   role.ModelProfile,
		WorktreePath:   worktreePath,
		SessionID:      sessionID,
		IsFreshSession: isFreshSession,
		ToolBaseURL:    c.toolBaseURL(),
		ToolToken:      token,
		TokenFilePath:  tokenFilePath,
		TeamctlPath:    c.cfg.TeamctlPath,
		TeamBinDir:     teamBinDir,
		TeamHomeDir:    teamHomeDir,
		RoleHomeDir:    roleHomeDir,
		RecycleReason:  recycleReason,
		StandingPrompt: standingPrompt,
		Prompt:         prompt,
	})
	if err != nil {
		if errors.Is(err, ErrBackendUpgradeInProgress) {
			c.deferLaunchForUpgrade(ctx, handle, pid, "deferred_backend_upgrade: "+err.Error())
			return err
		}
		c.failLaunch(ctx, handle, pid, "launch_failed: "+err.Error())
		return err
	}
	c.mu.Lock()
	handle.pid = pid
	c.mu.Unlock()

	turnID, err := c.runtime.SendPrompt(ctx, instanceID, sessionID, worktreePath, prompt)
	if err != nil {
		if errors.Is(err, ErrBackendUpgradeInProgress) {
			c.deferLaunchForUpgrade(ctx, handle, pid, "deferred_backend_upgrade: "+err.Error())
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
	if err := c.store.MarkRunRunning(ctx, run.ID, sessionID, turnID); err != nil {
		return err
	}
	go c.watchRunTimeout(runCtx, handle)
	return nil
}

func (c *Coordinator) failLaunch(ctx context.Context, handle *activeRunHandle, pid int, reason string) {
	now := c.cfg.Now().UTC()
	c.tokens.RevokeByRun(handle.run.ID, reason)
	c.releaseRunToken(handle, handle.run.ProjectID, handle.run.RoleID)
	c.sendIntents.ClearTyping(ctx, handle.run.ID)
	_ = c.guards.FinishRun(handle.run.ID, RunFailed, now)
	if pid > 0 {
		_ = c.runtime.Stop(ctx, handle.run.CarrierInstanceID, pid, time.Second)
	}
	_ = c.store.FinishRun(ctx, handle.run.ID, RunFailed, "", reason)
	_ = c.store.MarkInboxDone(ctx, handle.inboxID)
	c.removeActiveRun(handle.run.ID)
	handle.closeDone()
	c.NotifyStatusCard(handle.run.ProjectID, true)
	if c.crashBreaker != nil {
		if tripped, tripReason := c.crashBreaker.RecordStartFailure(handle.run.ProjectID, handle.run.RoleID, reason, now); tripped {
			c.postCrashBreakerNotice(ctx, handle.run.ProjectID, handle.run.RoleID, tripReason)
		}
	}
}

func (c *Coordinator) watchRunTimeout(runCtx context.Context, handle *activeRunHandle) {
	timer := time.NewTimer(c.cfg.RunTimeout)
	defer timer.Stop()
	select {
	case <-runCtx.Done():
		return
	case <-timer.C:
		c.stopRun(context.Background(), handle.run, RunFailed, "run_timeout", false)
		c.handleRunTimeoutRecovery(context.Background(), handle.run)
	}
}

func (c *Coordinator) HandleCarrierTurnCompleted(ctx context.Context, runID, sessionID string, status RunStatus, exitReason string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !IsTerminalRunStatus(status) {
		status = RunDone
	}
	run, err := c.store.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.Status == RunStopping && status == RunDone {
		status = RunCanceled
	}
	c.tokens.RevokeByRun(runID, "run_finished")
	c.sendIntents.ClearTyping(ctx, runID)
	if !IsTerminalRunStatus(run.Status) {
		if err := c.store.FinishRun(ctx, runID, status, sessionID, exitReason); err != nil {
			return err
		}
	}
	handle := c.removeActiveRun(runID)
	now := c.cfg.Now().UTC()
	if status == RunDone {
		if handle != nil && handle.taskIsolated && run.TaskID != "" {
			_ = c.store.UpdateTaskSession(ctx, run.TaskID, sessionID)
		} else {
			_ = c.store.RecordMemberSessionTurn(ctx, run.ProjectID, run.RoleID, sessionID, now)
		}
		if c.liveStall != nil {
			c.liveStall.RecordProgress(run.ProjectID, run.RoleID)
		}
	}
	startedAt := run.StartedAt
	c.releaseRunToken(handle, run.ProjectID, run.RoleID)
	if handle != nil {
		if !handle.startedAt.IsZero() {
			startedAt = handle.startedAt
		}
		if handle.inboxID != "" {
			_ = c.store.MarkInboxDone(ctx, handle.inboxID)
		}
		handle.closeDone()
	}
	if c.crashBreaker != nil {
		dur := now.Sub(startedAt)
		if startedAt.IsZero() || dur < 0 {
			dur = 0
		}
		if tripped, tripReason := c.crashBreaker.RecordRunFinished(run.ProjectID, run.RoleID, status, dur, exitReason, now); tripped {
			c.postCrashBreakerNotice(ctx, run.ProjectID, run.RoleID, tripReason)
		}
	}
	guardOut := c.guards.FinishRun(runID, status, now)
	c.handleRunGuardOutcome(ctx, run, guardOut)
	if status == RunDone {
		c.maybeNudgeLeaderFinalSummary(ctx, run, startedAt)
	}
	c.NotifyStatusCard(run.ProjectID, true)
	c.Wake()
	return nil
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
	for _, run := range activeRuns {
		c.stopRun(ctx, run, RunCanceled, "superseded_by_spec_change", false)
	}
	c.NotifyStatusCard(updated.ProjectID, true)
	c.Wake()
	return updated, nil
}

func (c *Coordinator) PauseProject(ctx context.Context, projectID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.store.UpdateProjectStatus(ctx, projectID, ProjectPaused); err != nil {
		return err
	}
	runs, err := c.store.ListActiveRuns(ctx, projectID)
	if err != nil {
		return err
	}
	for _, run := range runs {
		c.stopRun(ctx, run, RunCanceled, "project_paused", true)
	}
	if members, mErr := c.store.ListProjectMembers(ctx, projectID); mErr == nil {
		for _, m := range members {
			c.releaseWarmRole(projectID, m.RoleID)
		}
	}
	c.NotifyStatusCard(projectID, true)
	return nil
}

func (c *Coordinator) ResumeProject(ctx context.Context, projectID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.store.UpdateProjectStatus(ctx, projectID, ProjectActive); err != nil {
		return err
	}
	c.ClearProjectParks(ctx, projectID)
	c.NotifyStatusCard(projectID, true)
	c.Wake()
	return nil
}

func (c *Coordinator) CancelTask(ctx context.Context, taskID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	canceledDecisions, _ := c.store.CancelPendingTaskDecisions(ctx, taskID, "任务已取消", "system:canceled")
	canceledTask, err := c.store.UpdateTaskStatus(ctx, taskID, TaskCanceled, "canceled")
	if err != nil {
		return err
	}
	if proj, pErr := c.store.GetProject(ctx, canceledTask.ProjectID); pErr == nil {
		enqueueCanceledDecisionCardPatches(ctx, c.store, c.outbox, proj.ChatID, "", canceledDecisions)
	}
	runs, err := c.store.ListActiveRuns(ctx, "")
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.TaskID == taskID {
			c.stopRun(ctx, run, RunCanceled, "task_canceled", false)
		}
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
	tasks, err := c.store.ListTasks(ctx, projectID)
	if err != nil {
		return 0, err
	}
	proj, _ := c.store.GetProject(ctx, projectID)
	canceled := 0
	for _, task := range tasks {
		if IsTerminalTaskStatus(task.Status) {
			continue
		}
		canceledDecisions, _ := c.store.CancelPendingTaskDecisions(ctx, task.ID, "任务已被用户停止", "system:canceled")
		if _, err := c.store.UpdateTaskStatus(ctx, task.ID, TaskCanceled, "stopped_by_user"); err == nil {
			canceled++
			enqueueCanceledDecisionCardPatches(ctx, c.store, c.outbox, proj.ChatID, "", canceledDecisions)
		}
	}
	runs, err := c.store.ListActiveRuns(ctx, projectID)
	if err == nil {
		for _, run := range runs {
			c.stopRun(ctx, run, RunCanceled, "stopped_by_user", false)
		}
	}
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
		c.stopRun(ctx, run, RunCanceled, reason, false)
	}
	c.releaseAllWarm()
}

func (c *Coordinator) stopRun(ctx context.Context, run AgentRun, finalStatus RunStatus, reason string, requeueInbox bool) {
	c.tokens.RevokeByRun(run.ID, reason)
	_ = c.store.MarkRunStopping(ctx, run.ID, reason)

	handle := c.getActiveRun(run.ID)
	pid := 0
	turnID := run.NativeTurnID
	if handle != nil {
		pid = handle.pid
		if handle.run.NativeTurnID != "" {
			turnID = handle.run.NativeTurnID
		}
	}
	_ = c.runtime.Interrupt(ctx, run.CarrierInstanceID, run.NativeSessionID, turnID)

	if handle != nil {
		timer := time.NewTimer(c.cfg.StopTimeout)
		select {
		case <-handle.doneCh:
			timer.Stop()
		case <-timer.C:
			_ = c.runtime.Stop(ctx, run.CarrierInstanceID, pid, time.Second)
		}
	}

	_ = c.store.FinishRun(ctx, run.ID, finalStatus, "", reason)
	c.sendIntents.ClearTyping(ctx, run.ID)
	_ = c.guards.FinishRun(run.ID, finalStatus, c.cfg.Now().UTC())
	removed := c.removeActiveRun(run.ID)
	c.releaseRunToken(removed, run.ProjectID, run.RoleID)
	if removed != nil {
		if removed.inboxID != "" {
			if requeueInbox {
				_ = c.store.RequeueInbox(ctx, removed.inboxID)
			} else {
				_ = c.store.MarkInboxDone(ctx, removed.inboxID)
			}
		}
		removed.closeDone()
	}
	if removed == nil || !removed.taskIsolated {
		c.releaseWarmRole(run.ProjectID, run.RoleID)
	}
	c.NotifyStatusCard(run.ProjectID, true)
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

func (c *Coordinator) buildProjectRoster(ctx context.Context, projectID string) []RosterMemberInfo {
	if c == nil || c.store == nil {
		return nil
	}
	members, err := c.store.ListProjectMembers(ctx, projectID)
	if err != nil || len(members) == 0 {
		return nil
	}
	activeRuns, _ := c.store.ListActiveRuns(ctx, projectID)
	busyCounts := make(map[string]int, len(activeRuns))
	for _, r := range activeRuns {
		busyCounts[r.RoleID]++
	}
	out := make([]RosterMemberInfo, 0, len(members))
	for _, m := range members {
		if m.Status == MemberRemoved {
			continue
		}
		role, rErr := c.store.GetRole(ctx, m.RoleID)
		if rErr != nil {
			continue
		}
		cnt := busyCounts[m.RoleID]
		out = append(out, RosterMemberInfo{
			Role:           role,
			MemberStatus:   m.Status,
			ActiveBusy:     cnt > 0,
			ActiveRunCount: cnt,
		})
	}
	return out
}

func (c *Coordinator) collectWakeWorkroomMessages(ctx context.Context, projectID string, role Role, taskPtr *Task) []TeamMessage {
	if c == nil || c.store == nil || taskPtr == nil || taskPtr.TaskNumber <= 0 || role.ReviewerIsolation {
		return nil
	}
	workroomTarget := fmt.Sprintf("#group:#%d", taskPtr.TaskNumber)
	msgs, err := c.store.ListMessages(ctx, ListMessagesQuery{
		ProjectID: projectID,
		Target:    workroomTarget,
		Limit:     10,
		Latest:    true,
	})
	if err != nil || len(msgs) == 0 {
		return nil
	}
	return msgs
}

func (c *Coordinator) recordWakeSourceSeen(ctx context.Context, projectID, roleID string, msg InboxMessage, workroomMsgs []TeamMessage) {
	if c == nil || c.store == nil || c.ledger == nil {
		return
	}
	if msg.SourceMsgID != "" {
		if m, err := c.store.GetMessageByRef(ctx, projectID, msg.SourceMsgID); err == nil {
			c.ledger.RecordSeen(projectID, roleID, m.Target, m.Seq)
			_ = c.store.AdvanceReadCursor(ctx, projectID, roleID, m.Target, m.Seq, m.ShortID)
		}
	}
	if len(workroomMsgs) > 0 {
		last := workroomMsgs[len(workroomMsgs)-1]
		c.ledger.RecordSeen(projectID, roleID, last.Target, last.Seq)
		_ = c.store.AdvanceReadCursor(ctx, projectID, roleID, last.Target, last.Seq, last.ShortID)
	}
}
