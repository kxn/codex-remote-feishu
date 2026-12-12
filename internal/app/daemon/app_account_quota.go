package daemon

import (
	"context"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/appserverargs"
	"github.com/kxn/codex-remote-feishu/internal/app/backendquota"
	"github.com/kxn/codex-remote-feishu/internal/app/codexprofile"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

// SetAccountQuotaManager overrides the daemon's quota manager (used in tests).
func (a *App) SetAccountQuotaManager(manager *backendquota.Manager) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.accountQuota = manager
	a.accountQuotaCustom = manager != nil
	a.mu.Unlock()
}

func (a *App) accountQuotaManager(appLocked bool) *backendquota.Manager {
	if a == nil {
		return nil
	}
	if !appLocked {
		a.mu.Lock()
		defer a.mu.Unlock()
	}
	return a.accountQuota
}

func (a *App) populateSnapshotEventRuntimeFields(event *eventcontract.Event, appLocked bool) {
	if a == nil || event == nil || event.Snapshot == nil {
		return
	}
	a.populateSnapshotFeishuPermissionGaps(event.Snapshot, event.SurfaceSessionID)
	a.populateSnapshotAccountQuota(event.Snapshot, appLocked)
}

func (a *App) populateSnapshotAccountQuota(snapshot *control.Snapshot, appLocked bool) {
	if a == nil || snapshot == nil {
		return
	}
	if a.isRemoteNodeIDValue(snapshot.NodeID) {
		return
	}
	if _, _, isRemote := state.ParseRemoteWorkspaceKey(snapshot.WorkspaceKey); isRemote {
		return
	}
	target := snapshotQuotaTarget(snapshot)
	if target.Backend == "" {
		return
	}
	manager, pctx := a.snapshotAccountQuotaInputs(target.Backend, target.ProfileID, appLocked)
	if manager == nil {
		return
	}
	snapshot.AccountQuota = manager.GetOrScheduleRefresh(context.Background(), target, pctx)
}

func snapshotQuotaTarget(snapshot *control.Snapshot) backendquota.Target {
	if snapshot == nil {
		return backendquota.Target{}
	}
	backend, ok := agentproto.ParseBackend(snapshot.Backend)
	if !ok {
		return backendquota.Target{}
	}
	profileID := ""
	switch backend {
	case agentproto.BackendCodex:
		profileID = state.NormalizeCodexProfileID(snapshot.CodexProfileID)
	case agentproto.BackendClaude:
		profileID = state.NormalizeClaudeProfileID(snapshot.ClaudeProfileID)
	}
	return backendquota.Target{
		Backend:    backend,
		ProfileID:  profileID,
		InstanceID: strings.TrimSpace(snapshot.Attachment.InstanceID),
	}
}

func (a *App) accountQuotaProbeContext(backend agentproto.Backend, profileID string, appLocked bool) backendquota.ProbeContext {
	_, pctx := a.snapshotAccountQuotaInputs(backend, profileID, appLocked)
	return pctx
}

func (a *App) snapshotAccountQuotaInputs(backend agentproto.Backend, profileID string, appLocked bool) (*backendquota.Manager, backendquota.ProbeContext) {
	if a == nil {
		return nil, backendquota.ProbeContext{ActiveRefreshDisabled: true}
	}
	if !appLocked {
		a.mu.Lock()
	}
	manager := a.accountQuota
	configPath := strings.TrimSpace(a.headlessRuntime.ConfigPath)
	codexRealBinary := strings.TrimSpace(a.headlessRuntime.CodexRealBinary)
	baseEnv := a.effectiveHeadlessBaseEnvLocked()
	codexVersion := strings.TrimSpace(a.serverIdentity.Version)
	hasLoadConfigHook := a.admin.loadConfig != nil
	customManager := a.accountQuotaCustom
	var serviceCodexKind state.CodexProfileKind
	var hasServiceCodexKind bool
	if backend == agentproto.BackendCodex && a.service != nil {
		serviceCodexKind, hasServiceCodexKind = a.service.CodexProfileKind(profileID)
	}
	if !appLocked {
		a.mu.Unlock()
	}
	if manager == nil {
		return nil, backendquota.ProbeContext{ActiveRefreshDisabled: true}
	}

	hasConfigSource := configPath != "" || hasLoadConfigHook
	pctx := backendquota.ProbeContext{
		ActiveRefreshDisabled: !customManager && configPath == "" && codexRealBinary == "" && !hasLoadConfigHook,
		CodexVersion:          codexVersion,
	}

	switch backend {
	case agentproto.BackendCodex:
		pctx.CodexProfileKind = a.resolveCodexProfileKindForQuota(profileID, serviceCodexKind, hasServiceCodexKind, hasConfigSource)
		pctx.ResolveCodexLaunch = func(ctx context.Context, targetProfileID string) (backendquota.CodexLaunchSpec, error) {
			return a.resolveCodexQuotaLaunchSpec(ctx, targetProfileID)
		}
	case agentproto.BackendClaude:
		pctx.ClaudeOfficialEligible = a.isClaudeOfficialQuotaEligible(profileID, baseEnv, hasConfigSource)
	case agentproto.BackendAntigravity:
		pctx.ResolveAntigravityLaunch = func(ctx context.Context) (string, []string, bool) {
			return a.resolveAntigravityQuotaLaunch(ctx)
		}
	}

	return manager, pctx
}

func (a *App) resolveCodexProfileKindForQuota(profileID string, serviceKind state.CodexProfileKind, hasServiceKind bool, hasConfigSource bool) state.CodexProfileKind {
	normID := state.NormalizeCodexProfileID(profileID)
	switch normID {
	case state.NativeCodexProfileID:
		return state.CodexProfileKindNative
	case state.OAuthCodexProfileID:
		return state.CodexProfileKindOAuth
	}
	if hasServiceKind && serviceKind != "" {
		return serviceKind
	}
	if hasConfigSource {
		if loaded, err := a.loadAdminConfig(); err == nil {
			if idx := config.IndexOfCodexAPIProfile(loaded.Config.Codex.Profiles, normID); idx >= 0 {
				if rev, ok := config.CurrentCodexAPIProfile(loaded.Config.Codex.Profiles[idx]); ok && rev.Kind == config.CodexProfileKindOAuth {
					return state.CodexProfileKindOAuth
				}
			}
		}
	}
	return state.CodexProfileKindAPI
}

func (a *App) isClaudeOfficialQuotaEligible(profileID string, baseEnv []string, hasConfigSource bool) bool {
	if claudeBaseEnvHasNonOfficialOverride(baseEnv) {
		return false
	}
	normID := state.NormalizeClaudeProfileID(profileID)
	if normID == state.DefaultClaudeProfileID {
		return true
	}
	if !hasConfigSource {
		return false
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return false
	}
	profile, _, ok := config.ResolveClaudeProfileWithStatus(loaded.Config, normID)
	if !ok {
		return false
	}
	return config.NormalizeClaudeAuthMode(profile.AuthMode) == config.ClaudeAuthModeInherit
}

func claudeBaseEnvHasNonOfficialOverride(env []string) bool {
	for _, key := range []string{
		"ANTHROPIC_API_KEY",
		"CLAUDE_CODE_USE_BEDROCK",
		"CLAUDE_CODE_USE_VERTEX",
		"CLAUDE_CODE_USE_FOUNDRY",
	} {
		if strings.TrimSpace(envutil.LookupPlatformOrEmpty(env, key)) != "" {
			return true
		}
	}
	if baseURL := strings.TrimSpace(envutil.LookupPlatformOrEmpty(env, config.ClaudeBaseURLEnv)); baseURL != "" {
		normalized := strings.TrimRight(strings.ToLower(baseURL), "/")
		if normalized != "https://api.anthropic.com" {
			return true
		}
	}
	return false
}

func (a *App) resolveCodexQuotaLaunchSpec(_ context.Context, profileID string) (backendquota.CodexLaunchSpec, error) {
	if a.isShuttingDown() {
		return backendquota.CodexLaunchSpec{}, nil
	}
	baseEnv := config.EnsureLoopbackNoProxy(a.effectiveHeadlessBaseEnv())
	a.mu.Lock()
	configuredBinary := strings.TrimSpace(a.headlessRuntime.CodexRealBinary)
	hasConfigSource := strings.TrimSpace(a.headlessRuntime.ConfigPath) != "" || a.admin.loadConfig != nil
	var serviceCodexKind state.CodexProfileKind
	var hasServiceCodexKind bool
	if a.service != nil {
		serviceCodexKind, hasServiceCodexKind = a.service.CodexProfileKind(profileID)
	}
	a.mu.Unlock()

	resolved, err := wrapper.ResolveNormalCodexBinaryPreviewWithEnv(baseEnv, configuredBinary)
	binaryPath := strings.TrimSpace(resolved.Path)
	if err != nil || binaryPath == "" {
		return backendquota.CodexLaunchSpec{}, nil
	}

	kind := a.resolveCodexProfileKindForQuota(profileID, serviceCodexKind, hasServiceCodexKind, hasConfigSource)
	switch kind {
	case state.CodexProfileKindOAuth:
		material := codexprofile.OAuthProbeLaunchMaterial(baseEnv)
		return backendquota.CodexLaunchSpec{
			Eligible:   true,
			Kind:       state.CodexProfileKindOAuth,
			BinaryPath: binaryPath,
			Env:        material.Env,
			Args:       material.Args,
		}, nil
	case state.CodexProfileKindNative:
		return backendquota.CodexLaunchSpec{
			Eligible:   true,
			Kind:       state.CodexProfileKindNative,
			BinaryPath: binaryPath,
			Env:        appserverargs.PrivateStdioEnv(baseEnv),
			Args:       []string{"app-server", "--listen=stdio://"},
		}, nil
	default:
		return backendquota.CodexLaunchSpec{Eligible: false, Kind: kind}, nil
	}
}

func (a *App) resolveAntigravityQuotaLaunch(_ context.Context) (string, []string, bool) {
	if a.isShuttingDown() {
		return "", nil, false
	}
	configuredBinary := ""
	if loaded, err := a.loadAdminConfig(); err == nil {
		configuredBinary = strings.TrimSpace(loaded.Config.Antigravity.BinaryPath)
	}
	baseEnv := a.effectiveHeadlessBaseEnv()
	resolvedBinary, resolveErr := resolveAntigravityForRequirements(baseEnv, configuredBinary)
	binaryPath := strings.TrimSpace(resolvedBinary.Path)
	if resolveErr != nil || binaryPath == "" {
		return "", nil, false
	}
	return binaryPath, antigravityModelsProbeEnv(baseEnv), true
}

func (a *App) observeInstanceAccountQuotaLocked(instanceID string, quota *agentproto.AccountQuotaSnapshot) {
	if a == nil || a.service == nil || quota == nil {
		return
	}
	if a.isRemoteSession(instanceID) {
		return
	}
	if inst := a.service.Instance(strings.TrimSpace(instanceID)); inst != nil && state.InstanceIsRemote(inst) {
		return
	}
	manager := a.accountQuotaManager(true)
	if manager == nil {
		return
	}
	backend, profileID, ok := a.service.InstanceQuotaTarget(instanceID)
	if !ok {
		return
	}
	pctx := a.accountQuotaProbeContext(backend, profileID, true)
	manager.ObservePassive(backendquota.Target{
		Backend:    backend,
		ProfileID:  profileID,
		InstanceID: strings.TrimSpace(instanceID),
	}, pctx, quota)
}

func (a *App) warmAccountQuotaForInstanceLocked(inst *state.InstanceRecord) {
	if a == nil || inst == nil || state.InstanceIsRemote(inst) || a.isRemoteSession(inst.InstanceID) {
		return
	}
	manager := a.accountQuotaManager(true)
	if manager == nil {
		return
	}
	backend := state.EffectiveInstanceBackend(inst)
	if backend != agentproto.BackendCodex && backend != agentproto.BackendAntigravity {
		return
	}
	profileID := ""
	if backend == agentproto.BackendCodex {
		profileID = state.NormalizeCodexProfileID(inst.CodexProfileID)
	}
	pctx := a.accountQuotaProbeContext(backend, profileID, true)
	manager.ScheduleRefreshIfStale(context.Background(), backendquota.Target{
		Backend:    backend,
		ProfileID:  profileID,
		InstanceID: strings.TrimSpace(inst.InstanceID),
	}, pctx)
}

func (a *App) invalidateAccountQuotaLocked(backend agentproto.Backend, profileID string) {
	if a == nil {
		return
	}
	if manager := a.accountQuotaManager(true); manager != nil {
		manager.Invalidate(backend, profileID)
	}
}

func (a *App) isShuttingDown() bool {
	if a == nil {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.shuttingDown
}
