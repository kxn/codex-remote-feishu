package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

const (
	defaultBackendDriftCheckInterval   = 60 * time.Second
	defaultBackendDriftRecycleCooldown = 60 * time.Second
	defaultBackendDriftAttemptTTL      = 5 * time.Minute
)

type recycleAttemptRecord struct {
	Fingerprint string
	AttemptedAt time.Time
}

type backendDriftRuntimeState struct {
	CheckInterval      time.Duration
	LastCheckedAt      time.Time
	CheckInFlight      bool
	Expected           map[agentproto.Backend]config.BinaryFingerprint
	LastRecycleAttempt map[string]recycleAttemptRecord
}

func newBackendDriftRuntimeState(startedAt time.Time) backendDriftRuntimeState {
	return backendDriftRuntimeState{
		CheckInterval:      defaultBackendDriftCheckInterval,
		LastCheckedAt:      startedAt,
		Expected:           map[agentproto.Backend]config.BinaryFingerprint{},
		LastRecycleAttempt: map[string]recycleAttemptRecord{},
	}
}

type backendReloadStats struct {
	ReloadedManagedCount int `json:"reloadedManagedCount"`
	ReloadedTeamCount    int `json:"reloadedTeamCount"`
	DeferredBusyCount    int `json:"deferredBusyCount"`
}

type runtimeRequirementsReloadResponse struct {
	Reload backendReloadStats          `json:"reload"`
	Detect runtimeRequirementsResponse `json:"detect"`
}

func allLocalHarnessBackends() []agentproto.Backend {
	return []agentproto.Backend{
		agentproto.BackendCodex,
		agentproto.BackendClaude,
		agentproto.BackendOpenCode,
		agentproto.BackendAntigravity,
		agentproto.BackendDeepSeek,
	}
}

func resolveCurrentBackendFingerprint(loaded config.LoadedAppConfig, baseEnv []string, backend agentproto.Backend) (config.ResolvedBackendBinary, config.BinaryFingerprint, error) {
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	target := normalizeDaemonBackend(backend)
	var (
		resolved config.ResolvedBackendBinary
		err      error
	)
	switch target {
	case agentproto.BackendCodex:
		codexRealBinary, _ := resolvedCodexRealBinarySettingWithEnv(loaded, baseEnv)
		resolved, err = wrapper.ResolveNormalCodexBinaryPreviewWithEnv(baseEnv, codexRealBinary)
	case agentproto.BackendClaude:
		resolved, err = resolveClaudeForRequirements(baseEnv, strings.TrimSpace(loaded.Config.Claude.BinaryPath))
	case agentproto.BackendOpenCode:
		resolved, err = resolveOpenCodeForRequirements(baseEnv, strings.TrimSpace(loaded.Config.OpenCode.BinaryPath))
	case agentproto.BackendAntigravity:
		resolved, err = resolveAntigravityForRequirements(baseEnv, strings.TrimSpace(loaded.Config.Antigravity.BinaryPath))
	case agentproto.BackendDeepSeek:
		resolved, err = resolveDeepSeekForRequirements(baseEnv, strings.TrimSpace(loaded.Config.DeepSeek.BinaryPath))
	default:
		return config.ResolvedBackendBinary{}, config.BinaryFingerprint{}, errors.New("unsupported backend")
	}
	if err != nil || strings.TrimSpace(resolved.Path) == "" {
		return resolved, config.BinaryFingerprint{}, err
	}
	return resolved, config.ComputeBinaryFingerprint(resolved), nil
}

func (a *App) currentBackendExpectedFingerprint(backend agentproto.Backend) string {
	if a == nil {
		return ""
	}
	target := normalizeDaemonBackend(backend)
	a.mu.Lock()
	if fp, ok := a.backendDriftRuntime.Expected[target]; ok {
		if key := fp.Key(); key != "" {
			a.mu.Unlock()
			return key
		}
	}
	a.mu.Unlock()

	loaded := a.loadAdminConfigOrDefault()
	baseEnv := a.effectiveHeadlessBaseEnv()
	_, fp, err := resolveCurrentBackendFingerprint(loaded, baseEnv, target)
	if err != nil {
		return ""
	}
	key := fp.Key()
	if key == "" {
		return ""
	}
	a.mu.Lock()
	if a.backendDriftRuntime.Expected == nil {
		a.backendDriftRuntime.Expected = map[agentproto.Backend]config.BinaryFingerprint{}
	}
	a.backendDriftRuntime.Expected[target] = fp
	a.mu.Unlock()
	return key
}

func (a *App) refreshExpectedBackendFingerprints(targetBackend agentproto.Backend) map[agentproto.Backend]config.BinaryFingerprint {
	if a == nil {
		return nil
	}
	loaded := a.loadAdminConfigOrDefault()
	baseEnv := a.effectiveHeadlessBaseEnv()

	backends := allLocalHarnessBackends()
	if targetBackend != "" {
		backends = []agentproto.Backend{normalizeDaemonBackend(targetBackend)}
	}
	probed := make(map[agentproto.Backend]config.BinaryFingerprint, len(backends))
	for _, b := range backends {
		_, fp, err := resolveCurrentBackendFingerprint(loaded, baseEnv, b)
		if err != nil || fp.Key() == "" {
			probed[b] = config.BinaryFingerprint{}
			continue
		}
		probed[b] = fp
	}

	a.mu.Lock()
	if a.backendDriftRuntime.Expected == nil {
		a.backendDriftRuntime.Expected = map[agentproto.Backend]config.BinaryFingerprint{}
	}
	for b, fp := range probed {
		if fp.Key() == "" {
			delete(a.backendDriftRuntime.Expected, b)
			continue
		}
		a.backendDriftRuntime.Expected[b] = fp
	}
	snapshot := make(map[agentproto.Backend]config.BinaryFingerprint, len(backends))
	for _, b := range backends {
		if fp, ok := a.backendDriftRuntime.Expected[b]; ok && fp.Key() != "" {
			snapshot[b] = fp
		}
	}
	a.mu.Unlock()
	return snapshot
}

func (a *App) maybeScheduleBackendDriftCheckLocked(now time.Time) {
	if a == nil || a.shuttingDown || a.backendDriftRuntime.CheckInFlight {
		return
	}
	interval := a.backendDriftRuntime.CheckInterval
	if interval <= 0 {
		interval = defaultBackendDriftCheckInterval
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !a.backendDriftRuntime.LastCheckedAt.IsZero() && now.Sub(a.backendDriftRuntime.LastCheckedAt) < interval {
		return
	}
	a.backendDriftRuntime.CheckInFlight = true
	a.backendDriftRuntime.LastCheckedAt = now
	go a.runBackendDriftCheck(now)
}

func (a *App) runBackendDriftCheck(now time.Time) {
	if a == nil {
		return
	}
	defer func() {
		a.mu.Lock()
		a.backendDriftRuntime.CheckInFlight = false
		a.mu.Unlock()
	}()

	a.mu.Lock()
	shuttingDown := a.shuttingDown
	a.mu.Unlock()
	if shuttingDown {
		return
	}
	if a.dynamicShellEnvEnabled() {
		config.InvalidateUserShellEnvCache()
	}

	expected := a.refreshExpectedBackendFingerprints("")

	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return
	}
	targets, _ := a.collectStaleBackendRecycleTargetsLocked(now, "", false)
	a.mu.Unlock()

	a.executeBackendRecycle(now, targets, expected, "")
}

func (a *App) resolvedManagedProcessBackendLocked(instanceID string, proc *headlessruntime.Process, pendingByInstance map[string]agentproto.Backend) agentproto.Backend {
	if proc != nil {
		if parsed, ok := agentproto.ParseBackend(proc.Backend); ok {
			return parsed
		}
	}
	if a.service != nil {
		if inst := a.service.Instance(instanceID); inst != nil && inst.Backend != "" {
			return normalizeDaemonBackend(inst.Backend)
		}
	}
	if pendingByInstance != nil {
		if b, ok := pendingByInstance[instanceID]; ok {
			return b
		}
	}
	return agentproto.BackendCodex
}

func (a *App) collectStaleBackendRecycleTargetsLocked(now time.Time, targetBackend agentproto.Backend, ignoreCooldown bool) ([]managedHeadlessStopTarget, int) {
	if a == nil || len(a.managedHeadlessRuntime.Processes) == 0 {
		return nil, 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	for id, rec := range a.backendDriftRuntime.LastRecycleAttempt {
		if now.Sub(rec.AttemptedAt) > defaultBackendDriftAttemptTTL {
			delete(a.backendDriftRuntime.LastRecycleAttempt, id)
		}
	}

	pendingByInstance := make(map[string]agentproto.Backend)
	if a.service != nil {
		for _, surface := range a.service.Surfaces() {
			if surface != nil && surface.PendingHeadless != nil && strings.TrimSpace(surface.PendingHeadless.InstanceID) != "" {
				pendingByInstance[surface.PendingHeadless.InstanceID] = normalizeDaemonBackend(surface.Backend)
			}
		}
	}

	busyIDs := a.collectBusyInstanceIDsLocked()
	instanceIDs := make([]string, 0, len(a.managedHeadlessRuntime.Processes))
	for instanceID := range a.managedHeadlessRuntime.Processes {
		instanceIDs = append(instanceIDs, instanceID)
	}
	sort.Strings(instanceIDs)

	var (
		targets           []managedHeadlessStopTarget
		deferredBusyCount int
	)
	for _, instanceID := range instanceIDs {
		proc := a.managedHeadlessRuntime.Processes[instanceID]
		if proc == nil || proc.PID <= 0 || a.isRemoteSession(instanceID) {
			continue
		}
		if proc.Status == headlessruntime.StatusStarting ||
			proc.Status == headlessruntime.StatusStopping ||
			proc.Status == headlessruntime.StatusOffline {
			continue
		}
		var inst *state.InstanceRecord
		if a.service != nil {
			inst = a.service.Instance(instanceID)
		}
		if inst != nil && (a.isRemoteNodeIDValue(inst.NodeID) || state.IsVSCodeOrDefaultSource(inst.Source)) {
			continue
		}
		procBackend := a.resolvedManagedProcessBackendLocked(instanceID, proc, pendingByInstance)
		if targetBackend != "" && procBackend != normalizeDaemonBackend(targetBackend) {
			continue
		}

		expectedKey := a.backendDriftRuntime.Expected[procBackend].Key()
		actualKey := strings.TrimSpace(proc.BackendBinaryFingerprint)
		if actualKey == "" && inst != nil {
			actualKey = strings.TrimSpace(inst.BackendBinaryFingerprint)
		}
		if actualKey == "" || expectedKey == "" || actualKey == expectedKey {
			continue
		}

		isIdle := proc.Status == headlessruntime.StatusIdle ||
			(!busyIDs[instanceID] && a.managedInstanceIdleForRecycleLocked(instanceID))
		if !isIdle {
			deferredBusyCount++
			continue
		}
		if !ignoreCooldown {
			if prev, ok := a.backendDriftRuntime.LastRecycleAttempt[instanceID]; ok &&
				prev.Fingerprint == expectedKey &&
				now.Sub(prev.AttemptedAt) < defaultBackendDriftRecycleCooldown {
				continue
			}
		}
		if a.backendDriftRuntime.LastRecycleAttempt == nil {
			a.backendDriftRuntime.LastRecycleAttempt = map[string]recycleAttemptRecord{}
		}
		a.backendDriftRuntime.LastRecycleAttempt[instanceID] = recycleAttemptRecord{
			Fingerprint: expectedKey,
			AttemptedAt: now,
		}
		targets = append(targets, managedHeadlessStopTarget{
			InstanceID: instanceID,
			PID:        proc.PID,
		})
	}
	return targets, deferredBusyCount
}

func (a *App) executeBackendRecycle(now time.Time, targets []managedHeadlessStopTarget, expected map[agentproto.Backend]config.BinaryFingerprint, stopAllIdleTeamFor agentproto.Backend) backendReloadStats {
	if a == nil {
		return backendReloadStats{}
	}
	var stats backendReloadStats
	stats.ReloadedManagedCount = a.stopManagedHeadlessTargets(targets, nil)

	if tr := a.activeTeamRuntime(); tr != nil && tr.Carrier != nil {
		if stopAllIdleTeamFor != "" {
			stats.ReloadedTeamCount = tr.Carrier.StopIdleSlotsForBackend(stopAllIdleTeamFor, 2*time.Second)
		} else if len(expected) > 0 {
			expectedKeys := make(map[agentproto.Backend]string, len(expected))
			for b, fp := range expected {
				if key := fp.Key(); key != "" {
					expectedKeys[b] = key
				}
			}
			if len(expectedKeys) > 0 {
				stats.ReloadedTeamCount = tr.Carrier.StopStaleIdleSlots(expectedKeys, 2*time.Second)
			}
		}
	}

	if stats.ReloadedManagedCount > 0 || stats.ReloadedTeamCount > 0 {
		if now.IsZero() {
			now = time.Now().UTC()
		}
		a.mu.Lock()
		if !a.shuttingDown {
			a.ensureMinIdleManagedHeadlessLocked(now)
			events := a.runSurfaceRecoveryPipelineLocked(context.Background(), now, surfaceRecoveryPipelineOptions{
				RunHeadlessRecovery:       true,
				HandleEvents:              false,
				SyncAllSurfaceResumeState: true,
			})
			a.enqueueDaemonAsyncResultLocked(daemonAsyncUIEvents(events))
		}
		a.mu.Unlock()
	}
	return stats
}

func (a *App) reloadBackendRuntimes(targetBackend agentproto.Backend) (runtimeRequirementsResponse, backendReloadStats, error) {
	if a == nil {
		return runtimeRequirementsResponse{}, backendReloadStats{}, errors.New("daemon app is nil")
	}
	a.refreshRuntimeEnvironmentState()
	expected := a.refreshExpectedBackendFingerprints(targetBackend)

	now := time.Now().UTC()
	a.mu.Lock()
	targets, deferredBusyCount := a.collectStaleBackendRecycleTargetsLocked(now, targetBackend, true)
	a.mu.Unlock()

	stats := a.executeBackendRecycle(now, targets, expected, "")
	stats.DeferredBusyCount = deferredBusyCount

	detect, err := a.buildRuntimeRequirementsResponseWithOptions(true)
	if err != nil {
		return runtimeRequirementsResponse{}, stats, err
	}
	return detect, stats, nil
}

func backendUpdateHint(backend string) string {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case string(agentproto.BackendCodex):
		return "使用官方客户端自动更新、Homebrew 或 npm i -g @openai/codex 升级后，系统会自动识别新版本并轮换空闲实例。"
	case string(agentproto.BackendClaude):
		return "通过 Claude Code CLI 自带更新（claude update）或包管理器升级后，系统会在空闲时自动切换。"
	case string(agentproto.BackendOpenCode):
		return "通过包管理器升级 opencode 后，系统会在空闲时自动轮换实例。"
	case string(agentproto.BackendAntigravity):
		return "通过 Antigravity 官方安装包/更新通道升级 agy 后，系统会在空闲时自动切换。"
	case string(agentproto.BackendDeepSeek):
		return "更新 DeepSeek Harness（dsh）后，系统会在空闲时自动切换。"
	default:
		return "升级本机 CLI 后，系统会自动检测版本变化并在空闲时轮换实例。"
	}
}

func (a *App) enrichBackendRuntimeInfosWithDrift(infos []backendRuntimeInfo) {
	if a == nil || len(infos) == 0 {
		return
	}
	// Resolve any missing expected fingerprint outside a.mu.
	missing := make([]int, 0)
	a.mu.Lock()
	for i := range infos {
		if b, ok := normalizeRuntimeRequirementBackend(infos[i].Backend); ok {
			if fp, exists := a.backendDriftRuntime.Expected[b]; !exists || fp.Key() == "" {
				missing = append(missing, i)
			}
		}
	}
	a.mu.Unlock()

	computed := make(map[agentproto.Backend]config.BinaryFingerprint, len(missing))
	for _, idx := range missing {
		info := infos[idx]
		b, ok := normalizeRuntimeRequirementBackend(info.Backend)
		if !ok || strings.TrimSpace(info.ResolvedPath) == "" {
			continue
		}
		fp := config.ComputeBinaryFingerprint(config.ResolvedBackendBinary{
			Path:     strings.TrimSpace(info.ResolvedPath),
			RealPath: strings.TrimSpace(info.RealPath),
			Source:   config.BinaryResolveSource(strings.TrimSpace(info.Source)),
		})
		if fp.Key() != "" {
			computed[b] = fp
		}
	}

	type driftCounts struct {
		running   int
		staleIdle int
		staleBusy int
	}
	countsByBackend := make(map[agentproto.Backend]driftCounts, len(infos))

	a.mu.Lock()
	if len(computed) > 0 {
		if a.backendDriftRuntime.Expected == nil {
			a.backendDriftRuntime.Expected = map[agentproto.Backend]config.BinaryFingerprint{}
		}
		for b, fp := range computed {
			a.backendDriftRuntime.Expected[b] = fp
		}
	}
	pendingByInstance := make(map[string]agentproto.Backend)
	if a.service != nil {
		for _, surface := range a.service.Surfaces() {
			if surface != nil && surface.PendingHeadless != nil && strings.TrimSpace(surface.PendingHeadless.InstanceID) != "" {
				pendingByInstance[surface.PendingHeadless.InstanceID] = normalizeDaemonBackend(surface.Backend)
			}
		}
	}
	busyIDs := a.collectBusyInstanceIDsLocked()
	for instanceID, proc := range a.managedHeadlessRuntime.Processes {
		if proc == nil || proc.PID <= 0 || a.isRemoteSession(instanceID) {
			continue
		}
		if proc.Status == headlessruntime.StatusStopping || proc.Status == headlessruntime.StatusOffline {
			continue
		}
		var inst *state.InstanceRecord
		if a.service != nil {
			inst = a.service.Instance(instanceID)
		}
		if inst != nil && (a.isRemoteNodeIDValue(inst.NodeID) || state.IsVSCodeOrDefaultSource(inst.Source)) {
			continue
		}
		b := a.resolvedManagedProcessBackendLocked(instanceID, proc, pendingByInstance)
		c := countsByBackend[b]
		c.running++

		expectedKey := a.backendDriftRuntime.Expected[b].Key()
		actualKey := strings.TrimSpace(proc.BackendBinaryFingerprint)
		if actualKey == "" && inst != nil {
			actualKey = strings.TrimSpace(inst.BackendBinaryFingerprint)
		}
		if actualKey != "" && expectedKey != "" && actualKey != expectedKey {
			isIdle := proc.Status == headlessruntime.StatusIdle ||
				(proc.Status != headlessruntime.StatusStarting && !busyIDs[instanceID] && a.managedInstanceIdleForRecycleLocked(instanceID))
			if isIdle {
				c.staleIdle++
			} else {
				c.staleBusy++
			}
		}
		countsByBackend[b] = c
	}
	a.mu.Unlock()

	for i := range infos {
		b, ok := normalizeRuntimeRequirementBackend(infos[i].Backend)
		if !ok {
			continue
		}
		c := countsByBackend[b]
		infos[i].RunningManagedCount = c.running
		infos[i].StaleIdleCount = c.staleIdle
		infos[i].StaleBusyCount = c.staleBusy
	}
}

func (a *App) handleRuntimeRequirementsReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Backend string `json:"backend,omitempty"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "invalid_request",
				Message: "invalid JSON body",
				Details: err.Error(),
			})
			return
		}
	}
	var targetBackend agentproto.Backend
	if trimmed := strings.TrimSpace(req.Backend); trimmed != "" {
		parsed, ok := normalizeRuntimeRequirementBackend(trimmed)
		if !ok {
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "invalid_backend",
				Message: "unsupported backend",
				Details: req.Backend,
			})
			return
		}
		targetBackend = parsed
	}
	detect, stats, err := a.reloadBackendRuntimes(targetBackend)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "runtime_requirements_reload_failed",
			Message: "failed to reload runtime requirements",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, runtimeRequirementsReloadResponse{
		Reload: stats,
		Detect: detect,
	})
}
