package orchestrator

import (
	"strconv"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const opencodeSteerUnsupportedNoticeText = "OpenCode ACP 当前暂不支持把补充输入并入当前执行；请等本轮结束后再发送。"

func queueItemSteerInputs(item *state.QueueItemRecord) []agentproto.Input {
	if item == nil {
		return nil
	}
	if len(item.SteerInputs) != 0 {
		return append([]agentproto.Input(nil), item.SteerInputs...)
	}
	return append([]agentproto.Input(nil), item.Inputs...)
}

func (s *Service) maybeAutoSteerReply(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	if surface == nil {
		return nil
	}
	replyTargetMessageID := strings.TrimSpace(action.TargetMessageID)
	sourceMessageID := strings.TrimSpace(action.MessageID)
	if replyTargetMessageID == "" || sourceMessageID == "" || len(action.SteerInputs) == 0 {
		return nil
	}
	inst, activeThreadID, activeTurnID, ok := s.activeReplySteerTarget(surface, replyTargetMessageID)
	if !ok {
		return nil
	}
	if !state.EffectiveInstanceCapabilities(inst).TurnSteer {
		return s.turnSteerUnsupportedNotice(surface, inst)
	}

	fullInputs := append([]agentproto.Input(nil), action.Inputs...)
	if len(fullInputs) == 0 {
		fullInputs = append(fullInputs, action.SteerInputs...)
	}
	if len(fullInputs) == 0 {
		return nil
	}

	s.nextQueueItemID++
	queueItemID := "queue-" + strconv.Itoa(s.nextQueueItemID)
	queueIndex := len(surface.QueuedQueueItemIDs)
	thread := inst.Threads[activeThreadID]
	cwd := strings.TrimSpace(xutil.FirstNonEmpty(threadCWDFromRecord(thread), inst.WorkspaceRoot))
	dispatchPlan := agentproto.DefaultPromptDispatchPlanForExecutionThread(activeThreadID)
	dispatchPlan.CWD = cwd
	dispatchPlan = agentproto.NormalizePromptDispatchPlan(dispatchPlan)
	item := &state.QueueItemRecord{
		ID:                    queueItemID,
		SurfaceSessionID:      surface.SurfaceSessionID,
		ActorUserID:           action.ActorUserID,
		SourceKind:            state.QueueItemSourceUser,
		SourceMessageID:       sourceMessageID,
		SourceMessagePreview:  normalizeSourceMessagePreview(action.Text),
		SourceMessageIDs:      uniqueStrings([]string{sourceMessageID}),
		ReplyToMessageID:      sourceMessageID,
		ReplyToMessagePreview: normalizeSourceMessagePreview(action.Text),
		Inputs:                fullInputs,
		SteerInputs:           append([]agentproto.Input(nil), action.SteerInputs...),
		RestoreAsStagedImage:  action.Kind == control.ActionImageMessage,
		FrozenDispatchPlan:    dispatchPlan,
		FrozenOverride:        s.resolveFrozenPromptOverride(inst, surface, activeThreadID, cwd, surface.PromptOverride),
		RouteModeAtEnqueue:    surface.RouteMode,
		Status:                state.QueueItemSteering,
	}
	surface.QueueItems[item.ID] = item
	if activeThreadID != "" {
		s.recordThreadUserMessage(inst, activeThreadID, action.Text)
	}
	s.bindPendingSteer(item.ID, &pendingSteerBinding{
		InstanceID:       inst.InstanceID,
		SurfaceSessionID: surface.SurfaceSessionID,
		QueueItemID:      item.ID,
		QueueItemIDs:     []string{item.ID},
		QueueIndices:     map[string]int{item.ID: queueIndex},
		SourceMessageID:  sourceMessageID,
		ThreadID:         activeThreadID,
		TurnID:           activeTurnID,
		QueueIndex:       queueIndex,
	})
	events := s.pendingInputEvents(surface, control.PendingInputState{
		QueueItemID: item.ID,
		Status:      string(item.Status),
		QueueOn:     true,
	}, []string{sourceMessageID})
	events = append(events, eventcontract.Event{
		Kind:             eventcontract.KindAgentCommand,
		SurfaceSessionID: surface.SurfaceSessionID,
		Command: &agentproto.Command{
			Kind: agentproto.CommandTurnSteer,
			Origin: agentproto.Origin{
				Surface:   surface.SurfaceSessionID,
				UserID:    queuedItemActorUserID(item, surface),
				ChatID:    surface.ChatID,
				MessageID: sourceMessageID,
			},
			Target: agentproto.Target{
				ThreadID: activeThreadID,
				TurnID:   activeTurnID,
			},
			Prompt: agentproto.Prompt{
				Inputs: queueItemSteerInputs(item),
			},
		},
	})
	return events
}

func threadCWDFromRecord(thread *state.ThreadRecord) string {
	if thread == nil {
		return ""
	}
	return strings.TrimSpace(thread.CWD)
}

func (s *Service) activeReplySteerTarget(surface *state.SurfaceConsoleRecord, replyTargetMessageID string) (*state.InstanceRecord, string, string, bool) {
	if surface == nil || strings.TrimSpace(replyTargetMessageID) == "" {
		return nil, "", "", false
	}
	inst := s.root.Instances[surface.AttachedInstanceID]
	if inst == nil || !inst.Online {
		return nil, "", "", false
	}
	binding := s.activeRemoteBindingForSurface(surface)
	if binding == nil || strings.TrimSpace(binding.TurnID) == "" {
		return nil, "", "", false
	}
	activeThreadID := strings.TrimSpace(binding.ThreadID)
	activeTurnID := strings.TrimSpace(binding.TurnID)
	if activeThreadID == "" || activeTurnID == "" {
		return nil, "", "", false
	}
	if s.progress.isCompactTurn(inst.InstanceID, activeThreadID, activeTurnID) {
		return nil, "", "", false
	}
	if strings.TrimSpace(inst.ActiveThreadID) != activeThreadID || strings.TrimSpace(inst.ActiveTurnID) != activeTurnID {
		return nil, "", "", false
	}
	if strings.TrimSpace(surface.ActiveQueueItemID) == "" {
		return nil, "", "", false
	}
	item := surface.QueueItems[surface.ActiveQueueItemID]
	if item == nil || item.Status != state.QueueItemRunning {
		return nil, "", "", false
	}
	if !queueItemHasSourceMessage(item, replyTargetMessageID) {
		return nil, "", "", false
	}
	return inst, activeThreadID, activeTurnID, true
}

func (s *Service) turnSteerUnsupportedNotice(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord) []eventcontract.Event {
	switch state.EffectiveInstanceBackend(inst) {
	case agentproto.BackendOpenCode:
		return notice(surface, "opencode_steer_not_supported", opencodeSteerUnsupportedNoticeText)
	case agentproto.BackendDeepSeek:
		return notice(surface, "deepseek_steer_not_supported", "DeepSeek Harness ACP 当前暂不支持把补充输入并入正在运行的轮次。")
	default:
		return notice(surface, "turn_steer_not_supported", "当前实例暂不支持把补充输入并入正在运行的轮次。")
	}
}
