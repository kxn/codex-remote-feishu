package orchestrator

import (
	"context"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/renderer"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/core/threadcatalogcontract"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type Config struct {
	TurnHandoffWait               time.Duration
	HeadlessLaunchWait            time.Duration
	HeadlessLaunchSlowNoticeDelay time.Duration
	LocalPauseMaxWait             time.Duration
	DetachAbandonWait             time.Duration
	GitAvailable                  bool
	PrimaryBotPermissionChecker   PrimaryBotPermissionChecker
}

type PrimaryBotPermissionChecker interface {
	CheckPrimaryBotPermission(context.Context, PrimaryBotPermissionRequest) PrimaryBotPermissionDecision
}

type PrimaryBotPermissionRequest struct {
	GatewayID    string
	ChatID       string
	ActorOpenID  string
	ForceRefresh bool
}

type PrimaryBotPermissionDecision struct {
	Allowed bool
	Scope   string
	Reason  string
	Err     error
}

type Service struct {
	now                       func() time.Time
	config                    Config
	root                      *state.Root
	renderer                  *renderer.Planner
	nextQueueItemID           int
	nextImageID               int
	nextFileID                int
	nextRequestCommandID      int
	nextHeadlessID            int
	nextAutoContinueEpisodeID int
	nextShellBindingSequence  int
	handoffUntil              map[string]time.Time
	pausedUntil               map[string]time.Time
	abandoningUntil           map[string]time.Time
	itemBuffers               map[string]*itemBuffer
	threadRefreshes           map[string]bool
	instanceClaims            map[string]*instanceClaimRecord
	workspaceClaims           map[string]*workspaceClaimRecord
	threadClaims              map[string]*threadClaimRecord
	surfaceUIRuntime          map[string]*surfaceUIRuntimeRecord
	detachedModelCatalogs     map[string]*agentproto.ModelCatalogSnapshot
	turns                     *serviceTurnRuntime
	pickers                   *servicePickerRuntime
	catalog                   *serviceCatalogRuntime
	progress                  *serviceProgressRuntime
	activeNoticeCooldowns     map[string]time.Time
	goalInterlocks            map[string]*GoalInterlockLease
	goalInterlockByCommand    map[string]string
	goalProbeByCommand        map[string]string
	goalGetByCommand          map[string]string
	goalPauseBackoff          map[string]time.Time
	goalPauseNoticeAt         map[string]time.Time
	goalUserCommands          map[string]goalUserCommand
	pendingGoalFingerprints   map[string]pendingGoalFingerprint
	codexNativeDefaults       state.ModelConfigRecord
	nodeCatalog               NodeCatalogProvider
	remoteDirectoryLister     RemoteDirectoryLister
	remoteWorkspaceCatalog    RemoteWorkspaceCatalogProvider
	singleChatDefaults        singleChatDefaultsCache
}

type itemBuffer struct {
	InstanceID string
	ThreadID   string
	TurnID     string
	ItemID     string
	ItemKind   string
	textChunks []string
	textValue  string
}

type turnPlanSnapshotRecord struct {
	SurfaceSessionID string
	InstanceID       string
	ThreadID         string
	TurnID           string
	Snapshot         *agentproto.TurnPlanSnapshot
}

type remoteTurnBinding struct {
	InstanceID            string
	SurfaceSessionID      string
	QueueItemID           string
	AutoContinueEpisodeID string
	AttemptTriggerKind    string
	DispatchPlan          agentproto.PromptDispatchPlan
	BootstrapNewThread    bool
	ThreadCommitted       bool
	SourceMessageID       string
	SourceMessagePreview  string
	ReplyToMessageID      string
	ReplyToMessagePreview string
	CommandID             string
	ThreadID              string
	DurableThreadReady    bool
	TurnID                string
	Status                string
	StartedAt             time.Time
	InterruptRequested    bool
	InterruptRequestedAt  time.Time
	AnyOutputSeen         bool
	StartTotalUsage       agentproto.TokenUsageBreakdown
	HasStartTotalUsage    bool
	LastUsage             agentproto.TokenUsageBreakdown
	HasLastUsage          bool
	ModelReroute          *agentproto.TurnModelReroute
}

type compactTurnStatus string

const (
	compactTurnStatusDispatching compactTurnStatus = "dispatching"
	compactTurnStatusRunning     compactTurnStatus = "running"
)

type compactTurnBinding struct {
	InstanceID       string
	SurfaceSessionID string
	FlowID           string
	ThreadID         string
	CommandID        string
	TurnID           string
	Status           compactTurnStatus
	CompletionSeen   bool
}

type pendingSteerBinding struct {
	InstanceID         string
	SurfaceSessionID   string
	QueueItemID        string
	QueueItemIDs       []string
	QueueIndices       map[string]int
	SourceMessageID    string
	OwnerCardMessageID string
	CommandID          string
	ThreadID           string
	TurnID             string
	QueueIndex         int
}

type pendingShellBinding struct {
	InstanceID       string
	SurfaceSessionID string
	QueueItemID      string
	SourceMessageID  string
	CommandID        string
	ThreadID         string
	TurnID           string
	QueueIndex       int
	Sequence         int
}

type completedTextItem struct {
	InstanceID string
	ThreadID   string
	TurnID     string
	ItemID     string
	ItemKind   string
	Text       string
}

type turnFileChangeSummary struct {
	Files map[string]*turnFileChangeEntry
}

type turnFileChangeEntry struct {
	Path         string
	MovePath     string
	AddedLines   int
	RemovedLines int
}

type instanceClaimRecord struct {
	InstanceID       string
	SurfaceSessionID string
}

type workspaceClaimRecord struct {
	WorkspaceKey     string
	SurfaceSessionID string
	OwnerScope       workspaceClaimOwnerScope
	OwnerID          string
}

type threadClaimRecord struct {
	ThreadID         string
	InstanceID       string
	SurfaceSessionID string
}

type PathPickerConsumer interface {
	PathPickerConfirmed(*Service, *state.SurfaceConsoleRecord, control.PathPickerResult) []eventcontract.Event
	PathPickerCancelled(*Service, *state.SurfaceConsoleRecord, control.PathPickerResult) []eventcontract.Event
}

type PathPickerEntryFilter interface {
	PathPickerFilterEntry(*Service, *state.SurfaceConsoleRecord, *activePathPickerRecord, control.FeishuPathPickerEntry, string) (control.FeishuPathPickerEntry, bool)
}

type PathPickerConfirmLifecycleOwner interface {
	PathPickerOwnsConfirmLifecycle() bool
}

const (
	requestCaptureModeDeclineWithFeedback = "decline_with_feedback"
	requestCaptureModeSameRequestDecline  = "same_request_decline_with_feedback"
	requestCaptureModePlanReviseFeedback  = "plan_revise_feedback"
)

// SetCodexNativeDefaults updates the in-memory Codex CLI config.toml default
// model and reasoning effort used for native Codex surfaces without explicit overrides.
func (s *Service) SetCodexNativeDefaults(model, reasoningEffort string) {
	if s == nil {
		return
	}
	s.codexNativeDefaults = state.ModelConfigRecord{
		Model:           strings.TrimSpace(model),
		ReasoningEffort: normalizeModelReasoningEffort(reasoningEffort),
	}
}

func NewService(now func() time.Time, cfg Config, planner *renderer.Planner) *Service {
	if now == nil {
		now = time.Now
	}
	if cfg.TurnHandoffWait <= 0 {
		cfg.TurnHandoffWait = 800 * time.Millisecond
	}
	if cfg.HeadlessLaunchWait <= 0 {
		cfg.HeadlessLaunchWait = 45 * time.Second
	}
	if cfg.HeadlessLaunchSlowNoticeDelay <= 0 {
		cfg.HeadlessLaunchSlowNoticeDelay = 8 * time.Second
	}
	if cfg.LocalPauseMaxWait <= 0 {
		cfg.LocalPauseMaxWait = 15 * time.Second
	}
	if cfg.DetachAbandonWait <= 0 {
		cfg.DetachAbandonWait = 20 * time.Second
	}
	if planner == nil {
		planner = renderer.NewPlanner()
	}
	svc := &Service{
		now:                   now,
		config:                cfg,
		root:                  state.NewRoot(),
		renderer:              planner,
		handoffUntil:          map[string]time.Time{},
		pausedUntil:           map[string]time.Time{},
		abandoningUntil:       map[string]time.Time{},
		itemBuffers:           map[string]*itemBuffer{},
		threadRefreshes:       map[string]bool{},
		instanceClaims:        map[string]*instanceClaimRecord{},
		workspaceClaims:       map[string]*workspaceClaimRecord{},
		threadClaims:          map[string]*threadClaimRecord{},
		surfaceUIRuntime:      map[string]*surfaceUIRuntimeRecord{},
		detachedModelCatalogs: map[string]*agentproto.ModelCatalogSnapshot{},
		activeNoticeCooldowns: map[string]time.Time{},
	}
	svc.turns = newServiceTurnRuntime(svc)
	svc.pickers = newServicePickerRuntime(svc)
	svc.catalog = newServiceCatalogRuntime(svc)
	svc.progress = newServiceProgressRuntime(svc)
	svc.RegisterPathPickerConsumer(targetPickerWorkspaceCreatePathPickerConsumerKind, targetPickerWorkspaceCreatePathPickerConsumer{})
	svc.RegisterPathPickerConsumer(targetPickerAddWorkspacePathPickerConsumerKind, targetPickerAddWorkspacePathPickerConsumer{})
	svc.RegisterPathPickerConsumer(sendFilePathPickerConsumerKind, sendFilePathPickerConsumer{})
	return svc
}

func (s *Service) normalizeSurfaceProductMode(surface *state.SurfaceConsoleRecord) state.ProductMode {
	if surface == nil {
		return state.ProductModeNormal
	}
	s.setSurfaceDesiredContract(surface, state.SurfaceDesiredBackendContract(surface))
	surface.Verbosity = state.NormalizeSurfaceVerbosity(surface.Verbosity)
	surface.PlanMode = state.NormalizePlanModeSetting(surface.PlanMode)
	return surface.ProductMode
}

func (s *Service) UpsertInstance(inst *state.InstanceRecord) {
	if inst.Threads == nil {
		inst.Threads = map[string]*state.ThreadRecord{}
	}
	if inst.CWDDefaults == nil {
		inst.CWDDefaults = map[string]state.ModelConfigRecord{}
	}
	inst.WorkspaceRoot = state.NormalizeWorkspaceKey(inst.WorkspaceRoot)
	inst.WorkspaceKey = state.ResolveWorkspaceKey(inst.WorkspaceKey, inst.WorkspaceRoot)
	if inst.ShortName == "" {
		inst.ShortName = state.WorkspaceShortName(inst.WorkspaceKey)
	}
	if inst.DisplayName == "" {
		inst.DisplayName = inst.ShortName
	}
	s.root.Instances[inst.InstanceID] = inst
}

func (s *Service) SetPersistedThreadCatalog(catalog threadcatalogcontract.PersistedThreadCatalog) {
	if s == nil || s.catalog == nil {
		return
	}
	s.catalog.setPersistedThreadCatalog(catalog)
}

func (s *Service) SetPrimaryBotPermissionChecker(checker PrimaryBotPermissionChecker) {
	if s == nil {
		return
	}
	s.config.PrimaryBotPermissionChecker = checker
}

func (s *Service) ApplySurfaceAction(action control.Action) []eventcontract.Event {
	surface := s.ensureSurface(action)
	if blocked := s.rejectInvalidBotCapabilitySettings(surface, action); blocked != nil {
		return s.filterEventsForSurfaceVisibility(blocked)
	}
	action = s.resolveCatalogActionFromSurfaceContext(surface, action)
	if blocked := s.rejectExpiredCommandEntry(surface, action); blocked != nil {
		return s.filterEventsForSurfaceVisibility(blocked)
	}
	s.pruneExpiredPathPicker(surface)
	if surface.Abandoning {
		switch action.Kind {
		case control.ActionStatus:
			return s.filterEventsForSurfaceVisibility([]eventcontract.Event{{Kind: eventcontract.KindSnapshot, SurfaceSessionID: surface.SurfaceSessionID, Snapshot: s.buildSnapshot(surface)}})
		case control.ActionAutoContinueCommand:
			return s.filterEventsForSurfaceVisibility(s.handleAutoContinueCommand(surface, action))
		case control.ActionDetach:
			return s.filterEventsForSurfaceVisibility(notice(surface, "detach_pending", "当前仍在等待已发出的 turn 收尾，请稍后再试。"))
		default:
			return s.filterEventsForSurfaceVisibility(notice(surface, "detach_pending", "当前会话正在等待已发出的 turn 收尾，暂时不能执行新的操作。"))
		}
	}
	if blocked := s.pendingHeadlessActionBlocked(surface, action); blocked != nil {
		return s.filterEventsForSurfaceVisibility(blocked)
	}
	// Auto-close active pickers when the user sends a text message.
	// The picker card becomes stale if the user bypasses it by typing directly.
	if action.Kind == control.ActionTextMessage {
		s.dismissActivePickersForTextMessage(surface)
	}
	if blocked := s.blockActionForActivePathPicker(surface, action); blocked != nil {
		return s.filterEventsForSurfaceVisibility(blocked)
	}
	if blocked := s.blockActionForActiveTargetPicker(surface, action); blocked != nil {
		return s.filterEventsForSurfaceVisibility(blocked)
	}
	if blocked := s.unknownSlashCommandBlocked(surface, action); blocked != nil {
		return s.filterEventsForSurfaceVisibility(blocked)
	}
	switch action.Kind {
	case control.ActionTextMessage:
		s.recordInboundSurfaceMessage(surface, action.MessageID, state.SurfaceMessageKindText)
	case control.ActionImageMessage:
		s.recordInboundSurfaceMessage(surface, action.MessageID, state.SurfaceMessageKindImage)
	case control.ActionFileMessage:
		s.recordInboundSurfaceMessage(surface, action.MessageID, state.SurfaceMessageKindCard)
	}
	if blocked := s.rejectBotCapabilityMutationInReadOnlySurface(surface, action); blocked != nil {
		return s.filterEventsForSurfaceVisibility(blocked)
	}
	if blocked := s.commandSupportBlocked(surface, action); blocked != nil {
		return s.filterEventsForSurfaceVisibility(blocked)
	}
	if replay := s.replayActivePendingRequestVisibility(surface, ""); len(replay) != 0 && action.Kind == control.ActionStatus {
		events := []eventcontract.Event{{Kind: eventcontract.KindSnapshot, SurfaceSessionID: surface.SurfaceSessionID, Snapshot: s.buildSnapshot(surface)}}
		events = append(events, replay...)
		return s.filterEventsForSurfaceVisibility(events)
	}
	if blocked := s.checkRemoteNodeBlockedForAction(surface, action); blocked != nil {
		return s.filterEventsForSurfaceVisibility(blocked)
	}
	if intent, ok := control.FeishuUIIntentFromAction(action); ok {
		return s.filterEventsForSurfaceVisibility(s.applyFeishuUIIntent(surface, action, *intent))
	}
	s.applyCommandLauncherDisposition(surface, action)
	if events, ok := s.boundDaemonCommandEvents(surface, action); ok {
		return s.filterEventsForSurfaceVisibility(events)
	}
	if blocked := s.blockFeishuRoomNoWorkspaceDataPlane(surface, action); blocked != nil {
		return s.filterEventsForSurfaceVisibility(blocked)
	}
	var events []eventcontract.Event
	switch action.Kind {
	case control.ActionListInstances:
		if s.surfaceIsHeadless(surface) {
			events = s.openTargetPickerForAction(surface, action, "", nil, "", false)
			break
		}
		events = s.presentInstanceSelectionWithAction(surface, action, false)
	case control.ActionWorkspaceDetach:
		events = s.detachWorkspace(surface)
	case control.ActionNewThread:
		events = s.prepareNewThread(surface)
	case control.ActionCompact:
		events = s.handleCompactCommand(surface, action)
	case control.ActionSendFile:
		events = s.openSendFilePicker(surface)
	case control.ActionSteerAll:
		events = s.handleSteerAllCommand(surface, action)
	case control.ActionReviewCommand:
		events = s.handleReviewCommand(surface, action)
	case control.ActionReviewStartUncommitted:
		events = s.startReview(surface, s.resolveUncommittedReviewStartFromCurrentContext(surface, action))
	case control.ActionReviewOpenCommitPicker:
		events = s.openReviewCommitPicker(surface, action)
	case control.ActionReviewStart:
		events = s.startReviewFromFinalCard(surface, action)
	case control.ActionReviewFollowUp:
		events = s.beginReviewSessionFollowUp(surface, action)
	case control.ActionReviewDiscard:
		events = s.discardReviewSession(surface, action)
	case control.ActionReviewApply:
		events = s.applyReviewSessionResult(surface, action)
	case control.ActionAttachInstance:
		if s.surfaceIsHeadless(surface) && action.IsCardAction() {
			events = notice(surface, "attach_instance_headless_rejected", "该旧实例接入入口已下线。请使用 /list 选择工作区与托管会话。")
			break
		}
		events = s.attachInstance(surface, action.InstanceID)
	case control.ActionAttachWorkspace:
		events = s.attachWorkspace(surface, action.WorkspaceKey)
	case control.ActionTargetPickerConfirm:
		events = s.handleTargetPickerConfirm(surface, action.PickerID, action.ActorUserID, action.WorkspaceKey, action.TargetPickerValue, action.RequestAnswers)
	case control.ActionShowCommandHelp:
		events = []eventcontract.Event{s.helpTerminalPageEvent(surface)}
	case control.ActionShowHistory:
		events = s.openThreadHistory(surface, action.MessageID, action.IsCardAction())
	case control.ActionPrimaryCommand:
		events = s.handlePrimaryCommand(surface, action)
	case control.ActionCoworkersCommand:
		events = s.handleCoworkersCommand(surface, action)
	case control.ActionUpgradeOwnerFlow:
		ownerFlow := action.OwnerFlow
		if ownerFlow == nil {
			return notice(surface, "owner_flow_invalid", "当前升级确认动作缺少有效的 owner-flow 上下文。")
		}
		events = []eventcontract.Event{{
			Kind:             eventcontract.KindDaemonCommand,
			GatewayID:        surface.GatewayID,
			SurfaceSessionID: surface.SurfaceSessionID,
			SourceMessageID:  action.MessageID,
			DaemonCommand: &control.DaemonCommand{
				Kind:             control.DaemonCommandUpgradeOwnerFlow,
				GatewayID:        surface.GatewayID,
				SurfaceSessionID: surface.SurfaceSessionID,
				ActorUserID:      strings.TrimSpace(action.ActorUserID),
				SourceMessageID:  action.MessageID,
				FromCardAction:   action.IsCardAction(),
				PickerID:         ownerFlow.FlowID,
				OptionID:         ownerFlow.OptionID,
			},
		}}
	case control.ActionModelCommand:
		events = s.handleModelCommand(surface, action)
	case control.ActionReasoningCommand:
		events = s.handleReasoningCommand(surface, action)
	case control.ActionAccessCommand:
		events = s.handleAccessCommand(surface, action)
	case control.ActionPlanCommand:
		events = s.handlePlanCommand(surface, action)
	case control.ActionPlanProposalDecision:
		events = s.handlePlanProposalDecision(surface, action)
	case control.ActionVerboseCommand:
		events = s.handleVerboseCommand(surface, action)
	case control.ActionAutoContinueCommand:
		events = s.handleAutoContinueCommand(surface, action)
	case control.ActionModeCommand:
		events = s.handleModeCommand(surface, action)
	case control.ActionNodeCommand:
		events = s.handleNodeCommand(surface, action)
	case control.ActionCodexProfileCommand:
		events = s.handleCodexProfileCommand(surface, action)
	case control.ActionClaudeProfileCommand:
		events = s.handleClaudeProfileCommand(surface, action)
	case control.ActionOpenCodeProfileCommand:
		events = s.handleOpenCodeProfileCommand(surface, action)
	case control.ActionAntigravityProfileCommand:
		events = s.handleAntigravityProfileCommand(surface, action)
	case control.ActionDeepSeekProfileCommand:
		events = s.handleDeepSeekProfileCommand(surface, action)
	case control.ActionGoalCommand:
		events = s.handleGoalCommand(surface, action)
	case control.ActionRespondRequest:
		events = s.respondRequest(surface, action)
	case control.ActionAsyncUserInput:
		events = s.handleAsyncUserInput(surface, action)
	case control.ActionControlRequest:
		events = s.controlRequest(surface, action)
	case control.ActionUseThread:
		events = s.useThread(surface, action.ThreadID, action.AllowCrossWorkspace)
	case control.ActionConfirmKickThread:
		events = s.confirmKickThread(surface, action.ThreadID)
	case control.ActionCancelKickThread:
		events = notice(surface, "kick_cancelled", "已取消强踢。")
	case control.ActionFollowLocal:
		events = s.followLocal(surface)
	case control.ActionTextMessage:
		events = s.handleText(surface, action)
	case control.ActionImageMessage:
		events = s.stageImage(surface, action)
	case control.ActionFileMessage:
		events = s.stageFile(surface, action)
	case control.ActionReactionCreated:
		events = s.handleReactionCreated(surface, action)
	case control.ActionMessageRecalled:
		events = s.handleMessageRecalled(surface, action.TargetMessageID)
	case control.ActionStop:
		events = s.stopSurface(surface)
	case control.ActionStatus:
		s.markCommandLauncherTerminal(surface)
		events = []eventcontract.Event{{Kind: eventcontract.KindSnapshot, SurfaceSessionID: surface.SurfaceSessionID, Snapshot: s.buildSnapshot(surface)}}
	case control.ActionDetach:
		events = s.detach(surface)
	case control.ActionSubmitPromptSuggestion:
		events = s.handleSubmitPromptSuggestion(surface, action)
	default:
		return nil
	}
	return s.filterEventsForSurfaceVisibility(events)
}

func (s *Service) ApplyAgentEvent(instanceID string, event agentproto.Event) []eventcontract.Event {
	inst := s.root.Instances[instanceID]
	if inst == nil {
		return nil
	}
	if isInternalHelperEvent(event) {
		return nil
	}
	preface := s.flushPendingTurnTextIfTurnContinues(instanceID, event)
	s.observeRemoteTurnActivity(instanceID, event)

	switch event.Kind {
	case agentproto.EventThreadFocused:
		s.maybePromoteWorkspaceRoot(inst, event.CWD)
		inst.ObservedFocusedThreadID = event.ThreadID
		thread := s.ensureThread(inst, event.ThreadID)
		thread.WorkspaceKey = state.ResolveWorkspaceKey(thread.WorkspaceKey, inst.WorkspaceKey, inst.WorkspaceRoot)
		markThreadLoaded(thread, false)
		if event.CWD != "" {
			thread.CWD = event.CWD
		}
		s.touchThread(thread)
		return s.filterEventsForSurfaceVisibility(append(preface, s.threadFocusEvents(instanceID, event.ThreadID)...))
	case agentproto.EventConfigObserved:
		s.observeConfig(inst, event.ThreadID, event.CWD, event.ConfigScope, event.Model, event.ReasoningEffort, event.AccessMode, event.PlanMode, event.ObservedPermission)
		refreshEvents := s.refreshOpenConfigPagesForInstance(inst, false)
		return s.filterEventsForSurfaceVisibility(append(preface, refreshEvents...))
	case agentproto.EventModelCatalogUpdated:
		s.applyModelCatalogUpdated(inst, event)
		driftEvents := s.reconcileSurfacesOnModelCatalogUpdated(inst)
		refreshEvents := s.refreshOpenConfigPagesForInstance(inst, true)
		if backend, profileID, ok := s.cacheDetachedModelCatalogFromInstance(inst); ok {
			refreshEvents = append(refreshEvents, s.refreshOpenConfigPagesForDetachedCatalog(backend, profileID)...)
		}
		return s.filterEventsForSurfaceVisibility(append(append(preface, driftEvents...), refreshEvents...))
	case agentproto.EventThreadDiscovered:
		s.maybePromoteWorkspaceRoot(inst, event.CWD)
		thread := s.ensureThread(inst, event.ThreadID)
		thread = s.materializeReviewThreadDiscovery(instanceID, inst, event, thread)
		thread.WorkspaceKey = state.ResolveWorkspaceKey(thread.WorkspaceKey, inst.WorkspaceKey, inst.WorkspaceRoot)
		if forkedFromID := strings.TrimSpace(xutil.MetadataString(event.Metadata, "forkedFromId")); forkedFromID != "" {
			thread.ForkedFromID = forkedFromID
		}
		if source := threadSourceFromMetadata(event.Metadata); source != nil {
			thread.Source = source
		}
		if event.TrafficClass != "" {
			thread.TrafficClass = event.TrafficClass
		}
		if event.Name != "" {
			thread.Name = event.Name
		}
		if event.Preview != "" {
			thread.Preview = event.Preview
			if strings.TrimSpace(thread.LastAssistantMessage) == "" {
				thread.LastAssistantMessage = previewOfText(event.Preview)
			}
		}
		if event.CWD != "" {
			thread.CWD = event.CWD
		}
		if event.Model != "" {
			thread.ExplicitModel = event.Model
		}
		if event.ReasoningEffort != "" {
			thread.ExplicitReasoningEffort = event.ReasoningEffort
		}
		if event.AccessMode != "" {
			thread.ObservedAccessMode = agentproto.NormalizeAccessMode(event.AccessMode)
		}
		if event.PlanMode != "" {
			applyObservedPlanMode(thread, event.PlanMode)
		}
		if event.ObservedPermission != nil {
			thread.ObservedPermission = agentproto.CloneObservedPermissionState(event.ObservedPermission)
		}
		if event.RuntimeStatus != nil {
			applyThreadRuntimeStatus(thread, event.RuntimeStatus)
		} else {
			markThreadLoaded(thread, strings.TrimSpace(event.TurnID) != "")
			if event.Status != "" {
				thread.State = event.Status
			}
		}
		s.touchThread(thread)
		if strings.TrimSpace(event.TurnID) != "" {
			s.maybeActivateReviewSession(instanceID, event)
		}
		return s.filterEventsForSurfaceVisibility(append(preface, s.threadFocusEvents(instanceID, event.ThreadID)...))
	case agentproto.EventThreadRuntimeStatusUpdated:
		thread := s.ensureThread(inst, event.ThreadID)
		if event.RuntimeStatus != nil {
			applyThreadRuntimeStatus(thread, event.RuntimeStatus)
		} else {
			syncThreadLoadedState(thread, event.Loaded, false)
			if event.Status != "" {
				thread.State = event.Status
			}
		}
		if threadRuntimeActive(thread) {
			s.touchThread(thread)
		}
		if isCodexLiveInstance(inst) {
			preface = append(preface, s.syncCodexLiveRuntimeStatus(instanceID, thread)...)
		}
		return s.filterEventsForSurfaceVisibility(append(preface, s.applyGoalCommandResult(instanceID, event)...))
	case agentproto.EventThreadLifecycleUpdated:
		return s.filterEventsForSurfaceVisibility(append(preface, s.applyThreadLifecycleUpdate(instanceID, event)...))
	case agentproto.EventThreadGoalUpdated:
		if update := agentproto.NormalizeThreadGoalUpdate(event.ThreadGoal); update != nil && update.ExternalMutation {
			s.revokeGoalInterlockOnExternalMutation(instanceID, update.ThreadID)
		}
		return s.filterEventsForSurfaceVisibility(append(preface, s.applyThreadGoalUpdate(instanceID, event)...))
	case agentproto.EventThreadGoalCommandResult:
		return s.filterEventsForSurfaceVisibility(append(preface, s.applyGoalCommandResult(instanceID, event)...))
	case agentproto.EventThreadSettingsUpdated:
		threadEvents := s.applyThreadSettingsUpdate(instanceID, event)
		refreshEvents := s.refreshOpenConfigPagesForInstance(inst, false)
		return s.filterEventsForSurfaceVisibility(append(append(preface, threadEvents...), refreshEvents...))
	case agentproto.EventCapabilityStateUpdated:
		return s.filterEventsForSurfaceVisibility(append(preface, s.applyCapabilityStateUpdate(instanceID, event)...))
	case agentproto.EventThreadsSnapshot:
		delete(s.threadRefreshes, instanceID)
		nextThreads := map[string]*state.ThreadRecord{}
		for threadID, thread := range inst.Threads {
			if thread == nil {
				continue
			}
			copied := cloneThreadRecord(thread)
			// A paginated threads.snapshot (e.g., thread/list limit=50) does not prove
			// that an unlisted thread was unloaded. Preserve authoritative RuntimeStatus
			// and live-turn Loaded state; explicit unload arrives via thread.runtime_status.updated,
			// thread.lifecycle.updated (closed), or an entry present in event.Threads.
			if copied.RuntimeStatus == nil && !s.threadHasLiveTurn(inst, threadID) {
				copied.Loaded = false
			}
			nextThreads[threadID] = copied
		}
		for _, thread := range event.Threads {
			s.maybePromoteWorkspaceRoot(inst, thread.CWD)
			current := nextThreads[thread.ThreadID]
			if current == nil {
				current = &state.ThreadRecord{ThreadID: thread.ThreadID}
			}
			effectiveWorkspaceKey := thread.WorkspaceKey
			if effectiveWorkspaceKey == "" {
				if thread.CWD != "" && cwdBelongsToInstanceWorkspace(inst, thread.CWD) {
					effectiveWorkspaceKey = state.ResolveWorkspaceKey(inst.WorkspaceKey, inst.WorkspaceRoot, thread.CWD)
				} else if thread.CWD != "" {
					effectiveWorkspaceKey = state.ResolveWorkspaceKey(thread.CWD)
				} else {
					effectiveWorkspaceKey = state.ResolveWorkspaceKey(inst.WorkspaceKey, inst.WorkspaceRoot)
				}
			}
			current.WorkspaceKey = state.ResolveWorkspaceKey(effectiveWorkspaceKey, current.WorkspaceKey)
			current.TrafficClass = agentproto.TrafficClassPrimary
			if thread.Name != "" {
				current.Name = thread.Name
			}
			if thread.Preview != "" {
				current.Preview = thread.Preview
				if strings.TrimSpace(current.LastAssistantMessage) == "" {
					current.LastAssistantMessage = previewOfText(thread.Preview)
				}
			}
			if thread.CWD != "" {
				current.CWD = thread.CWD
			}
			if thread.Model != "" {
				current.ExplicitModel = thread.Model
			}
			if thread.ReasoningEffort != "" {
				current.ExplicitReasoningEffort = thread.ReasoningEffort
			}
			if thread.AccessMode != "" {
				current.ObservedAccessMode = agentproto.NormalizeAccessMode(thread.AccessMode)
			}
			if thread.ForkedFromID != "" {
				current.ForkedFromID = thread.ForkedFromID
			}
			if thread.Source != nil {
				current.Source = agentproto.CloneThreadSourceRecord(thread.Source)
			}
			if thread.PlanMode != "" {
				applyObservedPlanMode(current, thread.PlanMode)
			}
			if thread.ObservedPermission != nil {
				current.ObservedPermission = agentproto.CloneObservedPermissionState(thread.ObservedPermission)
			}
			current.Archived = thread.Archived
			snapshotUnloaded := (thread.RuntimeStatus != nil && !thread.RuntimeStatus.IsLoaded()) ||
				(thread.RuntimeStatus == nil && !thread.Loaded)
			if snapshotUnloaded && s.threadHasLiveTurn(inst, thread.ThreadID) {
				markThreadLoaded(current, true)
			} else if thread.RuntimeStatus != nil {
				applyThreadRuntimeStatus(current, thread.RuntimeStatus)
			} else {
				syncThreadLoadedState(current, thread.Loaded, false)
				if thread.State != "" {
					current.State = thread.State
				}
			}
			current.ListOrder = thread.ListOrder
			nextThreads[thread.ThreadID] = current
		}
		inst.Threads = nextThreads
		events := append(preface, s.reconcileInstanceSurfaceThreads(instanceID)...)
		return s.filterEventsForSurfaceVisibility(append(events, s.threadFocusEvents(instanceID, "")...))
	case agentproto.EventLocalInteractionObserved:
		if event.ThreadID != "" {
			inst.ObservedFocusedThreadID = event.ThreadID
			thread := s.ensureThread(inst, event.ThreadID)
			thread.WorkspaceKey = state.ResolveWorkspaceKey(thread.WorkspaceKey, inst.WorkspaceKey, inst.WorkspaceRoot)
			if event.CWD != "" {
				thread.CWD = event.CWD
			}
			s.touchThread(thread)
		}
		if isCodexLiveInstance(inst) {
			s.pauseCodexLiveForLocalTurn(instanceID, event.ThreadID)
			return s.filterEventsForSurfaceVisibility(preface)
		}
		events := append(preface, s.pauseForLocal(instanceID)...)
		return s.filterEventsForSurfaceVisibility(events)
	case agentproto.EventThreadTokenUsageUpdated:
		return s.filterEventsForSurfaceVisibility(append(preface, s.progress.applyThreadTokenUsageUpdate(instanceID, event)...))
	case agentproto.EventTurnModelRerouted:
		event.Initiator = s.normalizeTurnInitiator(instanceID, event)
		return s.filterEventsForSurfaceVisibility(append(preface, s.applyTurnModelReroute(instanceID, event)...))
	case agentproto.EventTurnModelVerification:
		event.Initiator = s.normalizeTurnInitiator(instanceID, event)
		return s.filterEventsForSurfaceVisibility(append(preface, s.applyTurnModelVerification(instanceID, event)...))
	case agentproto.EventTurnModelSafetyBufferingUpdated:
		event.Initiator = s.normalizeTurnInitiator(instanceID, event)
		return s.filterEventsForSurfaceVisibility(append(preface, s.applyTurnModelSafetyBuffering(instanceID, event)...))
	case agentproto.EventTurnDiffUpdated:
		s.progress.recordTurnDiffSnapshot(instanceID, event)
		return s.filterEventsForSurfaceVisibility(preface)
	case agentproto.EventTurnPlanUpdated:
		event.Initiator = s.normalizeTurnInitiator(instanceID, event)
		planEvents := s.applyTurnPlanUpdate(instanceID, event)
		if len(planEvents) == 0 {
			return s.filterEventsForSurfaceVisibility(preface)
		}
		events := append(preface, planEvents...)
		events = s.insertExecCommandProgressBoundary(instanceID, event.ThreadID, event.TurnID, events)
		return s.filterEventsForSurfaceVisibility(events)
	case agentproto.EventTurnStarted:
		event.Initiator = s.normalizeTurnInitiator(instanceID, event)
		preface = append(preface, s.maybeSealPlanProposalForTurnStart(instanceID, event.ThreadID, event.TurnID)...)
		preface = append(preface, s.clearPromptSuggestionForTurnStart(instanceID, event.ThreadID)...)
		trackActiveTurn := s.shouldTrackInstanceActiveTurn(instanceID, event)
		if trackActiveTurn {
			inst.ActiveTurnID = event.TurnID
			inst.ActiveThreadID = event.ThreadID
		}
		if event.ThreadID != "" {
			thread := s.ensureThread(inst, event.ThreadID)
			if event.CodexEffectiveThread != nil {
				thread.CodexEffectiveThread = agentproto.CloneCodexEffectiveThreadContract(event.CodexEffectiveThread)
			}
			s.touchThread(thread)
		}
		s.maybeActivateReviewSession(instanceID, event)
		if trackActiveTurn {
			if surface := s.surfaceForInitiator(instanceID, event); surface != nil {
				surface.ActiveTurnOrigin = event.Initiator.Kind
			}
		}
		compactEvents := s.promoteCompactTurn(instanceID, event)
		if event.Initiator.Kind == agentproto.InitiatorLocalUI {
			if !trackActiveTurn && isCodexLiveInstance(inst) {
				return s.filterEventsForSurfaceVisibility(append(preface, compactEvents...))
			}
			if event.ThreadID != "" {
				inst.ObservedFocusedThreadID = event.ThreadID
				thread := s.ensureThread(inst, event.ThreadID)
				thread.WorkspaceKey = state.ResolveWorkspaceKey(thread.WorkspaceKey, inst.WorkspaceKey, inst.WorkspaceRoot)
				markThreadLoaded(thread, true)
				if event.CWD != "" {
					thread.CWD = event.CWD
				}
				s.touchThread(thread)
			}
			if isCodexLiveInstance(inst) {
				s.pauseCodexLiveForLocalTurn(instanceID, event.ThreadID)
				events := append(preface, compactEvents...)
				return s.filterEventsForSurfaceVisibility(events)
			}
			events := append(preface, s.pauseForLocal(instanceID)...)
			events = append(events, compactEvents...)
			return s.filterEventsForSurfaceVisibility(events)
		}
		events := append(preface, compactEvents...)
		events = append(events, s.markRemoteTurnRunning(instanceID, event)...)
		return s.filterEventsForSurfaceVisibility(events)
	case agentproto.EventTurnCompleted:
		event.Initiator = s.normalizeTurnInitiator(instanceID, event)
		clearTrackedTurn := shouldClearTrackedInstanceActiveTurn(inst, event.ThreadID, event.TurnID)
		if clearTrackedTurn {
			inst.ActiveTurnID = ""
		}
		s.clearRequestsForTurn(instanceID, event.ThreadID, event.TurnID)
		var thread *state.ThreadRecord
		if event.ThreadID != "" {
			// An idle instance may learn the last local thread from a final
			// without a start (attach replay). Never split a running pair.
			idleLocal := inst.ActiveTurnID == "" && event.Initiator.Kind == agentproto.InitiatorLocalUI && s.shouldTrackInstanceActiveTurn(instanceID, event)
			if clearTrackedTurn || idleLocal {
				inst.ActiveThreadID = event.ThreadID
			}
			thread = s.ensureThread(inst, event.ThreadID)
			s.touchThread(thread)
		}
		surface := s.turnSurface(instanceID, event.ThreadID, event.TurnID)
		if clearTrackedTurn && surface != nil {
			surface.ActiveTurnOrigin = ""
		}
		s.clearItemBuffers(instanceID, event.ThreadID, event.TurnID)
		summary := s.progress.takeTurnFileChangeSummary(instanceID, event.ThreadID, event.TurnID)
		turnDiff := s.progress.takeTurnDiffSnapshot(instanceID, event.ThreadID, event.TurnID)
		finalText := s.pendingTurnTextValue(instanceID, event.ThreadID, event.TurnID)
		reviewEvents := s.maybeCompleteReviewSessionTurn(instanceID, event)
		finalizeTurnOutput := shouldMaterializeFinalTurnOutput(event, finalText)
		finalRenderSummary := (*control.FileChangeSummary)(nil)
		finalRenderTurnDiff := (*control.TurnDiffSnapshot)(nil)
		finalRenderTurnSummary := (*control.FinalTurnSummary)(nil)
		if finalizeTurnOutput {
			finalRenderSummary = summary
			finalRenderTurnDiff = turnDiff
			finalRenderTurnSummary = finalTurnSummaryForBinding(s.now().UTC(), s.lookupRemoteTurn(instanceID, event.ThreadID, event.TurnID), inst, thread)
		}
		events := s.flushPendingTurnTextWithSummary(
			instanceID,
			event.ThreadID,
			event.TurnID,
			finalizeTurnOutput,
			finalRenderSummary,
			finalRenderTurnDiff,
			finalRenderTurnSummary,
		)
		events = append(events, reviewEvents...)
		events = append(events, s.finalizeExecCommandProgressForTurn(instanceID, event.ThreadID, event.TurnID, event.Status, finalText)...)
		s.clearTurnPlanSnapshots(instanceID, event.ThreadID, event.TurnID)
		s.clearMCPToolCallProgress(instanceID, event.ThreadID, event.TurnID)
		s.progress.clearExternalUserItemsForTurn(instanceID, event.ThreadID, event.TurnID)
		compactEvents := s.completeCompactTurn(instanceID, event)
		if event.Initiator.Kind == agentproto.InitiatorLocalUI {
			if isCodexLiveInstance(inst) {
				eventThreadID := strings.TrimSpace(event.ThreadID)
				for _, attached := range s.findAttachedSurfaces(instanceID) {
					if attached != nil && attached.DispatchMode == state.DispatchModePausedForLocal &&
						(eventThreadID == "" || strings.TrimSpace(attached.SelectedThreadID) == eventThreadID) {
						s.restoreSurfaceDispatchNormal(attached)
					}
				}
			} else {
				events = append(events, s.enterHandoff(instanceID)...)
			}
			events = append(events, s.maybePresentCompletedPlanProposal(instanceID, event.ThreadID, event.TurnID, nil)...)
			events = append(events, compactEvents...)
			if surface != nil {
				events = append(events, s.finishSurfaceAfterWork(surface)...)
				if isCodexLiveInstance(inst) && !surface.Abandoning {
					events = append(events, s.dispatchNext(surface)...)
				}
			}
			completedNormally := len(compactEvents) == 0 && turnCompletedSuccessfully(event)
			targetSurface := s.promptSuggestionTurnTargetSurface(instanceID, event.ThreadID, event.TurnID, surface)
			events = append(events, s.maybeRequestPromptSuggestionAfterTurn(targetSurface, instanceID, event.ThreadID, event.TurnID, completedNormally)...)
			return s.filterEventsForSurfaceVisibility(events)
		}
		outcome := s.deriveRemoteTurnOutcome(instanceID, event, finalText, summary)
		events = append(events, s.completeRemoteTurn(outcome)...)
		var planBinding *remoteTurnBinding
		var remoteSurface *state.SurfaceConsoleRecord
		if outcome != nil {
			planBinding = outcome.Binding
			remoteSurface = outcome.Surface
		}
		events = append(events, s.maybePresentCompletedPlanProposal(instanceID, event.ThreadID, event.TurnID, planBinding)...)
		events = append(events, s.detourReturnNoticeEvent(outcome)...)
		if remoteSurface != nil {
			events = append(events, s.finishSurfaceAfterWork(remoteSurface)...)
			events = append(events, s.dispatchNext(remoteSurface)...)
		}
		if event.ThreadID != "" {
			events = append(events, s.pumpAndResumeGoalInterlock(instanceID, event.ThreadID)...)
		}
		events = append(events, compactEvents...)
		completedNormally := len(compactEvents) == 0 && turnCompletedSuccessfully(event) && outcome != nil && outcome.Cause == terminalCauseCompleted
		targetSurface := s.promptSuggestionTurnTargetSurface(instanceID, event.ThreadID, event.TurnID, remoteSurface)
		events = append(events, s.maybeRequestPromptSuggestionAfterTurn(targetSurface, instanceID, event.ThreadID, event.TurnID, completedNormally)...)
		return s.filterEventsForSurfaceVisibility(events)
	case agentproto.EventPromptSuggestion:
		return s.filterEventsForSurfaceVisibility(append(preface, s.applyPromptSuggestionEvent(instanceID, event)...))
	case agentproto.EventItemStarted:
		if s.maybeApplyReviewLifecycleItem(instanceID, event) {
			return s.filterEventsForSurfaceVisibility(preface)
		}
		if echo := s.codexLiveExternalUserEchoEvents(instanceID, event); len(echo) != 0 {
			preface = append(preface, echo...)
		}
		s.trackItemStart(instanceID, event)
		return s.filterEventsForSurfaceVisibility(append(preface, s.handleProcessProgressItemStarted(instanceID, event)...))
	case agentproto.EventItemDelta:
		s.trackItemDelta(instanceID, event)
		if strings.TrimSpace(event.ItemKind) == "agent_message" && strings.TrimSpace(event.Delta) != "" {
			preface = append(preface, s.flushAndSealExecCommandProgressForTurn(instanceID, event.ThreadID, event.TurnID)...)
		}
		return s.filterEventsForSurfaceVisibility(append(preface, s.handleProcessProgressItemDelta(instanceID, event)...))
	case agentproto.EventItemTerminalInteraction, agentproto.EventItemReasoningSummaryPartAdded:
		return s.filterEventsForSurfaceVisibility(preface)
	case agentproto.EventItemFileChangePatchUpdated:
		s.progress.recordTurnFileChangeSnapshot(instanceID, event)
		return s.filterEventsForSurfaceVisibility(preface)
	case agentproto.EventItemCompleted:
		if s.maybeApplyReviewLifecycleItem(instanceID, event) {
			return s.filterEventsForSurfaceVisibility(preface)
		}
		if echo := s.codexLiveExternalUserEchoEvents(instanceID, event); len(echo) != 0 {
			preface = append(preface, echo...)
		}
		events := append(preface, s.handleProcessProgressItemCompleted(instanceID, event)...)
		events = append(events, s.completeItem(instanceID, event)...)
		events = s.insertExecCommandProgressBoundary(instanceID, event.ThreadID, event.TurnID, events)
		return s.filterEventsForSurfaceVisibility(events)
	case agentproto.EventRequestStarted:
		events := append(preface, s.presentRequestPrompt(instanceID, event)...)
		events = s.insertExecCommandProgressBoundary(instanceID, event.ThreadID, event.TurnID, events)
		return s.filterEventsForSurfaceVisibility(events)
	case agentproto.EventRequestResolved:
		return s.filterEventsForSurfaceVisibility(append(preface, s.resolveRequestPrompt(instanceID, event)...))
	case agentproto.EventProtocolNotice:
		events := append(preface, s.recordProtocolNotice(instanceID, event)...)
		events = s.insertExecCommandProgressBoundary(instanceID, event.ThreadID, event.TurnID, events)
		return s.filterEventsForSurfaceVisibility(events)
	case agentproto.EventSystemError:
		problem := problemFromEvent(event)
		events := append(preface, s.handleCompactProblem(instanceID, problem)...)
		events = append(events, s.handleProblem(instanceID, problem)...)
		events = s.insertExecCommandProgressBoundary(instanceID, event.ThreadID, event.TurnID, events)
		return s.filterEventsForSurfaceVisibility(events)
	default:
		return s.filterEventsForSurfaceVisibility(preface)
	}
}
