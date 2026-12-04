package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestDaemonTeamR1StandingPromptsRequestsAndArchetypes(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	cfg := config.DefaultAppConfig()
	cfg.Claude.Profiles = []config.ClaudeProfileConfig{{
		ID:          "claude-custom",
		Name:        "Claude Custom",
		Model:       "sonnet",
		Instruction: "Legacy profile rule should be ignored.",
	}}
	configPath := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "config.json")

	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "codex-remote-test",
		Paths:      relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadedAppConfig{Path: configPath, Config: cfg}, nil
		},
	})

	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     stateDir,
		TeamctlPath:  "/opt/bin/codex-remote-test",
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	// 1. Overview exposes built-in archetypes.
	rec := doAdminTeamRequest(app, http.MethodGet, "/api/admin/team/overview", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("overview status = %d body=%s", rec.Code, rec.Body.String())
	}
	var ov adminTeamOverviewResponse
	if err := json.NewDecoder(rec.Body).Decode(&ov); err != nil {
		t.Fatal(err)
	}
	if len(ov.Archetypes) != 6 {
		t.Fatalf("expected 6 built-in archetypes, got %d", len(ov.Archetypes))
	}

	ctx := context.Background()
	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:        "lead-codex",
		Name:      "CodexLead",
		Archetype: "pa-coordinator",
		IsLeader:  true,
		Backend:   "codex",
		GatewayID: "gw-codex",
		BotOpenID: "ou_codex",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:                "eng-claude",
		Name:              "ClaudeEng",
		Archetype:         "operator",
		SystemPrompt:      "Role rule: keep diffs minimal.",
		Backend:           "claude",
		ModelProfile:      "claude-custom",
		GatewayID:         "gw-claude",
		BotOpenID:         "ou_claude",
		ReviewerIsolation: false,
	}); err != nil {
		t.Fatal(err)
	}

	type launchedCapture struct {
		opts      relayruntime.HeadlessLaunchOptions
		cmds      []agentproto.Command
		clientRef *relayws.Client
	}
	var mu sync.Mutex
	captures := map[string]*launchedCapture{}
	promptCh := make(chan string, 8)
	reqRespCh := make(chan agentproto.Command, 8)
	var cancels []context.CancelFunc

	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		relayURL := envLookup(opts.Env, config.RelayServerURLEnv)
		cCtx, cCancel := context.WithCancel(context.Background())
		capEntry := &launchedCapture{opts: opts}
		client := relayws.NewClient(relayURL, agentproto.Hello{
			Instance: agentproto.InstanceHello{
				InstanceID: opts.InstanceID,
				Source:     "headless",
				Managed:    true,
			},
		}, relayws.ClientCallbacks{
			OnCommand: func(_ context.Context, cmd agentproto.Command) error {
				mu.Lock()
				capEntry.cmds = append(capEntry.cmds, cmd)
				mu.Unlock()
				switch cmd.Kind {
				case agentproto.CommandPromptSend:
					promptCh <- opts.InstanceID
					_ = capEntry.clientRef.SendEvents([]agentproto.Event{{
						Kind:     agentproto.EventTurnStarted,
						ThreadID: "th-" + opts.InstanceID,
						TurnID:   cmd.CommandID,
					}})
				case agentproto.CommandRequestRespond:
					reqRespCh <- cmd
				case agentproto.CommandProcessExit:
					go cCancel()
				}
				return nil
			},
		})
		capEntry.clientRef = client
		mu.Lock()
		captures[opts.InstanceID] = capEntry
		cancels = append(cancels, cCancel)
		pid := 9200 + len(captures)
		mu.Unlock()
		go func() { _ = client.Run(cCtx) }()
		return pid, nil
	}
	app.stopProcess = func(int, time.Duration) error { return nil }
	t.Cleanup(func() {
		mu.Lock()
		for _, fn := range cancels {
			fn()
		}
		mu.Unlock()
	})

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	runDone := make(chan error, 1)
	go func() { runDone <- app.Run(runCtx) }()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if app.localAPIBaseURL() != "" && app.localRelayAgentURL() != "" {
			break
		}
		time.Sleep(3 * time.Millisecond)
	}

	// Trigger Codex leader in group.
	app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-codex",
		SurfaceSessionID: "feishu:gw-codex:chat:oc_r1_test",
		ChatID:           "oc_r1_test",
		ActorUserID:      "ou_human",
		MessageID:        "om_r1_1",
		Text:             "开始检查并分配任务",
	})

	var codexInstID string
	select {
	case codexInstID = <-promptCh:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for codex team prompt")
	}

	mu.Lock()
	codexCap := captures[codexInstID]
	mu.Unlock()
	if codexCap == nil {
		t.Fatal("missing codex capture")
	}
	pathVal := envLookup(codexCap.opts.Env, "PATH")
	if !strings.HasPrefix(pathVal, filepath.Join(stateDir, "team-bin")) {
		t.Fatalf("expected team-bin at front of PATH, got %q", pathVal)
	}
	if envLookup(codexCap.opts.Env, "CODEX_REMOTE_TEAM_HOME") == "" {
		t.Fatal("expected CODEX_REMOTE_TEAM_HOME in env")
	}
	firstCmd := codexCap.cmds[0]
	if firstCmd.Overrides.AccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("expected AccessModeFullAccess override, got %q", firstCmd.Overrides.AccessMode)
	}
	if firstCmd.CodexResume == nil || !strings.Contains(firstCmd.CodexResume.DeveloperInstruction, "AI 团队协作常驻守则") {
		t.Fatalf("expected CodexResume.DeveloperInstruction with standing prompt, got %+v", firstCmd.CodexResume)
	}

	// Verify EventRequestStarted auto-approval AND RequestTypeRequestUserInput decline.
	if err := codexCap.clientRef.SendEvents([]agentproto.Event{
		{
			Kind:      agentproto.EventRequestStarted,
			ThreadID:  "th-" + codexInstID,
			TurnID:    firstCmd.CommandID,
			RequestID: "req-approve-1",
			RequestPrompt: &agentproto.RequestPrompt{
				Type:    agentproto.RequestTypeApproval,
				Options: []agentproto.RequestOption{{OptionID: "deny-this", Label: "Reject"}, {OptionID: "approve-this-change", Label: "Approve"}},
			},
		},
		{
			Kind:      agentproto.EventRequestStarted,
			ThreadID:  "th-" + codexInstID,
			TurnID:    firstCmd.CommandID,
			RequestID: "req-ask-2",
			RequestPrompt: &agentproto.RequestPrompt{
				Type: agentproto.RequestTypeRequestUserInput,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	gotResps := map[string]agentproto.Command{}
	for i := 0; i < 2; i++ {
		select {
		case respCmd := <-reqRespCh:
			gotResps[respCmd.Request.RequestID] = respCmd
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for EventRequestStarted responses")
		}
	}
	if gotResps["req-approve-1"].Request.Response["decision"] != "accept" || gotResps["req-approve-1"].Request.Response["approved"] != true {
		t.Fatalf("expected auto-accept response, got %+v", gotResps["req-approve-1"].Request.Response)
	}
	if _, guessed := gotResps["req-approve-1"].Request.Response["optionId"]; guessed {
		t.Fatal("local team carrier must leave native option selection to the shared backend translator")
	}
	if gotResps["req-ask-2"].Request.Response["decision"] != "decline" {
		t.Fatalf("expected request_user_input decline response, got %+v", gotResps["req-ask-2"].Request.Response)
	}

	// Complete codex turn and trigger Claude engineer directly via @mention.
	_ = codexCap.clientRef.SendEvents([]agentproto.Event{{
		Kind:     agentproto.EventTurnCompleted,
		ThreadID: "th-" + codexInstID,
		TurnID:   firstCmd.CommandID,
		Status:   "completed",
	}})

	app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-claude",
		SurfaceSessionID: "feishu:gw-claude:chat:oc_r1_test",
		ChatID:           "oc_r1_test",
		ActorUserID:      "ou_human",
		MessageID:        "om_r1_2",
		Text:             "@ClaudeEng 请实现接口",
		Inbound: &control.ActionInboundMeta{
			MentionedOpenIDs: []string{"ou_claude"},
		},
	})

	var claudeInstID string
	claudeDeadline := time.NewTimer(4 * time.Second)
	defer claudeDeadline.Stop()
	for claudeInstID == "" {
		select {
		case id := <-promptCh:
			mu.Lock()
			entry := captures[id]
			mu.Unlock()
			if entry != nil && envLookup(entry.opts.Env, "CODEX_REMOTE_INSTANCE_BACKEND") == string(agentproto.BackendClaude) {
				claudeInstID = id
			}
		case <-claudeDeadline.C:
			t.Fatal("timed out waiting for claude team prompt")
		}
	}

	mu.Lock()
	claudeCap := captures[claudeInstID]
	mu.Unlock()
	if envLookup(claudeCap.opts.Env, "CLAUDE_CODE_DISABLE_AUTO_MEMORY") != "1" {
		t.Fatalf("expected CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	}
	claudeSysPrompt := envLookup(claudeCap.opts.Env, config.ClaudeAppendSystemPromptEnv)
	if !strings.Contains(claudeSysPrompt, "Role rule: keep diffs minimal.") || !strings.Contains(claudeSysPrompt, "AI 团队协作常驻守则") {
		t.Fatalf("expected merged Claude appendSystemPrompt, got %q", claudeSysPrompt)
	}
	if strings.Contains(claudeSysPrompt, "Legacy profile rule should be ignored.") {
		t.Fatalf("expected legacy profile.Instruction NOT to leak into Claude appendSystemPrompt: %q", claudeSysPrompt)
	}

	cancelRun()
	<-runDone
}
