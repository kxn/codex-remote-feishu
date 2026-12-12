package daemon

import (
	"log"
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

// InspectBackendSlots returns active (busy) and warm-idle team carrier slots
// matching the target backend.
func (r *TeamCarrierRuntime) InspectBackendSlots(backend agentproto.Backend) (busy []teamBackendBusySlot, idle []teamBackendIdleSlot) {
	if r == nil {
		return nil, nil
	}
	target := normalizeDaemonBackend(backend)

	r.mu.Lock()
	seenActive := make(map[*teamCarrierSlot]bool, len(r.slots))
	for _, slot := range r.slots {
		if slot == nil || seenActive[slot] || slot.finished || slot.stopping || slot.remoteBacked {
			continue
		}
		seenActive[slot] = true
		if normalizeDaemonBackend(slot.backend) != target {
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
		if slot == nil || slot.stopping || normalizeDaemonBackend(slot.backend) != target {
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

func (r *TeamCarrierRuntime) StopIdleSlotsForBackend(backend agentproto.Backend, grace time.Duration) int {
	target := normalizeDaemonBackend(backend)
	return r.stopIdleSlots(grace, func(slot *teamCarrierSlot) bool { return normalizeDaemonBackend(slot.backend) == target })
}

// StopStaleIdleSlots retires warm-pooled idle team slots whose recorded binary
// fingerprint differs from the current expected fingerprint for their backend.
func (r *TeamCarrierRuntime) StopStaleIdleSlots(expected map[agentproto.Backend]string, grace time.Duration) int {
	return r.stopIdleSlots(grace, func(slot *teamCarrierSlot) bool {
		want := strings.TrimSpace(expected[normalizeDaemonBackend(slot.backend)])
		return want != "" && slot.binaryFingerprint != "" && want != slot.binaryFingerprint
	})
}

func (r *TeamCarrierRuntime) stopIdleSlots(grace time.Duration, matches func(*teamCarrierSlot) bool) int {
	if r == nil {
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
		if slot == nil || slot.stopping || !matches(slot) {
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

	stopped := 0
	for _, t := range targets {
		if r.cleanupCarrierWithGrace(t.carrierID, t.connID, t.pid, grace) {
			stopped++
		}
	}
	return stopped
}

func (r *TeamCarrierRuntime) cleanupCarrierWithGrace(instanceID string, connID uint64, pid int, grace time.Duration) bool {
	if r == nil || r.app == nil {
		return false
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
		if err := r.app.stopProcess(pid, grace); err != nil {
			log.Printf("stop retired team carrier %s (pid %d): %v", instanceID, pid, err)
			return false
		}
		return true
	}
	return false
}
