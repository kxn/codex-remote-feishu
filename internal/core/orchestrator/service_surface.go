package orchestrator

import (
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type SurfaceResumeAttempt struct {
	InstanceID       string
	ThreadID         string
	ThreadTitle      string
	ThreadCWD        string
	WorkspaceKey     string
	Backend          agentproto.Backend
	PrepareNewThread bool
	ResumeHeadless   bool
	ReserveRoomSlot  bool
}

type SurfaceResumeStatus string

const (
	SurfaceResumeStatusSkipped           SurfaceResumeStatus = "skipped"
	SurfaceResumeStatusWaiting           SurfaceResumeStatus = "waiting"
	SurfaceResumeStatusStarting          SurfaceResumeStatus = "starting"
	SurfaceResumeStatusInstanceAttached  SurfaceResumeStatus = "instance_attached"
	SurfaceResumeStatusThreadAttached    SurfaceResumeStatus = "thread_attached"
	SurfaceResumeStatusWorkspaceAttached SurfaceResumeStatus = "workspace_attached"
	SurfaceResumeStatusFailed            SurfaceResumeStatus = "failed"
)

type SurfaceResumeResult struct {
	Status      SurfaceResumeStatus
	FailureCode string
}

type attachSurfaceToKnownThreadMode string

const (
	attachSurfaceToKnownThreadDefault         attachSurfaceToKnownThreadMode = "default"
	attachSurfaceToKnownThreadHeadlessRestore attachSurfaceToKnownThreadMode = "headless_restore"
	attachSurfaceToKnownThreadSurfaceResume   attachSurfaceToKnownThreadMode = "surface_resume"
)

type startHeadlessMode string

const (
	startHeadlessModeDefault         startHeadlessMode = "default"
	startHeadlessModeHeadlessRestore startHeadlessMode = "headless_restore"
)

type attachWorkspaceOptions struct {
	ResumeNotice          bool
	PrepareNewThread      bool
	SuppressAutoUsePrompt bool
	SilentSuccess         bool
	OverlayCleanup        surfaceOverlayRouteCleanupOptions
}

type attachInstanceMode string

const (
	attachInstanceModeDefault       attachInstanceMode = "default"
	attachInstanceModeSurfaceResume attachInstanceMode = "surface_resume"
)

type threadSelectionDisplayMode string

const (
	threadSelectionDisplayRecent      threadSelectionDisplayMode = "recent"
	threadSelectionDisplayAll         threadSelectionDisplayMode = "all"
	threadSelectionDisplayAllExpanded threadSelectionDisplayMode = "all_expanded"
	threadSelectionDisplayScopedAll   threadSelectionDisplayMode = "scoped_all"
)

func (s *Service) ensureSurface(action control.Action) *state.SurfaceConsoleRecord {
	surface := s.root.Surfaces[action.SurfaceSessionID]
	if surface != nil {
		if action.GatewayID != "" {
			surface.GatewayID = action.GatewayID
		}
		if action.ChatID != "" {
			surface.ChatID = action.ChatID
		}
		if action.ActorUserID != "" {
			surface.ActorUserID = action.ActorUserID
		}
		if surface.PendingRequests == nil {
			surface.PendingRequests = map[string]*state.RequestPromptRecord{}
		}
		ensurePendingRequestOrder(surface)
		if surface.SurfaceMessages == nil {
			surface.SurfaceMessages = map[string]*state.SurfaceMessageRecord{}
		}
		s.projectLatestBotCapabilitySettingsToSurface(surface)
		s.normalizeSurfaceProductMode(surface)
		if !s.IsTargetPickerDraftNavigation(action) {
			s.surfaceCurrentWorkspaceKey(surface)
		}
		s.ensureFeishuRoomContextForSurface(surface)
		surface.LastInboundAt = s.now()
		return surface
	}

	surface = &state.SurfaceConsoleRecord{
		SurfaceSessionID:    action.SurfaceSessionID,
		Platform:            "feishu",
		GatewayID:           action.GatewayID,
		ChatID:              action.ChatID,
		ActorUserID:         action.ActorUserID,
		ProductMode:         state.ProductModeNormal,
		Backend:             agentproto.BackendCodex,
		Verbosity:           state.SurfaceVerbosityNormal,
		RouteMode:           state.RouteModeUnbound,
		DispatchMode:        state.DispatchModeNormal,
		LastInboundAt:       s.now(),
		QueueItems:          map[string]*state.QueueItemRecord{},
		StagedImages:        map[string]*state.StagedImageRecord{},
		StagedFiles:         map[string]*state.StagedFileRecord{},
		PendingRequests:     map[string]*state.RequestPromptRecord{},
		PendingRequestOrder: []string{},
		SurfaceMessages:     map[string]*state.SurfaceMessageRecord{},
	}
	s.root.Surfaces[action.SurfaceSessionID] = surface
	s.projectLatestBotCapabilitySettingsToSurface(surface)
	s.ensureFeishuRoomContextForSurface(surface)
	return surface
}

func (s *Service) pendingHeadlessActionBlocked(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	if surface == nil || surface.PendingHeadless == nil {
		return nil
	}
	if s.targetPickerHasBlockingProcessing(surface) {
		return nil
	}
	switch action.Kind {
	case control.ActionStatus,
		control.ActionAutoContinueCommand,
		control.ActionPlanCommand,
		control.ActionModeCommand,
		control.ActionDebugCommand,
		control.ActionUpgradeCommand,
		control.ActionDetach,
		control.ActionReactionCreated,
		control.ActionMessageRecalled:
		return nil
	default:
		return notice(surface, headlessPendingNoticeCode(surface.PendingHeadless), headlessPendingNoticeText(surface.PendingHeadless))
	}
}

func (s *Service) expirePendingHeadless(surface *state.SurfaceConsoleRecord, pending *state.HeadlessLaunchRecord) []eventcontract.Event {
	if surface == nil || pending == nil {
		return nil
	}
	if current := s.consumeSurfacePendingHeadlessLaunch(surface, pending.InstanceID); current == nil {
		return nil
	}
	s.releaseFeishuRoomActiveReservationByReason(surface, feishuRoomGroupOnDemandReservationReason)
	events := []eventcontract.Event{}
	if pending.Purpose == state.HeadlessLaunchPurposePromptDispatchRestart {
		s.releaseFeishuRoomActiveReservation(surface, "")
		s.finishPromptDispatchRestartPendingRoute(surface, pending)
	} else if pending.Purpose == state.HeadlessLaunchPurposeWorkspaceRouteRestart {
		s.finishWorkspaceRouteRestartPendingRoute(surface, pending)
	} else if surface.AttachedInstanceID == pending.InstanceID {
		events = append(events, s.finalizeDetachedSurface(surface)...)
	}
	events = append(events, eventcontract.Event{
		Kind:             eventcontract.KindDaemonCommand,
		SurfaceSessionID: surface.SurfaceSessionID,
		DaemonCommand: &control.DaemonCommand{
			Kind:             control.DaemonCommandKillHeadless,
			SurfaceSessionID: surface.SurfaceSessionID,
			InstanceID:       pending.InstanceID,
			ThreadID:         pending.ThreadID,
			ThreadTitle:      pending.ThreadTitle,
			WorkspaceKey:     pending.WorkspaceKey,
			ThreadCWD:        pending.ThreadCWD,
		},
	})
	events = append(events, eventcontract.Event{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: surface.SurfaceSessionID,
		Notice:           pendingHeadlessTimeoutNotice(pending),
	})
	return s.maybeFinalizePendingTargetPicker(surface, events, pendingHeadlessTimeoutNotice(pending).Text)
}

func pendingHeadlessSlowNotice(pending *state.HeadlessLaunchRecord) *control.Notice {
	text := "后台运行环境启动时间较长，请耐心稍候。"
	if pending != nil && strings.TrimSpace(pending.ThreadTitle) != "" {
		text = fmt.Sprintf("后台运行环境启动时间较长，正在恢复会话（%s），请耐心稍候。", strings.TrimSpace(pending.ThreadTitle))
	}
	return &control.Notice{
		Code:  "headless_start_slow",
		Title: "正在准备运行环境",
		Text:  text,
	}
}

func filterOutNoticeCode(events []eventcontract.Event, code string) []eventcontract.Event {
	if len(events) == 0 || strings.TrimSpace(code) == "" {
		return events
	}
	out := make([]eventcontract.Event, 0, len(events))
	for _, event := range events {
		if event.Notice != nil && strings.TrimSpace(event.Notice.Code) == code {
			continue
		}
		out = append(out, event)
	}
	return out
}

func pendingHeadlessTimeoutNotice(pending *state.HeadlessLaunchRecord) *control.Notice {
	if pending != nil && pending.AutoRestore {
		return &control.Notice{
			Code:  "headless_restore_start_timeout",
			Title: "恢复失败",
			Text:  "之前的会话恢复超时，请稍后重试或尝试其他会话。",
		}
	}
	if pending != nil && pending.Purpose == state.HeadlessLaunchPurposeWorkspaceRouteRestart {
		return &control.Notice{
			Code:  "workspace_route_restart_timeout",
			Title: "当前工作区重启超时",
			Text:  "当前工作区的运行环境准备超时，已自动取消；工作区选择仍会保留，请稍后重试。",
		}
	}
	return &control.Notice{
		Code:  "headless_start_timeout",
		Title: "恢复超时",
		Text:  "后台恢复启动超时，已自动取消，请重新发送 /use 或 /useall 选择要恢复的会话。",
	}
}

func (s *Service) ensureThread(inst *state.InstanceRecord, threadID string) *state.ThreadRecord {
	if inst.Threads == nil {
		inst.Threads = map[string]*state.ThreadRecord{}
	}
	thread := inst.Threads[threadID]
	if thread != nil {
		return thread
	}
	thread = &state.ThreadRecord{ThreadID: threadID}
	inst.Threads[threadID] = thread
	return thread
}
