package daemon

import (
	"time"

	upgraderuntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/upgraderuntime"
)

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

// isSelfUpgradeActiveLocked reports whether an in-memory daemon self-upgrade check, start, or blocking flow is active.
func (a *App) isSelfUpgradeActiveLocked() bool {
	if a == nil {
		return false
	}
	a.clearStaleUpgradeStartInFlightLocked(time.Now().UTC())
	if a.upgradeRuntime.CheckInFlight || a.upgradeRuntime.StartInFlight {
		return true
	}
	if a.upgradeOwnerFlowBlocksInputLocked() {
		return true
	}
	flow := a.activeUpgradeOwnerFlowLocked()
	return flow != nil && flow.Stage == upgraderuntime.OwnerFlowStageChecking
}

// hasBusyPendingUpgradeOnDisk checks install-state.json outside a.mu using only upgradeStateIOMu.
func (a *App) hasBusyPendingUpgradeOnDisk() bool {
	if a == nil {
		return false
	}
	path := a.installStatePath()
	a.upgradeStateIOMu.Lock()
	statePtr, err := loadInstallStateIfPresent(path)
	a.upgradeStateIOMu.Unlock()
	if err != nil || statePtr == nil {
		return false
	}
	return pendingUpgradeBusy(statePtr.PendingUpgrade)
}
