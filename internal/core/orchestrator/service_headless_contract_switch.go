package orchestrator

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type headlessContractSwitchContinuation struct {
	Attempt               SurfaceResumeAttempt
	AutoRestore           bool
	RestartManagedNow     bool
	RestartInstanceID     string
	WorkspaceRouteRestart bool
}

func (s *Service) buildHeadlessWorkspaceContinuation(surface *state.SurfaceConsoleRecord, workspaceKey string, backend agentproto.Backend, prepareNewThread bool) headlessContractSwitchContinuation {
	workspaceKey = normalizeWorkspaceClaimKey(workspaceKey)
	backend = agentproto.NormalizeBackend(backend)
	if surface == nil || workspaceKey == "" || backend == "" {
		return headlessContractSwitchContinuation{}
	}
	continuation := headlessContractSwitchContinuation{
		Attempt: SurfaceResumeAttempt{
			WorkspaceKey:     workspaceKey,
			Backend:          backend,
			PrepareNewThread: prepareNewThread,
		},
	}
	if resolution := s.resolveWorkspaceContract(surface, workspaceKey, backend); resolution.Mode == contractResolutionRestartManaged && resolution.RestartInstance != nil {
		continuation.RestartManagedNow = true
		continuation.RestartInstanceID = strings.TrimSpace(resolution.RestartInstance.InstanceID)
	}
	return continuation
}

func (s *Service) buildHeadlessWorkspaceRouteRestartContinuation(surface *state.SurfaceConsoleRecord, workspaceKey string, backend agentproto.Backend, prepareNewThread bool) headlessContractSwitchContinuation {
	continuation := s.buildHeadlessWorkspaceContinuation(surface, workspaceKey, backend, prepareNewThread)
	if continuation.Attempt.WorkspaceKey != "" {
		continuation.WorkspaceRouteRestart = true
	}
	return continuation
}

func (s *Service) buildCurrentHeadlessResumeAttempt(surface *state.SurfaceConsoleRecord, workspaceKey string, backend agentproto.Backend) SurfaceResumeAttempt {
	workspaceKey = normalizeWorkspaceClaimKey(workspaceKey)
	backend = agentproto.NormalizeBackend(backend)
	if surface == nil || workspaceKey == "" || backend == "" {
		return SurfaceResumeAttempt{}
	}

	attempt := SurfaceResumeAttempt{
		WorkspaceKey:     workspaceKey,
		Backend:          backend,
		PrepareNewThread: surface.RouteMode == state.RouteModeNewThreadReady,
	}
	selectedThreadID := strings.TrimSpace(surface.SelectedThreadID)
	if selectedThreadID == "" || !s.surfaceOwnsThread(surface, selectedThreadID) {
		return attempt
	}

	attempt.ThreadID = selectedThreadID
	attempt.ResumeHeadless = true

	if view := s.mergedThreadViewForBackend(surface, selectedThreadID, backend, true); view != nil {
		attempt.ThreadTitle = displayThreadTitle(view.Inst, view.Thread)
		attempt.ThreadCWD = threadCWD(view)
	}
	if attempt.ThreadTitle == "" && surface.LastSelection != nil &&
		strings.TrimSpace(surface.LastSelection.ThreadID) == selectedThreadID {
		attempt.ThreadTitle = strings.TrimSpace(surface.LastSelection.Title)
	}
	if attempt.ThreadCWD == "" {
		inst := s.root.Instances[strings.TrimSpace(surface.AttachedInstanceID)]
		if inst != nil {
			thread := inst.Threads[selectedThreadID]
			if thread != nil {
				attempt.ThreadCWD = strings.TrimSpace(thread.CWD)
				if attempt.ThreadTitle == "" {
					attempt.ThreadTitle = displayThreadTitle(inst, thread)
				}
			}
		}
	}
	if attempt.ThreadCWD == "" {
		attempt.ThreadCWD = workspaceKey
	}
	return attempt
}

func (s *Service) buildHeadlessContractSwitchContinuation(surface *state.SurfaceConsoleRecord, workspaceKey string, backend agentproto.Backend) headlessContractSwitchContinuation {
	workspaceKey = normalizeWorkspaceClaimKey(workspaceKey)
	backend = agentproto.NormalizeBackend(backend)
	if surface == nil || workspaceKey == "" || backend == "" {
		return headlessContractSwitchContinuation{}
	}

	continuation := headlessContractSwitchContinuation{
		Attempt: s.buildCurrentHeadlessResumeAttempt(surface, workspaceKey, backend),
	}

	selectedThreadID := strings.TrimSpace(continuation.Attempt.ThreadID)
	if selectedThreadID == "" {
		continuation.WorkspaceRouteRestart = true
		if resolution := s.resolveWorkspaceContract(surface, workspaceKey, backend); resolution.Mode == contractResolutionRestartManaged && resolution.RestartInstance != nil {
			continuation.RestartManagedNow = true
			continuation.RestartInstanceID = strings.TrimSpace(resolution.RestartInstance.InstanceID)
		}
		return continuation
	}

	if inst := s.root.Instances[strings.TrimSpace(surface.AttachedInstanceID)]; isHeadlessInstance(inst) && state.EffectiveInstanceBackend(inst) == backend {
		continuation.RestartManagedNow = true
		continuation.RestartInstanceID = strings.TrimSpace(inst.InstanceID)
	}
	if view := s.mergedThreadViewForBackend(surface, selectedThreadID, backend, true); view != nil {
		resolution := s.resolveThreadContract(surface, view, view.CurrentVisible && s.currentVisibleThreadEligible(surface, view.ThreadID), true)
		if resolution.Mode == contractResolutionRestartManaged && resolution.RestartInstance != nil {
			continuation.RestartManagedNow = true
			continuation.RestartInstanceID = strings.TrimSpace(resolution.RestartInstance.InstanceID)
		}
	}
	return continuation
}

func (s *Service) restartHeadlessContractContinuation(surface *state.SurfaceConsoleRecord, continuation headlessContractSwitchContinuation) []eventcontract.Event {
	return s.restartHeadlessContractContinuationWithOverlayCleanup(surface, continuation, surfaceOverlayRouteCleanupOptions{})
}

func (s *Service) restartHeadlessContractContinuationWithOverlayCleanup(surface *state.SurfaceConsoleRecord, continuation headlessContractSwitchContinuation, cleanup surfaceOverlayRouteCleanupOptions) []eventcontract.Event {
	if surface == nil {
		return nil
	}
	attempt := continuation.Attempt
	if normalizeWorkspaceClaimKey(attempt.WorkspaceKey) == "" {
		return nil
	}
	return s.startHeadlessForContractSwitchWithOverlayCleanup(surface, continuation, cleanup)
}

func (s *Service) executeResolvedWorkspaceContinuation(surface *state.SurfaceConsoleRecord, continuation headlessContractSwitchContinuation, resolution contractResolution, options attachWorkspaceOptions) []eventcontract.Event {
	if surface == nil {
		return nil
	}
	workspaceKey := normalizeWorkspaceClaimKey(continuation.Attempt.WorkspaceKey)
	if workspaceKey == "" {
		return nil
	}
	if !continuation.AutoRestore {
		if blocked := s.headlessProfileDispatchGate(surface); len(blocked) != 0 {
			return blocked
		}
	}
	options.PrepareNewThread = options.PrepareNewThread || continuation.Attempt.PrepareNewThread
	switch resolution.Mode {
	case contractResolutionAttachVisible, contractResolutionReuseManaged:
		return s.attachWorkspaceWithOptions(surface, workspaceKey, options)
	case contractResolutionRestartManaged, contractResolutionCreateHeadless:
		events := s.queueHeadlessContractRestart(nil, surface, continuation)
		return append(events, s.restartHeadlessContractContinuationWithOverlayCleanup(surface, continuation, options.OverlayCleanup)...)
	case contractResolutionUnavailable:
		return notice(surface,
			xutil.FirstNonEmpty(strings.TrimSpace(resolution.NoticeCode), "workspace_instance_busy"),
			xutil.FirstNonEmpty(strings.TrimSpace(resolution.NoticeText), "目标工作区当前暂时不可接管，请稍后重试。"),
		)
	default:
		return nil
	}
}

func (s *Service) startHeadlessForContractSwitchWithOverlayCleanup(surface *state.SurfaceConsoleRecord, continuation headlessContractSwitchContinuation, cleanup surfaceOverlayRouteCleanupOptions) []eventcontract.Event {
	if surface == nil {
		return nil
	}
	attempt := continuation.Attempt
	if strings.TrimSpace(attempt.ThreadID) != "" {
		view := s.headlessRestoreView(surface, attempt)
		if view != nil {
			mode := startHeadlessModeDefault
			if continuation.AutoRestore {
				mode = startHeadlessModeHeadlessRestore
			}
			return s.startHeadlessForResolvedThreadWithModeAndOverlayCleanup(surface, view, mode, cleanup)
		}
	}
	if continuation.WorkspaceRouteRestart {
		return s.startWorkspaceRouteRestartHeadlessWithAutoRestoreAndOverlayCleanup(surface, attempt, continuation.AutoRestore, cleanup)
	}
	return s.startFreshWorkspaceHeadlessWithAutoRestoreAndOverlayCleanup(surface, attempt.WorkspaceKey, attempt.PrepareNewThread, continuation.AutoRestore, cleanup)
}

func (s *Service) queueHeadlessContractRestart(events []eventcontract.Event, surface *state.SurfaceConsoleRecord, continuation headlessContractSwitchContinuation) []eventcontract.Event {
	if surface == nil || !continuation.RestartManagedNow || strings.TrimSpace(continuation.RestartInstanceID) == "" {
		return events
	}
	return append(events, eventcontract.Event{
		Kind:             eventcontract.KindDaemonCommand,
		SurfaceSessionID: surface.SurfaceSessionID,
		DaemonCommand: &control.DaemonCommand{
			Kind:             control.DaemonCommandKillHeadless,
			SurfaceSessionID: surface.SurfaceSessionID,
			InstanceID:       continuation.RestartInstanceID,
			ThreadID:         continuation.Attempt.ThreadID,
			ThreadTitle:      continuation.Attempt.ThreadTitle,
			ThreadCWD:        continuation.Attempt.ThreadCWD,
			NodeID:           s.surfaceTargetNodeID(surface),
		},
	})
}
