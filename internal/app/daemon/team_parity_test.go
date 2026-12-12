package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestTeamRuntimeSnakeCaseItemEventsAndUsage(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "codex-remote-test",
		Paths:      relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     stateDir,
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	ctx := context.Background()
	eng, _ := tr.Store.UpsertRole(ctx, team.Role{ID: "eng", Name: "Eng", Backend: "codex", GatewayID: "gw-eng"})
	proj, _ := tr.Store.CreateProject(ctx, team.Project{Name: "SnakeCaseProj", ChatID: "oc_sc_1", LeaderRoleID: eng.ID})
	_, _ = tr.Store.UpsertProjectMember(ctx, team.ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: team.MemberActive})

	m1, _, _ := tr.Store.AppendMessage(ctx, team.TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "human", SenderID: "u1", Kind: "chat", Body: "seen-before-compaction",
	})
	tr.Coordinator.Ledger().RecordSeenForScope(proj.ID, eng.ID, "", "#group", m1.Seq)

	run, err := tr.Store.CreateRun(ctx, team.AgentRun{
		ID: "run-sc-1", ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "inst-sc-1", Status: team.RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	tr.Coordinator.Guards().StartRun(team.RunTelemetry{
		RunID: run.ID, ProjectID: proj.ID, RoleID: eng.ID, MsgKey: "inbox:sc-1",
	})

	tr.Carrier.mu.Lock()
	tr.Carrier.slots["inst-sc-1"] = &teamCarrierSlot{
		runID:             run.ID,
		projectID:         proj.ID,
		roleID:            eng.ID,
		instanceID:        "inst-sc-1",
		carrierInstanceID: "inst-sc-1",
		backend:           agentproto.BackendCodex,
		connID:            77,
	}
	tr.Carrier.mu.Unlock()

	meta := relayws.ConnectionMeta{ConnectionID: 77}
	win := 200000
	tr.Carrier.OnCarrierEvents(ctx, meta, "inst-sc-1", []agentproto.Event{
		{Kind: agentproto.EventItemStarted, ItemID: "cmd-1", ItemKind: "command_execution", Preview: "ls -la"},
		{Kind: agentproto.EventItemCompleted, ItemID: "cmd-1", ItemKind: "command_execution"},
		{Kind: agentproto.EventItemDelta, ItemID: "msg-1", ItemKind: "agent_message", Delta: "done reading repo"},
		{Kind: agentproto.EventItemCompleted, ItemID: "msg-1", ItemKind: "agent_message", Preview: "done reading repo"},
		{Kind: agentproto.EventThreadTokenUsageUpdated, TokenUsage: &agentproto.ThreadTokenUsage{
			Last:               agentproto.TokenUsageBreakdown{TotalTokens: 96000},
			ModelContextWindow: &win,
		}},
		{Kind: agentproto.EventItemCompleted, ItemID: "cmp-1", ItemKind: "context_compaction"},
	})

	if got := tr.Coordinator.Guards().ContextTokens(proj.ID, eng.ID); got != 96000 {
		t.Fatalf("expected ContextTokens=96000, got %d", got)
	}
	if pct := tr.Coordinator.Guards().ContextUtilization(proj.ID, eng.ID); pct != 48 {
		t.Fatalf("expected ContextUtilization=48%%, got %d", pct)
	}
	if seen := tr.Coordinator.Ledger().GetSeenForScope(proj.ID, eng.ID, "", "#group"); seen != 0 {
		t.Fatalf("expected context_compaction event to ResetSession baseline to 0, got %d", seen)
	}
	out := tr.Coordinator.Guards().FinishRun(run.ID, team.RunDone, time.Now().UTC())
	if out.NoProgressStreak != 0 {
		t.Fatalf("expected snake_case command_execution + agent_message to count as progress (streak=0), got %+v", out)
	}
}

func TestTeamRuntimeSteerActiveTurnBackends(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "codex-remote-test",
		Paths:      relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     stateDir,
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	go func() { _ = app.Run(runCtx) }()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if app.localRelayAgentURL() != "" {
			break
		}
		time.Sleep(3 * time.Millisecond)
	}
	wsURL := app.localRelayAgentURL()
	if wsURL == "" {
		t.Fatal("app did not expose localRelayAgentURL in time")
	}

	ctx := context.Background()
	var mu sync.Mutex
	received := map[string][]agentproto.Command{}
	connectSlot := func(instID, projID, roleID string, backend agentproto.Backend, sessID, turnID string) {
		helloCh := make(chan struct{})
		tr.Carrier.mu.Lock()
		tr.Carrier.slots[instID] = &teamCarrierSlot{
			runID:             "run-" + roleID,
			projectID:         projID,
			roleID:            roleID,
			instanceID:        instID,
			carrierInstanceID: instID,
			backend:           backend,
			sessionID:         sessID,
			turnID:            turnID,
			helloCh:           helloCh,
		}
		tr.Carrier.mu.Unlock()

		cCtx, cCancel := context.WithCancel(ctx)
		t.Cleanup(cCancel)
		client := relayws.NewClient(wsURL, agentproto.Hello{
			Instance: agentproto.InstanceHello{InstanceID: instID, Source: "headless", Managed: true},
		}, relayws.ClientCallbacks{
			OnCommand: func(_ context.Context, cmd agentproto.Command) error {
				mu.Lock()
				received[roleID] = append(received[roleID], cmd)
				mu.Unlock()
				return nil
			},
		})
		go func() { _ = client.Run(cCtx) }()
		select {
		case <-helloCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("carrier %s did not complete OnCarrierHello in time", instID)
		}
	}

	connectSlot("team-steer-codex", "proj-steer", "r-codex", agentproto.BackendCodex, "th-codex", "turn-codex")
	connectSlot("team-steer-claude", "proj-steer", "r-claude", agentproto.BackendClaude, "th-claude", "turn-claude")
	connectSlot("team-steer-opencode", "proj-steer", "r-opencode", agentproto.BackendOpenCode, "th-oc", "turn-oc")

	if ok, err := tr.Carrier.SteerActiveTurn(ctx, team.AgentRun{ID: "old-run", ProjectID: "proj-steer", RoleID: "r-codex"}, "obsolete steer"); err != nil || ok {
		t.Fatalf("stale run reused active slot: ok=%v err=%v", ok, err)
	}
	okCodex, err := tr.Carrier.SteerActiveTurn(ctx, team.AgentRun{ID: "run-r-codex", ProjectID: "proj-steer", RoleID: "r-codex"}, "codex steer msg")
	if err != nil || !okCodex {
		t.Fatalf("expected Codex steer to succeed, got ok=%v err=%v", okCodex, err)
	}
	okClaude, err := tr.Carrier.SteerActiveTurn(ctx, team.AgentRun{ID: "run-r-claude", ProjectID: "proj-steer", RoleID: "r-claude"}, "claude steer msg")
	if err != nil || !okClaude {
		t.Fatalf("expected Claude steer to succeed, got ok=%v err=%v", okClaude, err)
	}
	okOC, sErr := tr.Carrier.SteerActiveTurn(ctx, team.AgentRun{ID: "run-r-opencode", ProjectID: "proj-steer", RoleID: "r-opencode"}, "opencode steer msg")
	if sErr != nil || okOC {
		t.Fatalf("expected OpenCode steer to return (false, nil), got ok=%v err=%v", okOC, sErr)
	}

	// A duplicate run ID must never be routed to an arbitrary slot.
	connectSlot("team-steer-pool-1", "proj-steer", "r-pool", agentproto.BackendCodex, "th-pool-1", "turn-pool-1")
	connectSlot("team-steer-pool-2", "proj-steer", "r-pool", agentproto.BackendCodex, "th-pool-2", "turn-pool-2")
	if okMulti, mErr := tr.Carrier.SteerActiveTurn(ctx, team.AgentRun{ID: "run-r-pool", ProjectID: "proj-steer", RoleID: "r-pool"}, "ambiguous steer"); mErr != nil || okMulti {
		t.Fatalf("expected multi-slot SteerActiveTurn to return (false, nil), got ok=%v err=%v", okMulti, mErr)
	}
	// Task-isolated warm pool slots keep separate keys and are both reclaimed cleanly by ReleaseWarmRole.
	tr.Carrier.mu.Lock()
	s1 := &teamCarrierSlot{projectID: "proj-steer", roleID: "r-pool", taskID: "task-1", taskIsolated: true, instanceID: "inst-w1", carrierInstanceID: "inst-w1"}
	s2 := &teamCarrierSlot{projectID: "proj-steer", roleID: "r-pool", taskID: "task-2", taskIsolated: true, instanceID: "inst-w2", carrierInstanceID: "inst-w2"}
	tr.Carrier.parkSlotLocked(s1, time.Minute)
	tr.Carrier.parkSlotLocked(s2, time.Minute)
	warmCount := len(tr.Carrier.idleSlots)
	tr.Carrier.mu.Unlock()
	if warmCount != 2 {
		t.Fatalf("expected 2 independent task-isolated warm slots, got %d", warmCount)
	}
	tr.Carrier.ReleaseWarmRole("proj-steer", "r-pool")
	tr.Carrier.mu.Lock()
	afterRelease := len(tr.Carrier.idleSlots)
	tr.Carrier.mu.Unlock()
	if afterRelease != 0 {
		t.Fatalf("expected ReleaseWarmRole to clear both task warm slots, got %d", afterRelease)
	}

	steerDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(steerDeadline) {
		mu.Lock()
		done := len(received["r-codex"]) == 1 && len(received["r-claude"]) == 1
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(3 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(received["r-codex"]) != 1 || received["r-codex"][0].Kind != agentproto.CommandTurnSteer || received["r-codex"][0].Target.TurnID != "turn-codex" {
		t.Fatalf("unexpected codex steer command: %+v", received["r-codex"])
	}
	if len(received["r-claude"]) != 1 || received["r-claude"][0].Kind != agentproto.CommandTurnSteer || received["r-claude"][0].Target.ThreadID != "th-claude" {
		t.Fatalf("unexpected claude steer command: %+v", received["r-claude"])
	}
	if len(received["r-opencode"]) != 0 {
		t.Fatalf("opencode must not receive CommandTurnSteer, got %+v", received["r-opencode"])
	}
}

func TestClaudeForkSideAskExecutorSandboxAndGuards(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub requires POSIX /bin/sh")
	}
	tmpDir := t.TempDir()
	captureFile := filepath.Join(tmpDir, "captured.json")
	stubPath := filepath.Join(tmpDir, "claude-stub.sh")
	script := `#!/bin/sh
cat > /dev/null
python3 - "$CAPTURE_FILE" "$@" <<'PY'
import json, os, sys
out = {
  "args": sys.argv[2:],
  "env": {k: os.environ.get(k, "") for k in [
    "TEAMCTL_TOKEN", "TEAMCTL_URL", "CODEX_REMOTE_STATE_DIR", "CLAUDECODE",
    "CLAUDE_CODE_DISABLE_AUTO_MEMORY", "ANTHROPIC_BASE_URL"
  ] if k in os.environ}
}
with open(sys.argv[1], "w") as f:
  json.dump(out, f)
PY
echo '{"result":"只读核对结论：使用 RFC6749 PKCE","is_error":false}'
`
	if err := os.WriteFile(stubPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TEAMCTL_TOKEN", "secret-token")
	t.Setenv("TEAMCTL_URL", "http://127.0.0.1:9999")
	t.Setenv("CODEX_REMOTE_STATE_DIR", "/tmp/state")
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("ANTHROPIC_BASE_URL", "https://api.example.test")
	t.Setenv("CAPTURE_FILE", captureFile)

	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	store, err := team.OpenStore(filepath.Join(tmpDir, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	coord := team.NewCoordinator(store, nil, team.NewWorkspaceManager(tmpDir), team.NewTokenRegistry(), nil, team.CoordinatorConfig{
		StateDir: tmpDir,
	})
	exec := NewClaudeForkSideAskExecutor(app, coord)
	exec.binaryOverride = stubPath

	// Context >= 85% must skip safely without invoking binary.
	coord.Guards().RecordContextUtilization("proj-1", "eng-claude", 88)
	if _, err := exec.RunReadOnlySideAsk(context.Background(), team.SideAskRequest{
		Project: team.Project{ID: "proj-1", Name: "P", WorkspaceRoot: tmpDir}, Role: team.Role{ID: "eng-claude", Name: "ClaudeEng"},
		SessionID: "sess-main", Question: "进度怎么样？", CWD: tmpDir,
	}); err == nil || !strings.Contains(err.Error(), "context utilization") {
		t.Fatalf("expected skip when context utilization >= 85%%, got err=%v", err)
	}
	coord.Guards().RecordContextUtilization("proj-1", "eng-claude", 40)

	ans, err := exec.RunReadOnlySideAsk(context.Background(), team.SideAskRequest{
		Project: team.Project{ID: "proj-1", Name: "P", WorkspaceRoot: tmpDir}, Role: team.Role{ID: "eng-claude", Name: "ClaudeEng"},
		SessionID: "sess-main", Question: "进度怎么样？", CWD: tmpDir,
	})
	if err != nil {
		t.Fatalf("RunReadOnlySideAsk failed: %v", err)
	}
	if !strings.Contains(ans, "RFC6749 PKCE") {
		t.Fatalf("unexpected side-ask answer: %q", ans)
	}

	raw, err := os.ReadFile(captureFile)
	if err != nil {
		t.Fatal(err)
	}
	var captured struct {
		Args []string          `json:"args"`
		Env  map[string]string `json:"env"`
	}
	if err := json.Unmarshal(raw, &captured); err != nil {
		t.Fatal(err)
	}
	joinedArgs := strings.Join(captured.Args, " ")
	for _, want := range []string{
		"-p",
		"--resume sess-main",
		"--fork-session",
		"--no-session-persistence",
		"--strict-mcp-config",
		"--tools Read,Grep,Glob",
		"--permission-mode dontAsk",
		"--output-format json",
	} {
		if !strings.Contains(joinedArgs, want) {
			t.Fatalf("missing expected read-only fork flag %q in args: %v", want, captured.Args)
		}
	}
	for _, banned := range []string{"TEAMCTL_TOKEN", "TEAMCTL_URL", "CODEX_REMOTE_STATE_DIR", "CLAUDECODE"} {
		if _, present := captured.Env[banned]; present {
			t.Fatalf("sensitive env %q must be stripped from side-ask fork, got env=%v", banned, captured.Env)
		}
	}
	if captured.Env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Fatalf("expected CLAUDE_CODE_DISABLE_AUTO_MEMORY=1, got %v", captured.Env)
	}
}

func TestTeamRuntimeOpenCodeProfileProjectionAndFatalError(t *testing.T) {
	record, err := config.PrepareOpenCodeAPIProfileCreate(nil, config.OpenCodeAPIProfileInput{
		Name:              "Team OpenCode R6",
		BaseURL:           "https://opencode-team.example/v1",
		APIKey:            "oc-r6-secret",
		Model:             "kimi-k2",
		SmallModel:        "kimi-small",
		ProjectConfigMode: config.OpenCodeProjectConfigDisable,
	})
	if err != nil {
		t.Fatalf("PrepareOpenCodeAPIProfileCreate: %v", err)
	}
	profile, ok := config.CurrentOpenCodeAPIProfile(record)
	if !ok {
		t.Fatal("CurrentOpenCodeAPIProfile did not return created profile")
	}

	tmpDir := evalSymlinkForTest(t, t.TempDir())
	configPath := filepath.Join(tmpDir, "config.json")
	cfg := config.DefaultAppConfig()
	cfg.OpenCode.Profiles = []config.OpenCodeAPIProfileRecord{record}
	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "codex-remote-test",
		ConfigPath: configPath,
		Paths:      relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		Services:   defaultFeishuServices(),
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     tmpDir,
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	var captured relayruntime.HeadlessLaunchOptions
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		captured = opts
		go tr.Carrier.OnCarrierHello(context.Background(), relayws.ConnectionMeta{ConnectionID: 88}, agentproto.Hello{
			Instance: agentproto.InstanceHello{InstanceID: opts.InstanceID, Backend: agentproto.BackendOpenCode},
		})
		return 4412, nil
	}

	workDir := filepath.Join(tmpDir, "ws")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	pid, err := tr.Carrier.Launch(ctx, team.CarrierLaunchRequest{
		RunID:        "run-oc-ok",
		ProjectID:    "proj-oc",
		RoleID:       "eng-oc",
		InstanceID:   "team-proj-eng-oc",
		Backend:      agentproto.BackendOpenCode,
		ModelProfile: profile.ID,
		WorktreePath: workDir,
	})
	if err != nil || pid != 4412 {
		t.Fatalf("expected OpenCode team carrier Launch to succeed, got pid=%d err=%v", pid, err)
	}
	if got := envLookup(captured.Env, config.OpenCodeRuntimeProfileIDEnv); got != profile.ID {
		t.Fatalf("expected %s=%q, got %q", config.OpenCodeRuntimeProfileIDEnv, profile.ID, got)
	}
	cfgContent := envLookup(captured.Env, config.OpenCodeConfigContentEnv)
	authContent := envLookup(captured.Env, config.OpenCodeAuthContentEnv)
	if !strings.Contains(cfgContent, "kimi-k2") || !strings.Contains(authContent, "oc-r6-secret") {
		t.Fatalf("expected OpenCode profile config/auth env projected on team carrier, got cfg=%q auth=%q", cfgContent, authContent)
	}

	_, missingErr := tr.Carrier.Launch(ctx, team.CarrierLaunchRequest{
		RunID:        "run-oc-bad",
		ProjectID:    "proj-oc",
		RoleID:       "eng-oc",
		InstanceID:   "team-proj-eng-oc-bad",
		Backend:      agentproto.BackendOpenCode,
		ModelProfile: state.NormalizeOpenCodeProfileID("op_missing_r6"),
		WorktreePath: workDir,
	})
	if missingErr == nil || !team.IsFatalBootError(missingErr.Error()) {
		t.Fatalf("expected missing OpenCode profile to return fatal boot error matching IsFatalBootError, got %v", missingErr)
	}
}

func TestTeamRoleBotOpenIDBackfillOnFactsRefresh(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{})
	app.admin.loadConfig = func() (config.LoadedAppConfig, error) {
		return config.LoadedAppConfig{Config: config.AppConfig{
			Feishu: config.FeishuSettings{Apps: []config.FeishuAppConfig{
				{ID: "gw-late", Name: "Late Bot", AppID: "cli_late_app", AppSecret: "secret"},
			}},
		}}, nil
	}
	app.configureFeishuFactsStateLocked(stateDir)
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     stateDir,
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	ctx := context.Background()
	_, err = tr.Store.UpsertRole(ctx, team.Role{
		ID: "eng-late", Name: "Late Eng", Backend: "codex", GatewayID: "gw-late",
	})
	if err != nil {
		t.Fatal(err)
	}

	prevBot := getFeishuBotInfo
	prevScopes := listFeishuAppConfiguredScopes
	defer func() {
		getFeishuBotInfo = prevBot
		listFeishuAppConfiguredScopes = prevScopes
	}()
	getFeishuBotInfo = func(context.Context, feishu.LiveGatewayConfig) (feishu.BotInfo, error) {
		return feishu.BotInfo{AppName: "Late Bot", OpenID: "ou_late_bot_99"}, nil
	}
	listFeishuAppConfiguredScopes = func(context.Context, feishu.LiveGatewayConfig) ([]feishu.AppScopeStatus, error) {
		return nil, nil
	}

	if _, err := app.RefreshFeishuBotFacts(ctx, "gw-late"); err != nil {
		t.Fatalf("RefreshFeishuBotFacts: %v", err)
	}
	role, err := tr.Store.GetRole(ctx, "eng-late")
	if err != nil {
		t.Fatal(err)
	}
	if role.BotAppID != "cli_late_app" || role.BotOpenID != "ou_late_bot_99" {
		t.Fatalf("expected role bot identity backfilled on facts refresh, got %+v", role)
	}
}

func TestObserveTokenUsageBaselineSubtractionAndContextPctIsolation(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     stateDir,
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	ctx := context.Background()
	_, _ = tr.Store.UpsertRole(ctx, team.Role{ID: "lead", Name: "负责人", IsLeader: true, Backend: "antigravity", GatewayID: "gw-l"})
	proj, _ := tr.Store.CreateProject(ctx, team.Project{Name: "UsageProj", ChatID: "oc_u1", LeaderRoleID: "lead"})
	run1, _ := tr.Store.CreateRun(ctx, team.AgentRun{ProjectID: proj.ID, RoleID: "lead", Status: team.RunRunning})
	run2, _ := tr.Store.CreateRun(ctx, team.AgentRun{ProjectID: proj.ID, RoleID: "lead", Status: team.RunRunning})

	rt := tr.Carrier
	window := 1048576
	slot := &teamCarrierSlot{
		runID:      run1.ID,
		projectID:  proj.ID,
		roleID:     "lead",
		instanceID: "inst-1",
		connID:     7,
	}
	rt.mu.Lock()
	rt.slots["inst-1"] = slot
	rt.mu.Unlock()

	// Run 1 accumulates 1M inputTokens across multiple calls, while actual context occupancy is 120k (11%).
	rt.observeTokenUsage(7, "inst-1", tr.Coordinator, agentproto.Event{
		Kind: agentproto.EventThreadTokenUsageUpdated,
		TokenUsage: &agentproto.ThreadTokenUsage{
			ModelContextWindow: &window,
			Last:               agentproto.TokenUsageBreakdown{TotalTokens: 120000},
			Total:              agentproto.TokenUsageBreakdown{InputTokens: 1000000, CachedInputTokens: 900000, OutputTokens: 12000, ReasoningOutputTokens: 3000, TotalTokens: 1012000},
		},
	})
	if pct := tr.Coordinator.Guards().ContextUtilization(proj.ID, "lead"); pct != 11 {
		t.Fatalf("ContextUtilization = %d, want 11 (must not use cumulative Total)", pct)
	}
	got1, _ := tr.Store.GetRun(ctx, run1.ID)
	if got1.InputTokens != 1000000 || got1.CachedInputTokens != 900000 || got1.OutputTokens != 12000 || got1.ContextTokens != 120000 {
		t.Fatalf("unexpected run1 usage: %+v", got1)
	}

	// Simulate warm slot reuse for run 2: baseline snapshots lastSessionTotal, so run 2 only records delta!
	rt.mu.Lock()
	slot.runID = run2.ID
	slot.runUsageBaseline = slot.lastSessionTotal
	rt.mu.Unlock()
	rt.observeTokenUsage(7, "inst-1", tr.Coordinator, agentproto.Event{
		Kind: agentproto.EventThreadTokenUsageUpdated,
		TokenUsage: &agentproto.ThreadTokenUsage{
			ModelContextWindow: &window,
			Last:               agentproto.TokenUsageBreakdown{TotalTokens: 160000},
			Total:              agentproto.TokenUsageBreakdown{InputTokens: 1450000, CachedInputTokens: 1320000, OutputTokens: 18000, ReasoningOutputTokens: 4500, TotalTokens: 1468000},
		},
	})
	got2, _ := tr.Store.GetRun(ctx, run2.ID)
	if got2.InputTokens != 450000 || got2.CachedInputTokens != 420000 || got2.OutputTokens != 6000 || got2.ReasoningOutputTokens != 1500 || got2.ContextTokens != 160000 {
		t.Fatalf("unexpected run2 delta usage: %+v", got2)
	}

	// Cumulative Total alone with Last.TotalTokens == 0 must NOT inflate ContextUtilization to >= 80%.
	rt.observeTokenUsage(7, "inst-1", tr.Coordinator, agentproto.Event{
		Kind: agentproto.EventThreadTokenUsageUpdated,
		TokenUsage: &agentproto.ThreadTokenUsage{
			ModelContextWindow: &window,
			Last:               agentproto.TokenUsageBreakdown{},
			Total:              agentproto.TokenUsageBreakdown{TotalTokens: 9680000},
		},
	})
	if pct := tr.Coordinator.Guards().ContextUtilization(proj.ID, "lead"); pct != 15 {
		t.Fatalf("cumulative-only event polluted ContextUtilization to %d, want 15", pct)
	}
}
