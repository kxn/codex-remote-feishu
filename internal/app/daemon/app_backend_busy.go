package daemon

import (
	"fmt"
	"sort"
	"strings"

	headlessruntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type backendBusyReason struct {
	InstanceID string
	SurfaceID  string
	Reason     string
}

func backendDisplayName(backend agentproto.Backend) string {
	switch normalizeDaemonBackend(backend) {
	case agentproto.BackendCodex:
		return "Codex"
	case agentproto.BackendClaude:
		return "Claude"
	case agentproto.BackendOpenCode:
		return "OpenCode"
	case agentproto.BackendAntigravity:
		return "Antigravity"
	case agentproto.BackendDeepSeek:
		return "DeepSeek Harness"
	default:
		return string(backend)
	}
}

func backendAffectsInstance(backend agentproto.Backend, inst *state.InstanceRecord) bool {
	if inst == nil || state.InstanceIsRemote(inst) {
		return false
	}
	target := normalizeDaemonBackend(backend)
	if normalizeDaemonBackend(inst.Backend) != target {
		return false
	}
	if target == agentproto.BackendCodex {
		return !state.IsVSCodeOrDefaultSource(inst.Source)
	}
	return true
}

func (a *App) backendAffectsInstanceIDLocked(backend agentproto.Backend, instanceID string) bool {
	if strings.TrimSpace(instanceID) == "" || a.service == nil {
		return false
	}
	return backendAffectsInstance(backend, a.service.Instance(instanceID))
}

func (a *App) backendAffectsSurfaceLocked(backend agentproto.Backend, surface *state.SurfaceConsoleRecord) bool {
	if surface == nil {
		return false
	}
	if a.isRemoteNodeIDValue(a.surfaceTargetNodeIDLocked(surface)) {
		return false
	}
	target := normalizeDaemonBackend(backend)
	if instanceID := strings.TrimSpace(surface.AttachedInstanceID); instanceID != "" && a.service != nil {
		if inst := a.service.Instance(instanceID); inst != nil {
			return backendAffectsInstance(target, inst)
		}
	}
	return normalizeDaemonBackend(surface.Backend) == target
}

func (a *App) collectBackendBusyReasons(backend agentproto.Backend) []string {
	if a == nil {
		return nil
	}
	backend = normalizeDaemonBackend(backend)
	_, blocked, _ := a.collectTeamBusyReasons(backend)
	a.mu.Lock()
	daemonReasons := a.backendBusyReasonsLocked(backend)
	a.mu.Unlock()
	if len(daemonReasons) > 0 {
		blocked = append(blocked, formatBackendBusyReasons(daemonReasons))
	}
	return blocked
}

func (a *App) collectTeamBusyReasons(backend agentproto.Backend) (busyReasons []backendBusyReason, blocked []string, idleCount int) {
	tr := a.activeTeamRuntime()
	if tr == nil {
		return nil, nil, 0
	}
	if tr.Carrier != nil {
		busyTeam, idleTeam := tr.Carrier.InspectBackendSlots(backend)
		idleCount = len(idleTeam)
		for _, slot := range busyTeam {
			busyReasons = append(busyReasons, backendBusyReason{
				InstanceID: slot.InstanceID,
				Reason:     "team_slot_active",
			})
			blocked = append(blocked, fmt.Sprintf("AI Team 角色 %s 正在运行中", xutil.FirstNonEmpty(strings.TrimSpace(slot.RoleID), strings.TrimSpace(slot.InstanceID))))
		}
	}
	if tr.Coordinator != nil && tr.Coordinator.HasActiveRunsForBackend(backend) {
		busyReasons = append(busyReasons, backendBusyReason{Reason: "team_coordinator_active"})
		blocked = append(blocked, fmt.Sprintf("AI Team 调度器仍有 %s 运行中任务", backendDisplayName(backend)))
	}
	if tr.RoleDM != nil && tr.RoleDM.HasActiveRunsForBackend(backend) {
		busyReasons = append(busyReasons, backendBusyReason{Reason: "team_role_dm_active"})
		blocked = append(blocked, fmt.Sprintf("AI Team 角色私聊仍有 %s 任务在执行中", backendDisplayName(backend)))
	}
	return busyReasons, blocked, idleCount
}

func (a *App) backendBusyReasonsLocked(backend agentproto.Backend) []backendBusyReason {
	backend = normalizeDaemonBackend(backend)
	var reasons []backendBusyReason
	if a.service != nil {
		for _, inst := range a.service.Instances() {
			if inst == nil || !inst.Online || !backendAffectsInstance(backend, inst) {
				continue
			}
			if strings.TrimSpace(inst.ActiveTurnID) != "" {
				reasons = append(reasons, backendBusyReason{
					InstanceID: inst.InstanceID,
					Reason:     "active_turn",
				})
			}
		}
		for _, pending := range a.service.PendingRemoteTurns() {
			if !a.backendAffectsInstanceIDLocked(backend, pending.InstanceID) {
				continue
			}
			reasons = append(reasons, backendBusyReason{
				InstanceID: pending.InstanceID,
				SurfaceID:  pending.SurfaceSessionID,
				Reason:     "pending_remote_dispatch",
			})
		}
		for _, lease := range a.service.GoalInterlockLeases() {
			if lease.Phase == orchestrator.GoalInterlockNone || !a.backendAffectsInstanceIDLocked(backend, lease.InstanceID) {
				continue
			}
			reasons = append(reasons, backendBusyReason{
				InstanceID: lease.InstanceID,
				SurfaceID:  lease.TriggerSurfaceID,
				Reason:     "goal_interlock",
			})
		}
		for _, surface := range a.service.Surfaces() {
			if surface == nil || !a.backendAffectsSurfaceLocked(backend, surface) {
				continue
			}
			if reason := backendSurfaceBusyReason(a.service, surface); reason != "" {
				reasons = append(reasons, backendBusyReason{
					InstanceID: strings.TrimSpace(surface.AttachedInstanceID),
					SurfaceID:  strings.TrimSpace(surface.SurfaceSessionID),
					Reason:     reason,
				})
			}
		}
	}
	for _, readReq := range a.pendingThreadHistoryReads {
		if a.backendAffectsInstanceIDLocked(backend, readReq.InstanceID) {
			reasons = append(reasons, backendBusyReason{
				InstanceID: readReq.InstanceID,
				SurfaceID:  readReq.SurfaceSessionID,
				Reason:     "thread_history_read",
			})
		}
	}
	for _, oauthReq := range a.pendingMCPOAuthLogins {
		if a.backendAffectsInstanceIDLocked(backend, oauthReq.InstanceID) {
			reasons = append(reasons, backendBusyReason{
				InstanceID: oauthReq.InstanceID,
				SurfaceID:  oauthReq.SurfaceSessionID,
				Reason:     "mcp_oauth_login",
			})
		}
	}
	for _, proc := range a.managedHeadlessRuntime.Processes {
		if proc == nil || normalizeDaemonBackend(proc.Backend) != backend {
			continue
		}
		if proc.Status == headlessruntime.StatusStarting && proc.PID <= 0 {
			reasons = append(reasons, backendBusyReason{
				InstanceID: proc.InstanceID,
				Reason:     "headless_starting",
			})
		}
	}
	if backend == agentproto.BackendCodex {
		if a.codexRuntimeCapability.checking || a.codexNativeConnection.checking || a.codexOAuthProfileState.probeInFlight {
			reasons = append(reasons, backendBusyReason{Reason: "codex_probe_in_flight"})
		}
	}
	if a.accountQuota != nil && a.accountQuota.HasInFlight(backend) {
		reasons = append(reasons, backendBusyReason{Reason: "quota_probe_in_flight"})
	}
	return reasons
}

func (a *App) collectBusyInstanceIDsLocked() map[string]bool {
	busy := map[string]bool{}
	if a == nil || a.service == nil {
		return busy
	}
	for _, inst := range a.service.Instances() {
		if inst != nil && strings.TrimSpace(inst.ActiveTurnID) != "" {
			busy[inst.InstanceID] = true
		}
	}
	for _, pending := range a.service.PendingRemoteTurns() {
		if id := strings.TrimSpace(pending.InstanceID); id != "" {
			busy[id] = true
		}
	}
	for _, lease := range a.service.GoalInterlockLeases() {
		if lease.Phase != orchestrator.GoalInterlockNone {
			if id := strings.TrimSpace(lease.InstanceID); id != "" {
				busy[id] = true
			}
		}
	}
	for _, readReq := range a.pendingThreadHistoryReads {
		if id := strings.TrimSpace(readReq.InstanceID); id != "" {
			busy[id] = true
		}
	}
	for _, oauthReq := range a.pendingMCPOAuthLogins {
		if id := strings.TrimSpace(oauthReq.InstanceID); id != "" {
			busy[id] = true
		}
	}
	for _, surface := range a.service.Surfaces() {
		if surface == nil || backendSurfaceBusyReason(a.service, surface) == "" {
			continue
		}
		if id := strings.TrimSpace(surface.AttachedInstanceID); id != "" {
			busy[id] = true
		}
		if surface.PendingHeadless != nil {
			if id := strings.TrimSpace(surface.PendingHeadless.InstanceID); id != "" {
				busy[id] = true
			}
		}
	}
	return busy
}

func (a *App) managedInstanceIdleForRecycleLocked(instanceID string) bool {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" || a == nil {
		return false
	}
	busy := a.collectBusyInstanceIDsLocked()
	return !busy[instanceID]
}

func surfaceBusyReason(surface *state.SurfaceConsoleRecord) string {
	if surface == nil {
		return ""
	}
	switch {
	case surface.Abandoning:
		return "surface_abandoning"
	case surface.PendingHeadless != nil:
		return "pending_headless"
	case surface.ActiveQueueItemID != "":
		return "active_queue_item"
	case len(surface.QueuedQueueItemIDs) != 0:
		return "queued_inputs"
	case surface.ActiveRequestCapture != nil:
		return "request_capture"
	case len(surface.PendingRequests) != 0:
		return "pending_requests"
	default:
		return ""
	}
}

func backendSurfaceBusyReason(svc *orchestrator.Service, surface *state.SurfaceConsoleRecord) string {
	if surface == nil {
		return ""
	}
	if base := surfaceBusyReason(surface); base != "" {
		return base
	}
	if svc != nil && svc.SurfaceHasPendingCompact(surface.SurfaceSessionID) {
		return "pending_compact"
	}
	if surface.ReviewSession != nil && (surface.ReviewSession.Phase == state.ReviewSessionPhasePending || surface.ReviewSession.Phase == state.ReviewSessionPhaseActive) {
		return "review_session"
	}
	if ep := surface.AutoContinue.Episode; ep != nil && (ep.State == state.AutoContinueEpisodeScheduled || ep.State == state.AutoContinueEpisodeRunning) {
		return "auto_continue"
	}
	if surface.PromptSuggestion != nil && strings.TrimSpace(surface.PromptSuggestion.PendingCodexTurn) != "" {
		return "prompt_suggestion"
	}
	return ""
}

func formatBackendBusyReasons(reasons []backendBusyReason) string {
	if len(reasons) == 0 {
		return ""
	}
	parts := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		label := strings.TrimSpace(reason.Reason)
		if instanceID := strings.TrimSpace(reason.InstanceID); instanceID != "" {
			label = instanceID + ":" + label
		}
		if surfaceID := strings.TrimSpace(reason.SurfaceID); surfaceID != "" {
			label = label + "@" + surfaceID
		}
		parts = append(parts, label)
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}
