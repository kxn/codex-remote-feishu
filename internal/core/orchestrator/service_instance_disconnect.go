package orchestrator

import (
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type InstanceDisconnectOptions struct {
	SuppressOfflineNotice bool
}

func (s *Service) ApplyInstanceDisconnected(instanceID string) []eventcontract.Event {
	return s.ApplyInstanceDisconnectedWithOptions(instanceID, InstanceDisconnectOptions{})
}

func (s *Service) ApplyInstanceDisconnectedWithOptions(instanceID string, opts InstanceDisconnectOptions) []eventcontract.Event {
	inst := s.root.Instances[instanceID]
	if inst == nil {
		return nil
	}
	inst.Online = false
	inst.ActiveTurnID = ""
	inst.ModelCatalog = nil
	events := s.failCompactTurn(instanceID, "当前实例已离线，上下文压缩已中断。", nil, false)

	for _, surface := range s.root.Surfaces {
		pending := s.consumeSurfacePendingHeadlessLaunch(surface, instanceID)
		if pending == nil {
			continue
		}
		s.releaseFeishuRoomActiveReservationByReason(surface, feishuRoomGroupOnDemandReservationReason)
		if pending.Purpose == state.HeadlessLaunchPurposePromptDispatchRestart {
			s.releaseFeishuRoomActiveReservation(surface, "")
			s.finishPromptDispatchRestartPendingRoute(surface, pending)
		}
		if pending.Purpose == state.HeadlessLaunchPurposeWorkspaceRouteRestart {
			s.finishWorkspaceRouteRestartPendingRoute(surface, pending)
			events = append(events, eventcontract.Event{
				Kind:             eventcontract.KindNotice,
				SurfaceSessionID: surface.SurfaceSessionID,
				Notice: &control.Notice{
					Code:  "workspace_route_restart_interrupted",
					Title: "当前工作区重启中断",
					Text:  "当前工作区的运行环境准备已中断，请稍后重试。",
				},
			})
			continue
		}
		events = append(events, s.maybeFinalizePendingTargetPicker(surface, nil, "当前工作目标准备已中断，请重新发送 /list、/use 或 /useall 再试一次。")...)
	}

	surfaces := s.findAttachedSurfaces(instanceID)
	events = append(events, s.restorePendingSteersForInstance(instanceID)...)
	if len(surfaces) == 0 {
		s.clearInstanceClaim(instanceID)
		s.clearInstanceRemoteTurnOwnership(instanceID)
		return events
	}

	for _, surface := range surfaces {
		s.persistCurrentClaudeWorkspaceProfileSnapshot(surface)
		clearSurfacePromptRuntimeOverride(surface)
		s.resetSurfaceExecutionGates(surface)
		clearSurfaceRequests(surface)

		if surface.ActiveQueueItemID != "" {
			if item := surface.QueueItems[surface.ActiveQueueItemID]; item != nil && (item.Status == state.QueueItemDispatching || item.Status == state.QueueItemRunning) {
				var offlineNotice *control.Notice
				if !opts.SuppressOfflineNotice {
					offlineNotice = &control.Notice{
						Code: "attached_instance_offline",
						Text: s.attachmentOfflineText(surface, inst),
					}
				}
				events = append(events, s.failSurfaceActiveQueueItem(surface, item, offlineNotice, false)...)
			} else {
				s.clearSurfaceActiveQueueItem(surface, "")
			}
		}

		events = append(events, s.finalizeDetachedSurface(surface)...)
		if !opts.SuppressOfflineNotice {
			events = append(events, eventcontract.Event{
				Kind:             eventcontract.KindNotice,
				SurfaceSessionID: surface.SurfaceSessionID,
				Notice: &control.Notice{
					Code: "attached_instance_offline",
					Text: s.attachmentOfflineText(surface, inst),
				},
			})
		}
	}
	s.clearInstanceClaim(instanceID)
	s.clearInstanceRemoteTurnOwnership(instanceID)
	return events
}
