package daemon

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	headlessruntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (a *App) startIngressPump(parent context.Context, errCh chan<- error) {
	a.ingressRunMu.Lock()
	defer a.ingressRunMu.Unlock()
	if a.ingressCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	a.ingressCancel = cancel
	a.ingressStarted = true
	a.ingressWG.Add(1)
	go func() {
		defer a.ingressWG.Done()
		if err := a.ingress.Run(ctx, a.processIngressWork); err != nil && err != context.Canceled {
			if errCh == nil {
				log.Printf("daemon ingress pump failed: %v", err)
				return
			}
			select {
			case errCh <- err:
			default:
				log.Printf("daemon ingress pump failed after shutdown: %v", err)
			}
		}
	}()
}

func (a *App) stopIngressPump() {
	a.ingressRunMu.Lock()
	cancel := a.ingressCancel
	started := a.ingressStarted
	a.ingressCancel = nil
	a.ingressStarted = false
	a.ingressRunMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if a.ingress != nil {
		a.ingress.Close()
	}
	if started {
		a.ingress.Wait()
	}
}

func (a *App) enqueueHello(ctx context.Context, meta relayws.ConnectionMeta, hello agentproto.Hello) {
	if h := a.teamCarrierHandler(); h != nil && h.OwnsInstance(hello.Instance.InstanceID) {
		h.OnCarrierHello(ctx, meta, hello)
		return
	}
	a.rememberRelayConnectionWithPID(hello.Instance.InstanceID, meta.ConnectionID, hello.Instance.PID)
	item := ingressWorkItem{
		instanceID:   hello.Instance.InstanceID,
		connectionID: meta.ConnectionID,
		kind:         ingressWorkHello,
		hello:        &hello,
	}
	if err := a.ingress.Enqueue(item); err != nil && !errors.Is(err, errIngressPumpClosed) {
		log.Printf("daemon ingress enqueue hello failed: instance=%s err=%v", hello.Instance.InstanceID, err)
	}
}

func (a *App) enqueueEvents(ctx context.Context, meta relayws.ConnectionMeta, instanceID string, events []agentproto.Event) {
	if h := a.teamCarrierHandler(); h != nil && h.OwnsInstance(instanceID) {
		h.OnCarrierEvents(ctx, meta, instanceID, events)
		return
	}
	item := ingressWorkItem{
		instanceID:   instanceID,
		connectionID: meta.ConnectionID,
		kind:         ingressWorkEvents,
		events:       append([]agentproto.Event(nil), events...),
	}
	if err := a.ingress.Enqueue(item); errors.Is(err, errIngressQueueFull) {
		go a.handleIngressOverload(instanceID, meta.ConnectionID)
		return
	} else if err != nil && !errors.Is(err, errIngressPumpClosed) {
		log.Printf("daemon ingress enqueue events failed: instance=%s err=%v", instanceID, err)
	}
}

func (a *App) enqueueCommandAck(ctx context.Context, meta relayws.ConnectionMeta, instanceID string, ack agentproto.CommandAck) {
	if h := a.teamCarrierHandler(); h != nil && h.OwnsInstance(instanceID) {
		h.OnCarrierCommandAck(ctx, meta, instanceID, ack)
		return
	}
	item := ingressWorkItem{
		instanceID:   instanceID,
		connectionID: meta.ConnectionID,
		kind:         ingressWorkCommandAck,
		ack:          &ack,
	}
	if err := a.ingress.Enqueue(item); errors.Is(err, errIngressQueueFull) {
		go a.handleIngressOverload(instanceID, meta.ConnectionID)
		return
	} else if err != nil && !errors.Is(err, errIngressPumpClosed) {
		log.Printf("daemon ingress enqueue command ack failed: instance=%s command=%s err=%v", instanceID, ack.CommandID, err)
	}
}

func (a *App) enqueueDisconnect(ctx context.Context, meta relayws.ConnectionMeta, instanceID string) {
	if h := a.teamCarrierHandler(); h != nil && h.OwnsInstance(instanceID) {
		h.OnCarrierDisconnect(ctx, meta, instanceID)
		return
	}
	item := ingressWorkItem{
		instanceID:   instanceID,
		connectionID: meta.ConnectionID,
		kind:         ingressWorkDisconnect,
	}
	if err := a.ingress.Enqueue(item); err != nil && !errors.Is(err, errIngressPumpClosed) {
		log.Printf("daemon ingress enqueue disconnect failed: instance=%s err=%v", instanceID, err)
	}
}

func (a *App) processIngressWork(item ingressWorkItem) {
	switch item.kind {
	case ingressWorkHello:
		if item.hello != nil && a.currentRelayConnection(item.instanceID) == item.connectionID {
			a.onHello(context.Background(), *item.hello)
			return
		}
	case ingressWorkEvents:
		if len(item.events) != 0 && a.currentRelayConnection(item.instanceID) == item.connectionID {
			a.onEvents(context.Background(), item.instanceID, item.events)
			return
		}
	case ingressWorkCommandAck:
		if item.ack != nil && a.currentRelayConnection(item.instanceID) == item.connectionID {
			a.onCommandAck(context.Background(), item.instanceID, *item.ack)
			return
		}
	case ingressWorkDisconnect:
		current, degraded := a.markRelayConnectionDropped(item.instanceID, item.connectionID)
		if degraded {
			a.debugf("suppress disconnect after transport degraded: instance=%s connection=%d", item.instanceID, item.connectionID)
			return
		}
		if current {
			a.onDisconnect(context.Background(), item.instanceID)
			return
		}
	}
	stats := a.ingress.MarkStaleDrop(item.instanceID)
	a.debugf(
		"drop stale ingress item: instance=%s connection=%d current=%d kind=%s depth=%d peak=%d stale=%d",
		item.instanceID,
		item.connectionID,
		a.currentRelayConnection(item.instanceID),
		item.kind,
		stats.CurrentDepth,
		stats.PeakDepth,
		stats.StaleDropCount,
	)
}

func (a *App) handleIngressOverload(instanceID string, connectionID uint64) {
	apply, emitNotice := a.beginRelayTransportDegrade(instanceID, connectionID, time.Now())
	if !apply {
		return
	}
	stats := a.ingress.Stats(instanceID)
	log.Printf(
		"daemon ingress overload: instance=%s connection=%d depth=%d peak=%d overloads=%d",
		instanceID,
		connectionID,
		stats.CurrentDepth,
		stats.PeakDepth,
		stats.OverloadCount,
	)
	closed := a.relay.CloseConnection(instanceID, connectionID)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.handleUIEventsLocked(context.Background(), a.service.ApplyInstanceTransportDegraded(instanceID, emitNotice))
	if !closed {
		a.debugf("transport degraded connection already replaced: instance=%s connection=%d", instanceID, connectionID)
	}
}

func (a *App) HandleAction(ctx context.Context, action control.Action) {
	_ = a.handleAction(ctx, action)
}

func (a *App) HandleGatewayAction(ctx context.Context, action control.Action) *feishu.ActionResult {
	return a.handleAction(ctx, action)
}

func (a *App) handleAction(ctx context.Context, action control.Action) *feishu.ActionResult {
	if isGroupAction(action) {
		if res, handled := a.tryRouteGroupAction(ctx, action); handled {
			return res
		}
	}
	if handler := a.roleDMActionHandler(); handler != nil {
		if res, handled := handler.TryHandleDirectAction(ctx, action); handled {
			return res
		}
	}
	if action.Kind == control.ActionFeishuBotAddedToGroup {
		return a.handleFeishuBotAddedToGroup(ctx, action)
	}
	var prepErr error
	action, prepErr = a.prepareRemoteSingleChatActionBeforeLock(ctx, action)
	if prepErr != nil {
		a.handleRemotePrepareActionError(ctx, action, prepErr)
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.handleActionLocked(ctx, action)
}

func (a *App) handleActionLocked(ctx context.Context, action control.Action) *feishu.ActionResult {
	if a.shuttingDown {
		log.Printf(
			"surface action ignored during shutdown: surface=%s chat=%s actor=%s kind=%s message=%s",
			action.SurfaceSessionID,
			action.ChatID,
			action.ActorUserID,
			action.Kind,
			action.MessageID,
		)
		return nil
	}
	action = a.classifyInboundAction(action)
	draftNavigation := a.service.IsTargetPickerDraftNavigation(action)
	a.traceUserTextAction(action)
	log.Printf(
		"surface action: surface=%s chat=%s actor=%s kind=%s message=%s instance=%s thread=%s verdict=%s reason=%s event=%s request=%s message_time=%s menu_time=%s card_lifecycle=%s text=%q",
		action.SurfaceSessionID,
		action.ChatID,
		action.ActorUserID,
		action.Kind,
		action.MessageID,
		action.InstanceID,
		action.ThreadID,
		inboundVerdict(action),
		inboundReason(action),
		strings.TrimSpace(action.Inbound.EventID),
		strings.TrimSpace(action.Inbound.RequestID),
		inboundTimeValue(action.Inbound.MessageCreateTime),
		inboundTimeValue(action.Inbound.MenuClickTime),
		strings.TrimSpace(action.Inbound.CardDaemonLifecycleID),
		actionTextPreview(action.Text),
	)
	if notice := rejectedInboundNotice(action); notice != nil {
		if !draftNavigation || a.service.Surface(action.SurfaceSessionID) == nil {
			a.ensureSurfaceRouteForNotice(action)
		}
		a.handleUIEventsLocked(ctx, []eventcontract.Event{{
			Kind:             eventcontract.KindNotice,
			GatewayID:        action.GatewayID,
			SurfaceSessionID: action.SurfaceSessionID,
			Notice:           notice,
		}})
		if !draftNavigation {
			a.syncSurfaceResumeStateLocked(nil)
			a.syncClaudeWorkspaceProfileStateLocked()
		}
		return nil
	}
	if notice := a.feishuRoomWorkspaceConflictNotice(action); notice != nil {
		a.ensureSurfaceRouteForNotice(action)
		a.handleUIEventsLocked(ctx, []eventcontract.Event{{
			Kind:             eventcontract.KindNotice,
			GatewayID:        action.GatewayID,
			SurfaceSessionID: action.SurfaceSessionID,
			Notice:           notice,
		}})
		return nil
	}
	if a.upgradeOwnerFlowBlocksInputLocked() && !upgradeOwnerFlowAllowsAction(action) {
		a.ensureSurfaceRouteForNotice(action)
		a.handleUIEventsLocked(ctx, upgradeOwnerFlowBlockedEvents(action.SurfaceSessionID))
		a.syncSurfaceResumeStateLocked(nil)
		a.syncClaudeWorkspaceProfileStateLocked()
		return nil
	}
	// Editing the existing target picker only mutates its in-memory draft.
	// Its read model was captured on open; do not run durable-state or workspace
	// synchronization (or construct an unrelated catalog-backed snapshot) before
	// returning the synchronous card replacement.
	if draftNavigation {
		events := a.service.ApplySurfaceAction(action)
		contract := control.ResolveFeishuFrontstageActionContract(action)
		result, appendEvents := a.synchronousCurrentCardActionResultLocked(action, contract, events)
		if len(appendEvents) != 0 {
			a.handleUIEventsLocked(ctx, appendEvents)
		}
		return result
	}
	previousCoworkersLimit := (*int)(nil)
	if action.Kind == control.ActionCoworkersCommand {
		previousCoworkersLimit = a.service.FeishuRoomConcurrencyLimit(action.SurfaceSessionID)
	}
	switch action.Kind {
	case control.ActionStatus, control.ActionModelCommand, control.ActionReasoningCommand:
		a.syncCodexNativeDefaultsLocked()
	}
	before := a.service.SurfaceSnapshot(action.SurfaceSessionID)
	events := a.applyIngressActionLocked(action)
	clearTargets := a.surfaceResumeClearTargetsForActionLocked(action, before, events)
	// Persist detach clearing before dispatching events: daemon/agent dispatch can
	// release the app lock and allow a recovery tick to run concurrently.
	a.syncSurfaceResumeStateLocked(clearTargets)
	coworkersLimitChanged := false
	if action.Kind == control.ActionCoworkersCommand {
		coworkersLimitChanged = !sameOptionalInt(previousCoworkersLimit, a.service.FeishuRoomConcurrencyLimit(action.SurfaceSessionID))
	}
	if coworkersLimitChanged {
		if err := a.syncFeishuRoomStateLocked(); err != nil {
			a.service.RestoreFeishuRoomConcurrencyLimit(action.SurfaceSessionID, previousCoworkersLimit)
			a.ensureSurfaceRouteForNotice(action)
			events = []eventcontract.Event{{
				Kind:             eventcontract.KindNotice,
				GatewayID:        action.GatewayID,
				SurfaceSessionID: action.SurfaceSessionID,
				Notice: &control.Notice{
					Code:     "coworkers_persist_failed",
					Title:    "设置失败",
					Text:     "本群并发上限未能保存，当前配置未改变，请稍后重试。",
					ThemeKey: "error",
				},
			}}
		}
	}
	contract := control.ResolveFeishuFrontstageActionContract(action)
	inlineResult, appendEvents := a.synchronousCurrentCardActionResultLocked(action, contract, events)
	inlineNavigationReplace := inlineResult != nil && contract.CurrentCardMode == control.FeishuFrontstageCurrentCardInlineView
	if !inlineNavigationReplace || len(appendEvents) != 0 {
		a.handleUIEventsLocked(ctx, appendEvents)
	}
	a.maybeReplayPendingRequestVisibilityAfterActionLocked(ctx, action)
	a.syncSurfaceResumeStateLocked(clearTargets)
	a.syncClaudeWorkspaceProfileStateLocked()
	a.syncBotCapabilitySettingsStateLocked()
	if action.Kind != control.ActionCoworkersCommand || !coworkersLimitChanged {
		a.syncFeishuRoomStateLocked()
	}
	a.syncWorkspaceSurfaceContextFilesLocked()
	return inlineResult
}

func (a *App) maybeReplayPendingRequestVisibilityAfterActionLocked(ctx context.Context, action control.Action) {
	if a == nil || a.service == nil {
		return
	}
	if action.Kind == control.ActionStatus {
		return
	}
	surfaceID := strings.TrimSpace(action.SurfaceSessionID)
	if surfaceID == "" {
		return
	}
	events := a.service.ReplayActivePendingRequestVisibility(surfaceID)
	if len(events) == 0 {
		return
	}
	a.handleUIEventsLocked(ctx, events)
}

func (a *App) synchronousCurrentCardActionResultLocked(action control.Action, contract control.FeishuFrontstageActionContract, events []eventcontract.Event) (*feishu.ActionResult, []eventcontract.Event) {
	if len(events) == 0 {
		return nil, events
	}
	if !control.SupportsFeishuSynchronousCurrentCardReplacement(action) {
		return nil, events
	}
	switch contract.CurrentCardMode {
	case control.FeishuFrontstageCurrentCardInlineView:
		replace, appendEvents := a.inlineViewCurrentCardActionResultLocked(action, events)
		if replace != nil {
			return replace, appendEvents
		}
		if action.Kind == control.ActionSubmitPromptSuggestion {
			return nil, events
		}
		if inlineFallbackReplacementBlockedByActivePicker(events) {
			return nil, events
		}
		return a.firstResultCardActionResultLocked(action, contract, events)
	case control.FeishuFrontstageCurrentCardFirstResultCard:
		return a.firstResultCardActionResultLocked(action, contract, events)
	default:
		return nil, events
	}
}

func inlineFallbackReplacementBlockedByActivePicker(events []eventcontract.Event) bool {
	if len(events) != 1 || events[0].Notice == nil {
		return false
	}
	switch strings.TrimSpace(events[0].Notice.Code) {
	case "path_picker_active", "target_picker_processing":
		return true
	default:
		return false
	}
}

func (a *App) inlineViewCurrentCardActionResultLocked(action control.Action, events []eventcontract.Event) (*feishu.ActionResult, []eventcontract.Event) {
	if len(events) == 0 {
		return nil, events
	}
	event := events[0]
	if !event.InlineReplaceCurrentCard || event.Command != nil || event.DaemonCommand != nil {
		return nil, events
	}
	if event.Kind == eventcontract.KindPromptSuggestionUpdated && event.PromptSuggestion != nil {
		if replace := a.buildPromptSuggestionInlineReplacementLocked(event); replace != nil {
			return replace, events[1:]
		}
		return nil, events[1:]
	}
	if event.Snapshot != nil {
		a.populateSnapshotEventRuntimeFields(&event, true)
		event.Payload = nil
	}
	event.DaemonLifecycleID = a.daemonLifecycleID
	ops := a.projector.ProjectEvent(a.service.SurfaceChatID(event.SurfaceSessionID), event.Normalized())
	if len(ops) != 1 || ops[0].Kind != feishu.OperationSendCard {
		return nil, events
	}
	a.maybeRefreshDetachedModelCatalogForPage(event, true)
	return &feishu.ActionResult{ReplaceCurrentCard: &ops[0]}, events[1:]
}

func removeUIEventAt(events []eventcontract.Event, idx int) []eventcontract.Event {
	if idx < 0 || idx >= len(events) {
		return append([]eventcontract.Event(nil), events...)
	}
	out := make([]eventcontract.Event, 0, len(events)-1)
	out = append(out, events[:idx]...)
	return append(out, events[idx+1:]...)
}

func filterUIEventsByFollowupPolicy(events []eventcontract.Event, policy eventcontract.FollowupPolicy) []eventcontract.Event {
	return eventcontract.FilterEventsByFollowupPolicy(events, policy)
}

func (a *App) firstResultCardActionResultLocked(action control.Action, contract control.FeishuFrontstageActionContract, events []eventcontract.Event) (*feishu.ActionResult, []eventcontract.Event) {
	if len(events) == 0 {
		return nil, events
	}
	replace, appendEvents := a.firstProjectableCardReplacementLocked(action, events)
	if replace == nil && contract.ContinuationDaemonCommand != "" && len(events) == 1 && events[0].DaemonCommand != nil {
		daemonCommand := *events[0].DaemonCommand
		if daemonCommand.Kind == contract.ContinuationDaemonCommand {
			followup := a.handleDaemonCommandLocked(daemonCommand)
			if len(followup) == 0 {
				return nil, nil
			}
			replace, appendEvents = a.firstProjectableCardReplacementLocked(action, followup)
			if replace == nil {
				return nil, followup
			}
		}
	}
	if replace == nil {
		return nil, events
	}
	if !contract.FollowupPolicy.Empty() {
		appendEvents = filterUIEventsByFollowupPolicy(appendEvents, contract.FollowupPolicy)
	}
	return replace, appendEvents
}

func (a *App) firstProjectableCardReplacementLocked(action control.Action, events []eventcontract.Event) (*feishu.ActionResult, []eventcontract.Event) {
	for i, event := range events {
		replace := a.projectFirstCardAsReplacementLocked(action, event)
		if replace == nil {
			continue
		}
		return replace, removeUIEventAt(events, i)
	}
	return nil, events
}

func (a *App) projectFirstCardAsReplacementLocked(action control.Action, event eventcontract.Event) *feishu.ActionResult {
	if event.Command != nil || event.DaemonCommand != nil {
		return nil
	}
	if strings.TrimSpace(event.GatewayID) == "" {
		event.GatewayID = action.GatewayID
	}
	if strings.TrimSpace(event.SurfaceSessionID) == "" {
		event.SurfaceSessionID = action.SurfaceSessionID
	}
	if event.Snapshot != nil {
		a.populateSnapshotEventRuntimeFields(&event, true)
		event.Payload = nil
	}
	event.DaemonLifecycleID = a.daemonLifecycleID
	ops := a.projector.ProjectEvent(a.service.SurfaceChatID(event.SurfaceSessionID), event.Normalized())
	ops = a.decorateReviewOperationsLocked(event, ops)
	if len(ops) != 1 || ops[0].Kind != feishu.OperationSendCard {
		return nil
	}
	return &feishu.ActionResult{ReplaceCurrentCard: &ops[0]}
}

func (a *App) ensureSurfaceRouteForNotice(action control.Action) {
	if strings.TrimSpace(action.SurfaceSessionID) == "" {
		return
	}
	_ = a.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        action.GatewayID,
		SurfaceSessionID: action.SurfaceSessionID,
		ChatID:           action.ChatID,
		ActorUserID:      action.ActorUserID,
	})
}

func (a *App) Service() *orchestrator.Service {
	return a.service
}

func (a *App) onHello(ctx context.Context, hello agentproto.Hello) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	now := time.Now().UTC()
	backend := agentproto.EffectiveHelloBackend(hello)
	capabilities := agentproto.EffectiveHelloCapabilities(hello)

	inst := a.service.Instance(hello.Instance.InstanceID)
	if inst == nil {
		inst = &state.InstanceRecord{
			InstanceID: hello.Instance.InstanceID,
			Threads:    map[string]*state.ThreadRecord{},
		}
	}
	inst.DisplayName = hello.Instance.DisplayName
	inst.NodeID = state.NormalizeBotNodeID(hello.Instance.NodeID)
	inst.NodeDisplayName = strings.TrimSpace(hello.Instance.NodeDisplayName)
	inst.NodeOS = strings.TrimSpace(hello.Instance.NodeOS)
	inst.WorkspaceRoot = state.NormalizeWorkspaceKey(hello.Instance.WorkspaceRoot)
	inst.WorkspaceKey = state.ResolveWorkspaceKey(hello.Instance.WorkspaceKey, inst.WorkspaceRoot)
	inst.ShortName = strings.TrimSpace(hello.Instance.ShortName)
	if inst.ShortName == "" {
		inst.ShortName = state.WorkspaceShortName(inst.WorkspaceKey)
	}
	inst.Backend = backend
	if backend == agentproto.BackendCodex {
		inst.CodexProfileID = state.NormalizeCodexProfileID(hello.Instance.CodexProfileID)
	} else {
		inst.CodexProfileID = ""
	}
	if backend == agentproto.BackendClaude {
		inst.ClaudeProfileID = state.NormalizeClaudeProfileID(hello.Instance.ClaudeProfileID)
		inst.ClaudeReasoningEffort = state.NormalizeClaudeReasoningEffort(hello.Instance.ClaudeReasoningEffort)
	} else {
		inst.ClaudeProfileID = ""
		inst.ClaudeReasoningEffort = ""
	}
	if backend == agentproto.BackendOpenCode {
		inst.OpenCodeProfileID = state.NormalizeOpenCodeProfileID(hello.Instance.OpenCodeProfileID)
		inst.OpenCodeRuntimeAccessMode = state.NormalizeOpenCodeRuntimeAccessMode(hello.Instance.OpenCodeRuntimeAccessMode)
	} else {
		inst.OpenCodeProfileID = ""
		inst.OpenCodeAdmissionRef = nil
		inst.OpenCodeRuntimeAccessMode = ""
	}
	if backend == agentproto.BackendAntigravity {
		inst.AntigravityProfileID = state.NormalizeAntigravityProfileID(hello.Instance.AntigravityProfileID)
		inst.AntigravityRuntimeAccessMode = state.NormalizeAntigravityRuntimeAccessMode(hello.Instance.AntigravityRuntimeAccessMode)
	} else {
		inst.AntigravityProfileID = ""
		inst.AntigravityRuntimeAccessMode = ""
	}
	if backend == agentproto.BackendDeepSeek {
		inst.DeepSeekProfileID = state.NormalizeDeepSeekProfileID(hello.Instance.DeepSeekProfileID)
		inst.DeepSeekRuntimeAccessMode = state.NormalizeDeepSeekRuntimeAccessMode(hello.Instance.DeepSeekRuntimeAccessMode)
	} else {
		inst.DeepSeekProfileID = ""
		inst.DeepSeekRuntimeAccessMode = ""
	}
	inst.Source = xutil.FirstNonEmpty(strings.TrimSpace(hello.Instance.Source), string(state.InstanceSourceVSCode))
	inst.BackendBinaryPath = strings.TrimSpace(hello.Instance.BackendBinaryPath)
	inst.BackendBinarySource = strings.TrimSpace(hello.Instance.BackendBinarySource)
	inst.BackendBinaryFingerprint = strings.TrimSpace(hello.Instance.BackendBinaryFingerprint)
	inst.BackendBinaryVersion = strings.TrimSpace(hello.Instance.BackendBinaryVersion)
	inst.Capabilities = capabilities
	inst.CapabilitiesDeclared = hello.CapabilitiesDeclared
	inst.Managed = hello.Instance.Managed
	inst.PID = hello.Instance.PID
	inst.Online = true
	a.service.UpsertInstance(inst)
	a.observeManagedHeadless(inst)
	a.warmAccountQuotaForInstanceLocked(inst)
	log.Printf(
		"relay instance connected: id=%s workspace=%s display=%s backend=%s source=%s managed=%t pid=%d",
		inst.InstanceID,
		inst.WorkspaceKey,
		inst.DisplayName,
		inst.Backend,
		inst.Source,
		inst.Managed,
		inst.PID,
	)
	connectEvents := a.service.ApplyInstanceConnected(inst.InstanceID)
	a.clearAttachedSurfaceResumeBackoffForInstanceLocked(inst.InstanceID)
	connectEvents = a.gateUngatedManagedHeadlessResumeOutcomeEventsLocked(connectEvents, now)
	a.handleUIEventsLocked(ctx, connectEvents)

	if capabilities.ThreadsRefresh {
		command := agentproto.Command{
			CommandID: a.nextCommandID(),
			Kind:      agentproto.CommandThreadsRefresh,
		}
		refreshDispatched := false
		a.mu.Unlock()
		err := a.sendAgentCommand(hello.Instance.InstanceID, command)
		a.mu.Lock()
		if err != nil {
			log.Printf("relay send command failed: instance=%s kind=%s err=%v", hello.Instance.InstanceID, command.Kind, err)
			if managed := a.managedHeadlessRuntime.Processes[hello.Instance.InstanceID]; managed != nil {
				managed.LastError = "服务无法向本地 wrapper 发送初始化 threads.refresh。"
			}
			a.handleUIEventsLocked(ctx, a.service.HandleProblem(hello.Instance.InstanceID, agentproto.ErrorInfoFromError(err, agentproto.ErrorInfo{
				Code:      "relay_send_command_failed",
				Layer:     "daemon",
				Stage:     "send_threads_refresh",
				Operation: string(command.Kind),
				Message:   "服务无法向本地 wrapper 发送初始化命令。",
				CommandID: command.CommandID,
				Retryable: true,
			})))
		} else {
			refreshDispatched = true
			if a.managedHeadlessRuntime.Processes[hello.Instance.InstanceID] != nil {
				a.markManagedThreadsRefreshRequestedLocked(hello.Instance.InstanceID, command.CommandID, now)
			}
		}
		if refreshDispatched {
			a.markStartupThreadsRefreshRequestedLocked(hello.Instance.InstanceID)
		} else {
			a.markStartupThreadsRefreshSettledLocked(hello.Instance.InstanceID)
		}
	} else {
		a.markStartupThreadsRefreshSettledLocked(hello.Instance.InstanceID)
	}
	if state.InstanceSupportsModelCatalog(inst) {
		command := agentproto.Command{
			CommandID: a.nextCommandID(),
			Kind:      agentproto.CommandModelList,
			ModelList: agentproto.ModelListCommand{
				IncludeHidden: false,
				Limit:         50,
			},
		}
		a.mu.Unlock()
		err := a.sendAgentCommand(hello.Instance.InstanceID, command)
		a.mu.Lock()
		if err != nil {
			log.Printf("relay send command failed: instance=%s kind=%s err=%v", hello.Instance.InstanceID, command.Kind, err)
		}
	}
	a.maybeShutdownExternalAccessIdleLocked(now)
	a.runSurfaceRecoveryPipelineLocked(ctx, now, surfaceRecoveryPipelineOptions{
		RunHeadlessRecovery:              true,
		HandleEvents:                     true,
		SyncAllSurfaceResumeState:        true,
		SyncClaudeWorkspaceProfileState:  true,
		SyncWorkspaceSurfaceContextFiles: true,
	})
}

func (a *App) onEvents(ctx context.Context, instanceID string, events []agentproto.Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	syncSurfaceResumeState := false
	syncBotCapabilitySettingsState := false
	for _, event := range events {
		now := time.Now().UTC()
		if historyEvents, handled := a.handleThreadHistoryEventLocked(instanceID, event); handled {
			a.handleUIEventsLocked(ctx, historyEvents)
			continue
		}
		if oauthEvents, handled := a.handleMCPOAuthLoginEventLocked(instanceID, event); handled {
			a.handleUIEventsLocked(ctx, oauthEvents)
			continue
		}
		if event.Kind == agentproto.EventProcessChildRestartUpdated {
			a.noteChildRestartOutcomeEventLocked(instanceID, event)
		}
		if event.Kind == agentproto.EventTurnCompleted {
			a.traceTurnLifecycle(instanceID, event)
		}
		if shouldLogAgentEvent(event) {
			log.Printf(
				"agent event: instance=%s kind=%s thread=%s turn=%s item=%s initiator=%s traffic=%s status=%s",
				instanceID,
				event.Kind,
				event.ThreadID,
				event.TurnID,
				event.ItemID,
				event.Initiator.Kind,
				event.TrafficClass,
				event.Status,
			)
		}
		uiEvents := a.service.ApplyAgentEvent(instanceID, event)
		if event.Kind == agentproto.EventCapabilityStateUpdated && event.CapabilityState != nil && event.CapabilityState.AccountQuota != nil {
			a.observeInstanceAccountQuotaLocked(instanceID, event.CapabilityState.AccountQuota)
		}
		a.logThreadRefreshCommand(instanceID, event, uiEvents)
		if event.Kind == agentproto.EventTurnStarted {
			a.traceTurnLifecycle(instanceID, event)
		}
		if event.Kind == agentproto.EventThreadsSnapshot {
			a.markStartupThreadsRefreshSettledLocked(instanceID)
			a.noteManagedThreadsSnapshotLocked(instanceID, now)
			a.syncManagedHeadlessLocked(now)
		}
		switch event.Kind {
		case agentproto.EventThreadsSnapshot, agentproto.EventThreadDiscovered, agentproto.EventThreadFocused:
			uiEvents = append(uiEvents, a.runSurfaceRecoveryPipelineLocked(ctx, now, surfaceRecoveryPipelineOptions{
				RunHeadlessRecovery: true,
			})...)
		}
		uiEvents = a.gateUngatedManagedHeadlessResumeOutcomeEventsLocked(uiEvents, now)
		a.handleUIEventsLocked(ctx, uiEvents)
		if eventAffectsSurfaceResumeState(event) {
			syncSurfaceResumeState = true
		}
		if eventAffectsBotCapabilitySettingsState(event) || uiEventsDropPromptOverride(uiEvents) {
			syncBotCapabilitySettingsState = true
		}
	}
	if syncSurfaceResumeState {
		a.syncSurfaceResumeStateForInstanceLocked(instanceID, nil)
		a.syncClaudeWorkspaceProfileStateLocked()
	}
	if syncBotCapabilitySettingsState {
		a.syncBotCapabilitySettingsStateLocked()
		a.syncClaudeWorkspaceProfileStateLocked()
	}
}

func (a *App) logThreadRefreshCommand(instanceID string, event agentproto.Event, uiEvents []eventcontract.Event) {
	inst := a.service.Instance(instanceID)
	activeTurnID := ""
	if inst != nil {
		activeTurnID = inst.ActiveTurnID
	}
	var refreshSurfaceIDs []string
	for _, uiEvent := range uiEvents {
		if uiEvent.Command != nil && uiEvent.Command.Kind == agentproto.CommandThreadsRefresh {
			refreshSurfaceIDs = append(refreshSurfaceIDs, uiEvent.SurfaceSessionID)
		}
	}
	if len(refreshSurfaceIDs) == 0 {
		if event.Kind == agentproto.EventThreadDiscovered && event.FocusSource == "remote_created_thread" {
			log.Printf(
				"thread discovered from remote create: instance=%s thread=%s pending=%s active=%s activeTurn=%s",
				instanceID,
				event.ThreadID,
				summarizeRemoteStatuses(a.service.PendingRemoteTurns()),
				summarizeRemoteStatuses(a.service.ActiveRemoteTurns()),
				activeTurnID,
			)
		}
		return
	}
	log.Printf(
		"auto thread refresh queued: instance=%s causeEvent=%s thread=%s focusSource=%s surfaces=%s pending=%s active=%s activeTurn=%s",
		instanceID,
		event.Kind,
		event.ThreadID,
		event.FocusSource,
		strings.Join(refreshSurfaceIDs, ","),
		summarizeRemoteStatuses(a.service.PendingRemoteTurns()),
		summarizeRemoteStatuses(a.service.ActiveRemoteTurns()),
		activeTurnID,
	)
}

func shouldLogAgentEvent(event agentproto.Event) bool {
	switch event.Kind {
	case agentproto.EventItemDelta:
		return false
	default:
		return true
	}
}

func eventAffectsSurfaceResumeState(event agentproto.Event) bool {
	switch event.Kind {
	case agentproto.EventThreadsSnapshot,
		agentproto.EventThreadDiscovered,
		agentproto.EventThreadRuntimeStatusUpdated,
		agentproto.EventThreadFocused,
		agentproto.EventItemCompleted,
		agentproto.EventTurnCompleted:
		return true
	default:
		return false
	}
}

func eventAffectsBotCapabilitySettingsState(event agentproto.Event) bool {
	switch event.Kind {
	case agentproto.EventRequestResolved, agentproto.EventModelCatalogUpdated:
		return true
	default:
		return false
	}
}

func uiEventsDropPromptOverride(events []eventcontract.Event) bool {
	for _, event := range events {
		if event.Notice == nil {
			continue
		}
		switch strings.TrimSpace(event.Notice.Code) {
		case "prompt_override_model_dropped", "prompt_override_reasoning_dropped":
			return true
		}
	}
	return false
}

func (a *App) onCommandAck(ctx context.Context, instanceID string, ack agentproto.CommandAck) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	log.Printf("relay command ack: instance=%s command=%s accepted=%t error=%s", instanceID, ack.CommandID, ack.Accepted, ack.Error)
	a.debugf(
		"command ack state: instance=%s command=%s accepted=%t pending=%s active=%s",
		instanceID,
		ack.CommandID,
		ack.Accepted,
		summarizeRemoteStatuses(a.service.PendingRemoteTurns()),
		summarizeRemoteStatuses(a.service.ActiveRemoteTurns()),
	)
	if a.noteManagedRefreshAckLocked(instanceID, ack) {
		return
	}
	a.noteChildRestartCommandAckLocked(ctx, instanceID, ack)
	if historyEvents, handled := a.handleThreadHistoryCommandAckLocked(instanceID, ack); handled {
		a.handleUIEventsLocked(ctx, historyEvents)
		return
	}
	if oauthEvents, handled := a.handleMCPOAuthLoginCommandAckLocked(instanceID, ack); handled {
		a.handleUIEventsLocked(ctx, oauthEvents)
		return
	}
	if ack.Accepted {
		a.handleUIEventsLocked(ctx, a.service.HandleCommandAccepted(instanceID, ack))
		return
	}
	a.handleUIEventsLocked(ctx, a.service.HandleCommandRejected(instanceID, ack))
}

func (a *App) onDisconnect(ctx context.Context, instanceID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	now := time.Now().UTC()
	a.markStartupThreadsRefreshSettledLocked(instanceID)
	managed := a.managedHeadlessRuntime.Processes[instanceID]
	inst := a.service.Instance(instanceID)
	if inst == nil {
		a.noteManagedHeadlessDisconnectedLocked(instanceID)
		a.failChildRestartWaitersForInstanceLocked(instanceID, agentproto.ErrorInfo{
			Layer:     "daemon",
			Stage:     "instance_disconnect",
			Operation: string(agentproto.CommandProcessChildRestart),
			Message:   "relay instance disconnected while waiting child restart outcome。",
		})
		return
	}
	suppressPlannedOfflineNotice := managed != nil && managed.Status == headlessruntime.StatusStopping
	uiEvents := a.service.ApplyInstanceDisconnectedWithOptions(instanceID, orchestrator.InstanceDisconnectOptions{
		SuppressOfflineNotice: suppressPlannedOfflineNotice,
	})
	a.failChildRestartWaitersForInstanceLocked(instanceID, agentproto.ErrorInfo{
		Layer:     "daemon",
		Stage:     "instance_disconnect",
		Operation: string(agentproto.CommandProcessChildRestart),
		Message:   "relay instance disconnected while waiting child restart outcome。",
	})
	a.noteManagedHeadlessDisconnectedLocked(instanceID)
	log.Printf(
		"relay instance disconnected: id=%s workspace=%s display=%s source=%s managed=%t pid=%d",
		inst.InstanceID,
		inst.WorkspaceKey,
		inst.DisplayName,
		inst.Source,
		inst.Managed,
		inst.PID,
	)
	a.handleUIEventsLocked(ctx, uiEvents)
	a.runSurfaceRecoveryPipelineLocked(ctx, now, surfaceRecoveryPipelineOptions{
		RunHeadlessRecovery:              !suppressPlannedOfflineNotice,
		HandleEvents:                     true,
		SyncAllSurfaceResumeState:        true,
		SyncWorkspaceSurfaceContextFiles: true,
	})
}

// onTick runs on the daemon's 100ms heartbeat.
// Only maintenance that cannot be tied to a specific ingress event belongs
// here, and anything non-trivial must already have its own interval/backoff.
func (a *App) onTick(ctx context.Context, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	a.drainDaemonAsyncResultsLocked(ctx)
	uiEvents := a.gateUngatedManagedHeadlessResumeOutcomeEventsLocked(a.service.Tick(now), now)
	uiEvents = append(uiEvents, a.maybeFlushUpgradeResultLocked(now)...)
	a.handleUIEventsLocked(ctx, uiEvents)
	a.syncManagedHeadlessLocked(now)
	a.maybeRefreshIdleManagedHeadlessLocked(now)
	if a.shuttingDown {
		return
	}
	a.reapIdleHeadless(now)
	if a.shuttingDown {
		return
	}
	a.ensureMinIdleManagedHeadlessLocked(now)
	a.runSurfaceRecoveryPipelineLocked(ctx, now, surfaceRecoveryPipelineOptions{
		RunHeadlessRecovery: true,
		HandleEvents:        true,
	})
	a.maybeStartFeishuFactsRefreshLocked(now)
	a.maybeShutdownExternalAccessIdleLocked(now)
	a.maybeScheduleBackendDriftCheckLocked(now)
	a.persistGoalInterlockStateLocked(now)
	if now.Unix()%2 == 0 {
		a.handleUIEventsLocked(ctx, a.service.ReconcileGoalInterlocks())
	}
}
