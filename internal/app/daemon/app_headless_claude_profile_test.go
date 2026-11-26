package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/surfaceresume"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestDaemonStartsClaudeHeadlessWithCustomProfileLaunchEnv(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Claude.Profiles = []config.ClaudeProfileConfig{{
		ID:              "devseek",
		Name:            "DevSeek",
		AuthMode:        config.ClaudeAuthModeAuthToken,
		BaseURL:         "https://proxy.internal/v1",
		AuthToken:       "profile-token",
		Model:           "mimo-v2.5-pro",
		SmallModel:      "mimo-v2.5-haiku",
		ReasoningEffort: "medium",
	}}
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "/tmp/codex-remote",
		ConfigPath: configPath,
		BaseEnv: []string{
			"PATH=/usr/bin",
			config.ClaudeConfigDirEnv + "=/tmp/old-claude",
			config.ClaudeBaseURLEnv + "=https://old.internal",
			config.ClaudeAuthTokenEnv + "=old-token",
			config.ClaudeModelEnv + "=old-model",
			config.ClaudeDefaultHaikuModelEnv + "=old-small-model",
			config.ClaudeEffortLevelEnv + "=old-effort",
			config.ClaudeDisableThinkingEnv + "=1",
		},
		Paths: relayruntime.Paths{
			LogsDir:  t.TempDir(),
			StateDir: t.TempDir(),
		},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath:      configPath,
		Services:        defaultFeishuServices(),
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://localhost:9501/admin/",
		SetupURL:        "http://localhost:9501/setup",
	})
	app.service.MaterializeSurfaceResume("surface-1", "", "chat-1", "user-1", "normal", agentproto.BackendClaude, "", "", "")

	var captured relayruntime.HeadlessLaunchOptions
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		captured = opts
		return 4322, nil
	}

	command := control.DaemonCommand{
		Kind:                  control.DaemonCommandStartHeadless,
		SurfaceSessionID:      "surface-1",
		InstanceID:            "inst-claude-profile",
		ThreadID:              "thread-claude",
		ThreadCWD:             evalSymlinkForTest(t, t.TempDir()),
		Backend:               agentproto.BackendClaude,
		ClaudeProfileID:       "devseek",
		ClaudeReasoningEffort: "high",
	}
	authorizePendingHeadlessForTest(t, app, command)
	app.startManagedHeadless(command)

	if !containsEnvEntry(captured.Env, "CODEX_REMOTE_INSTANCE_BACKEND=claude") {
		t.Fatalf("expected claude backend env for managed headless launch, got %#v", captured.Env)
	}
	if !containsEnvEntry(captured.Env, config.ResumeThreadIDEnv+"=thread-claude") {
		t.Fatalf("expected managed headless launch to carry resume thread id, got %#v", captured.Env)
	}
	if captured.LaunchMode != relayruntime.HeadlessLaunchModeClaudeAppServer {
		t.Fatalf("expected claude managed headless launch mode, got %#v", captured)
	}
	if !containsEnvEntry(captured.Env, config.ClaudeConfigDirEnv+"=/tmp/old-claude") {
		t.Fatalf("expected custom profile to preserve shared CLAUDE_CONFIG_DIR, got %#v", captured.Env)
	}
	if !containsEnvEntry(captured.Env, config.ClaudeBaseURLEnv+"=https://proxy.internal/v1") ||
		!containsEnvEntry(captured.Env, config.ClaudeAuthTokenEnv+"=profile-token") ||
		!containsEnvEntry(captured.Env, config.ClaudeModelEnv+"=mimo-v2.5-pro") ||
		!containsEnvEntry(captured.Env, config.ClaudeDefaultHaikuModelEnv+"=mimo-v2.5-haiku") ||
		!containsEnvEntry(captured.Env, config.ClaudeEffortLevelEnv+"=high") {
		t.Fatalf("expected custom profile env overrides, got %#v", captured.Env)
	}
	if !containsEnvEntry(captured.Env, config.ClaudeDisableAdaptiveEnv+"=1") {
		t.Fatalf("expected high reasoning override to disable adaptive thinking, got %#v", captured.Env)
	}
	if containsEnvEntry(captured.Env, config.ClaudeDisableThinkingEnv+"=1") {
		t.Fatalf("expected explicit reasoning to re-enable thinking, got %#v", captured.Env)
	}
	if containsEnvEntry(captured.Env, config.ClaudeAuthTokenEnv+"=old-token") ||
		containsEnvEntry(captured.Env, config.ClaudeModelEnv+"=old-model") {
		t.Fatalf("expected stale claude env to be replaced, got %#v", captured.Env)
	}
	settings := mustReadClaudeRuntimeSettingsEnv(t, captured.Env)
	if got := settings.Env[config.ClaudeBaseURLEnv]; got != "https://proxy.internal/v1" {
		t.Fatalf("expected runtime settings base url override, got %#v", settings)
	}
	if got := settings.Env[config.ClaudeAuthTokenEnv]; got != "profile-token" {
		t.Fatalf("expected runtime settings auth token override, got %#v", settings)
	}
	if got := settings.Env[config.ClaudeModelEnv]; got != "mimo-v2.5-pro" {
		t.Fatalf("expected runtime settings model override, got %#v", settings)
	}
	if got := settings.Env[config.ClaudeDefaultHaikuModelEnv]; got != "mimo-v2.5-haiku" {
		t.Fatalf("expected runtime settings small model override, got %#v", settings)
	}
	if got := settings.Env[config.ClaudeEffortLevelEnv]; got != "high" {
		t.Fatalf("expected runtime settings reasoning override, got %#v", settings)
	}
	if got := settings.Env[config.ClaudeDisableAdaptiveEnv]; got != "1" {
		t.Fatalf("expected runtime settings to disable adaptive thinking, got %#v", settings)
	}
	if got := settings.Env[config.ClaudeDisableThinkingEnv]; got != "" {
		t.Fatalf("expected runtime settings to clear disable-thinking flag, got %#v", settings)
	}
}

func TestDaemonClaudeReasoningOverrideClearsProfileBudgetThinkingFlags(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Claude.Profiles = []config.ClaudeProfileConfig{{
		ID:              "devseek",
		Name:            "DevSeek",
		Model:           "mimo-v2.5-pro",
		ReasoningEffort: "high",
	}}
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "/tmp/codex-remote",
		ConfigPath: configPath,
		BaseEnv: []string{
			"PATH=/usr/bin",
			config.ClaudeConfigDirEnv + "=/tmp/old-claude",
		},
		Paths: relayruntime.Paths{
			LogsDir:  t.TempDir(),
			StateDir: t.TempDir(),
		},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath:      configPath,
		Services:        defaultFeishuServices(),
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://localhost:9501/admin/",
		SetupURL:        "http://localhost:9501/setup",
	})
	app.service.MaterializeSurfaceResume("surface-1", "", "chat-1", "user-1", "normal", agentproto.BackendClaude, "", "", "")

	var captured relayruntime.HeadlessLaunchOptions
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		captured = opts
		return 4322, nil
	}

	command := control.DaemonCommand{
		Kind:                  control.DaemonCommandStartHeadless,
		SurfaceSessionID:      "surface-1",
		InstanceID:            "inst-claude-profile-low",
		ThreadID:              "thread-claude",
		ThreadCWD:             evalSymlinkForTest(t, t.TempDir()),
		Backend:               agentproto.BackendClaude,
		ClaudeProfileID:       "devseek",
		ClaudeReasoningEffort: "low",
	}
	authorizePendingHeadlessForTest(t, app, command)
	app.startManagedHeadless(command)

	if !containsEnvEntry(captured.Env, config.ClaudeEffortLevelEnv+"=low") {
		t.Fatalf("expected explicit low reasoning override, got %#v", captured.Env)
	}
	if containsEnvEntry(captured.Env, config.ClaudeDisableAdaptiveEnv+"=1") {
		t.Fatalf("expected low reasoning override to keep adaptive thinking enabled, got %#v", captured.Env)
	}
	if containsEnvEntry(captured.Env, config.ClaudeDisableThinkingEnv+"=1") {
		t.Fatalf("expected low reasoning override to remove thinking disable flag, got %#v", captured.Env)
	}
	settings := mustReadClaudeRuntimeSettingsEnv(t, captured.Env)
	if got := settings.Env[config.ClaudeModelEnv]; got != "mimo-v2.5-pro" {
		t.Fatalf("expected runtime settings to keep profile model override, got %#v", settings)
	}
	if got := settings.Env[config.ClaudeEffortLevelEnv]; got != "low" {
		t.Fatalf("expected runtime settings low reasoning override, got %#v", settings)
	}
	if got := settings.Env[config.ClaudeDisableAdaptiveEnv]; got != "" {
		t.Fatalf("expected runtime settings to preserve adaptive thinking for low effort, got %#v", settings)
	}
	if got := settings.Env[config.ClaudeDisableThinkingEnv]; got != "" {
		t.Fatalf("expected runtime settings to clear disable-thinking flag, got %#v", settings)
	}
}

func TestDaemonStartsClaudeHeadlessWithBuiltInDefaultProfileKeepsCurrentClaudeEnv(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(configPath, config.DefaultAppConfig()); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "/tmp/codex-remote",
		ConfigPath: configPath,
		BaseEnv: []string{
			"PATH=/usr/bin",
			config.ClaudeConfigDirEnv + "=/tmp/current-claude",
			config.ClaudeModelEnv + "=current-model",
		},
		Paths: relayruntime.Paths{
			LogsDir:  t.TempDir(),
			StateDir: t.TempDir(),
		},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath:      configPath,
		Services:        defaultFeishuServices(),
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://localhost:9501/admin/",
		SetupURL:        "http://localhost:9501/setup",
	})
	app.service.MaterializeSurfaceResume("surface-1", "", "chat-1", "user-1", "normal", agentproto.BackendClaude, "", "", "")

	var captured relayruntime.HeadlessLaunchOptions
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		captured = opts
		return 4323, nil
	}

	command := control.DaemonCommand{
		Kind:             control.DaemonCommandStartHeadless,
		SurfaceSessionID: "surface-1",
		InstanceID:       "inst-claude-default",
		ThreadID:         "thread-claude",
		ThreadCWD:        evalSymlinkForTest(t, t.TempDir()),
		Backend:          agentproto.BackendClaude,
		ClaudeProfileID:  config.ClaudeDefaultProfileID,
	}
	authorizePendingHeadlessForTest(t, app, command)
	app.startManagedHeadless(command)

	if !containsEnvEntry(captured.Env, config.ClaudeConfigDirEnv+"=/tmp/current-claude") ||
		!containsEnvEntry(captured.Env, config.ClaudeModelEnv+"=current-model") {
		t.Fatalf("expected built-in default profile to preserve current claude env, got %#v", captured.Env)
	}
	if captured.LaunchMode != relayruntime.HeadlessLaunchModeClaudeAppServer {
		t.Fatalf("expected built-in default Claude launch mode, got %#v", captured)
	}
	if _, ok := lookupEnvEntry(captured.Env, config.ClaudeRuntimeSettingsJSONEnv); ok {
		t.Fatalf("expected built-in default profile launch to avoid runtime settings overlay, got %#v", captured.Env)
	}
}

func TestDaemonRejectsHeadlessStartWithoutFrozenBackendContract(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(configPath, config.DefaultAppConfig()); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "/tmp/codex-remote",
		ConfigPath: configPath,
		BaseEnv:    []string{"PATH=/usr/bin"},
		Paths: relayruntime.Paths{
			LogsDir:  t.TempDir(),
			StateDir: t.TempDir(),
		},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath:      configPath,
		Services:        defaultFeishuServices(),
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://localhost:9501/admin/",
		SetupURL:        "http://localhost:9501/setup",
	})
	app.service.MaterializeSurfaceResume("surface-1", "", "chat-1", "user-1", "normal", agentproto.BackendClaude, "devseek", "", "")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-missing-backend",
		DisplayName:   "repo",
		WorkspaceRoot: "/data/dl/repo",
		WorkspaceKey:  evalSymlinkForTest(t, t.TempDir()),
		ShortName:     "repo",
		Backend:       agentproto.BackendClaude,
		Online:        false,
		Threads: map[string]*state.ThreadRecord{
			"thread-claude": {ThreadID: "thread-claude", Name: "Claude 会话", CWD: "/data/dl/repo", Loaded: true},
		},
	})
	startEvents := app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		ThreadID:         "thread-claude",
	})
	if len(startEvents) != 2 || startEvents[1].DaemonCommand == nil || startEvents[1].DaemonCommand.Kind != control.DaemonCommandStartHeadless {
		t.Fatalf("expected use-thread flow to prepare pending headless launch, got %#v", startEvents)
	}
	command := *startEvents[1].DaemonCommand
	command.Backend = ""

	var startCalled bool
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		startCalled = true
		return 0, nil
	}

	events := app.startManagedHeadless(command)

	if startCalled {
		t.Fatal("expected daemon to reject missing frozen backend contract before launch")
	}
	if len(events) == 0 || events[0].Notice == nil || events[0].Notice.Code != "headless_start_failed" {
		t.Fatalf("expected headless_start_failed notice, got %#v", events)
	}
	if snapshot := app.service.SurfaceSnapshot("surface-1"); snapshot == nil || snapshot.PendingHeadless.InstanceID != "" {
		t.Fatalf("expected failed launch to clear pending headless snapshot, got %#v", snapshot)
	}
}

func TestApplyClaudeHeadlessProfileEnvReturnsMissingProfileError(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(configPath, config.DefaultAppConfig()); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "/tmp/codex-remote",
		ConfigPath: configPath,
		BaseEnv:    []string{"PATH=/usr/bin"},
		Paths: relayruntime.Paths{
			LogsDir:  t.TempDir(),
			StateDir: t.TempDir(),
		},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath:      configPath,
		Services:        defaultFeishuServices(),
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://localhost:9501/admin/",
		SetupURL:        "http://localhost:9501/setup",
	})
	_, _, err := app.applyClaudeHeadlessProfileEnv([]string{"PATH=/usr/bin"}, agentproto.BackendClaude, "missing-profile")
	if err == nil || !strings.Contains(err.Error(), "missing-profile") {
		t.Fatalf("expected missing profile error, got %v", err)
	}
	if !errors.Is(err, errClaudeProfileNotFound) {
		t.Fatalf("expected missing profile error to match errClaudeProfileNotFound, got %v", err)
	}
}

func TestStartManagedHeadlessMissingClaudeProfileIsNonRetryable(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(configPath, config.DefaultAppConfig()); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "/tmp/codex-remote",
		ConfigPath: configPath,
		BaseEnv:    []string{"PATH=/usr/bin"},
		Paths: relayruntime.Paths{
			LogsDir:  t.TempDir(),
			StateDir: t.TempDir(),
		},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath:      configPath,
		Services:        defaultFeishuServices(),
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://localhost:9501/admin/",
		SetupURL:        "http://localhost:9501/setup",
	})
	app.service.MaterializeSurfaceResume("surface-1", "", "chat-1", "user-1", "normal", agentproto.BackendClaude, "mimo", "", "")
	app.service.Surface("surface-1").PendingHeadless = &state.HeadlessLaunchRecord{
		InstanceID:      "inst-claude-mimo",
		WorkspaceKey:    evalSymlinkForTest(t, t.TempDir()),
		ThreadCWD:       evalSymlinkForTest(t, t.TempDir()),
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: "mimo",
		Status:          state.HeadlessLaunchStarting,
		Purpose:         state.HeadlessLaunchPurposeFreshWorkspace,
	}

	events := app.startManagedHeadless(control.DaemonCommand{
		Kind:             control.DaemonCommandStartHeadless,
		SurfaceSessionID: "surface-1",
		InstanceID:       "inst-claude-mimo",
		WorkspaceKey:     evalSymlinkForTest(t, t.TempDir()),
		ThreadCWD:        evalSymlinkForTest(t, t.TempDir()),
		Backend:          agentproto.BackendClaude,
		ClaudeProfileID:  "mimo",
	})
	if len(events) != 1 || events[0].Notice == nil {
		t.Fatalf("expected single notice event, got %#v", events)
	}
	if !strings.Contains(events[0].Notice.Text, "claude_profile_prepare_failed") {
		t.Fatalf("expected notice text to include claude_profile_prepare_failed, got %q", events[0].Notice.Text)
	}
	if strings.Contains(events[0].Notice.Text, "可重试：是") {
		t.Fatalf("expected non-retryable notice for missing claude profile, got %q", events[0].Notice.Text)
	}
}

func TestDaemonAutoResumeMissingClaudeProfileDoesNotSpamAcrossTicks(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	workspaceDir := evalSymlinkForTest(t, t.TempDir())
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(configPath, config.DefaultAppConfig()); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	surfaceID := "feishu:Codex-6:user:ou_user"
	putSurfaceResumeStateForTest(t, stateDir, surfaceresume.Entry{
		SurfaceSessionID:   surfaceID,
		GatewayID:          "Codex-6",
		ChatID:             "ou_user",
		ActorUserID:        "ou_user",
		ProductMode:        "normal",
		Backend:            "claude",
		ClaudeProfileID:    "mimo",
		ResumeWorkspaceKey: workspaceDir,
		ResumeRouteMode:    "new_thread_ready",
	})

	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "/tmp/codex-remote",
		ConfigPath: configPath,
		BaseEnv:    []string{"PATH=/usr/bin"},
		Paths: relayruntime.Paths{
			LogsDir:  t.TempDir(),
			StateDir: stateDir,
		},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath:      configPath,
		Services:        defaultFeishuServices(),
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://localhost:9501/admin/",
		SetupURL:        "http://localhost:9501/setup",
	})
	app.service.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:       "Codex-6",
		ProductMode:     state.ProductModeNormal,
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: "mimo",
	}})
	launchCount := 0
	app.startHeadless = func(relayruntime.HeadlessLaunchOptions) (int, error) {
		launchCount++
		return 0, errors.New("should not launch with missing claude profile")
	}

	now := time.Date(2026, 11, 26, 13, 30, 0, 0, time.UTC)
	app.onEvents(context.Background(), "inst-seed", []agentproto.Event{{Kind: agentproto.EventThreadsSnapshot}})
	opsBeforeTicks := len(gateway.operations)
	for _, op := range gateway.operations {
		if strings.Contains(op.CardBody, "接入为可用工作区") {
			t.Fatalf("expected auto-resume not to emit workspace_create_starting noise, got %#v", op)
		}
	}
	if opsBeforeTicks > 1 {
		t.Fatalf("expected at most 1 restore failure notice on initial failure, got %d ops=%#v", opsBeforeTicks, gateway.operations)
	}
	for i := 0; i < 5; i++ {
		app.onTick(context.Background(), now.Add(time.Duration(i+1)*100*time.Millisecond))
	}
	if len(gateway.operations) != 1 {
		t.Fatalf("expected exactly 1 failure notice across initial recovery + 5 ticks, got %d ops=%#v", len(gateway.operations), gateway.operations)
	}
	if gateway.operations[0].CardTitle != "恢复失败" {
		t.Fatalf("expected single restore failure notice card, got %#v", gateway.operations[0])
	}
	rawRepair, err := json.Marshal(gateway.operations[0].CardElements)
	if err != nil {
		t.Fatalf("marshal repair CardElements: %v", err)
	}
	if !strings.Contains(string(rawRepair), "Claude 配置 mimo 已不存在") || !strings.Contains(string(rawRepair), "select_static") {
		t.Fatalf("expected interactive DM repair card for missing mimo profile, got %s", string(rawRepair))
	}
	if launchCount != 0 {
		t.Fatalf("expected 0 process launches, got %d", launchCount)
	}
	app.mu.Lock()
	recovery := app.surfaceResumeRuntime.recovery[surfaceID]
	app.mu.Unlock()
	if recovery == nil || recovery.TerminalFailureCode != "headless_restore_claude_profile_unavailable" {
		t.Fatalf("expected terminal failure code headless_restore_claude_profile_unavailable, got %#v", recovery)
	}
}

func TestDaemonGroupChatOnDemandLaunchWithMissingClaudeProfileEmitsReadOnlyNotice(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	workspaceDir := evalSymlinkForTest(t, t.TempDir())
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(configPath, config.DefaultAppConfig()); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	surfaceID := "feishu:Codex-6:chat:oc_room"

	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "/tmp/codex-remote",
		ConfigPath: configPath,
		BaseEnv:    []string{"PATH=/usr/bin"},
		Paths: relayruntime.Paths{
			LogsDir:  t.TempDir(),
			StateDir: stateDir,
		},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath:      configPath,
		Services:        defaultFeishuServices(),
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://localhost:9501/admin/",
		SetupURL:        "http://localhost:9501/setup",
	})
	app.service.MaterializeClaudeProfiles(nil)
	app.service.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:       "Codex-6",
		ProductMode:     state.ProductModeNormal,
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: "mimo",
	}})
	app.service.MaterializeFeishuRoomState([]state.FeishuRoomStateRecord{{
		RoomID:           "feishu:chat:oc_room",
		ChatID:           "oc_room",
		WorkspaceKey:     workspaceDir,
		PrimaryGatewayID: "Codex-6",
	}})
	launchCount := 0
	app.startHeadless = func(relayruntime.HeadlessLaunchOptions) (int, error) {
		launchCount++
		return 0, errors.New("should not launch with missing claude profile")
	}

	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: surfaceID,
		GatewayID:        "Codex-6",
		ChatID:           "oc_room",
		ActorUserID:      "ou_user",
		MessageID:        "msg-room-1",
		Text:             "hello group",
	})
	if launchCount != 0 {
		t.Fatalf("expected 0 process launches when group chat encounters missing claude profile, got %d", launchCount)
	}
	if len(gateway.operations) == 0 {
		t.Fatalf("expected read-only notice card on group chat blocked dispatch")
	}
	var sawNotice bool
	for _, op := range gateway.operations {
		raw, _ := json.Marshal(op.CardElements)
		if strings.Contains(string(raw), "select_static") {
			t.Fatalf("group chat blocked dispatch must not render writable dropdown card: %s", string(raw))
		}
		if strings.Contains(op.CardBody, "私聊") && strings.Contains(op.CardBody, "/claudeprofile") && strings.Contains(op.CardBody, "mimo") {
			sawNotice = true
		}
	}
	if !sawNotice {
		t.Fatalf("expected read-only DM guidance mentioning mimo and /claudeprofile in group chat, got %#v", gateway.operations)
	}
}

func mustReadClaudeRuntimeSettingsEnv(t *testing.T, env []string) config.ClaudeRuntimeSettings {
	t.Helper()
	raw, ok := lookupEnvEntry(env, config.ClaudeRuntimeSettingsJSONEnv)
	if !ok || strings.TrimSpace(raw) == "" {
		t.Fatalf("expected %s in env, got %#v", config.ClaudeRuntimeSettingsJSONEnv, env)
	}
	var settings config.ClaudeRuntimeSettings
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatalf("decode %s: %v", config.ClaudeRuntimeSettingsJSONEnv, err)
	}
	return settings
}

func lookupEnvEntry(env []string, key string) (string, bool) {
	for _, item := range env {
		currentKey, value, ok := strings.Cut(item, "=")
		if ok && currentKey == key {
			return value, true
		}
	}
	return "", false
}
