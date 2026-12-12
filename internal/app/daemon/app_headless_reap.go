package daemon

import (
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
)

func (a *App) reapIdleHeadless(now time.Time) {
	ttl := a.headlessRuntime.IdleTTL
	if ttl <= 0 {
		return
	}
	var targets []managedHeadlessStopTarget
	for id, proc := range a.managedHeadlessRuntime.Processes {
		if proc == nil || proc.Status != headlessruntime.StatusIdle || proc.IdleSince.IsZero() || now.Sub(proc.IdleSince) < ttl {
			continue
		}
		targets = append(targets, managedHeadlessStopTarget{InstanceID: id, PID: proc.PID})
	}
	a.runManagedStopsLocked(a.reserveManagedStopsLocked(targets, expirePrewarm))
}
