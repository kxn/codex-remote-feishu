package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	codexupgraderuntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/codexupgraderuntime"
	upgraderuntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/upgraderuntime"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
)

const upgradeHelperLaunchStaleTimeout = 90 * time.Second

// isAnyBackendUpgradeActiveLocked reports whether any backend CLI upgrade transaction or active flow is running.
func (a *App) isAnyBackendUpgradeActiveLocked() bool {
	if a == nil {
		return false
	}
	if a.codexUpgradeRuntime.Active != nil {
		return true
	}
	now := time.Now().UTC()
	a.pruneExpiredCodexUpgradeOwnerFlowsLocked(now)
	for _, flow := range a.codexUpgradeRuntime.ActiveFlows {
		if flow != nil && isBackendFlowBusyStage(flow.Stage) {
			return true
		}
	}
	if flow := a.codexUpgradeRuntime.ActiveFlow; flow != nil && isBackendFlowBusyStage(flow.Stage) {
		return true
	}
	return false
}

func isBackendFlowBusyStage(stage codexupgraderuntime.OwnerCardFlowStage) bool {
	return stage == codexupgraderuntime.OwnerFlowStageChecking || stage == codexupgraderuntime.OwnerFlowStageRunning
}

func (a *App) activeBackendUpgradeNoticeReasonLocked() string {
	if a == nil {
		return ""
	}
	if tx := a.codexUpgradeRuntime.Active; tx != nil {
		return fmt.Sprintf("当前正在升级 %s，暂时不能执行系统自升级。", backendupgrade.DisplayName(normalizeDaemonBackend(tx.Backend)))
	}
	now := time.Now().UTC()
	a.pruneExpiredCodexUpgradeOwnerFlowsLocked(now)
	for _, flow := range a.codexUpgradeRuntime.ActiveFlows {
		if flow != nil && isBackendFlowBusyStage(flow.Stage) {
			return fmt.Sprintf("当前正在检查或升级 %s，暂时不能执行系统自升级。", ownerFlowDisplayName(flow))
		}
	}
	if flow := a.codexUpgradeRuntime.ActiveFlow; flow != nil && isBackendFlowBusyStage(flow.Stage) {
		return fmt.Sprintf("当前正在检查或升级 %s，暂时不能执行系统自升级。", ownerFlowDisplayName(flow))
	}
	return ""
}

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

func (a *App) selfUpgradeBlockedByBackendNoticeLocked(surfaceID string) []eventcontract.Event {
	reason := a.activeBackendUpgradeNoticeReasonLocked()
	if strings.TrimSpace(reason) == "" {
		reason = "当前正在执行后台 CLI 升级，暂时不能执行系统自升级。"
	}
	return []eventcontract.Event{upgradeNoticeEvent(surfaceID, "upgrade_blocked_by_backend_upgrade", reason)}
}

// cancelAndDrainBackendUpgrade cancels any active backend CLI upgrade and waits up to timeout for cleanup.
func (a *App) cancelAndDrainBackendUpgrade(timeout time.Duration) {
	if a == nil {
		return
	}
	a.mu.Lock()
	active := a.codexUpgradeRuntime.Active
	if active == nil {
		a.mu.Unlock()
		return
	}
	cancel := active.Cancel
	done := active.Done
	a.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done == nil {
		return
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}
