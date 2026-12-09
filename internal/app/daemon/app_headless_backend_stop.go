package daemon

import (
	"log"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type managedHeadlessStopTarget struct {
	InstanceID string
	PID        int
}

func normalizeDaemonBackend(raw agentproto.Backend) agentproto.Backend {
	if raw == "" {
		return agentproto.BackendCodex
	}
	if parsed, ok := agentproto.ParseBackend(raw); ok {
		return parsed
	}
	return agentproto.BackendCodex
}

func (a *App) isBackendUpgradeActive(backend agentproto.Backend) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.isBackendUpgradeActiveLocked(backend)
}

func (a *App) isBackendUpgradeActiveLocked(backend agentproto.Backend) bool {
	if a == nil || a.codexUpgradeRuntime.Active == nil {
		return false
	}
	activeBackend := a.codexUpgradeRuntime.Active.Backend
	if activeBackend == "" {
		activeBackend = agentproto.BackendCodex
	}
	return activeBackend == normalizeDaemonBackend(backend)
}

func (a *App) allManagedDaemonPIDs() []int {
	if a == nil {
		return nil
	}
	seen := make(map[int]bool)
	pids := make([]int, 0)
	addPID := func(pid int) {
		if pid <= 0 || seen[pid] {
			return
		}
		seen[pid] = true
		pids = append(pids, pid)
	}

	a.mu.Lock()
	for _, proc := range a.managedHeadlessRuntime.Processes {
		if proc != nil {
			addPID(proc.PID)
		}
	}
	for _, inst := range a.service.Instances() {
		if inst != nil && inst.Managed && !a.isRemoteSession(inst.InstanceID) && !a.isRemoteNodeIDValue(inst.NodeID) {
			addPID(inst.PID)
		}
	}
	a.mu.Unlock()

	if tr := a.activeTeamRuntime(); tr != nil && tr.Carrier != nil {
		for _, pid := range tr.Carrier.AllTrackedPIDs() {
			addPID(pid)
		}
	}
	return pids
}

func (a *App) collectManagedHeadlessForBackendLocked(backend agentproto.Backend) []managedHeadlessStopTarget {
	if a == nil {
		return nil
	}
	targetBackend := normalizeDaemonBackend(backend)
	targets := make([]managedHeadlessStopTarget, 0)
	seen := make(map[string]bool)

	for _, inst := range a.service.Instances() {
		if inst == nil || strings.TrimSpace(inst.InstanceID) == "" {
			continue
		}
		if a.isRemoteSession(inst.InstanceID) || a.isRemoteNodeIDValue(inst.NodeID) {
			continue
		}
		managedProc := a.managedHeadlessRuntime.Processes[inst.InstanceID]
		if !inst.Managed && managedProc == nil {
			continue
		}
		if targetBackend == agentproto.BackendCodex && state.IsVSCodeOrDefaultSource(inst.Source) {
			continue
		}
		if normalizeDaemonBackend(inst.Backend) != targetBackend {
			continue
		}
		pid := inst.PID
		if pid <= 0 && managedProc != nil {
			pid = managedProc.PID
		}
		if pid <= 0 {
			continue
		}
		seen[inst.InstanceID] = true
		targets = append(targets, managedHeadlessStopTarget{
			InstanceID: inst.InstanceID,
			PID:        pid,
		})
	}

	pendingBackendByInstance := make(map[string]agentproto.Backend)
	for _, surface := range a.service.Surfaces() {
		if surface != nil && surface.PendingHeadless != nil && strings.TrimSpace(surface.PendingHeadless.InstanceID) != "" {
			pendingBackendByInstance[surface.PendingHeadless.InstanceID] = normalizeDaemonBackend(surface.Backend)
		}
	}

	for instanceID, proc := range a.managedHeadlessRuntime.Processes {
		if proc == nil || seen[instanceID] || proc.PID <= 0 || a.isRemoteSession(instanceID) {
			continue
		}
		procBackend := agentproto.BackendCodex
		if parsed, ok := agentproto.ParseBackend(proc.Backend); ok {
			procBackend = parsed
		} else if b, ok := pendingBackendByInstance[instanceID]; ok {
			procBackend = b
		}
		if procBackend != targetBackend {
			continue
		}
		seen[instanceID] = true
		targets = append(targets, managedHeadlessStopTarget{
			InstanceID: instanceID,
			PID:        proc.PID,
		})
	}

	return targets
}

// stopManagedHeadlessTargets terminates managed headless instances with PID > 0
// before a backend CLI upgrade runs, removes them from runtime/orchestrator state,
// and preserves DispatchModePausedForLocal on surfaces held paused by the transaction.
func (a *App) stopManagedHeadlessTargets(targets []managedHeadlessStopTarget, repauseSurfaces map[string]bool) int {
	return a.stopManagedHeadlessTargetsInternal(targets, repauseSurfaces, true)
}

func (a *App) stopManagedHeadlessTargetsWithoutResumeSync(targets []managedHeadlessStopTarget) int {
	return a.stopManagedHeadlessTargetsInternal(targets, nil, false)
}

func (a *App) stopManagedHeadlessTargetsInternal(targets []managedHeadlessStopTarget, repauseSurfaces map[string]bool, syncResume bool) int {
	if a == nil || len(targets) == 0 {
		return 0
	}

	a.mu.Lock()
	// Snapshot resume targets BEFORE marking StatusStopping or tearing down instances
	// so attached surfaces automatically reattach/resume after the upgrade completes.
	if syncResume {
		a.syncSurfaceResumeStateLocked(nil)
	}
	grace := a.headlessRuntime.KillGrace
	if grace <= 0 {
		grace = 2 * time.Second
	}
	for _, target := range targets {
		if proc := a.managedHeadlessRuntime.Processes[target.InstanceID]; proc != nil {
			proc.Status = headlessruntime.StatusStopping
		}
	}
	stopFn := a.stopProcess
	a.mu.Unlock()

	stopped := 0
	for _, target := range targets {
		if target.PID <= 0 {
			continue
		}
		if stopFn != nil {
			if err := stopFn(target.PID, grace); err != nil {
				log.Printf("backend upgrade stop managed headless instance=%s pid=%d failed: %v", target.InstanceID, target.PID, err)
			}
		}
		stopped++
	}

	a.mu.Lock()
	for _, target := range targets {
		delete(a.managedHeadlessRuntime.Processes, target.InstanceID)
		a.service.RemoveInstance(target.InstanceID)
	}
	for surfaceID, paused := range repauseSurfaces {
		if !paused || strings.TrimSpace(surfaceID) == "" {
			continue
		}
		if surface := a.service.Surface(surfaceID); surface != nil {
			a.service.PauseSurfaceDispatch(surfaceID)
		}
	}
	a.mu.Unlock()

	return stopped
}
