package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	"github.com/kxn/codex-remote-feishu/internal/app/codexupgrade"
	codexupgraderuntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/codexupgraderuntime"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type backendUpgradePreflightResult struct {
	Backend              agentproto.Backend                        `json:"backend"`
	DisplayName          string                                    `json:"displayName"`
	ConfiguredBinary     string                                    `json:"configuredBinary,omitempty"`
	ResolvedBinary       string                                    `json:"resolvedBinary,omitempty"`
	RealBinary           string                                    `json:"realBinary,omitempty"`
	Source               string                                    `json:"source,omitempty"`
	CurrentVersion       string                                    `json:"currentVersion,omitempty"`
	LatestVersion        string                                    `json:"latestVersion,omitempty"`
	TargetVersion        string                                    `json:"targetVersion,omitempty"`
	Strategy             string                                    `json:"strategy,omitempty"`
	CommandSummary       string                                    `json:"commandSummary,omitempty"`
	Upgradeable          bool                                      `json:"upgradeable"`
	HasUpdate            bool                                      `json:"hasUpdate"`
	CanUpgrade           bool                                      `json:"canUpgrade"`
	Problem              string                                    `json:"problem,omitempty"`
	BlockedReasons       []string                                  `json:"blockedReasons,omitempty"`
	BusyReasons          []codexUpgradeBusyReason                  `json:"-"`
	ManagedIdleCount     int                                       `json:"managedIdleCount"`
	TeamIdleCount        int                                       `json:"teamIdleCount"`
	ExternalProcesses    []codexupgraderuntime.ExternalProcessInfo `json:"externalProcesses,omitempty"`
	ActiveUpgradeBackend string                                    `json:"activeUpgradeBackend,omitempty"`
	Inspection           backendupgrade.Inspection                 `json:"-"`
}

type backendUpgradeStartRequest struct {
	Backend          agentproto.Backend
	SurfaceSessionID string
	ActorUserID      string
	KillExternal     bool
	ExternalTargets  []relayruntime.ProcessTarget
	ExpectedVersion  string
	OnStageChange    func(codexupgraderuntime.TransactionSnapshot)
	OnComplete       func(codexupgraderuntime.TransactionSnapshot, error)
}

func (a *App) loadConfiguredBackendBinary(backend agentproto.Backend) (string, error) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return "", err
	}
	switch normalizeDaemonBackend(backend) {
	case agentproto.BackendCodex:
		configured, _ := resolvedCodexRealBinarySetting(loaded)
		return configured, nil
	case agentproto.BackendClaude:
		return strings.TrimSpace(loaded.Config.Claude.BinaryPath), nil
	case agentproto.BackendOpenCode:
		return strings.TrimSpace(loaded.Config.OpenCode.BinaryPath), nil
	case agentproto.BackendAntigravity:
		return strings.TrimSpace(loaded.Config.Antigravity.BinaryPath), nil
	case agentproto.BackendDeepSeek:
		return strings.TrimSpace(loaded.Config.DeepSeek.BinaryPath), nil
	default:
		return "", fmt.Errorf("unsupported backend %s", backend)
	}
}

func codexInstallationToBackendInspection(inst codexupgrade.Installation) backendupgrade.Inspection {
	copyInst := inst
	ins := backendupgrade.Inspection{
		Backend:          agentproto.BackendCodex,
		DisplayName:      backendupgrade.DisplayName(agentproto.BackendCodex),
		ConfiguredBinary: strings.TrimSpace(inst.ConfiguredBinary),
		ResolvedBinary:   xutil.FirstNonEmpty(strings.TrimSpace(inst.ResolvedBinary), strings.TrimSpace(inst.EffectiveBinary)),
		RealBinary:       xutil.FirstNonEmpty(strings.TrimSpace(inst.PackageBinPath), strings.TrimSpace(inst.ResolvedBinary), strings.TrimSpace(inst.EffectiveBinary)),
		PackageRoot:      strings.TrimSpace(inst.PackageRoot),
		CurrentVersion:   strings.TrimSpace(inst.CurrentVersion()),
		Upgradeable:      inst.Upgradeable(),
		Problem:          strings.TrimSpace(inst.Problem),
		NPMCommand:       strings.TrimSpace(inst.NPMCommand),
		PackageName:      xutil.FirstNonEmpty(strings.TrimSpace(inst.PackageName), "@openai/codex"),
		CodexInstall:     &copyInst,
	}
	switch {
	case inst.BundleBacked():
		ins.Strategy = backendupgrade.StrategyVSCodeBundle
		ins.Upgradeable = false
		if ins.Problem == "" {
			ins.Problem = "当前 Codex 来自 VS Code 扩展包，请通过 VS Code 更新，不在这里直接覆盖。"
		}
	case inst.Upgradeable():
		ins.Strategy = backendupgrade.StrategyNPMGlobal
		ins.CommandSummary = fmt.Sprintf("npm install -g %s@latest", ins.PackageName)
	default:
		ins.Strategy = backendupgrade.StrategyUnsupported
	}
	return ins
}

type backendInspectHooks struct {
	baseEnv         []string
	dynamicShellEnv bool
	inspectBackend  func(context.Context, backendupgrade.InspectOptions) backendupgrade.Inspection
	legacyInspect   codexupgraderuntime.InspectFunc
	legacyLookup    func(context.Context) (string, error)
}

func (a *App) captureBackendInspectHooksLocked() backendInspectHooks {
	return backendInspectHooks{
		baseEnv:         a.effectiveHeadlessBaseEnvLocked(),
		dynamicShellEnv: a.headlessRuntime.DynamicShellEnv,
		inspectBackend:  a.codexUpgradeRuntime.InspectBackend,
		legacyInspect:   a.codexUpgradeRuntime.Inspect,
		legacyLookup:    a.codexUpgradeRuntime.LatestLookup,
	}
}

func inspectBackendWithHooks(ctx context.Context, backend agentproto.Backend, configuredBinary string, lookupLatest bool, hooks backendInspectHooks) (backendupgrade.Inspection, error) {
	backend = normalizeDaemonBackend(backend)
	env := hooks.baseEnv
	if hooks.dynamicShellEnv {
		env = config.SupplementDetachedPATH(env)
	}
	if hooks.inspectBackend != nil {
		return hooks.inspectBackend(ctx, backendupgrade.InspectOptions{
			Backend:          backend,
			ConfiguredBinary: configuredBinary,
			Env:              env,
			LookupLatest:     lookupLatest,
		}), nil
	}

	var ins backendupgrade.Inspection
	if backend == agentproto.BackendCodex && hooks.legacyInspect != nil {
		inst, err := hooks.legacyInspect(ctx, codexupgrade.InspectOptions{
			ConfiguredBinary: configuredBinary,
			Env:              env,
		})
		if err != nil {
			return backendupgrade.Inspection{}, err
		}
		ins = codexInstallationToBackendInspection(inst)
	} else {
		// Defer latest lookup when legacy LatestLookup test stub is installed.
		shouldLookup := lookupLatest && !(backend == agentproto.BackendCodex && hooks.legacyLookup != nil)
		ins = backendupgrade.Inspect(ctx, backendupgrade.InspectOptions{
			Backend:          backend,
			ConfiguredBinary: configuredBinary,
			Env:              env,
			LookupLatest:     shouldLookup,
		})
	}

	if backend == agentproto.BackendCodex && lookupLatest && ins.Upgradeable && hooks.legacyLookup != nil {
		latest, err := hooks.legacyLookup(ctx)
		if err != nil {
			return ins, err
		}
		latest = strings.TrimSpace(latest)
		ins.LatestVersion = latest
		ins.TargetVersion = latest
		ins.HasUpdate = latest != "" && latest != strings.TrimSpace(ins.CurrentVersion)
		if ins.Strategy == backendupgrade.StrategyNPMGlobal && latest != "" {
			ins.CommandSummary = fmt.Sprintf("npm install -g %s@%s", xutil.FirstNonEmpty(ins.PackageName, "@openai/codex"), latest)
		}
	}
	return ins, nil
}

func (a *App) inspectBackendForUpgrade(ctx context.Context, backend agentproto.Backend, lookupLatest bool) (backendupgrade.Inspection, error) {
	configured, err := a.loadConfiguredBackendBinary(backend)
	if err != nil {
		return backendupgrade.Inspection{}, err
	}
	a.mu.Lock()
	hooks := a.captureBackendInspectHooksLocked()
	a.mu.Unlock()
	if hooks.dynamicShellEnv {
		hooks.baseEnv = a.effectiveHeadlessBaseEnv()
		hooks.dynamicShellEnv = false
	}
	return inspectBackendWithHooks(ctx, backend, configured, lookupLatest, hooks)
}

func (a *App) inspectBackendForUpgradeLocked(ctx context.Context, backend agentproto.Backend, lookupLatest bool) (backendupgrade.Inspection, error) {
	configured, err := a.loadConfiguredBackendBinary(backend)
	if err != nil {
		return backendupgrade.Inspection{}, err
	}
	hooks := a.captureBackendInspectHooksLocked()
	return inspectBackendWithHooks(ctx, backend, configured, lookupLatest, hooks)
}

func (a *App) preflightBackendUpgrade(ctx context.Context, backend agentproto.Backend, initiatorSurfaceID string, lookupLatest bool) (backendUpgradePreflightResult, error) {
	backend = normalizeDaemonBackend(backend)
	result := backendUpgradePreflightResult{
		Backend:     backend,
		DisplayName: backendupgrade.DisplayName(backend),
	}

	ins, err := a.inspectBackendForUpgrade(ctx, backend, lookupLatest)
	if err != nil {
		return result, err
	}
	result.Inspection = ins
	result.ConfiguredBinary = ins.ConfiguredBinary
	result.ResolvedBinary = ins.ResolvedBinary
	result.RealBinary = ins.RealBinary
	result.Source = ins.Source
	result.CurrentVersion = ins.CurrentVersion
	result.LatestVersion = ins.LatestVersion
	result.TargetVersion = ins.TargetVersion
	result.Strategy = string(ins.Strategy)
	result.CommandSummary = ins.CommandSummary
	result.Upgradeable = ins.Upgradeable
	result.HasUpdate = ins.HasUpdate
	result.Problem = ins.Problem

	// Query TeamRuntime strictly outside a.mu to preserve lock order.
	teamBusyReasons, blockedReasons, teamIdleCount := a.collectTeamBusyReasons(backend)
	result.TeamIdleCount = teamIdleCount

	a.mu.Lock()
	listProcsFn := a.codexUpgradeRuntime.ListProcesses
	activeTx := a.codexUpgradeRuntime.Active
	selfUpgradeActive := a.isSelfUpgradeActiveLocked()
	sessionBusy := a.backendUpgradeBusyReasonsLocked(backend, strings.TrimSpace(initiatorSurfaceID))
	managedIdleTargets := a.collectManagedHeadlessForBackendLocked(backend)
	a.mu.Unlock()
	if !selfUpgradeActive {
		selfUpgradeActive = a.hasBusyPendingUpgradeOnDisk()
	}
	if selfUpgradeActive {
		blockedReasons = append(blockedReasons, "当前正在执行系统自升级，请稍后再试")
	}

	result.ManagedIdleCount = len(managedIdleTargets)

	var allBlocked []string
	var allBusy []codexUpgradeBusyReason
	if activeTx != nil {
		activeBackend := normalizeDaemonBackend(activeTx.Backend)
		result.ActiveUpgradeBackend = string(activeBackend)
		allBusy = append(allBusy, codexUpgradeBusyReason{
			SurfaceID: activeTx.InitiatorSurface,
			Reason:    "upgrade_running",
		})
		allBlocked = append(allBlocked, fmt.Sprintf("当前正在升级 %s", backendupgrade.DisplayName(activeBackend)))
	}
	for _, r := range sessionBusy {
		if r.Reason == "upgrade_running" {
			continue
		}
		allBusy = append(allBusy, r)
		allBlocked = append(allBlocked, describeBusyReasonHuman(r))
	}
	allBusy = append(allBusy, teamBusyReasons...)
	allBlocked = append(allBlocked, blockedReasons...)
	result.BusyReasons = allBusy
	result.BlockedReasons = dedupeNonEmptyStrings(allBlocked)

	if listProcsFn == nil {
		listProcsFn = relayruntime.ListCurrentUserProcesses
	}
	if ins.ResolvedBinary != "" || ins.RealBinary != "" || ins.PackageRoot != "" || len(ins.ExtraMatchRoots) > 0 {
		if procs, procErr := listProcsFn(); procErr == nil {
			managedRoots := append(a.allManagedDaemonPIDs(), os.Getpid())
			excludePIDs := relayruntime.ExpandProcessTreePIDs(procs, managedRoots)
			excludePIDs[os.Getpid()] = true
			ext := relayruntime.MatchBackendExternalProcesses(procs, relayruntime.BackendProcessMatchOptions{
				Backend:         string(backend),
				ResolvedBinary:  ins.ResolvedBinary,
				RealBinary:      ins.RealBinary,
				PackageRoot:     ins.PackageRoot,
				ExtraMatchRoots: ins.ExtraMatchRoots,
				ExcludePIDs:     excludePIDs,
			})
			result.ExternalProcesses = toExternalProcessInfos(ext)
		} else {
			log.Printf("backend upgrade preflight list processes failed (%s): %v", backend, procErr)
		}
	}

	result.CanUpgrade = ins.Upgradeable && ins.HasUpdate && len(result.BlockedReasons) == 0 && activeTx == nil
	return result, nil
}

func (a *App) startBackendUpgrade(ctx context.Context, req backendUpgradeStartRequest) (codexupgraderuntime.TransactionSnapshot, error) {
	backend := normalizeDaemonBackend(req.Backend)
	displayName := backendupgrade.DisplayName(backend)

	preflight, err := a.preflightBackendUpgrade(ctx, backend, req.SurfaceSessionID, true)
	if err != nil {
		return codexupgraderuntime.TransactionSnapshot{}, err
	}
	if preflight.ActiveUpgradeBackend != "" {
		return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: 已有 %s 升级任务正在运行中", ErrBackendUpgradeActive, backendupgrade.DisplayName(normalizeDaemonBackend(agentproto.Backend(preflight.ActiveUpgradeBackend))))
	}
	if !preflight.Upgradeable {
		if preflight.Inspection.Strategy == backendupgrade.StrategyVSCodeBundle {
			return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: current codex binary is backed by a vscode bundle", ErrBackendUpgradeUnsupported)
		}
		if strings.TrimSpace(preflight.Problem) != "" {
			return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: %s", ErrBackendUpgradeUnsupported, preflight.Problem)
		}
		return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: 当前 %s 环境不支持自动升级", ErrBackendUpgradeUnsupported, displayName)
	}

	targetVersion := strings.TrimSpace(preflight.TargetVersion)
	if strings.TrimSpace(req.ExpectedVersion) != "" {
		if strings.TrimSpace(preflight.LatestVersion) != "" && !sameVersionLabel(req.ExpectedVersion, preflight.LatestVersion) {
			return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: 目标版本已变为 %s（请求为 %s），请刷新后重试", ErrBackendUpgradeVersionMismatch, preflight.LatestVersion, strings.TrimSpace(req.ExpectedVersion))
		}
		targetVersion = strings.TrimSpace(req.ExpectedVersion)
	}
	if preflight.Inspection.Strategy == backendupgrade.StrategyNPMGlobal {
		if targetVersion == "" {
			return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: missing target version for %s upgrade", ErrBackendUpgradeUnsupported, displayName)
		}
		hasUpdate := preflight.HasUpdate || (strings.TrimSpace(req.ExpectedVersion) != "" && strings.TrimSpace(preflight.LatestVersion) == "" && targetVersion != strings.TrimSpace(preflight.CurrentVersion))
		if !hasUpdate || targetVersion == preflight.CurrentVersion {
			return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: 当前 %s 已是版本 %s", ErrBackendUpgradeVersionMismatch, displayName, xutil.FirstNonEmpty(preflight.CurrentVersion, "latest"))
		}
	} else if !preflight.HasUpdate {
		return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: 当前 %s 暂无可用更新", ErrBackendUpgradeUnsupported, displayName)
	}

	if len(preflight.BlockedReasons) > 0 {
		return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: %s", ErrBackendUpgradeBusy, strings.Join(preflight.BlockedReasons, "；"))
	}

	extTargets, extErr := authorizeExternalTargets(req.KillExternal, req.ExternalTargets, preflight.ExternalProcesses)
	if extErr != nil {
		return codexupgraderuntime.TransactionSnapshot{}, extErr
	}

	if a.hasBusyPendingUpgradeOnDisk() {
		return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: 当前正在执行系统自升级，暂时不能升级 %s", ErrBackendUpgradeBusy, displayName)
	}

	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: 服务正在关闭", ErrBackendUpgradeBusy)
	}
	if a.isSelfUpgradeActiveLocked() {
		a.mu.Unlock()
		return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: 当前正在执行系统自升级，暂时不能升级 %s", ErrBackendUpgradeBusy, displayName)
	}
	if a.codexUpgradeRuntime.Active != nil {
		a.mu.Unlock()
		return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: another upgrade transaction is already running", ErrBackendUpgradeActive)
	}
	busyReasons := a.backendUpgradeBusyReasonsLocked(backend, strings.TrimSpace(req.SurfaceSessionID))
	if len(busyReasons) > 0 {
		a.mu.Unlock()
		return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: other instances are still busy: %s", ErrBackendUpgradeBusy, formatCodexUpgradeBusyReasons(busyReasons))
	}

	managedTargets := a.collectManagedHeadlessForBackendLocked(backend)
	managedSet := make(map[string]bool, len(managedTargets))
	for _, target := range managedTargets {
		managedSet[target.InstanceID] = true
	}

	var installCopy codexupgrade.Installation
	if preflight.Inspection.CodexInstall != nil {
		installCopy = *preflight.Inspection.CodexInstall
	}

	runCtx, runCancel := context.WithTimeout(context.Background(), codexUpgradeInstallTimeout)
	doneCh := make(chan struct{})
	tx := &codexupgraderuntime.Transaction{
		ID:                 a.nextBackendUpgradeIDLocked(backend),
		Backend:            backend,
		Install:            installCopy,
		Inspection:         preflight.Inspection,
		CurrentVersion:     preflight.CurrentVersion,
		BeforeVersion:      preflight.CurrentVersion,
		TargetVersion:      targetVersion,
		Strategy:           string(preflight.Inspection.Strategy),
		InitiatorSurface:   strings.TrimSpace(req.SurfaceSessionID),
		InitiatorUserID:    strings.TrimSpace(req.ActorUserID),
		KillExternal:       req.KillExternal,
		ExternalTargets:    extTargets,
		RestartInstanceIDs: a.affectedRestartInstanceIDsLocked(backend, managedSet),
		PausedSurfaceIDs:   map[string]bool{},
		Stage:              codexupgraderuntime.TxStagePending,
		Message:            fmt.Sprintf("准备升级 %s...", displayName),
		StartedAt:          time.Now().UTC(),
		Cancel:             runCancel,
		Done:               doneCh,
	}
	a.pauseBackendUpgradeSurfacesLocked(tx)
	a.codexUpgradeRuntime.Active = tx
	a.mu.Unlock()

	// Final non-a.mu Team busy recheck after committing Active so no new team launch can sneak in (TOCTOU closed).
	_, lateBlocked, _ := a.collectTeamBusyReasons(backend)
	if len(lateBlocked) > 0 {
		runCancel()
		close(doneCh)
		a.mu.Lock()
		if a.codexUpgradeRuntime.Active == tx {
			resumeEvents := a.finishBackendUpgradeLocked(tx)
			if len(resumeEvents) != 0 {
				a.queueDaemonAsyncUIEventsLocked(resumeEvents)
			}
		}
		a.mu.Unlock()
		a.runQueuedDaemonAsyncResults()
		if tr := a.activeTeamRuntime(); tr != nil && tr.Coordinator != nil {
			tr.Coordinator.Wake()
		}
		return codexupgraderuntime.TransactionSnapshot{}, fmt.Errorf("%w: %s", ErrBackendUpgradeBusy, strings.Join(lateBlocked, "；"))
	}

	a.mu.Lock()
	snap := tx.Snapshot(nil)
	a.mu.Unlock()

	go a.runBackendUpgrade(runCtx, tx, managedTargets, req)
	return snap, nil
}

func (a *App) runBackendUpgrade(ctx context.Context, tx *codexupgraderuntime.Transaction, managedTargets []managedHeadlessStopTarget, req backendUpgradeStartRequest) {
	if tx != nil && tx.Done != nil {
		defer close(tx.Done)
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), codexUpgradeInstallTimeout)
		defer cancel()
	} else if tx != nil && tx.Cancel != nil {
		defer tx.Cancel()
	}

	displayName := backendupgrade.DisplayName(tx.Backend)
	publishStage := func(stage codexupgraderuntime.TransactionStage, msg string) {
		a.mu.Lock()
		if a.codexUpgradeRuntime.Active == tx {
			tx.Stage = stage
			tx.Message = msg
		}
		snap := tx.Snapshot(nil)
		a.mu.Unlock()
		if req.OnStageChange != nil {
			req.OnStageChange(snap)
		}
	}

	var (
		runErr    error
		runResult backendupgrade.RunResult
		finalSnap codexupgraderuntime.TransactionSnapshot
	)
	defer func() {
		if r := recover(); r != nil {
			runErr = fmt.Errorf("upgrade panicked: %v", r)
		}
		finishedAt := time.Now().UTC()
		a.mu.Lock()
		tx.OutputTail = strings.TrimSpace(runResult.OutputTail)
		if runErr != nil {
			tx.AfterVersion = ""
			tx.Changed = false
			tx.Stage = codexupgraderuntime.TxStageFailed
			tx.Error = runErr.Error()
			tx.Message = fmt.Sprintf("%s 升级失败：%v", displayName, runErr)
		} else {
			tx.AfterVersion = strings.TrimSpace(runResult.AfterVersion)
			tx.Changed = runResult.Changed || (tx.AfterVersion != "" && tx.AfterVersion != tx.BeforeVersion)
			tx.Stage = codexupgraderuntime.TxStageSucceeded
			tx.Error = ""
			tx.Message = fmt.Sprintf("%s 升级完成。", displayName)
		}
		finalSnap = tx.Snapshot(&finishedAt)
		a.codexUpgradeRuntime.Last = &finalSnap

		events := a.finishBackendUpgradeLocked(tx)
		if !a.shuttingDown {
			a.ensureMinIdleManagedHeadlessLocked(finishedAt)
			recoveryEvents := a.runSurfaceRecoveryPipelineLocked(context.Background(), finishedAt, surfaceRecoveryPipelineOptions{
				RunHeadlessRecovery:       true,
				SyncAllSurfaceResumeState: true,
			})
			events = append(events, recoveryEvents...)
		}
		if len(events) != 0 {
			a.queueDaemonAsyncUIEventsLocked(events)
		}
		a.mu.Unlock()
		a.runQueuedDaemonAsyncResults()
		if tr := a.activeTeamRuntime(); tr != nil && tr.Coordinator != nil {
			tr.Coordinator.Wake()
		}

		if req.OnComplete != nil {
			req.OnComplete(finalSnap, runErr)
		}
	}()

	a.mu.Lock()
	pausedCopy := make(map[string]bool, len(tx.PausedSurfaceIDs))
	for k, v := range tx.PausedSurfaceIDs {
		pausedCopy[k] = v
	}
	legacyInstall := a.codexUpgradeRuntime.Install
	legacyInspect := a.codexUpgradeRuntime.Inspect
	overrideRun := a.codexUpgradeRuntime.RunBackendUpgrade
	termFn := a.codexUpgradeRuntime.TerminateProcess
	a.mu.Unlock()

	if termFn == nil {
		termFn = relayruntime.TerminateVerifiedProcess
	}

	// Step 1: Stop idle warm team slots & managed headless instances BEFORE upgrade.
	publishStage(codexupgraderuntime.TxStageStoppingIdle, fmt.Sprintf("正在停止空闲的 %s 托管实例与 AI Team 预热槽...", displayName))
	stoppedTeam := 0
	if tr := a.activeTeamRuntime(); tr != nil && tr.Carrier != nil {
		stoppedTeam = tr.Carrier.StopIdleSlotsForBackend(tx.Backend, 2*time.Second)
	}
	stoppedManaged := a.stopManagedHeadlessTargets(managedTargets, pausedCopy)
	a.mu.Lock()
	tx.StoppedTeamCount = stoppedTeam
	tx.StoppedManagedCount = stoppedManaged
	a.mu.Unlock()

	// Step 2: Terminate confirmed same-user external processes (if approved by user).
	if err := ctx.Err(); err != nil {
		runErr = err
		return
	}
	killedExt := 0
	if tx.KillExternal && len(tx.ExternalTargets) > 0 {
		publishStage(codexupgraderuntime.TxStageKillingExt, fmt.Sprintf("正在结束已确认的外部 %s 进程...", displayName))
		for _, target := range tx.ExternalTargets {
			if err := ctx.Err(); err != nil {
				runErr = err
				return
			}
			if err := termFn(target, 2*time.Second); err != nil {
				if errors.Is(err, relayruntime.ErrProcessPIDReused) {
					log.Printf("backend upgrade skipped pid=%d due to PID reuse (%s): %v", target.PID, tx.Backend, err)
					continue
				}
				runErr = fmt.Errorf("结束外部进程 pid=%d 失败：%w", target.PID, err)
				return
			}
			killedExt++
		}
		a.mu.Lock()
		tx.KilledExternalCount = killedExt
		a.mu.Unlock()
	}

	// Step 3: Run CLI upgrade command & re-inspect.
	if err := ctx.Err(); err != nil {
		runErr = err
		return
	}
	publishStage(codexupgraderuntime.TxStageUpgrading, fmt.Sprintf("正在执行 %s 升级...", displayName))
	freshEnv := a.effectiveHeadlessBaseEnv()
	configuredBinary, _ := a.loadConfiguredBackendBinary(tx.Backend)
	switch {
	case tx.Backend == agentproto.BackendCodex && legacyInstall != nil:
		if err := legacyInstall(ctx, tx.Install, tx.TargetVersion); err != nil {
			runErr = err
		} else {
			var verified backendupgrade.Inspection
			var vErr error
			if legacyInspect != nil {
				inst, err := legacyInspect(ctx, codexupgrade.InspectOptions{
					ConfiguredBinary: tx.Install.ConfiguredBinary,
					NPMCommand:       tx.Install.NPMCommand,
					Env:              freshEnv,
				})
				if err != nil {
					vErr = err
				} else {
					verified = codexInstallationToBackendInspection(inst)
				}
			} else {
				verified = backendupgrade.Inspect(ctx, backendupgrade.InspectOptions{
					Backend:          agentproto.BackendCodex,
					ConfiguredBinary: tx.Install.ConfiguredBinary,
					NPMCommand:       tx.Install.NPMCommand,
					Env:              freshEnv,
				})
			}
			if vErr != nil {
				runErr = fmt.Errorf("verify codex installation after upgrade: %w", vErr)
			} else if !verified.Upgradeable {
				runErr = fmt.Errorf("codex upgrade finished but runtime binary is no longer upgradeable")
			} else if tx.TargetVersion != "" && verified.CurrentVersion != tx.TargetVersion {
				runErr = fmt.Errorf("codex upgrade finished with version %s, want %s", xutil.FirstNonEmpty(verified.CurrentVersion, "unknown"), tx.TargetVersion)
			} else {
				runResult.BeforeVersion = tx.BeforeVersion
				runResult.AfterVersion = verified.CurrentVersion
				runResult.Changed = verified.CurrentVersion != "" && verified.CurrentVersion != tx.BeforeVersion
			}
		}
	case overrideRun != nil:
		runResult, runErr = overrideRun(ctx, tx.Inspection, tx.TargetVersion, freshEnv, configuredBinary)
	default:
		runResult, runErr = backendupgrade.RunUpgrade(ctx, tx.Inspection, tx.TargetVersion, freshEnv, configuredBinary)
	}
	if runErr != nil {
		return
	}

	// Step 4: Refresh runtime shell PATH cache and restart remaining synthetic instances with a fresh budget.
	verifyCtx, verifyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer verifyCancel()
	a.refreshRuntimeEnvironmentState()
	if after := strings.TrimSpace(runResult.AfterVersion); after == "" {
		if recheck, err := a.inspectBackendForUpgrade(verifyCtx, tx.Backend, false); err == nil {
			runResult.AfterVersion = recheck.CurrentVersion
		}
	}
	if err := ctx.Err(); err != nil {
		runErr = err
		return
	}
	if len(tx.RestartInstanceIDs) > 0 {
		publishStage(codexupgraderuntime.TxStageRestarting, fmt.Sprintf("正在重启关联 %s 实例...", displayName))
		for _, instanceID := range tx.RestartInstanceIDs {
			restartCtx, restartCancel := context.WithTimeout(verifyCtx, childRestartOutcomeTimeout)
			err := a.restartRelayChildCodexAndWait(restartCtx, instanceID)
			restartCancel()
			if err != nil {
				runErr = fmt.Errorf("restart child %s for %s: %w", tx.Backend, instanceID, err)
				return
			}
		}
	}
}

func (a *App) finishBackendUpgradeLocked(tx *codexupgraderuntime.Transaction) []eventcontract.Event {
	return a.finishStandaloneCodexUpgradeLocked(tx)
}

func (a *App) pauseBackendUpgradeSurfacesLocked(tx *codexupgraderuntime.Transaction) {
	if tx == nil {
		return
	}
	backend := normalizeDaemonBackend(tx.Backend)
	for _, surface := range a.service.Surfaces() {
		if surface == nil {
			continue
		}
		surfaceID := strings.TrimSpace(surface.SurfaceSessionID)
		if surfaceID == "" || surfaceID == tx.InitiatorSurface || !a.backendUpgradeAffectsSurfaceLocked(backend, surface) {
			continue
		}
		a.service.PauseSurfaceDispatch(surfaceID)
		tx.PausedSurfaceIDs[surfaceID] = true
	}
}

func (a *App) nextBackendUpgradeIDLocked(backend agentproto.Backend) string {
	a.codexUpgradeRuntime.NextSeq++
	prefix := strings.TrimSpace(string(normalizeDaemonBackend(backend)))
	if prefix == "" || prefix == string(agentproto.BackendCodex) {
		return fmt.Sprintf("codex-upgrade-%d", a.codexUpgradeRuntime.NextSeq)
	}
	return fmt.Sprintf("%s-upgrade-%d", prefix, a.codexUpgradeRuntime.NextSeq)
}

func (a *App) affectedRestartInstanceIDsLocked(backend agentproto.Backend, stoppedManaged map[string]bool) []string {
	backend = normalizeDaemonBackend(backend)
	instances := a.service.Instances()
	values := make([]string, 0, len(instances))
	for _, inst := range instances {
		if inst == nil || !inst.Online || inst.PID > 0 || stoppedManaged[inst.InstanceID] {
			continue
		}
		if !backendUpgradeAffectsInstance(backend, inst) {
			continue
		}
		values = append(values, inst.InstanceID)
	}
	sort.Strings(values)
	return values
}

func (a *App) backendUpgradeStatusSnapshot() (active *codexupgraderuntime.TransactionSnapshot, last *codexupgraderuntime.TransactionSnapshot) {
	if a == nil {
		return nil, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.codexUpgradeRuntime.Active != nil {
		snap := a.codexUpgradeRuntime.Active.Snapshot(nil)
		active = &snap
	}
	if a.codexUpgradeRuntime.Last != nil {
		snap := *a.codexUpgradeRuntime.Last
		last = &snap
	}
	return active, last
}

func (a *App) backendUpgradeVisibleLocked(backend agentproto.Backend) bool {
	ins, err := a.inspectBackendForUpgradeLocked(context.Background(), backend, false)
	return err == nil && ins.Upgradeable
}

func toExternalProcessInfos(procs []relayruntime.HostProcess) []codexupgraderuntime.ExternalProcessInfo {
	if len(procs) == 0 {
		return nil
	}
	out := make([]codexupgraderuntime.ExternalProcessInfo, 0, len(procs))
	for _, proc := range procs {
		out = append(out, codexupgraderuntime.ExternalProcessInfo{
			PID:       proc.PID,
			PPID:      proc.PPID,
			StartTime: proc.StartTime,
			ExePath:   proc.ExePath,
			RealExe:   proc.RealExe,
			CmdLine:   proc.CmdLine,
			CWD:       proc.CWD,
		})
	}
	return out
}

func describeBusyReasonHuman(reason codexUpgradeBusyReason) string {
	target := strings.TrimSpace(reason.InstanceID)
	if target == "" {
		target = strings.TrimSpace(reason.SurfaceID)
	}
	var action string
	switch reason.Reason {
	case "active_turn":
		action = "正在执行对话任务"
	case "pending_remote_dispatch":
		action = "正在派发远端请求"
	case "surface_abandoning":
		action = "正在终止对话"
	case "pending_headless":
		action = "正在启动托管进程"
	case "active_queue_item", "queued_inputs":
		action = "仍有排队消息待处理"
	case "request_capture":
		action = "正在等待输入补充"
	case "pending_requests":
		action = "仍有待确认请求未处理"
	case "pending_compact":
		action = "正在压缩上下文"
	case "review_session":
		action = "正在进行代码审查"
	case "auto_continue":
		action = "自动续跑正在处理中"
	case "auto_whip":
		action = "AutoWhip 调度正在处理中"
	case "prompt_suggestion":
		action = "建议提示仍在等待执行"
	case "goal_interlock":
		action = "Goal 互锁事务正在进行"
	case "thread_history_read":
		action = "正在读取会话历史"
	case "mcp_oauth_login":
		action = "正在进行 MCP OAuth 登录"
	case "headless_starting":
		action = "托管实例正在启动中"
	case "codex_probe_in_flight":
		action = "正在探测 Codex 运行时状态"
	default:
		action = xutil.FirstNonEmpty(strings.TrimSpace(reason.Reason), "正在忙碌中")
	}
	if target != "" {
		return fmt.Sprintf("会话 %s %s", target, action)
	}
	return action
}

func dedupeNonEmptyStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

func formatExternalProcessPreviewLines(procs []codexupgraderuntime.ExternalProcessInfo, limit int) []string {
	if len(procs) == 0 {
		return nil
	}
	if limit <= 0 || limit > len(procs) {
		limit = len(procs)
	}
	lines := make([]string, 0, limit+1)
	for i := 0; i < limit; i++ {
		p := procs[i]
		parts := []string{fmt.Sprintf("PID %d", p.PID)}
		if cwd := strings.TrimSpace(p.CWD); cwd != "" {
			parts = append(parts, cwd)
		}
		if cmd := strings.TrimSpace(p.CmdLine); cmd != "" {
			parts = append(parts, cmd)
		}
		lines = append(lines, "• "+strings.Join(parts, " · "))
	}
	if len(procs) > limit {
		lines = append(lines, fmt.Sprintf("• 另有 %d 个外部进程（可在管理页查看完整列表）", len(procs)-limit))
	}
	return lines
}

var _ = state.IsVSCodeOrDefaultSource
