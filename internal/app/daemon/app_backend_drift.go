package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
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
	ProbeGeneration    uint64
	Published          map[agentproto.Backend]uint64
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

func (a *App) beginBackendProbe() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.backendDriftRuntime.ProbeGeneration++
	return a.backendDriftRuntime.ProbeGeneration
}

// A slow version probe may finish after a config change. Publish per backend
// so refreshing one does not invalidate concurrent probes of other backends.
func (r *backendDriftRuntimeState) publish(b agentproto.Backend, fp config.BinaryFingerprint, generation uint64) {
	if r.Published[b] > generation {
		return
	}
	if r.Published == nil {
		r.Published = make(map[agentproto.Backend]uint64)
	}
	r.Published[b] = generation
	if fp.Key() == "" {
		delete(r.Expected, b)
		return
	}
	if r.Expected == nil {
		r.Expected = map[agentproto.Backend]config.BinaryFingerprint{}
	}
	r.Expected[b] = fp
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

	return a.refreshExpectedBackendFingerprints(target)[target].Key()
}

func (a *App) refreshExpectedBackendFingerprints(targetBackend agentproto.Backend) map[agentproto.Backend]config.BinaryFingerprint {
	if a == nil {
		return nil
	}
	generation := a.beginBackendProbe()
	loaded := a.loadAdminConfigOrDefault()
	baseEnv := a.effectiveHeadlessBaseEnv()

	specs := resolveBackendRuntimeSpecs(loaded, baseEnv, targetBackend)
	probed := make(map[agentproto.Backend]config.BinaryFingerprint, len(specs))
	for b, spec := range specs {
		probed[b] = spec.fingerprint()
	}

	a.mu.Lock()
	for b, fp := range probed {
		a.backendDriftRuntime.publish(b, fp, generation)
	}
	snapshot := make(map[agentproto.Backend]config.BinaryFingerprint, len(probed))
	for b := range probed {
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
	a.backendMaintenance.Add(1)
	go func() {
		defer a.backendMaintenance.Done()
		a.runBackendDriftCheck(now)
	}()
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

	a.refreshExpectedBackendFingerprints("")
	a.recycleStaleBackends(now, "", false)
}

func (a *App) recycleStaleBackends(now time.Time, backend agentproto.Backend, manual bool) backendReloadStats {
	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return backendReloadStats{}
	}
	targets, deferred := a.collectStaleBackendRecycleTargetsLocked(now, backend, manual)
	stops := a.reserveManagedStopsLocked(targets, recycleIdle)
	stopped, _ := a.runManagedStopsLocked(stops)
	keys := make(map[agentproto.Backend]string)
	for b, fp := range a.backendDriftRuntime.Expected {
		if (backend == "" || b == backend) && fp.Key() != "" {
			keys[b] = fp.Key()
		}
	}
	a.mu.Unlock()
	stats := backendReloadStats{ReloadedManagedCount: stopped, DeferredBusyCount: deferred}
	if tr := a.activeTeamRuntime(); tr != nil && tr.Carrier != nil && len(keys) > 0 {
		stats.ReloadedTeamCount = tr.Carrier.StopStaleIdleSlots(keys, 2*time.Second)
	}
	if stats.ReloadedManagedCount > 0 || stats.ReloadedTeamCount > 0 {
		a.mu.Lock()
		if !a.shuttingDown {
			a.ensureMinIdleManagedHeadlessLocked(now)
			events := a.runSurfaceRecoveryPipelineLocked(context.Background(), now, surfaceRecoveryPipelineOptions{RunHeadlessRecovery: true, SyncAllSurfaceResumeState: true})
			a.enqueueDaemonAsyncResultLocked(daemonAsyncUIEvents(events))
		}
		a.mu.Unlock()
	}
	return stats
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

	var targets []managedHeadlessStopTarget
	deferredBusyCount := 0
	for _, item := range a.managedDriftLocked(a.backendDriftRuntime.Expected) {
		if !item.stale || (targetBackend != "" && item.backend != targetBackend) {
			continue
		}
		if item.busy {
			deferredBusyCount++
			continue
		}
		instanceID, expectedKey := item.target.InstanceID, item.expected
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
		targets = append(targets, item.target)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].InstanceID < targets[j].InstanceID })
	return targets, deferredBusyCount
}

func (a *App) reloadBackendRuntimes(targetBackend agentproto.Backend) (runtimeRequirementsResponse, backendReloadStats, error) {
	if a == nil {
		return runtimeRequirementsResponse{}, backendReloadStats{}, errors.New("daemon app is nil")
	}
	a.refreshRuntimeEnvironmentState()
	a.refreshExpectedBackendFingerprints(targetBackend)
	stats := a.recycleStaleBackends(time.Now().UTC(), targetBackend, true)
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

type managedDrift struct {
	target      managedHeadlessStopTarget
	backend     agentproto.Backend
	expected    string
	stale, busy bool
}

// Both the admin projection and the recycler classify the same set of
// processes. A cached idle status never overrides a live turn or request.
func (a *App) managedDriftLocked(expected map[agentproto.Backend]config.BinaryFingerprint) []managedDrift {
	var items []managedDrift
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
		want := expected[b].Key()
		actual := strings.TrimSpace(proc.BackendBinaryFingerprint)
		if actual == "" && inst != nil {
			actual = strings.TrimSpace(inst.BackendBinaryFingerprint)
		}
		items = append(items, managedDrift{
			target: managedHeadlessStopTarget{InstanceID: instanceID, PID: proc.PID}, backend: b, expected: want,
			stale: actual != "" && want != "" && actual != want,
			busy:  proc.Status == headlessruntime.StatusStarting || busyIDs[instanceID],
		})
	}
	return items
}

func (a *App) enrichBackendRuntimeInfosWithDrift(infos []backendRuntimeInfo, generation uint64) {
	expected := make(map[agentproto.Backend]config.BinaryFingerprint, len(infos))
	index := make(map[agentproto.Backend]*backendRuntimeInfo, len(infos))
	for i := range infos {
		if b, ok := normalizeRuntimeRequirementBackend(infos[i].Backend); ok {
			expected[b] = infos[i].fingerprint
			index[b] = &infos[i]
		}
	}
	a.mu.Lock()
	for b, fp := range expected {
		a.backendDriftRuntime.publish(b, fp, generation)
	}
	items := a.managedDriftLocked(expected)
	a.mu.Unlock()
	for _, item := range items {
		info := index[item.backend]
		if info == nil {
			continue
		}
		info.RunningManagedCount++
		if item.stale {
			if item.busy {
				info.StaleBusyCount++
			} else {
				info.StaleIdleCount++
			}
		}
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
