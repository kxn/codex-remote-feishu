package daemon

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (a *App) handleUIEvents(ctx context.Context, events []eventcontract.Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.handleUIEventsLocked(ctx, events)
}

func (a *App) handleUIEventsLocked(ctx context.Context, events []eventcontract.Event) {
	_ = ctx
	turnAttention := a.planTurnAttentionAnnotationsLocked(events)
	runtimeNoticesFlushed := make(map[string]bool)
	for index, event := range events {
		if a.shuttingDown {
			return
		}
		event = event.Normalized()
		if event.DaemonCommand != nil {
			a.mu.Unlock()
			followup := a.handleDaemonCommand(*event.DaemonCommand)
			a.mu.Lock()
			a.handleUIEventsLocked(context.Background(), followup)
			continue
		}
		if event.Command != nil {
			if event.Command.CommandID == "" {
				event.Command.CommandID = a.nextCommandID()
			}
			instanceID := strings.TrimSpace(event.TargetInstanceID)
			if instanceID == "" {
				instanceID = a.service.AttachedInstanceID(event.SurfaceSessionID)
			}
			snapshot := a.service.SurfaceSnapshot(event.SurfaceSessionID)
			a.debugf(
				"dispatch prepare: surface=%s instance=%s command=%s kind=%s selectedThread=%s route=%s promptThread=%s promptCreate=%t pending=%s active=%s sourceMessage=%s",
				event.SurfaceSessionID,
				instanceID,
				event.Command.CommandID,
				event.Command.Kind,
				snapshotSelectedThreadID(snapshot),
				snapshotRouteMode(snapshot),
				snapshotPromptThreadID(snapshot),
				snapshotPromptCreateThread(snapshot),
				summarizeRemoteStatuses(a.service.PendingRemoteTurns()),
				summarizeRemoteStatuses(a.service.ActiveRemoteTurns()),
				event.Command.Origin.MessageID,
			)
			switch event.Command.Kind {
			case agentproto.CommandReviewStart:
				a.service.BindPendingReviewStartCommand(event.SurfaceSessionID, event.Command.CommandID)
			case agentproto.CommandThreadShellCommand:
				a.service.BindPendingShellCommand(event.SurfaceSessionID, event.Command.CommandID)
			case agentproto.CommandPromptSend, agentproto.CommandTurnSteer, agentproto.CommandThreadCompactStart:
				a.service.BindPendingRemoteCommand(event.SurfaceSessionID, event.Command.CommandID)
			}
			a.debugf(
				"dispatch bound: surface=%s instance=%s command=%s pending=%s",
				event.SurfaceSessionID,
				instanceID,
				event.Command.CommandID,
				summarizeRemoteStatuses(a.service.PendingRemoteTurns()),
			)
			log.Printf(
				"ui command: surface=%s instance=%s kind=%s thread=%s turn=%s sourceMessage=%s",
				event.SurfaceSessionID,
				instanceID,
				event.Command.Kind,
				event.Command.Target.ThreadID,
				event.Command.Target.TurnID,
				event.Command.Origin.MessageID,
			)
			if instanceID == "" {
				log.Printf("ui command skipped: surface=%s kind=%s err=no attached instance", event.SurfaceSessionID, event.Command.Kind)
				if orchestrator.NonTurnAgentCommand(event.Command.Kind) {
					continue
				}
				rollback := a.service.HandleCommandDispatchFailure(event.SurfaceSessionID, event.Command.CommandID, agentproto.ErrorInfo{
					Code:             "no_attached_instance",
					Layer:            "daemon",
					Stage:            "dispatch_prepare",
					Operation:        string(event.Command.Kind),
					Message:          "当前飞书会话还没有接管实例。",
					SurfaceSessionID: event.SurfaceSessionID,
					CommandID:        event.Command.CommandID,
				})
				a.handleUIEventsLocked(context.Background(), rollback)
				continue
			}
			dispatchCommand := *event.Command
			if !orchestrator.NonTurnAgentCommand(dispatchCommand.Kind) {
				a.traceSteerCommand(event.SurfaceSessionID, instanceID, dispatchCommand)
			}
			dispatchCommand = a.prepareAgentCommandForDispatch(instanceID, dispatchCommand)
			var err error
			if proc := a.managedHeadlessRuntime.Processes[instanceID]; proc != nil && proc.Status == headlessruntime.StatusStopping {
				err = errors.New("后台实例正在停止，请稍后重试")
			} else {
				a.mu.Unlock()
				err = a.sendAgentCommand(instanceID, dispatchCommand)
				a.mu.Lock()
			}
			if err != nil {
				log.Printf("relay send command failed: instance=%s kind=%s err=%v", instanceID, event.Command.Kind, err)
				if orchestrator.NonTurnAgentCommand(event.Command.Kind) {
					continue
				}
				rollback := a.service.HandleCommandDispatchFailure(event.SurfaceSessionID, event.Command.CommandID, agentproto.ErrorInfoFromError(err, agentproto.ErrorInfo{
					Code:             "relay_send_command_failed",
					Layer:            "daemon",
					Stage:            "relay_send_command",
					Operation:        string(event.Command.Kind),
					Message:          "服务无法把消息发送到本地 wrapper。",
					SurfaceSessionID: event.SurfaceSessionID,
					CommandID:        event.Command.CommandID,
					Retryable:        true,
				}))
				a.handleUIEventsLocked(context.Background(), rollback)
			} else {
				a.debugf(
					"dispatch sent: surface=%s instance=%s command=%s kind=%s pending=%s active=%s",
					event.SurfaceSessionID,
					instanceID,
					event.Command.CommandID,
					event.Command.Kind,
					summarizeRemoteStatuses(a.service.PendingRemoteTurns()),
					summarizeRemoteStatuses(a.service.ActiveRemoteTurns()),
				)
			}
			continue
		}
		if event.Kind == eventcontract.KindPromptSuggestionUpdated {
			a.handlePromptSuggestionUpdatedLocked(a.uiDeliveryParentContext(), event)
			continue
		}
		surfaceID := strings.TrimSpace(event.SurfaceSessionID)
		if _, seen := runtimeNoticesFlushed[surfaceID]; !seen {
			pending := len(a.pendingGlobalRuntimeNotices[surfaceID]) > 0
			runtimeNoticesFlushed[surfaceID] = pending
			if pending {
				a.flushPendingGlobalRuntimeNoticesLocked(surfaceID)
			}
		}
		event, isGlobalRuntimeNotice := normalizeGlobalRuntimeNoticeEvent(event)
		if isGlobalRuntimeNotice && a.shouldSuppressGlobalRuntimeNoticeLocked(event, time.Now()) {
			continue
		}
		attention := turnAttention[index]
		if isGlobalRuntimeNotice && attention.Empty() {
			attention = a.globalRuntimeAttentionAnnotationForEventLocked(event, time.Now(), false)
		}
		requestKey := ""
		if attention.Empty() {
			attention, requestKey = a.requestAttentionAnnotationCandidateLocked(event, time.Now())
		}
		if !attention.Empty() {
			event.Meta.Attention = attention
		}
		if err := a.deliverUIEventLocked(a.uiDeliveryParentContext(), event); err != nil {
			chatID := a.service.SurfaceChatID(event.SurfaceSessionID)
			log.Printf("gateway apply failed: chat=%s event=%s err=%v", chatID, event.Kind, err)
			a.recordUpgradeResultDeliveryFailureLocked(event, err, time.Now())
			a.queueGatewayFailureNotice(event, err)
			continue
		}
		deliveredAt := time.Now()
		a.ackUpgradeResultDeliveryLocked(event)
		if isGlobalRuntimeNotice {
			a.recordGlobalRuntimeNoticeLocked(event, deliveredAt)
		}
		if requestKey != "" {
			a.recordRequestAttentionPingLocked(requestKey, deliveredAt)
		}
	}
	// Give a new failure notice one attempt in this batch. A failed notice stays
	// queued for a later batch; never replay the original UI event or command.
	for surfaceID, flushed := range runtimeNoticesFlushed {
		if !flushed {
			a.flushPendingGlobalRuntimeNoticesLocked(surfaceID)
		}
	}
}

func (a *App) deliverUIEvent(event eventcontract.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.deliverUIEventLocked(context.Background(), event)
}

func (a *App) deliverUIEventLocked(ctx context.Context, event eventcontract.Event) error {
	return a.deliverUIEventWithContextMode(ctx, event, true)
}

func (a *App) deliverUIEventWithContext(ctx context.Context, event eventcontract.Event) error {
	return a.deliverUIEventWithContextMode(ctx, event, false)
}

func (a *App) deliverUIEventWithContextMode(ctx context.Context, event eventcontract.Event, appLocked bool) error {
	event = event.Normalized()
	event = a.enrichTemporarySessionEventLocked(event)
	chatID := a.service.SurfaceChatID(event.SurfaceSessionID)
	actorUserID := a.service.SurfaceActorUserID(event.SurfaceSessionID)
	gatewayID := xutil.FirstNonEmpty(event.GatewayID, a.service.SurfaceGatewayID(event.SurfaceSessionID))
	receiveID, receiveIDType := feishu.ResolveReceiveTarget(chatID, actorUserID)
	if receiveID == "" || receiveIDType == "" {
		return nil
	}
	log.Printf("ui event: surface=%s chat=%s actor=%s kind=%s", event.SurfaceSessionID, chatID, actorUserID, event.Kind)
	var (
		previewReq previewpkg.FinalBlockPreviewRequest
		previewErr error
		didPreview bool
	)
	if a.finalBlockPreviewer != nil && event.Kind == eventcontract.KindBlockCommitted && event.Block != nil {
		targetNodeID := a.previewTargetNodeID(event.SurfaceSessionID, *event.Block, appLocked)
		wsRoot := a.previewWorkspaceRoot(event.SurfaceSessionID, *event.Block, appLocked)
		threadCWD := a.previewThreadCWD(event.SurfaceSessionID, *event.Block, appLocked)
		previewCtx, previewCancel := a.newTimeoutContext(ctx, a.finalPreviewTimeout)
		previewReq = previewpkg.FinalBlockPreviewRequest{
			GatewayID:        gatewayID,
			SurfaceSessionID: event.SurfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      actorUserID,
			NodeID:           targetNodeID,
			WorkspaceRoot:    wsRoot,
			ThreadCWD:        threadCWD,
			PreviewGrantKey:  a.previewGrantKey(gatewayID, event.SurfaceSessionID, *event.Block),
			TurnDiffSnapshot: event.TurnDiffSnapshot,
			Block:            *event.Block,
		}
		var (
			previewResult previewpkg.FinalBlockPreviewResult
			err           error
		)
		didPreview = true
		if appLocked {
			a.mu.Unlock()
			previewResult, err = a.finalBlockPreviewer.RewriteFinalBlock(previewCtx, previewReq)
			a.mu.Lock()
		} else {
			previewResult, err = a.finalBlockPreviewer.RewriteFinalBlock(previewCtx, previewReq)
		}
		previewCancel()
		previewErr = err
		event.Block = &previewResult.Block
		event.TurnDiffPreview = previewResult.TurnDiffPreview
		if err != nil {
			log.Printf(
				"final block preview rewrite failed (continuing without preview rewrite): surface=%s instance=%s thread=%s item=%s err=%v",
				event.SurfaceSessionID,
				previewResult.Block.InstanceID,
				previewResult.Block.ThreadID,
				previewResult.Block.ItemID,
				err,
			)
		}
	}
	event.DaemonLifecycleID = a.daemonLifecycleID
	if event.Snapshot != nil {
		a.populateSnapshotEventRuntimeFields(&event, appLocked)
	}
	// Root fields may be enriched or rewritten above. Rebuild canonical payload from
	// the updated root state so payload-first projection stays aligned.
	event.Payload = nil
	event = event.Normalized()
	operations := a.projector.ProjectEvent(chatID, event)
	operations = a.decorateReviewOperationsLocked(event, operations)
	for i := range operations {
		if operations[i].GatewayID == "" {
			operations[i].GatewayID = gatewayID
		}
		if operations[i].SurfaceSessionID == "" {
			operations[i].SurfaceSessionID = event.SurfaceSessionID
		}
		if operations[i].ReceiveID == "" {
			operations[i].ReceiveID = receiveID
		}
		if operations[i].ReceiveIDType == "" {
			operations[i].ReceiveIDType = receiveIDType
		}
	}
	applyCtx, applyCancel := a.newTimeoutContext(ctx, a.gatewayApplyTimeout)
	defer applyCancel()
	var err error
	if appLocked {
		a.mu.Unlock()
		err = a.gateway.Apply(applyCtx, operations)
		a.mu.Lock()
	} else {
		err = a.gateway.Apply(applyCtx, operations)
	}
	if err != nil {
		if a.observeFeishuPermissionError(gatewayID, err) {
			log.Printf("feishu permission gap observed during ui delivery: gateway=%s surface=%s event=%s err=%v", gatewayID, event.SurfaceSessionID, event.Kind, err)
			if isUpgradeResultDeliveryEvent(event) {
				return err
			}
			return nil
		}
		return err
	}
	a.recordUIEventDelivery(event, operations)
	a.maybeRefreshDetachedModelCatalogForPage(event, appLocked)
	a.maybeApplyFinalSuggestionAnchor(ctx, event, operations, appLocked)
	if didPreview {
		a.maybeScheduleSecondChanceFinalPatchLocked(gatewayID, chatID, event, operations, previewReq, previewErr)
	}
	a.traceAssistantBlock(event)
	return nil
}

func (a *App) enrichTemporarySessionEventLocked(event eventcontract.Event) eventcontract.Event {
	if a == nil || a.service == nil {
		return event
	}
	surfaceLabel := a.service.ResolveTemporarySessionLabel(event.SurfaceSessionID, "", "", "")
	if event.PageView != nil && strings.TrimSpace(event.PageView.TemporarySessionLabel) == "" {
		event.PageView.TemporarySessionLabel = surfaceLabel
	}
	if event.RequestView != nil && strings.TrimSpace(event.RequestView.TemporarySessionLabel) == "" {
		event.RequestView.TemporarySessionLabel = surfaceLabel
	}
	if event.Notice != nil && strings.TrimSpace(event.Notice.TemporarySessionLabel) == "" {
		event.Notice.TemporarySessionLabel = surfaceLabel
	}
	if event.PlanUpdate != nil && strings.TrimSpace(event.PlanUpdate.TemporarySessionLabel) == "" {
		event.PlanUpdate.TemporarySessionLabel = surfaceLabel
	}
	if event.ExecCommandProgress != nil && strings.TrimSpace(event.ExecCommandProgress.TemporarySessionLabel) == "" {
		event.ExecCommandProgress.TemporarySessionLabel = surfaceLabel
	}
	if event.Block != nil {
		if strings.TrimSpace(event.Block.TemporarySessionLabel) == "" {
			event.Block.TemporarySessionLabel = a.service.ResolveTemporarySessionLabel(
				event.SurfaceSessionID,
				event.Block.InstanceID,
				event.Block.ThreadID,
				event.Block.TurnID,
			)
		}
		if event.Block.Final && !event.Block.KeepDefaultTitle {
			event.Block.KeepDefaultTitle = a.service.ShouldKeepDefaultFinalTitle(
				event.SurfaceSessionID,
				event.Block.InstanceID,
				event.Block.ThreadID,
				event.Block.TurnID,
			)
		}
	}
	return event
}

func (a *App) recordUIEventDelivery(event eventcontract.Event, operations []feishu.Operation) {
	if payload, ok := requestPayloadFromEvent(event); ok {
	deliveryLoop:
		for _, operation := range operations {
			switch operation.Kind {
			case feishu.OperationSendCard, feishu.OperationUpdateCard:
				messageID := strings.TrimSpace(operation.MessageID)
				if messageID == "" {
					continue
				}
				a.service.RecordRequestPromptDelivery(orchestrator.RequestDeliveryReport{
					SurfaceSessionID: event.SurfaceSessionID,
					RequestID:        strings.TrimSpace(payload.View.RequestID),
					MessageID:        messageID,
					DeliveredAt:      time.Now(),
				})
				break deliveryLoop
			}
		}
	}
	for _, operation := range operations {
		if kind, ok := outboundSurfaceMessageKind(operation.Kind); ok && strings.TrimSpace(operation.MessageID) != "" {
			a.service.RecordSurfaceOutboundMessage(
				event.SurfaceSessionID,
				operation.MessageID,
				kind,
				operation.ReplyToMessageID,
			)
		}
	}
	if blockPayload, ok := blockPayloadFromEvent(event); event.Kind == eventcontract.KindBlockCommitted && ok && blockPayload.Block.Final {
		for _, operation := range operations {
			if operation.Kind != feishu.OperationSendCard {
				continue
			}
			if strings.TrimSpace(operation.MessageID) == "" {
				continue
			}
			a.service.RecordFinalCardMessage(
				event.SurfaceSessionID,
				blockPayload.Block,
				event.SourceMessageID,
				operation.MessageID,
				event.DaemonLifecycleID,
			)
			break
		}
	}
	if payload, ok := threadHistoryPayloadFromEvent(event); ok {
		for _, operation := range operations {
			if operation.Kind != feishu.OperationSendCard {
				continue
			}
			if strings.TrimSpace(operation.MessageID) == "" {
				continue
			}
			a.service.RecordThreadHistoryMessage(
				event.SurfaceSessionID,
				payload.View.PickerID,
				operation.MessageID,
			)
			break
		}
	}
	if payload, ok := targetPickerPayloadFromEvent(event); ok {
		for _, operation := range operations {
			if operation.Kind != feishu.OperationSendCard {
				continue
			}
			if strings.TrimSpace(operation.MessageID) == "" {
				continue
			}
			a.service.RecordTargetPickerMessage(
				event.SurfaceSessionID,
				payload.View.PickerID,
				operation.MessageID,
			)
			break
		}
	}
	if payload, ok := pathPickerPayloadFromEvent(event); ok {
		for _, operation := range operations {
			if operation.Kind != feishu.OperationSendCard {
				continue
			}
			if strings.TrimSpace(operation.MessageID) == "" {
				continue
			}
			a.service.RecordPathPickerMessage(
				event.SurfaceSessionID,
				payload.View.PickerID,
				operation.MessageID,
			)
			break
		}
	}
	if payload, ok := pagePayloadFromEvent(event); ok && strings.TrimSpace(payload.View.TrackingKey) != "" {
		for _, operation := range operations {
			if operation.Kind != feishu.OperationSendCard {
				continue
			}
			if strings.TrimSpace(operation.MessageID) == "" {
				continue
			}
			a.service.RecordPageTrackingMessage(
				event.SurfaceSessionID,
				payload.View.TrackingKey,
				operation.MessageID,
			)
			a.recordUpgradeOwnerCardMessageLocked(
				payload.View.TrackingKey,
				operation.MessageID,
			)
			break
		}
	}
	progressPayload, ok := execCommandProgressPayloadFromEvent(event)
	if !ok {
		return
	}
	for _, operation := range operations {
		switch operation.Kind {
		case feishu.OperationSendCard, feishu.OperationUpdateCard:
			if strings.TrimSpace(operation.MessageID) == "" {
				continue
			}
			a.service.RecordExecCommandProgressSegmentWindow(
				event.SurfaceSessionID,
				progressPayload.Progress.ThreadID,
				progressPayload.Progress.TurnID,
				progressPayload.Progress.ItemID,
				operation.MessageID,
				operation.ProgressCardStartSeq,
				operation.ProgressCardEndSeq,
			)
		case feishu.OperationDeleteMessage:
			if strings.TrimSpace(operation.MessageID) == "" {
				continue
			}
			a.service.ClearExecCommandProgressSegmentMessage(
				event.SurfaceSessionID,
				progressPayload.Progress.ThreadID,
				progressPayload.Progress.TurnID,
				progressPayload.Progress.ItemID,
				operation.MessageID,
			)
		}
	}
}

func outboundSurfaceMessageKind(kind feishu.OperationKind) (state.SurfaceMessageKind, bool) {
	switch kind {
	case feishu.OperationSendText:
		return state.SurfaceMessageKindText, true
	case feishu.OperationSendCard:
		return state.SurfaceMessageKindCard, true
	case feishu.OperationSendImage:
		return state.SurfaceMessageKindImage, true
	default:
		return "", false
	}
}

func (a *App) newTimeoutContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	base := context.Background()
	if parent != nil {
		base = parent
	}
	if timeout <= 0 {
		return context.WithCancel(base)
	}
	return context.WithTimeout(base, timeout)
}

func (a *App) queueGatewayFailureNotice(event eventcontract.Event, err error) {
	if strings.TrimSpace(event.SurfaceSessionID) == "" {
		return
	}
	if payload, ok := requestPayloadFromEvent(event); ok {
		a.service.RecordRequestPromptDeliveryFailure(
			event.SurfaceSessionID,
			strings.TrimSpace(payload.View.RequestID),
			err,
		)
	}
	if event.Notice != nil && event.Notice.Code == "gateway_apply_failed" {
		return
	}
	problem := agentproto.ErrorInfoFromError(err, agentproto.ErrorInfo{
		Code:             "gateway_apply_failed",
		Layer:            "daemon",
		Stage:            "gateway_apply",
		Operation:        string(event.Kind),
		Message:          "飞书回显投递失败。",
		SurfaceSessionID: event.SurfaceSessionID,
		Retryable:        true,
	})
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) && apiErr != nil &&
		apiErr.API == "im.v1.message.patch" && apiErr.Code == 230001 {
		message := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(apiErr.Msg), "."))
		const notACard = "this message is not a card"
		if message == notACard || strings.HasSuffix(message, ", ext="+notACard) {
			problem.Retryable = false
		}
	}
	problem.Message += "请先查询当前状态确认操作结果，勿重复提交原操作。"
	notice := orchestrator.GlobalRuntimeGatewayApplyFailureNotice(problem)
	a.queueGlobalRuntimeNoticeLocked(eventcontract.Event{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: event.SurfaceSessionID,
		Notice:           &notice,
	})
}

func (a *App) previewTargetNodeID(surfaceID string, block render.Block, appLocked bool) string {
	if a == nil {
		return ""
	}
	instanceID := strings.TrimSpace(block.InstanceID)
	if instanceID != "" {
		if nid := a.remoteSessionNodeID(instanceID); a.isRemoteNodeIDValue(nid) {
			return nid
		}
	}
	if !appLocked {
		a.mu.Lock()
		defer a.mu.Unlock()
	}
	if instanceID == "" && a.service != nil {
		instanceID = a.service.AttachedInstanceID(surfaceID)
	}
	if instanceID != "" {
		if nid := a.remoteSessionNodeID(instanceID); a.isRemoteNodeIDValue(nid) {
			return nid
		}
		if a.service != nil {
			if inst := a.service.Instance(instanceID); state.InstanceIsRemote(inst) {
				if a.isRemoteNodeIDValue(inst.NodeID) {
					return strings.TrimSpace(inst.NodeID)
				}
			}
		}
	}
	if a.service != nil {
		if surface := a.service.Surface(surfaceID); surface != nil {
			if nid := a.surfaceTargetNodeIDLocked(surface); a.isRemoteNodeIDValue(nid) {
				return nid
			}
		}
	}
	return ""
}

func (a *App) previewTargetIsRemote(surfaceID string, block render.Block, appLocked bool) bool {
	return a.isRemoteNodeIDValue(a.previewTargetNodeID(surfaceID, block, appLocked))
}

func (a *App) previewWorkspaceRoot(surfaceID string, block render.Block, appLocked bool) string {
	if !appLocked {
		a.mu.Lock()
		defer a.mu.Unlock()
	}
	if a == nil || a.service == nil {
		return ""
	}
	instanceID := strings.TrimSpace(block.InstanceID)
	if instanceID == "" {
		instanceID = a.service.AttachedInstanceID(surfaceID)
	}
	if instanceID == "" {
		return ""
	}
	inst := a.service.Instance(instanceID)
	if inst == nil {
		return ""
	}
	if strings.TrimSpace(inst.WorkspaceRoot) != "" {
		return inst.WorkspaceRoot
	}
	return inst.WorkspaceKey
}

func (a *App) previewThreadCWD(surfaceID string, block render.Block, appLocked bool) string {
	if !appLocked {
		a.mu.Lock()
		defer a.mu.Unlock()
	}
	if a == nil || a.service == nil {
		return ""
	}
	instanceID := strings.TrimSpace(block.InstanceID)
	if instanceID == "" {
		instanceID = a.service.AttachedInstanceID(surfaceID)
	}
	if instanceID == "" {
		return ""
	}
	inst := a.service.Instance(instanceID)
	if inst == nil {
		return ""
	}
	if thread := inst.Threads[block.ThreadID]; thread != nil {
		return thread.CWD
	}
	return ""
}
