package orchestrator

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func (s *Service) finalizeDetachedSurface(surface *state.SurfaceConsoleRecord) []eventcontract.Event {
	return s.finalizeDetachedSurfaceWithOverlayCleanup(surface, surfaceOverlayRouteCleanupOptions{})
}

func (s *Service) finalizeDetachedSurfaceWithOverlayCleanup(surface *state.SurfaceConsoleRecord, cleanup surfaceOverlayRouteCleanupOptions) []eventcontract.Event {
	if surface == nil {
		return nil
	}
	s.persistCurrentClaudeWorkspaceProfileSnapshot(surface)
	instanceID := surface.AttachedInstanceID
	events := s.maybeSealPlanProposalForRouteChange(surface, "当前工作目标已断开，当前提案计划已失效。")
	clearAutoContinueRuntime(surface)
	s.clearRemoteOwnership(surface)
	s.clearCompactTurnsForSurface(surface.SurfaceSessionID)
	s.revokeGoalInterlockForSurface(surface.SurfaceSessionID)
	s.transitionSurfaceRouteCore(surface, nil, surfaceRouteCoreState{})
	events = append(events, s.cleanupContextBoundSurfaceOverlays(surface, "当前工作目标已断开", surfaceOverlayRouteCleanupOptions{
		PreserveTargetPicker:  cleanup.PreserveTargetPicker,
		ForceClearReviewState: true,
	})...)
	s.resetSurfaceExecutionGates(surface)
	clearSurfacePromptRuntimeOverride(surface)
	s.consumeSurfacePendingHeadlessLaunch(surface, "")
	s.clearSurfaceActiveQueueItem(surface, "")
	clearSurfaceRequests(surface)
	s.clearPlanProposalRuntime(surface)
	clearSurfaceFinalCards(surface)
	surface.LastSelection = nil
	s.clearPendingTextInput(surface)
	if strings.TrimSpace(instanceID) == "" {
		return events
	}
	if inst := s.root.Instances[instanceID]; inst == nil || !inst.Online {
		return events
	}
	return append(events, s.reevaluateFollowSurfaces(instanceID)...)
}

func (s *Service) finishSurfaceAfterWork(surface *state.SurfaceConsoleRecord) []eventcontract.Event {
	if surface == nil {
		return nil
	}
	inst := s.root.Instances[surface.AttachedInstanceID]
	if surface.Abandoning && !s.surfaceNeedsDelayedDetach(surface, inst) {
		instanceID := surface.AttachedInstanceID
		events := s.finalizeDetachedSurface(surface)
		events = append(events, s.releaseManagedHeadlessAfterDetach(surface, instanceID)...)
		return append(events, notice(surface, "detached", s.detachedText(surface))...)
	}
	if surface.RouteMode == state.RouteModeFollowLocal && !s.surfaceHasLiveRemoteWork(surface) {
		return s.reevaluateFollowSurface(surface)
	}
	return nil
}

func (s *Service) followLocal(surface *state.SurfaceConsoleRecord) []eventcontract.Event {
	return notice(surface, "follow_retired", "外部 IDE 跟随命令 /follow 已下线。请使用 /list 选择工作区，并通过 /use 或 /new 切换托管会话。")
}

func (s *Service) followLocalWouldRetarget(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord) bool {
	_, _ = surface, inst
	return false
}

func (s *Service) reevaluateFollowSurfaces(instanceID string) []eventcontract.Event {
	_ = instanceID
	return nil
}

func (s *Service) reevaluateFollowSurface(surface *state.SurfaceConsoleRecord) []eventcontract.Event {
	_ = surface
	return nil
}

func (s *Service) presentKickThreadPrompt(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, threadID string, owner *state.SurfaceConsoleRecord) []eventcontract.Event {
	thread := inst.Threads[threadID]
	title := displayThreadTitle(inst, thread)
	return []eventcontract.Event{s.selectionViewEvent(surface, control.FeishuSelectionView{
		PromptKind: control.SelectionPromptKickThread,
		KickThread: &control.FeishuKickThreadSelectionView{
			ThreadID:       threadID,
			ThreadLabel:    title,
			ThreadSubtitle: "",
			Hint:           "只有对方当前空闲时才能强踢；确认前会再次校验状态。",
			CancelLabel:    "取消",
			ConfirmLabel:   "强踢并占用",
		},
	})}
}

func (s *Service) confirmKickThread(surface *state.SurfaceConsoleRecord, threadID string) []eventcontract.Event {
	inst := s.root.Instances[surface.AttachedInstanceID]
	if inst == nil {
		return notice(surface, "not_attached", s.notAttachedText(surface))
	}
	events := []eventcontract.Event{}
	if surface.RouteMode == state.RouteModeNewThreadReady {
		if blocked := s.blockPreparedNewThreadRouteExit(surface); blocked != nil {
			return blocked
		}
		events = append(events, s.discardDrafts(surface)...)
	} else if blocked := s.blockThreadSwitch(surface); blocked != nil {
		return blocked
	}
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return append(events, notice(surface, "selection_invalid", "缺少目标会话，无法执行强踢。")...)
	}
	owner := s.threadClaimSurface(threadID)
	if owner == nil {
		return append(events, s.useThread(surface, threadID, false)...)
	}
	if owner.SurfaceSessionID == surface.SurfaceSessionID {
		return append(events, s.useThread(surface, threadID, false)...)
	}
	switch s.threadKickStatus(inst, owner, threadID) {
	case threadKickIdle:
		return append(events, s.kickThreadOwner(surface, inst, threadID, owner)...)
	case threadKickQueued:
		return append(events, notice(surface, "thread_busy_queued", "目标会话当前还有排队任务，暂时不能强踢。")...)
	case threadKickRunning:
		return append(events, notice(surface, "thread_busy_running", "目标会话当前正在执行，暂时不能强踢。")...)
	default:
		return append(events, notice(surface, "thread_busy", "目标会话当前已被其他飞书会话占用。")...)
	}
}

func (s *Service) kickThreadOwner(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, threadID string, victim *state.SurfaceConsoleRecord) []eventcontract.Event {
	events := s.releaseVictimThread(victim, inst, threadID)
	clearAutoContinueRuntime(surface)
	events = append(events, s.bindSurfaceToThreadMode(surface, inst, threadID, s.surfaceThreadPickRouteMode(surface))...)
	events = append(events, notice(surface, "thread_kicked", "已接管目标会话。原拥有者已退回未绑定状态。")...)
	return events
}

func (s *Service) releaseVictimThread(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, threadID string) []eventcontract.Event {
	if surface == nil {
		return nil
	}
	clearSurfaceRequestsForTurn(surface, threadID, "")
	clearAutoContinueRuntime(surface)
	prevThreadID := surface.SelectedThreadID
	prevRouteMode := surface.RouteMode
	routeMode := state.RouteModeUnbound
	title := "未选择会话"
	events := s.discardStagedInputsForRouteChange(surface, prevThreadID, prevRouteMode, "", state.RouteModeUnbound)
	if surface.RouteMode == state.RouteModeFollowLocal {
		routeMode = state.RouteModeFollowLocal
		title = "跟随当前 VS Code（等待中）"
		events = s.discardStagedInputsForRouteChange(surface, prevThreadID, prevRouteMode, "", state.RouteModeFollowLocal)
	}
	if !s.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID: inst.InstanceID,
		RouteMode:          routeMode,
	}) {
		return events
	}
	events = append(events, s.cleanupContextBoundSurfaceOverlays(surface, "当前工作目标已变化", surfaceOverlayRouteCleanupOptions{})...)
	events = append(events, s.threadSelectionEvents(surface, "", string(routeMode), title)...)
	events = append(events, eventcontract.Event{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: surface.SurfaceSessionID,
		Notice: &control.Notice{
			Code: "thread_claim_lost",
			Text: "当前会话已被其他飞书会话接管。请重新 /use 选择会话，或等待本地切换。",
		},
	})
	if routeMode == state.RouteModeUnbound {
		events = append(events, s.autoPromptUseThread(surface, inst)...)
	} else {
		events = append(events, s.reevaluateFollowSurface(surface)...)
	}
	return events
}
