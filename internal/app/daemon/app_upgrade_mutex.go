package daemon

import "time"

const upgradeHelperLaunchStaleTimeout = 90 * time.Second

func (a *App) clearStaleUpgradeStartInFlightLocked(now time.Time) bool {
	if a == nil || !a.upgradeRuntime.StartInFlight {
		return false
	}
	if a.upgradeRuntime.StartStartedAt.IsZero() || a.upgradeRuntime.StartCancel != nil {
		return false
	}
	if now.Sub(a.upgradeRuntime.StartStartedAt) <= upgradeHelperLaunchStaleTimeout {
		return false
	}
	a.upgradeRuntime.StartInFlight = false
	a.upgradeRuntime.StartStartedAt = time.Time{}
	return true
}
