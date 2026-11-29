package daemon

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	"github.com/kxn/codex-remote-feishu/internal/app/codexupgrade"
	codexupgraderuntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/codexupgraderuntime"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type codexUpgradeBusyReason struct {
	InstanceID string
	SurfaceID  string
	Reason     string
}

type codexUpgradeCheckResult struct {
	Installation   codexupgrade.Installation
	CurrentVersion string
	LatestVersion  string
	BusyReasons    []codexUpgradeBusyReason
	HasUpdate      bool
	CanUpgrade     bool
}

type codexUpgradeStartRequest struct {
	SurfaceSessionID string
	ActorUserID      string
	TargetVersion    string
	OnComplete       func(error)
}

func (a *App) inspectStandaloneCodexInstallation(ctx context.Context) (codexupgrade.Installation, error) {
	ins, err := a.inspectBackendForUpgrade(ctx, agentproto.BackendCodex, false)
	if err != nil {
		return codexupgrade.Installation{}, err
	}
	return installationFromBackendInspection(ins), nil
}

func (a *App) inspectStandaloneCodexInstallationLocked(ctx context.Context) (codexupgrade.Installation, error) {
	ins, err := a.inspectBackendForUpgradeLocked(ctx, agentproto.BackendCodex, false)
	if err != nil {
		return codexupgrade.Installation{}, err
	}
	return installationFromBackendInspection(ins), nil
}

func installationFromBackendInspection(ins backendupgrade.Inspection) codexupgrade.Installation {
	if ins.CodexInstall != nil {
		return *ins.CodexInstall
	}
	sourceKind := codexupgrade.SourceUnknown
	switch ins.Strategy {
	case backendupgrade.StrategyNPMGlobal:
		sourceKind = codexupgrade.SourceStandaloneNPM
	case backendupgrade.StrategyVSCodeBundle:
		sourceKind = codexupgrade.SourceVSCodeBundle
	case backendupgrade.StrategyCLISelfUpdate:
		sourceKind = codexupgrade.SourceStandaloneOther
	}
	return codexupgrade.Installation{
		ConfiguredBinary: ins.ConfiguredBinary,
		EffectiveBinary:  ins.ResolvedBinary,
		ResolvedBinary:   ins.ResolvedBinary,
		SourceKind:       sourceKind,
		PackageVersion:   ins.CurrentVersion,
		NPMCommand:       ins.NPMCommand,
		PackageName:      ins.PackageName,
		PackageRoot:      ins.PackageRoot,
		PackageBinPath:   ins.RealBinary,
		Problem:          ins.Problem,
	}
}

func (a *App) checkStandaloneCodexUpgrade(ctx context.Context, initiatorSurfaceID string) (codexUpgradeCheckResult, error) {
	preflight, err := a.preflightBackendUpgrade(ctx, agentproto.BackendCodex, initiatorSurfaceID, true)
	inst := installationFromBackendInspection(preflight.Inspection)
	result := codexUpgradeCheckResult{
		Installation:   inst,
		CurrentVersion: xutil.FirstNonEmpty(strings.TrimSpace(preflight.CurrentVersion), inst.CurrentVersion()),
		LatestVersion:  strings.TrimSpace(preflight.LatestVersion),
		BusyReasons:    append([]codexUpgradeBusyReason(nil), preflight.BusyReasons...),
		HasUpdate:      preflight.HasUpdate,
		CanUpgrade:     preflight.CanUpgrade,
	}
	if err != nil {
		return result, err
	}
	return result, nil
}

func (a *App) startStandaloneCodexUpgrade(ctx context.Context, req codexUpgradeStartRequest) error {
	_, err := a.startBackendUpgrade(ctx, backendUpgradeStartRequest{
		Backend:          agentproto.BackendCodex,
		SurfaceSessionID: req.SurfaceSessionID,
		ActorUserID:      req.ActorUserID,
		ExpectedVersion:  strings.TrimSpace(req.TargetVersion),
		OnComplete: func(_ codexupgraderuntime.TransactionSnapshot, runErr error) {
			if req.OnComplete != nil {
				req.OnComplete(runErr)
			}
		},
	})
	return err
}

func (a *App) finishStandaloneCodexUpgradeLocked(tx *codexupgraderuntime.Transaction) []eventcontract.Event {
	if tx == nil {
		return nil
	}
	active := a.codexUpgradeRuntime.Active
	if active == nil || active.ID != tx.ID {
		return nil
	}
	a.codexUpgradeRuntime.Active = nil
	surfaceIDs := make([]string, 0, len(active.PausedSurfaceIDs))
	for surfaceID := range active.PausedSurfaceIDs {
		surfaceIDs = append(surfaceIDs, surfaceID)
	}
	sort.Strings(surfaceIDs)
	events := make([]eventcontract.Event, 0, len(surfaceIDs))
	for _, surfaceID := range surfaceIDs {
		events = append(events, a.service.ResumeSurfaceDispatch(surfaceID, nil)...)
	}
	return events
}

func (a *App) pauseCodexUpgradeSurfacesLocked(tx *codexupgraderuntime.Transaction) {
	a.pauseBackendUpgradeSurfacesLocked(tx)
}

func (a *App) nextCodexUpgradeIDLocked() string {
	return a.nextBackendUpgradeIDLocked(agentproto.BackendCodex)
}

func (a *App) affectedOnlineInstanceIDsLocked() []string {
	return a.affectedRestartInstanceIDsLocked(agentproto.BackendCodex, nil)
}

func (a *App) codexUpgradeBusyReasonsLocked(initiatorSurfaceID string) []codexUpgradeBusyReason {
	return a.backendUpgradeBusyReasonsLocked(agentproto.BackendCodex, initiatorSurfaceID)
}

func codexUpgradeSurfaceBusyReason(surface *state.SurfaceConsoleRecord, initiatorSurfaceID string) string {
	if surface == nil {
		return ""
	}
	if initiatorSurfaceID != "" && strings.TrimSpace(surface.SurfaceSessionID) == strings.TrimSpace(initiatorSurfaceID) {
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

func formatCodexUpgradeBusyReasons(reasons []codexUpgradeBusyReason) string {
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

var _ = fmt.Sprint
var _ = time.Now
