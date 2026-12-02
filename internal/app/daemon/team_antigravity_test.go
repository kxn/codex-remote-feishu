package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestAntigravityTeamCarrierLaunchAndCommandIntentMetadata(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	configPath := filepath.Join(tmpDir, "config.json")
	teamHome := filepath.Join(tmpDir, "team-home-eng")

	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{ConfigPath: configPath})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     tmpDir,
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	var launches []relayruntime.HeadlessLaunchOptions
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		launches = append(launches, opts)
		go tr.Carrier.OnCarrierHello(context.Background(), relayws.ConnectionMeta{ConnectionID: uint64(100 + len(launches))}, agentproto.Hello{
			Instance: agentproto.InstanceHello{InstanceID: opts.InstanceID, Backend: agentproto.BackendAntigravity},
		})
		return 5500 + len(launches), nil
	}

	workDir := filepath.Join(tmpDir, "ws")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	pid, err := tr.Carrier.Launch(ctx, team.CarrierLaunchRequest{
		RunID:          "run-agy-1",
		ProjectID:      "proj-agy",
		RoleID:         "eng-agy",
		InstanceID:     "team-proj-eng-agy-1",
		Backend:        agentproto.BackendAntigravity,
		ModelProfile:   "gemini-4-neon",
		StandingPrompt: "Always check tests.",
		WorktreePath:   workDir,
		TeamHomeDir:    teamHome,
	})
	if err != nil || pid != 5501 {
		t.Fatalf("Launch explicit model = pid=%d err=%v", pid, err)
	}
	first := launches[0]
	if first.LaunchMode != relayruntime.HeadlessLaunchModeAntigravityACP {
		t.Fatalf("LaunchMode = %q, want %q", first.LaunchMode, relayruntime.HeadlessLaunchModeAntigravityACP)
	}
	if got := envLookup(first.Env, config.AntigravityRuntimeAccessModeEnv); got != agentproto.AccessModeFullAccess {
		t.Fatalf("access mode env = %q, want full_access", got)
	}
	if got := envLookup(first.Env, config.AntigravityModelEnv); got != "gemini-4-neon" {
		t.Fatalf("model env = %q, want gemini-4-neon", got)
	}
	if got := envLookup(first.Env, config.AntigravityPromptInjectionModeEnv); got != config.AntigravityPromptInjectionRuleFile {
		t.Fatalf("prompt injection mode env = %q, want %q", got, config.AntigravityPromptInjectionRuleFile)
	}
	if got := envLookup(first.Env, config.AntigravityAppendSystemPromptEnv); got != "" {
		t.Fatalf("rule_file default must not set %s, got %q", config.AntigravityAppendSystemPromptEnv, got)
	}
	wantRuleDir := filepath.Join(teamHome, "antigravity-rules")
	if got := envLookup(first.Env, config.AntigravityRuleDirEnv); got != wantRuleDir {
		t.Fatalf("rule dir env = %q, want %q", got, wantRuleDir)
	}
	ruleBytes, err := os.ReadFile(filepath.Join(wantRuleDir, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read isolated AGENTS.md: %v", err)
	}
	if string(ruleBytes) != "Always check tests.\n" {
		t.Fatalf("AGENTS.md content = %q, want %q", string(ruleBytes), "Always check tests.\n")
	}
	if _, err := os.Stat(filepath.Join(workDir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("workDir AGENTS.md must not be created (stat err=%v)", err)
	}

	_, err = tr.Carrier.Launch(ctx, team.CarrierLaunchRequest{
		RunID:        "run-agy-2",
		ProjectID:    "proj-agy",
		RoleID:       "lead-agy",
		InstanceID:   "team-proj-lead-agy-2",
		Backend:      agentproto.BackendAntigravity,
		ModelProfile: "default",
		WorktreePath: workDir,
	})
	if err != nil {
		t.Fatalf("Launch default model: %v", err)
	}
	if got := envLookup(launches[1].Env, config.AntigravityModelEnv); got != "" {
		t.Fatalf("default modelProfile should not set %s, got %q", config.AntigravityModelEnv, got)
	}
	if got := envLookup(launches[1].Env, config.AntigravityRuleDirEnv); got != "" {
		t.Fatalf("empty standingPrompt should not set %s, got %q", config.AntigravityRuleDirEnv, got)
	}

	// Verify observeItemCommandIntent extracts teamctl send intent from ACP metadata["command"]
	// end-to-end through Coordinator.DispatchOnce and fires a OneSecond reaction.
	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = app.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancelRun()
		<-runDone
	})
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if app.localRelayAgentURL() != "" {
			break
		}
		time.Sleep(3 * time.Millisecond)
	}
	if app.localRelayAgentURL() == "" {
		t.Fatal("app did not expose localRelayAgentURL in time")
	}

	var clientsMu sync.Mutex
	var cancels []context.CancelFunc
	t.Cleanup(func() {
		clientsMu.Lock()
		for _, fn := range cancels {
			fn()
		}
		clientsMu.Unlock()
	})
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		launches = append(launches, opts)
		relayURL := envLookup(opts.Env, config.RelayServerURLEnv)
		cCtx, cCancel := context.WithCancel(context.Background())
		var client *relayws.Client
		client = relayws.NewClient(relayURL, agentproto.Hello{
			Instance: agentproto.InstanceHello{InstanceID: opts.InstanceID, Backend: agentproto.BackendAntigravity, Source: "headless", Managed: true},
		}, relayws.ClientCallbacks{
			OnCommand: func(_ context.Context, cmd agentproto.Command) error {
				if cmd.Kind == agentproto.CommandPromptSend {
					go func() {
						_ = client.SendEvents([]agentproto.Event{{
							Kind:     agentproto.EventItemStarted,
							ItemKind: "command_execution",
							Metadata: map[string]any{"command": "teamctl msg send --to leader --body done"},
						}})
					}()
				}
				return nil
			},
		})
		clientsMu.Lock()
		cancels = append(cancels, cCancel)
		clientsMu.Unlock()
		go func() { _ = client.Run(cCtx) }()
		return 5500 + len(launches), nil
	}
	app.stopProcess = func(int, time.Duration) error { return nil }

	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:        "eng-agy",
		Name:      "Engineer",
		Backend:   string(agentproto.BackendAntigravity),
		GatewayID: "gw-agy",
	}); err != nil {
		t.Fatalf("UpsertRole: %v", err)
	}
	proj, err := tr.Store.CreateProject(ctx, team.Project{
		Name:          "P",
		ChatID:        "chat-agy",
		LeaderRoleID:  "eng-agy",
		WorkspaceRoot: workDir,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := tr.Store.UpsertProjectMember(ctx, team.ProjectMember{
		ProjectID: proj.ID,
		RoleID:    "eng-agy",
		Status:    team.MemberActive,
	}); err != nil {
		t.Fatalf("UpsertProjectMember: %v", err)
	}
	if _, _, err := tr.Store.EnqueueInbox(ctx, team.InboxMessage{
		DedupKey:     "agy:intent:1",
		ProjectID:    proj.ID,
		TargetRoleID: "eng-agy",
		FromActor:    "user:u1",
		SourceMsgID:  "om_src_intent_1",
		Content:      "请发送进度通知",
	}); err != nil {
		t.Fatalf("EnqueueInbox: %v", err)
	}
	n, err := tr.Coordinator.DispatchOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("DispatchOnce = (%d, %v), want (1, nil)", n, err)
	}
	var sawReaction bool
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		for _, op := range gw.snapshotOps() {
			if op.Kind == feishu.OperationAddReaction && op.MessageID == "om_src_intent_1" && op.EmojiType == "OneSecond" {
				sawReaction = true
				break
			}
		}
		if sawReaction {
			break
		}
		time.Sleep(3 * time.Millisecond)
	}
	if !sawReaction {
		t.Fatalf("expected OneSecond reaction op on om_src_intent_1, got ops=%+v", gw.snapshotOps())
	}
	if _, ok := defaultWarmIdleTTLMap()[agentproto.BackendAntigravity]; !ok {
		t.Fatal("expected BackendAntigravity in defaultWarmIdleTTLMap")
	}
}

func TestAntigravityFatalBootErrorsTripCrashBreakerOnFirstFailure(t *testing.T) {
	cases := []struct {
		name      string
		roleID    string
		event     agentproto.Event
		wantCode  string
		wantMatch string
	}{
		{
			name:   "system error model unavailable",
			roleID: "role-bad-model",
			event: agentproto.Event{
				Kind:     agentproto.EventSystemError,
				ThreadID: "agy-ses-bad-model",
				Problem: &agentproto.ErrorInfo{
					Code:    "antigravity_model_unavailable",
					Message: `Antigravity model "missing-model" is not available`,
				},
			},
			wantCode:  "antigravity_model_unavailable",
			wantMatch: "antigravity_model_unavailable",
		},
		{
			name:   "system error auth required",
			roleID: "role-no-auth",
			event: agentproto.Event{
				Kind:     agentproto.EventSystemError,
				ThreadID: "agy-ses-no-auth",
				Problem: &agentproto.ErrorInfo{
					Code:    "antigravity_auth_required",
					Message: "Antigravity CLI 尚未登录（Authentication required）。",
				},
			},
			wantCode:  "antigravity_auth_required",
			wantMatch: "antigravity_auth_required",
		},
		{
			name:   "turn completed failed auth required",
			roleID: "role-turn-auth",
			event: agentproto.Event{
				Kind:     agentproto.EventTurnCompleted,
				ThreadID: "agy-ses-turn-auth",
				Status:   "failed",
				Problem: &agentproto.ErrorInfo{
					Code:    "antigravity_auth_required",
					Message: "Antigravity CLI 尚未登录（Authentication required）。",
				},
			},
			wantCode:  "antigravity_auth_required",
			wantMatch: "antigravity_auth_required",
		},
	}

	tmpDir := t.TempDir()
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     tmpDir,
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	ctx := context.Background()
	proj, err := tr.Store.CreateProject(ctx, team.Project{
		Name:   "FatalBoot",
		ChatID: "chat-fatal-boot",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tr.Store.UpsertRole(ctx, team.Role{
				ID:      tc.roleID,
				Name:    tc.roleID,
				Backend: string(agentproto.BackendAntigravity),
			}); err != nil {
				t.Fatalf("UpsertRole: %v", err)
			}
			instanceID := "inst-" + tc.roleID
			run, err := tr.Store.CreateRun(ctx, team.AgentRun{
				ID:                "run-" + tc.roleID,
				ProjectID:         proj.ID,
				RoleID:            tc.roleID,
				CarrierInstanceID: instanceID,
				Status:            team.RunRunning,
				StartedAt:         time.Now().UTC(),
			})
			if err != nil {
				t.Fatalf("CreateRun: %v", err)
			}
			connID := uint64(300 + i)
			tr.Carrier.mu.Lock()
			tr.Carrier.slots[instanceID] = &teamCarrierSlot{
				instanceID:        instanceID,
				carrierInstanceID: instanceID,
				projectID:         proj.ID,
				roleID:            tc.roleID,
				runID:             run.ID,
				backend:           agentproto.BackendAntigravity,
				connID:            connID,
			}
			tr.Carrier.carrierSlots[instanceID] = tr.Carrier.slots[instanceID]
			tr.Carrier.mu.Unlock()

			tr.Carrier.OnCarrierEvents(ctx, relayws.ConnectionMeta{ConnectionID: connID}, instanceID, []agentproto.Event{tc.event})

			blocked, reason := tr.Coordinator.CrashBreaker().IsBlocked(proj.ID, tc.roleID)
			if !blocked || !strings.Contains(reason, tc.wantMatch) {
				t.Fatalf("expected immediate crash breaker block containing %q, got blocked=%v reason=%q", tc.wantMatch, blocked, reason)
			}
			gotRun, err := tr.Store.GetRun(ctx, run.ID)
			if err != nil {
				t.Fatalf("GetRun: %v", err)
			}
			if gotRun.Status != team.RunFailed || !strings.Contains(gotRun.ExitReason, tc.wantCode) {
				t.Fatalf("expected RunFailed with code %q, got status=%s exitReason=%q", tc.wantCode, gotRun.Status, gotRun.ExitReason)
			}
		})
	}
}

func TestAntigravityTeamRuleFileMaterializationAndRefresh(t *testing.T) {
	tmpDir := t.TempDir()
	teamHome := filepath.Join(tmpDir, "team-home")

	// Fallback path when TeamHomeDir is empty must stay under stateDir with sanitized segments.
	fallbackDir := antigravityTeamRuleDir(tmpDir, team.CarrierLaunchRequest{
		ProjectID: "proj/../weird",
		RoleID:    "role:alpha",
	})
	wantFallbackPrefix := filepath.Join(tmpDir, "team-antigravity-rules") + string(filepath.Separator)
	if !strings.HasPrefix(fallbackDir, wantFallbackPrefix) {
		t.Fatalf("fallback rule dir = %q, want under %q", fallbackDir, wantFallbackPrefix)
	}

	gotDir, err := syncAntigravityTeamRuleFile(antigravityTeamRuleDir(tmpDir, team.CarrierLaunchRequest{TeamHomeDir: teamHome}), "Rule v1")
	if err != nil {
		t.Fatalf("syncAntigravityTeamRuleFile v1: %v", err)
	}
	wantDir := filepath.Join(teamHome, "antigravity-rules")
	if gotDir != wantDir {
		t.Fatalf("gotDir = %q, want %q", gotDir, wantDir)
	}
	data, err := os.ReadFile(filepath.Join(wantDir, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	if string(data) != "Rule v1\n" {
		t.Fatalf("AGENTS.md = %q, want %q", string(data), "Rule v1\n")
	}

	// Clearing standingPrompt deletes stale AGENTS.md and returns empty ruleDir.
	gotDir, err = syncAntigravityTeamRuleFile(wantDir, "   ")
	if err != nil {
		t.Fatalf("syncAntigravityTeamRuleFile clear: %v", err)
	}
	if gotDir != "" {
		t.Fatalf("expected empty ruleDir on cleared prompt, got %q", gotDir)
	}
	if _, err := os.Stat(filepath.Join(wantDir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("expected stale AGENTS.md removed, stat err=%v", err)
	}
}

func TestAntigravityTeamPromptInjectionModesAndWarmPoolEviction(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	workDir := filepath.Join(tmpDir, "ws")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(tmpDir, "config.json")

	var modeMu sync.Mutex
	configuredMode := config.AntigravityPromptInjectionAppend

	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		LoadConfig: func() (config.LoadedAppConfig, error) {
			modeMu.Lock()
			mode := configuredMode
			modeMu.Unlock()
			cfg := config.DefaultAppConfig()
			cfg.Antigravity.PromptInjectionMode = mode
			return config.LoadedAppConfig{Path: configPath, Config: cfg}, nil
		},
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

	var launches []relayruntime.HeadlessLaunchOptions
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		launches = append(launches, opts)
		go tr.Carrier.OnCarrierHello(context.Background(), relayws.ConnectionMeta{ConnectionID: uint64(200 + len(launches))}, agentproto.Hello{
			Instance: agentproto.InstanceHello{InstanceID: opts.InstanceID, Backend: agentproto.BackendAntigravity},
		})
		return 6500 + len(launches), nil
	}
	app.stopProcess = func(int, time.Duration) error { return nil }

	ctx := context.Background()
	teamHome := filepath.Join(tmpDir, "team-home-append")
	// 1. config.json = system_prompt_append -> sends append env, skips rule dir.
	pid, err := tr.Carrier.Launch(ctx, team.CarrierLaunchRequest{
		RunID:          "run-append-1",
		ProjectID:      "proj-mode",
		RoleID:         "reviewer",
		InstanceID:     "team-proj-reviewer-1",
		Backend:        agentproto.BackendAntigravity,
		StandingPrompt: "Review only.",
		WorktreePath:   workDir,
		TeamHomeDir:    teamHome,
	})
	if err != nil || pid != 6501 {
		t.Fatalf("append launch = pid=%d err=%v", pid, err)
	}
	if got := envLookup(launches[0].Env, config.AntigravityPromptInjectionModeEnv); got != config.AntigravityPromptInjectionAppend {
		t.Fatalf("append mode env = %q", got)
	}
	if got := envLookup(launches[0].Env, config.AntigravityAppendSystemPromptEnv); !strings.Contains(got, "Review only.") {
		t.Fatalf("append prompt env = %q", got)
	}
	if got := envLookup(launches[0].Env, config.AntigravityRuleDirEnv); got != "" {
		t.Fatalf("system_prompt_append must omit rule dir env, got %q", got)
	}

	// 2. Switch config to rule_file and test env override precedence.
	modeMu.Lock()
	configuredMode = config.AntigravityPromptInjectionRuleFile
	modeMu.Unlock()
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths:   relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
		BaseEnv: []string{config.AntigravityPromptInjectionModeEnv + "=" + config.AntigravityPromptInjectionAppend},
	})
	_, err = tr.Carrier.Launch(ctx, team.CarrierLaunchRequest{
		RunID:          "run-env-override",
		ProjectID:      "proj-mode",
		RoleID:         "env-role",
		InstanceID:     "team-proj-env-role-1",
		Backend:        agentproto.BackendAntigravity,
		StandingPrompt: "Override rule.",
		WorktreePath:   workDir,
		TeamHomeDir:    teamHome,
	})
	if err != nil {
		t.Fatalf("env override launch: %v", err)
	}
	if got := envLookup(launches[1].Env, config.AntigravityPromptInjectionModeEnv); got != config.AntigravityPromptInjectionAppend {
		t.Fatalf("env override should win over config rule_file, got %q", got)
	}
	if got := envLookup(launches[1].Env, config.AntigravityRuleDirEnv); got != "" {
		t.Fatalf("env override append mode should not set rule dir, got %q", got)
	}

	// 3. Test warm pool reuse in rule_file and eviction when config flips to system_prompt_append.
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
	})
	tr.Carrier.SetWarmIdleTTL(agentproto.BackendAntigravity, 5*time.Second)

	warmReq := team.CarrierLaunchRequest{
		RunID:          "run-warm-1",
		ProjectID:      "proj-warm",
		RoleID:         "worker",
		InstanceID:     "team-proj-worker-1",
		Backend:        agentproto.BackendAntigravity,
		StandingPrompt: "Warm rule.",
		WorktreePath:   workDir,
		TeamHomeDir:    filepath.Join(tmpDir, "team-home-warm"),
		TokenFilePath:  filepath.Join(tmpDir, "token.json"),
	}
	pid1, err := tr.Carrier.Launch(ctx, warmReq)
	if err != nil {
		t.Fatalf("warm launch 1: %v", err)
	}
	tr.Carrier.mu.Lock()
	slot := tr.Carrier.slots[warmReq.InstanceID]
	delete(tr.Carrier.slots, warmReq.InstanceID)
	tr.Carrier.parkSlotLocked(slot, 5*time.Second)
	tr.Carrier.mu.Unlock()

	warmReq2 := warmReq
	warmReq2.RunID = "run-warm-2"
	warmReq2.InstanceID = "team-proj-worker-2"
	pid2, err := tr.Carrier.Launch(ctx, warmReq2)
	if err != nil {
		t.Fatalf("warm launch 2: %v", err)
	}
	if pid2 != pid1 {
		t.Fatalf("expected warm slot reuse under matching rule_file mode: got pid %d vs %d", pid2, pid1)
	}

	// Park again, then switch config to system_prompt_append -> warm slot must be evicted!
	tr.Carrier.mu.Lock()
	slot2 := tr.Carrier.slots[warmReq2.InstanceID]
	delete(tr.Carrier.slots, warmReq2.InstanceID)
	tr.Carrier.parkSlotLocked(slot2, 5*time.Second)
	tr.Carrier.mu.Unlock()

	modeMu.Lock()
	configuredMode = config.AntigravityPromptInjectionAppend
	modeMu.Unlock()

	warmReq3 := warmReq
	warmReq3.RunID = "run-warm-3"
	warmReq3.InstanceID = "team-proj-worker-3"
	pid3, err := tr.Carrier.Launch(ctx, warmReq3)
	if err != nil {
		t.Fatalf("warm launch 3 after mode switch: %v", err)
	}
	if pid3 == pid1 {
		t.Fatalf("expected warm slot eviction after promptInjectionMode change, still reused pid %d", pid3)
	}
	last := launches[len(launches)-1]
	if got := envLookup(last.Env, config.AntigravityPromptInjectionModeEnv); got != config.AntigravityPromptInjectionAppend {
		t.Fatalf("post-eviction launch mode = %q, want %q", got, config.AntigravityPromptInjectionAppend)
	}
}

func TestAntigravityHeadlessLaunchEnvInjectionModes(t *testing.T) {
	cases := []struct {
		name           string
		configuredMode string
		wantMode       string
		wantAppend     string
	}{
		{
			name:           "default rule_file strips inherited append env",
			configuredMode: "",
			wantMode:       config.AntigravityPromptInjectionRuleFile,
			wantAppend:     "",
		},
		{
			name:           "system_prompt_append preserves append env",
			configuredMode: config.AntigravityPromptInjectionAppend,
			wantMode:       config.AntigravityPromptInjectionAppend,
			wantAppend:     "inherited-rule",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			t.Setenv("HOME", tmpDir)
			workDir := filepath.Join(tmpDir, "ws")
			if err := os.MkdirAll(workDir, 0o755); err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(tmpDir, "config.json")

			gw := &teamTestGateway{}
			app := New(":0", ":0", gw, agentproto.ServerIdentity{})
			var launched relayruntime.HeadlessLaunchOptions
			app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
				launched = opts
				return 7101, nil
			}
			app.ConfigureAdmin(AdminRuntimeOptions{
				ConfigPath: configPath,
				LoadConfig: func() (config.LoadedAppConfig, error) {
					cfg := config.DefaultAppConfig()
					cfg.Antigravity.PromptInjectionMode = tc.configuredMode
					return config.LoadedAppConfig{Path: configPath, Config: cfg}, nil
				},
			})
			app.SetHeadlessRuntime(HeadlessRuntimeConfig{
				BinaryPath: "codex-remote-test",
				Paths:      relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
				BaseEnv:    []string{config.AntigravityAppendSystemPromptEnv + "=inherited-rule"},
			})

			_ = app.startManagedHeadless(control.DaemonCommand{
				Kind:       control.DaemonCommandStartHeadless,
				InstanceID: "inst-agy-single",
				Backend:    agentproto.BackendAntigravity,
				ThreadCWD:  workDir,
			})

			if got := envLookup(launched.Env, config.AntigravityPromptInjectionModeEnv); got != tc.wantMode {
				t.Fatalf("mode env = %q, want %q", got, tc.wantMode)
			}
			if got := envLookup(launched.Env, config.AntigravityAppendSystemPromptEnv); got != tc.wantAppend {
				t.Fatalf("append env = %q, want %q", got, tc.wantAppend)
			}
		})
	}
}

func TestAntigravityHeadlessLaunchStripsStaleProfileEnv(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	workDir := filepath.Join(tmpDir, "ws")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(tmpDir, "config.json")

	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	var launched relayruntime.HeadlessLaunchOptions
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		launched = opts
		return 7102, nil
	}
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadedAppConfig{Path: configPath, Config: config.DefaultAppConfig()}, nil
		},
	})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "codex-remote-test",
		Paths:      relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
		BaseEnv: []string{
			config.AntigravityModelEnv + "=stale-model",
			config.AntigravityEffortEnv + "=high",
			config.AntigravityRuleDirEnv + "=/tmp/stale-rules",
		},
	})

	_ = app.startManagedHeadless(control.DaemonCommand{
		Kind:                 control.DaemonCommandStartHeadless,
		InstanceID:           "inst-agy-clean",
		Backend:              agentproto.BackendAntigravity,
		AntigravityProfileID: config.AntigravityDefaultProfileID,
		ThreadCWD:            workDir,
	})

	for _, key := range []string{config.AntigravityModelEnv, config.AntigravityEffortEnv, config.AntigravityRuleDirEnv} {
		if got := envLookup(launched.Env, key); got != "" {
			t.Fatalf("expected stale %s stripped for default profile, got %q", key, got)
		}
	}
}
