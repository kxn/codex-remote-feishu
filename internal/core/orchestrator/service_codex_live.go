package orchestrator

import (
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func isCodexLiveBackend(backend agentproto.Backend) bool {
	return agentproto.NormalizeBackend(backend) == agentproto.BackendCodexLive
}

func isCodexLiveInstance(inst *state.InstanceRecord) bool {
	return inst != nil && state.EffectiveInstanceBackend(inst) == agentproto.BackendCodexLive
}

func (s *Service) isCodexLiveSurface(surface *state.SurfaceConsoleRecord) bool {
	if s == nil || surface == nil {
		return false
	}
	return isCodexLiveBackend(s.surfaceBackend(surface))
}

func (s *Service) surfaceUsesExclusiveClaims(surface *state.SurfaceConsoleRecord) bool {
	if surface == nil || !s.surfaceIsHeadless(surface) {
		return false
	}
	return !s.isCodexLiveSurface(surface)
}

func (s *Service) anotherSurfaceUsesCodexLiveThread(instanceID, threadID, excludeSurfaceID string) bool {
	if s == nil {
		return false
	}
	instanceID = strings.TrimSpace(instanceID)
	threadID = strings.TrimSpace(threadID)
	excludeSurfaceID = strings.TrimSpace(excludeSurfaceID)
	if instanceID == "" || threadID == "" {
		return false
	}
	for _, other := range s.root.Surfaces {
		if other == nil || strings.TrimSpace(other.SurfaceSessionID) == excludeSurfaceID {
			continue
		}
		if strings.TrimSpace(other.AttachedInstanceID) == instanceID && strings.TrimSpace(other.SelectedThreadID) == threadID {
			return true
		}
	}
	return false
}

func (s *Service) codexLiveSubscriptionDeltaEvents(
	surface *state.SurfaceConsoleRecord,
	prevInstanceID string,
	prevThreadID string,
	nextThreadID string,
	nextCWD string,
) []eventcontract.Event {
	if s == nil || surface == nil {
		return nil
	}
	prevInstanceID = strings.TrimSpace(prevInstanceID)
	prevThreadID = strings.TrimSpace(prevThreadID)
	nextInstanceID := strings.TrimSpace(surface.AttachedInstanceID)
	nextThreadID = strings.TrimSpace(nextThreadID)

	var events []eventcontract.Event
	if prevInstanceID != "" && prevThreadID != "" && (prevInstanceID != nextInstanceID || prevThreadID != nextThreadID) {
		if prevInst := s.root.Instances[prevInstanceID]; isCodexLiveInstance(prevInst) {
			if surface.DispatchMode == state.DispatchModePausedForLocal {
				s.restoreSurfaceDispatchNormal(surface)
			}
			if !s.anotherSurfaceUsesCodexLiveThread(prevInstanceID, prevThreadID, surface.SurfaceSessionID) {
				if strings.TrimSpace(prevInst.ActiveThreadID) == prevThreadID &&
					s.lookupRemoteTurn(prevInstanceID, prevThreadID, prevInst.ActiveTurnID) == nil {
					prevInst.ActiveTurnID = ""
					prevInst.ActiveThreadID = ""
				}
				if prevInst.Online {
					events = append(events, eventcontract.Event{
						Kind:             eventcontract.KindAgentCommand,
						SurfaceSessionID: surface.SurfaceSessionID,
						TargetInstanceID: prevInstanceID,
						Command: &agentproto.Command{
							Kind:   agentproto.CommandThreadUnsubscribe,
							Target: agentproto.Target{ThreadID: prevThreadID},
							Origin: agentproto.Origin{
								Surface: surface.SurfaceSessionID,
								UserID:  surface.ActorUserID,
								ChatID:  surface.ChatID,
							},
						},
					})
				}
			}
		}
	}
	if nextInstanceID != "" && nextThreadID != "" && (prevInstanceID != nextInstanceID || prevThreadID != nextThreadID) {
		if nextInst := s.root.Instances[nextInstanceID]; isCodexLiveInstance(nextInst) && nextInst.Online {
			cwd := strings.TrimSpace(nextCWD)
			if cwd == "" {
				if thread := nextInst.Threads[nextThreadID]; thread != nil {
					cwd = strings.TrimSpace(thread.CWD)
				}
			}
			if cwd == "" {
				cwd = strings.TrimSpace(nextInst.WorkspaceRoot)
			}
			events = append(events, eventcontract.Event{
				Kind:             eventcontract.KindAgentCommand,
				SurfaceSessionID: surface.SurfaceSessionID,
				TargetInstanceID: nextInstanceID,
				Command: &agentproto.Command{
					Kind: agentproto.CommandThreadSubscribe,
					Target: agentproto.Target{
						ThreadID: nextThreadID,
						CWD:      cwd,
					},
					Origin: agentproto.Origin{
						Surface: surface.SurfaceSessionID,
						UserID:  surface.ActorUserID,
						ChatID:  surface.ChatID,
					},
				},
			})
		}
	}
	return events
}

func (s *Service) codexLiveTurnSurface(instanceID, threadID string) *state.SurfaceConsoleRecord {
	if s == nil {
		return nil
	}
	threadID = strings.TrimSpace(threadID)
	var fallback *state.SurfaceConsoleRecord
	for _, surface := range s.findAttachedSurfaces(instanceID) {
		if surface == nil {
			continue
		}
		if threadID != "" {
			if strings.TrimSpace(surface.SelectedThreadID) == threadID {
				return surface
			}
			continue
		}
		if fallback == nil {
			fallback = surface
		}
	}
	return fallback
}

func (s *Service) pauseCodexLiveForLocalTurn(instanceID, threadID string) {
	if s == nil {
		return
	}
	threadID = strings.TrimSpace(threadID)
	for _, surface := range s.findAttachedSurfaces(instanceID) {
		if surface == nil {
			continue
		}
		if threadID != "" && strings.TrimSpace(surface.SelectedThreadID) != threadID {
			continue
		}
		// Codex Live relies on explicit turn/completed or thread/status/changed
		// idle signals rather than a fixed local-activity watchdog timeout.
		s.pauseSurfaceDispatchForLocal(surface, time.Time{})
	}
}

func (s *Service) syncCodexLiveRuntimeStatus(instanceID string, thread *state.ThreadRecord) []eventcontract.Event {
	if s == nil || thread == nil {
		return nil
	}
	inst := s.root.Instances[instanceID]
	if !isCodexLiveInstance(inst) {
		return nil
	}
	threadID := strings.TrimSpace(thread.ThreadID)
	if threadID == "" {
		return nil
	}
	if threadRuntimeActive(thread) {
		for _, surface := range s.findAttachedSurfaces(instanceID) {
			if surface == nil || strings.TrimSpace(surface.SelectedThreadID) != threadID {
				continue
			}
			if surface.ActiveQueueItemID == "" && !s.hasPendingRemoteTurn(instanceID) {
				s.pauseSurfaceDispatchForLocal(surface, time.Time{})
			}
		}
		return nil
	}
	if strings.TrimSpace(inst.ActiveTurnID) != "" && strings.TrimSpace(inst.ActiveThreadID) == threadID {
		return nil
	}
	var events []eventcontract.Event
	for _, surface := range s.findAttachedSurfaces(instanceID) {
		if surface == nil || strings.TrimSpace(surface.SelectedThreadID) != threadID {
			continue
		}
		if surface.DispatchMode == state.DispatchModePausedForLocal {
			s.restoreSurfaceDispatchNormal(surface)
			if !surface.Abandoning {
				events = append(events, s.dispatchNext(surface)...)
			}
		}
	}
	return events
}

func (s *Service) codexLiveExternalUserEchoEvents(instanceID string, event agentproto.Event) []eventcontract.Event {
	if s == nil || s.progress == nil {
		return nil
	}
	inst := s.root.Instances[instanceID]
	if !isCodexLiveInstance(inst) {
		return nil
	}
	if strings.TrimSpace(event.ItemKind) != "user_message" {
		return nil
	}
	event.Initiator = s.normalizeTurnInitiator(instanceID, event)
	if event.Initiator.Kind != agentproto.InitiatorLocalUI {
		return nil
	}
	text := strings.TrimSpace(xutil.MetadataString(event.Metadata, "text"))
	if text == "" {
		return nil
	}
	if !s.progress.markExternalUserItemSeen(instanceID, event.ThreadID, event.TurnID, event.ItemID) {
		return nil
	}
	surface := s.turnSurface(instanceID, event.ThreadID, event.TurnID)
	if surface == nil {
		return nil
	}
	return []eventcontract.Event{{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: surface.SurfaceSessionID,
		Notice: &control.Notice{
			Code:  "codex_live_external_user_message",
			Title: "💻 客户端提问",
			Text:  "💻 客户端提问：\n" + text,
		},
	}}
}

func codexLiveThreadStatusBadge(thread *state.ThreadRecord) string {
	if thread == nil || !thread.Loaded {
		return ""
	}
	if thread.RuntimeStatus != nil && thread.RuntimeStatus.Type == agentproto.ThreadRuntimeStatusTypeActive {
		return "🟢 执行中"
	}
	return "🟢 已打开"
}
