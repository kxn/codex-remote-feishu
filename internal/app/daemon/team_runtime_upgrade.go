package daemon

import (
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type teamBackendBusySlot struct {
	InstanceID   string
	CarrierID    string
	ProjectID    string
	RoleID       string
	TaskID       string
	PID          int
	SessionID    string
	TurnID       string
	IsDirectChat bool
}

type teamBackendIdleSlot struct {
	Key       string
	CarrierID string
	ProjectID string
	RoleID    string
	PID       int
	ConnID    uint64
}

func normalizeTeamBackend(raw agentproto.Backend) agentproto.Backend {
	if raw == "" {
		return agentproto.BackendCodex
	}
	if parsed, ok := agentproto.ParseBackend(raw); ok {
		return parsed
	}
	return agentproto.BackendCodex
}

// AllTrackedPIDs returns all non-zero carrier PIDs currently tracked by active
// or warm-pooled team slots so host process scanning excludes managed children.
func (r *TeamCarrierRuntime) AllTrackedPIDs() []int {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	seen := make(map[int]bool, len(r.slots)+len(r.idleSlots)+len(r.carrierSlots))
	pids := make([]int, 0, len(r.slots)+len(r.idleSlots))
	addSlotPID := func(slot *teamCarrierSlot) {
		if slot == nil || slot.pid <= 0 || seen[slot.pid] {
			return
		}
		seen[slot.pid] = true
		pids = append(pids, slot.pid)
	}
	for _, slot := range r.slots {
		addSlotPID(slot)
	}
	for _, slot := range r.idleSlots {
		addSlotPID(slot)
	}
	for _, slot := range r.carrierSlots {
		addSlotPID(slot)
	}
	return pids
}

// InspectBackendSlots returns active (busy) and warm-idle team carrier slots
// matching the target backend.
func (r *TeamCarrierRuntime) InspectBackendSlots(backend agentproto.Backend) (busy []teamBackendBusySlot, idle []teamBackendIdleSlot) {
	if r == nil {
		return nil, nil
	}
	target := normalizeTeamBackend(backend)

	r.mu.Lock()
	seenActive := make(map[*teamCarrierSlot]bool, len(r.slots))
	for _, slot := range r.slots {
		if slot == nil || seenActive[slot] || slot.finished || slot.stopping || slot.remoteBacked {
			continue
		}
		seenActive[slot] = true
		if normalizeTeamBackend(slot.backend) != target {
			continue
		}
		busy = append(busy, teamBackendBusySlot{
			InstanceID:   slot.instanceID,
			CarrierID:    slot.carrierInstanceID,
			ProjectID:    slot.projectID,
			RoleID:       slot.roleID,
			TaskID:       slot.taskID,
			PID:          slot.pid,
			SessionID:    slot.sessionID,
			TurnID:       slot.turnID,
			IsDirectChat: slot.isDirectChat,
		})
	}
	for key, slot := range r.idleSlots {
		if slot == nil || slot.stopping || normalizeTeamBackend(slot.backend) != target {
			continue
		}
		idle = append(idle, teamBackendIdleSlot{
			Key:       key,
			CarrierID: slot.carrierInstanceID,
			ProjectID: slot.projectID,
			RoleID:    slot.roleID,
			PID:       slot.pid,
			ConnID:    slot.connID,
		})
	}
	app := r.app
	r.mu.Unlock()

	if target == agentproto.BackendClaude && app != nil {
		if tr := app.activeTeamRuntime(); tr != nil && tr.SideAsk != nil && tr.SideAsk.RunningCount() > 0 {
			busy = append(busy, teamBackendBusySlot{
				InstanceID: "team-claude-side-ask",
				RoleID:     "side-ask",
			})
		}
	}
	return busy, idle
}

// StopIdleSlotsForBackend retires and terminates all warm-pooled team slots for
// backend before running a CLI upgrade.
func (r *TeamCarrierRuntime) StopIdleSlotsForBackend(backend agentproto.Backend, grace time.Duration) int {
	if r == nil {
		return 0
	}
	target := normalizeTeamBackend(backend)

	type retiredTarget struct {
		carrierID string
		connID    uint64
		pid       int
	}
	var targets []retiredTarget
	r.mu.Lock()
	for key, slot := range r.idleSlots {
		if slot == nil || normalizeTeamBackend(slot.backend) != target {
			continue
		}
		delete(r.idleSlots, key)
		carrierID, connID, pid := r.retireSlotLocked(slot)
		targets = append(targets, retiredTarget{
			carrierID: carrierID,
			connID:    connID,
			pid:       pid,
		})
	}
	r.mu.Unlock()

	for _, t := range targets {
		r.cleanupCarrierWithGrace(t.carrierID, t.connID, t.pid, grace)
	}
	return len(targets)
}

// StopStaleIdleSlots retires warm-pooled idle team slots whose recorded binary
// fingerprint differs from the current expected fingerprint for their backend.
func (r *TeamCarrierRuntime) StopStaleIdleSlots(expected map[agentproto.Backend]string, grace time.Duration) int {
	if r == nil || len(expected) == 0 {
		return 0
	}
	type retiredTarget struct {
		carrierID string
		connID    uint64
		pid       int
	}
	var targets []retiredTarget
	r.mu.Lock()
	for key, slot := range r.idleSlots {
		if slot == nil || slot.binaryFingerprint == "" {
			continue
		}
		want := strings.TrimSpace(expected[normalizeTeamBackend(slot.backend)])
		if want == "" || slot.binaryFingerprint == want {
			continue
		}
		delete(r.idleSlots, key)
		carrierID, connID, pid := r.retireSlotLocked(slot)
		targets = append(targets, retiredTarget{
			carrierID: carrierID,
			connID:    connID,
			pid:       pid,
		})
	}
	r.mu.Unlock()

	for _, t := range targets {
		r.cleanupCarrierWithGrace(t.carrierID, t.connID, t.pid, grace)
	}
	return len(targets)
}

func (r *TeamCarrierRuntime) cleanupCarrierWithGrace(instanceID string, connID uint64, pid int, grace time.Duration) {
	if r == nil || r.app == nil {
		return
	}
	if connID != 0 {
		_ = r.app.SendCarrierCommand(instanceID, agentproto.Command{
			CommandID: team.NewID("texit"),
			IssuedAt:  time.Now().UTC(),
			Kind:      agentproto.CommandProcessExit,
		})
		_ = r.app.CloseCarrierConnection(instanceID, connID)
	}
	if pid > 0 && r.app.stopProcess != nil {
		if grace <= 0 {
			grace = time.Second
		}
		_ = r.app.stopProcess(pid, grace)
	}
}
