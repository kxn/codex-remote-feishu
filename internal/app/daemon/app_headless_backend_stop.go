package daemon

import (
	"errors"
	"fmt"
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

// A reservation is made under App.mu in the same critical section as target
// selection. Keep both identities so an old completion cannot erase a new hello.
type managedStop struct {
	managedHeadlessStopTarget
	proc           *headlessruntime.Process
	inst           *state.InstanceRecord
	online         bool
	previousStatus string
}

type stopPolicy int

const (
	recycleIdle stopPolicy = iota
	expirePrewarm
	forceStop
)

func (a *App) reserveManagedStopsLocked(targets []managedHeadlessStopTarget, policy stopPolicy) []managedStop {
	if len(targets) == 0 || a.shuttingDown {
		return nil
	}
	var busy map[string]bool
	if policy != forceStop {
		busy = a.collectBusyInstanceIDsLocked()
	}
	var stops []managedStop
	for _, t := range targets {
		id := t.InstanceID
		proc := a.managedHeadlessRuntime.Processes[id]
		inst := a.service.Instance(id)
		if t.PID <= 0 || busy[id] || a.isRemoteSession(id) || (inst != nil && (a.isRemoteNodeIDValue(inst.NodeID) || (inst.PID > 0 && inst.PID != t.PID))) {
			continue
		}
		if proc == nil {
			if inst == nil || !inst.Managed {
				continue
			}
			proc = &headlessruntime.Process{InstanceID: id, PID: t.PID, Backend: inst.Backend}
			a.managedHeadlessRuntime.Processes[id] = proc
		}
		if proc.Status == headlessruntime.StatusStopping || (proc.PID > 0 && proc.PID != t.PID) {
			continue
		}
		if policy != forceStop && (proc.Status == headlessruntime.StatusStarting || proc.Status == headlessruntime.StatusOffline) {
			continue
		}
		if len(stops) == 0 && policy == recycleIdle {
			a.syncSurfaceResumeStateLocked(nil)
		}
		stops = append(stops, managedStop{t, proc, inst, inst != nil && inst.Online, proc.Status})
		proc.PID = t.PID
		proc.Status = headlessruntime.StatusStopping
		proc.DisconnectedWhileStopping = false
		proc.RefreshInFlight = false
		proc.RefreshCommandID = ""
		if inst != nil {
			inst.Online = false
		}
	}
	return stops
}

func (a *App) ownsManagedStopLocked(stop managedStop) bool {
	inst := a.service.Instance(stop.InstanceID)
	return a.managedHeadlessRuntime.Processes[stop.InstanceID] == stop.proc && stop.proc.PID == stop.PID &&
		(inst == nil || (inst == stop.inst && (inst.PID <= 0 || inst.PID == stop.PID)))
}

// runManagedStopsLocked releases App.mu only for the process operation.
// A transport disconnect while stopping must never be undone by a failed stop.
func (a *App) runManagedStopsLocked(stops []managedStop) (int, error) {
	if len(stops) == 0 {
		return 0, nil
	}
	// Add under App.mu before releasing it for the first stop. Shutdown
	// closes admission under the same lock before waiting for cleanup.
	a.backendMaintenance.Add(1)
	defer a.backendMaintenance.Done()
	grace := a.headlessRuntime.KillGrace
	if grace <= 0 {
		grace = 2 * time.Second
	}
	stopFn := a.stopProcess
	n := 0
	var errs []error
	for _, stop := range stops {
		if !a.ownsManagedStopLocked(stop) {
			continue
		}
		a.mu.Unlock()
		var err error
		if stopFn == nil {
			err = errors.New("missing process stop function")
		} else {
			err = stopFn(stop.PID, grace)
		}
		a.mu.Lock()
		if err != nil {
			err = fmt.Errorf("stop managed headless %s (pid %d): %w", stop.InstanceID, stop.PID, err)
			log.Print(err)
			errs = append(errs, err)
		}
		if !a.ownsManagedStopLocked(stop) {
			continue
		}
		if err != nil {
			stop.proc.LastError = err.Error()
			if stop.proc.DisconnectedWhileStopping {
				stop.proc.Status = headlessruntime.StatusOffline
				stop.proc.DisconnectedWhileStopping = false
			} else if stop.proc.Status == headlessruntime.StatusStopping {
				stop.proc.Status = stop.previousStatus
				if stop.inst != nil {
					stop.inst.Online = stop.online
				}
			}
			continue
		}
		delete(a.managedHeadlessRuntime.Processes, stop.InstanceID)
		a.service.RemoveInstance(stop.InstanceID)
		n++
	}
	return n, errors.Join(errs...)
}

func (a *App) evictIdleBackend(backend agentproto.Backend) {
	if tr := a.activeTeamRuntime(); tr != nil && tr.Carrier != nil {
		tr.Carrier.StopIdleSlotsForBackend(backend, 2*time.Second)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.backendBusyReasonsLocked(backend)) == 0 {
		a.runManagedStopsLocked(a.reserveManagedStopsLocked(a.collectManagedHeadlessForBackendLocked(backend), recycleIdle))
	}
}
