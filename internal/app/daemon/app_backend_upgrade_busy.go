package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	codexupgraderuntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/codexupgraderuntime"
	headlessruntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

var (
	ErrBackendUpgradeActive                = errors.New("backend upgrade already running")
	ErrBackendUpgradeBusy                  = errors.New("backend has active sessions or team runs")
	ErrBackendUpgradeVersionMismatch       = errors.New("backend upgrade version changed; please refresh")
	ErrBackendUpgradeInvalidExternalTarget = errors.New("unauthorized external process target")
	ErrBackendUpgradeUnsupported           = errors.New("backend upgrade unsupported")
)

const upgradeVisibilityCacheTTL = 60 * time.Second

func (a *App) collectBackendUpgradeBusyReasons(backend agentproto.Backend) []string {
	if a == nil {
		return nil
	}
	backend = normalizeDaemonBackend(backend)
	_, blocked, _ := a.collectTeamBusyReasons(backend)
	a.mu.Lock()
	daemonReasons := a.backendUpgradeBusyReasonsLocked(backend, "")
	a.mu.Unlock()
	if len(daemonReasons) > 0 {
		blocked = append(blocked, formatCodexUpgradeBusyReasons(daemonReasons))
	}
	return blocked
}

func (a *App) collectTeamBusyReasons(backend agentproto.Backend) (busyReasons []codexUpgradeBusyReason, blocked []string, idleCount int) {
	tr := a.activeTeamRuntime()
	if tr == nil {
		return nil, nil, 0
	}
	if tr.Carrier != nil {
		busyTeam, idleTeam := tr.Carrier.InspectBackendSlots(backend)
		idleCount = len(idleTeam)
		for _, slot := range busyTeam {
			busyReasons = append(busyReasons, codexUpgradeBusyReason{
				InstanceID: slot.InstanceID,
				Reason:     "team_slot_active",
			})
			blocked = append(blocked, fmt.Sprintf("AI Team 角色 %s 正在运行中", xutil.FirstNonEmpty(strings.TrimSpace(slot.RoleID), strings.TrimSpace(slot.InstanceID))))
		}
	}
	if tr.Coordinator != nil && tr.Coordinator.HasActiveRunsForBackend(backend) {
		busyReasons = append(busyReasons, codexUpgradeBusyReason{Reason: "team_coordinator_active"})
		blocked = append(blocked, fmt.Sprintf("AI Team 调度器仍有 %s 运行中任务", backendupgrade.DisplayName(backend)))
	}
	if tr.RoleDM != nil && tr.RoleDM.HasActiveRunsForBackend(backend) {
		busyReasons = append(busyReasons, codexUpgradeBusyReason{Reason: "team_role_dm_active"})
		blocked = append(blocked, fmt.Sprintf("AI Team 角色私聊仍有 %s 任务在执行中", backendupgrade.DisplayName(backend)))
	}
	return busyReasons, blocked, idleCount
}

func (a *App) backendUpgradeBusyReasonsLocked(backend agentproto.Backend, _ string) []codexUpgradeBusyReason {
	backend = normalizeDaemonBackend(backend)
	var reasons []codexUpgradeBusyReason

	for _, inst := range a.service.Instances() {
		if inst == nil || !inst.Online || !backendUpgradeAffectsInstance(backend, inst) {
			continue
		}
		if strings.TrimSpace(inst.ActiveTurnID) != "" {
			reasons = append(reasons, codexUpgradeBusyReason{
				InstanceID: inst.InstanceID,
				Reason:     "active_turn",
			})
		}
	}
	for _, pending := range a.service.PendingRemoteTurns() {
		if !a.backendUpgradeAffectsInstanceIDLocked(backend, pending.InstanceID) {
			continue
		}
		reasons = append(reasons, codexUpgradeBusyReason{
			InstanceID: pending.InstanceID,
			SurfaceID:  pending.SurfaceSessionID,
			Reason:     "pending_remote_dispatch",
		})
	}
	for _, lease := range a.service.GoalInterlockLeases() {
		if lease.Phase == orchestrator.GoalInterlockNone || !a.backendUpgradeAffectsInstanceIDLocked(backend, lease.InstanceID) {
			continue
		}
		reasons = append(reasons, codexUpgradeBusyReason{
			InstanceID: lease.InstanceID,
			SurfaceID:  lease.TriggerSurfaceID,
			Reason:     "goal_interlock",
		})
	}
	for _, surface := range a.service.Surfaces() {
		if surface == nil || !a.backendUpgradeAffectsSurfaceLocked(backend, surface) {
			continue
		}
		if reason := backendUpgradeSurfaceBusyReason(a.service, surface); reason != "" {
			reasons = append(reasons, codexUpgradeBusyReason{
				InstanceID: strings.TrimSpace(surface.AttachedInstanceID),
				SurfaceID:  strings.TrimSpace(surface.SurfaceSessionID),
				Reason:     reason,
			})
		}
	}
	for _, readReq := range a.pendingThreadHistoryReads {
		if a.backendUpgradeAffectsInstanceIDLocked(backend, readReq.InstanceID) {
			reasons = append(reasons, codexUpgradeBusyReason{
				InstanceID: readReq.InstanceID,
				SurfaceID:  readReq.SurfaceSessionID,
				Reason:     "thread_history_read",
			})
		}
	}
	for _, oauthReq := range a.pendingMCPOAuthLogins {
		if a.backendUpgradeAffectsInstanceIDLocked(backend, oauthReq.InstanceID) {
			reasons = append(reasons, codexUpgradeBusyReason{
				InstanceID: oauthReq.InstanceID,
				SurfaceID:  oauthReq.SurfaceSessionID,
				Reason:     "mcp_oauth_login",
			})
		}
	}
	for _, proc := range a.managedHeadlessRuntime.Processes {
		if proc == nil || normalizeDaemonBackend(proc.Backend) != backend {
			continue
		}
		if proc.Status == headlessruntime.StatusStarting && proc.PID <= 0 {
			reasons = append(reasons, codexUpgradeBusyReason{
				InstanceID: proc.InstanceID,
				Reason:     "headless_starting",
			})
		}
	}
	if backend == agentproto.BackendCodex {
		if a.codexRuntimeCapability.checking || a.codexNativeConnection.checking || a.codexOAuthProfileState.probeInFlight {
			reasons = append(reasons, codexUpgradeBusyReason{Reason: "codex_probe_in_flight"})
		}
	}
	if a.accountQuota != nil && a.accountQuota.HasInFlight(backend) {
		reasons = append(reasons, codexUpgradeBusyReason{Reason: "quota_probe_in_flight"})
	}
	return reasons
}

func backendUpgradeSurfaceBusyReason(svc *orchestrator.Service, surface *state.SurfaceConsoleRecord) string {
	if surface == nil {
		return ""
	}
	if base := codexUpgradeSurfaceBusyReason(surface, ""); base != "" {
		return base
	}
	if svc != nil && svc.SurfaceHasPendingCompact(surface.SurfaceSessionID) {
		return "pending_compact"
	}
	if surface.ReviewSession != nil && (surface.ReviewSession.Phase == state.ReviewSessionPhasePending || surface.ReviewSession.Phase == state.ReviewSessionPhaseActive) {
		return "review_session"
	}
	if ep := surface.AutoContinue.Episode; ep != nil && (ep.State == state.AutoContinueEpisodeScheduled || ep.State == state.AutoContinueEpisodeRunning) {
		return "auto_continue"
	}
	if surface.PromptSuggestion != nil && strings.TrimSpace(surface.PromptSuggestion.PendingCodexTurn) != "" {
		return "prompt_suggestion"
	}
	return ""
}

func authorizeExternalTargets(killExternal bool, requested []relayruntime.ProcessTarget, preflight []codexupgraderuntime.ExternalProcessInfo) ([]relayruntime.ProcessTarget, error) {
	if !killExternal {
		return nil, nil
	}
	if len(requested) == 0 {
		out := make([]relayruntime.ProcessTarget, 0, len(preflight))
		for _, proc := range preflight {
			if proc.PID <= 0 || proc.StartTime.IsZero() {
				continue
			}
			out = append(out, relayruntime.ProcessTarget{PID: proc.PID, StartTime: proc.StartTime})
		}
		return out, nil
	}
	allowedByPID := make(map[int]codexupgraderuntime.ExternalProcessInfo, len(preflight))
	for _, proc := range preflight {
		if proc.PID > 0 {
			allowedByPID[proc.PID] = proc
		}
	}
	out := make([]relayruntime.ProcessTarget, 0, len(requested))
	seen := make(map[int]bool, len(requested))
	for _, req := range requested {
		if req.PID <= 0 || req.StartTime.IsZero() {
			return nil, fmt.Errorf("%w: pid=%d missing recorded start time", ErrBackendUpgradeInvalidExternalTarget, req.PID)
		}
		allowed, ok := allowedByPID[req.PID]
		if !ok || allowed.StartTime.IsZero() {
			return nil, fmt.Errorf("%w: pid=%d is not an authorized external backend process", ErrBackendUpgradeInvalidExternalTarget, req.PID)
		}
		diff := allowed.StartTime.Sub(req.StartTime)
		if diff < 0 {
			diff = -diff
		}
		if diff > 2*time.Second {
			return nil, fmt.Errorf("%w: pid=%d start time mismatch", ErrBackendUpgradeInvalidExternalTarget, req.PID)
		}
		if seen[req.PID] {
			continue
		}
		seen[req.PID] = true
		out = append(out, relayruntime.ProcessTarget{
			PID:       allowed.PID,
			StartTime: allowed.StartTime,
		})
	}
	return out, nil
}

func sameVersionLabel(left, right string) bool {
	l := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(left, "v"), "V"))
	r := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(right, "v"), "V"))
	return l != "" && r != "" && strings.EqualFold(l, r)
}

func (a *App) hasInlineUpgradeInspectStubLocked() bool {
	return a != nil && (a.codexUpgradeRuntime.Inspect != nil || a.codexUpgradeRuntime.InspectBackend != nil)
}

func (a *App) cachedUpgradeVisibleLocked(backend agentproto.Backend) bool {
	if a == nil {
		return false
	}
	backend = normalizeDaemonBackend(backend)
	if a.hasInlineUpgradeInspectStubLocked() {
		ins, err := a.inspectBackendForUpgradeLocked(context.Background(), backend, false)
		return err == nil && ins.Upgradeable
	}
	if entry, ok := a.codexUpgradeRuntime.VisibilityCache[backend]; ok && time.Since(entry.CheckedAt) < upgradeVisibilityCacheTTL {
		return entry.Upgradeable
	}
	baseEnv := a.effectiveHeadlessBaseEnvLocked()
	configured := a.fastConfiguredBackendBinaryLocked(backend)
	visible := fastZeroSubprocessUpgradeVisible(backend, configured, baseEnv)
	if !a.codexUpgradeRuntime.VisibilityCacheRefreshing {
		a.codexUpgradeRuntime.VisibilityCacheRefreshing = true
		go a.refreshUpgradeVisibilityCache()
	}
	return visible
}

func (a *App) fastConfiguredBackendBinaryLocked(backend agentproto.Backend) string {
	if a == nil {
		return ""
	}
	configured, err := a.loadConfiguredBackendBinary(backend)
	if err == nil && strings.TrimSpace(configured) != "" {
		return strings.TrimSpace(configured)
	}
	if normalizeDaemonBackend(backend) == agentproto.BackendCodex {
		return strings.TrimSpace(a.headlessRuntime.CodexRealBinary)
	}
	return ""
}

func fastZeroSubprocessUpgradeVisible(backend agentproto.Backend, configured string, baseEnv []string) bool {
	switch normalizeDaemonBackend(backend) {
	case agentproto.BackendCodex:
		resolved, err := config.ResolveCodexBinaryWithStaleFallback(baseEnv, configured, nil)
		if err != nil {
			return false
		}
		if isVSCodeBundleBinaryPath(resolved.Path) || isVSCodeBundleBinaryPath(resolved.RealPath) {
			return false
		}
		return true
	case agentproto.BackendClaude:
		_, err := config.ResolveClaudeBinaryWithStaleFallback(baseEnv, configured)
		return err == nil
	case agentproto.BackendOpenCode:
		_, err := config.ResolveOpenCodeBinaryWithStaleFallback(baseEnv, configured)
		return err == nil
	case agentproto.BackendAntigravity:
		_, err := config.ResolveAntigravityBinaryWithStaleFallback(baseEnv, configured)
		return err == nil
	case agentproto.BackendDeepSeek:
		_, err := config.ResolveDeepSeekBinaryWithStaleFallback(baseEnv, configured)
		return err == nil
	default:
		return false
	}
}

func isVSCodeBundleBinaryPath(path string) bool {
	return strings.Contains(strings.ToLower(filepath.ToSlash(strings.TrimSpace(path))), "/openai.chatgpt-")
}

func (a *App) refreshUpgradeVisibilityCache() {
	if a == nil {
		return
	}
	defer func() {
		a.mu.Lock()
		a.codexUpgradeRuntime.VisibilityCacheRefreshing = false
		a.mu.Unlock()
	}()
	backends := []agentproto.Backend{
		agentproto.BackendCodex,
		agentproto.BackendClaude,
		agentproto.BackendOpenCode,
		agentproto.BackendAntigravity,
		agentproto.BackendDeepSeek,
	}
	results := make(map[agentproto.Backend]codexupgraderuntime.VisibilityCacheEntry, len(backends))
	now := time.Now().UTC()
	for _, b := range backends {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		ins, err := a.inspectBackendForUpgrade(ctx, b, false)
		cancel()
		results[b] = codexupgraderuntime.VisibilityCacheEntry{
			Upgradeable: err == nil && ins.Upgradeable,
			CheckedAt:   now,
		}
	}
	a.mu.Lock()
	if !a.shuttingDown {
		if a.codexUpgradeRuntime.VisibilityCache == nil {
			a.codexUpgradeRuntime.VisibilityCache = make(map[agentproto.Backend]codexupgraderuntime.VisibilityCacheEntry, len(results))
		}
		for b, entry := range results {
			a.codexUpgradeRuntime.VisibilityCache[b] = entry
		}
	}
	a.mu.Unlock()
}
