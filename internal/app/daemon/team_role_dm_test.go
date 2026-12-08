package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/app/node"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/markdown"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestRoleDMRoutingAndCommands(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{BinaryIdentity: agentproto.BinaryIdentity{Version: "test-dm"}})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	ctx := context.Background()
	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID: "role-parttime", Name: "兼职主力", IsLeader: true,
		Backend: "codex", GatewayID: "gw-pt", DirectChatEnabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID: "role-re", Name: "逆向专家",
		Backend: "claude", ModelProfile: "sonnet", GatewayID: "gw-re", DirectChatEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Prepare one skill and one tool in role-re's kit so /status reports them.
	roleHome, err := team.EnsureRoleKitDirs(stateDir, "role-re")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(roleHome, "skills", "apk-unpack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roleHome, "skills", "apk-unpack", "SKILL.md"), []byte("---\nname: apk-unpack\ndescription: 解包 APK\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roleHome, "bin", "jadx-re"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Bound role with DirectChatEnabled=false MUST intercept p2p with notice card (never fall back to free single-chat).
	if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-pt",
		SurfaceSessionID: "feishu:gw-pt:user:ou_u1",
		ChatID:           "oc_p2p_pt",
		ActorUserID:      "ou_u1",
		Text:             "hello",
	}); !handled {
		t.Fatal("bound role with DirectChatEnabled=false must intercept p2p instead of falling back to free single-chat")
	}

	// 1b. Unbound gateway must fall through to free single-chat orchestrator.
	if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-unbound",
		SurfaceSessionID: "feishu:gw-unbound:user:ou_u1",
		ChatID:           "oc_p2p_free",
		ActorUserID:      "ou_u1",
		Text:             "hello",
	}); handled {
		t.Fatal("unbound gateway must not be intercepted by RoleDM")
	}

	// 2. Group chat surface must NOT be handled by RoleDM even when DirectChatEnabled=true.
	if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-re",
		SurfaceSessionID: "feishu:gw-re:chat:oc_group",
		ChatID:           "oc_group",
		ActorUserID:      "ou_u1",
		Text:             "hello",
	}); handled {
		t.Fatal("group chat surface must not be handled by RoleDM")
	}

	// 3. /admin, /upgrade, and reaction actions pass through even for DirectChatEnabled=true.
	for _, kind := range []control.ActionKind{control.ActionAdminRoot, control.ActionAdminCommand, control.ActionUpgradeCommand, control.ActionReactionCreated} {
		if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
			Kind:             kind,
			GatewayID:        "gw-re",
			SurfaceSessionID: "feishu:gw-re:user:ou_u1",
			ChatID:           "oc_p2p_re",
			ActorUserID:      "ou_u1",
		}); handled {
			t.Fatalf("action %s should pass through RoleDM", kind)
		}
	}

	// 4. Generic /model command sends friendly notice explaining Role DM config lives in /admin.
	if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionModelCommand,
		GatewayID:        "gw-re",
		SurfaceSessionID: "feishu:gw-re:user:ou_u1",
		ChatID:           "oc_p2p_re",
		ActorUserID:      "ou_u1",
		MessageID:        "om_model_1",
	}); !handled {
		t.Fatal("expected /model on DirectChatEnabled bot to be intercepted")
	}

	// 5. /workspace <dir>, /workspace missing, /workspace reset, /status, /help, /new.
	customDir := evalSymlinkForTest(t, t.TempDir())
	for _, act := range []control.Action{
		{Kind: control.ActionShowCommandHelp, GatewayID: "gw-re", SurfaceSessionID: "feishu:gw-re:user:ou_u1", ChatID: "oc_p2p_re", ActorUserID: "ou_u1", MessageID: "om_1"},
		{Kind: control.ActionWorkspaceRoot, GatewayID: "gw-re", SurfaceSessionID: "feishu:gw-re:user:ou_u1", ChatID: "oc_p2p_re", ActorUserID: "ou_u1", MessageID: "om_2"},
		{Kind: control.ActionTextMessage, GatewayID: "gw-re", SurfaceSessionID: "feishu:gw-re:user:ou_u1", ChatID: "oc_p2p_re", ActorUserID: "ou_u1", MessageID: "om_3", Text: "/workspace /nonexistent/dir/xyz"},
		{Kind: control.ActionTextMessage, GatewayID: "gw-re", SurfaceSessionID: "feishu:gw-re:user:ou_u1", ChatID: "oc_p2p_re", ActorUserID: "ou_u1", MessageID: "om_4", Text: "/workspace " + customDir},
		{Kind: control.ActionStatus, GatewayID: "gw-re", SurfaceSessionID: "feishu:gw-re:user:ou_u1", ChatID: "oc_p2p_re", ActorUserID: "ou_u1", MessageID: "om_5"},
		{Kind: control.ActionTextMessage, GatewayID: "gw-re", SurfaceSessionID: "feishu:gw-re:user:ou_u1", ChatID: "oc_p2p_re", ActorUserID: "ou_u1", MessageID: "om_6", Text: "/workspace reset"},
		{Kind: control.ActionNewThread, GatewayID: "gw-re", SurfaceSessionID: "feishu:gw-re:user:ou_u1", ChatID: "oc_p2p_re", ActorUserID: "ou_u1", MessageID: "om_7"},
	} {
		if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, act); !handled {
			t.Fatalf("expected action %+v to be handled", act)
		}
	}

	ops := gw.snapshotOps()
	joined := ""
	for _, op := range ops {
		joined += "\n" + op.CardTitle + "\n" + op.CardBody
	}
	for _, want := range []string{"角色模式", "养成该角色", "目录 `" + "/nonexistent/dir/xyz" + "` 不可访问", customDir, "apk-unpack", "jadx-re", "已切回默认工作区", "全新私聊会话"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected Role DM card outputs to contain %q, got:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "工具箱") {
		t.Fatalf("did not expect 工具箱 in Role DM card outputs, got:\n%s", joined)
	}
}

func TestRoleDMCarrierExecutionPreservesRoleKitAndLongReplyAndStop(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{BinaryIdentity: agentproto.BinaryIdentity{Version: "test-dm-run"}})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "codex-remote-test",
		Paths:      relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})

	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     stateDir,
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}

	ctx := context.Background()
	role, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:                "role-re",
		Name:              "逆向专家",
		Specialties:       "二进制逆向",
		Responsibilities:  "分析与工具定制",
		SystemPrompt:      "SECRET_RE_SYSTEM_PROMPT",
		DirectChatEnabled: true,
		Backend:           "claude",
		GatewayID:         "gw-re",
	})
	if err != nil {
		t.Fatal(err)
	}

	type launchedInfo struct {
		opts relayruntime.HeadlessLaunchOptions
		cmd  agentproto.Command
	}
	launchCh := make(chan launchedInfo, 4)
	interruptCh := make(chan agentproto.Command, 4)

	var clientsMu sync.Mutex
	var clients []*relayws.Client
	var cancels []context.CancelFunc
	cancelByPID := map[int]context.CancelFunc{}
	turnSeq := 0

	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		relayURL := envLookup(opts.Env, config.RelayServerURLEnv)
		if relayURL == "" {
			return 0, fmt.Errorf("missing %s", config.RelayServerURLEnv)
		}
		cCtx, cCancel := context.WithCancel(context.Background())
		var clientRef *relayws.Client
		client := relayws.NewClient(relayURL, agentproto.Hello{
			Instance: agentproto.InstanceHello{
				InstanceID:    opts.InstanceID,
				Backend:       agentproto.BackendClaude,
				Source:        "headless",
				Managed:       true,
				PID:           8200,
				WorkspaceRoot: opts.WorkDir,
			},
		}, relayws.ClientCallbacks{
			OnCommand: func(_ context.Context, cmd agentproto.Command) error {
				switch cmd.Kind {
				case agentproto.CommandPromptSend:
					clientsMu.Lock()
					turnSeq++
					seq := turnSeq
					clientsMu.Unlock()
					launchCh <- launchedInfo{opts: opts, cmd: cmd}
					_ = clientRef.SendEvents([]agentproto.Event{{
						Kind:     agentproto.EventTurnStarted,
						ThreadID: "th-dm-1",
						TurnID:   cmd.CommandID,
					}})
					if seq == 1 {
						longText := strings.Repeat("Z", 5200)
						_ = clientRef.SendEvents([]agentproto.Event{
							{Kind: agentproto.EventItemStarted, ThreadID: "th-dm-1", TurnID: cmd.CommandID, ItemID: "msg-1", ItemKind: "assistant_message"},
							{Kind: agentproto.EventItemDelta, ThreadID: "th-dm-1", TurnID: cmd.CommandID, ItemID: "msg-1", ItemKind: "assistant_message", Delta: longText[:3000]},
							{Kind: agentproto.EventItemDelta, ThreadID: "th-dm-1", TurnID: cmd.CommandID, ItemID: "msg-1", ItemKind: "assistant_message", Delta: longText[3000:]},
							{Kind: agentproto.EventItemCompleted, ThreadID: "th-dm-1", TurnID: cmd.CommandID, ItemID: "msg-1", ItemKind: "assistant_message", Preview: longText},
							{Kind: agentproto.EventTurnCompleted, ThreadID: "th-dm-1", TurnID: cmd.CommandID, Status: "completed"},
						})
					}
				case agentproto.CommandTurnInterrupt:
					interruptCh <- cmd
					_ = clientRef.SendEvents([]agentproto.Event{{
						Kind:     agentproto.EventTurnCompleted,
						ThreadID: "th-dm-1",
						TurnID:   cmd.Target.TurnID,
						Status:   "interrupted",
					}})
				case agentproto.CommandProcessExit:
					go cCancel()
				}
				return nil
			},
		})
		clientRef = client
		clientsMu.Lock()
		clients = append(clients, client)
		cancels = append(cancels, cCancel)
		pid := 8200 + len(clients)
		cancelByPID[pid] = cCancel
		clientsMu.Unlock()
		go func() { _ = client.Run(cCtx) }()
		return pid, nil
	}
	app.stopProcess = func(pid int, _ time.Duration) error {
		clientsMu.Lock()
		fn := cancelByPID[pid]
		clientsMu.Unlock()
		if fn != nil {
			fn()
		}
		return nil
	}
	t.Cleanup(func() {
		clientsMu.Lock()
		for _, fn := range cancels {
			fn()
		}
		clientsMu.Unlock()
	})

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
	if app.localRelayAgentURL() == "" {
		t.Fatal("relay listener did not start in time")
	}

	// Send turn 1 -> verify env isolation + 5200-char untruncated response + session file persistence.
	app.HandleGatewayAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        role.GatewayID,
		SurfaceSessionID: "feishu:gw-re:user:ou_u1",
		ChatID:           "oc_dm_chat",
		ActorUserID:      "ou_u1",
		MessageID:        "om_dm_1",
		Text:             "帮我分析 libfoo.so",
	})

	var launch1 launchedInfo
	select {
	case launch1 = <-launchCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for turn 1 carrier prompt")
	}

	wantRoleHome := team.RoleHomeDir(stateDir, role.ID)
	if got := envLookup(launch1.opts.Env, config.RoleHomeEnv); got != wantRoleHome {
		t.Fatalf("%s = %q, want %q", config.RoleHomeEnv, got, wantRoleHome)
	}
	if got := envLookup(launch1.opts.Env, config.ClaudeAdditionalDirsEnv); got != wantRoleHome {
		t.Fatalf("%s = %q, want %q", config.ClaudeAdditionalDirsEnv, got, wantRoleHome)
	}
	if gotPath := envLookup(launch1.opts.Env, "PATH"); !strings.HasPrefix(gotPath, filepath.Join(wantRoleHome, "bin")) {
		t.Fatalf("expected PATH prefixed with role bin dir, got %q", gotPath)
	}
	for _, forbiddenEnv := range []string{"TEAMCTL_URL", "TEAMCTL_TOKEN", "TEAMCTL_TOKEN_FILE", "TEAMCTL_AUTH_FILE", "CODEX_REMOTE_TEAM_HOME"} {
		if got := envLookup(launch1.opts.Env, forbiddenEnv); got != "" {
			t.Fatalf("Role DM must NOT inject %s, got %q", forbiddenEnv, got)
		}
	}
	sysPromptEnv := envLookup(launch1.opts.Env, config.ClaudeAppendSystemPromptEnv)
	if !strings.Contains(sysPromptEnv, "SECRET_RE_SYSTEM_PROMPT") || !strings.Contains(sysPromptEnv, "严禁调用或提及 `teamctl`") {
		t.Fatalf("unexpected Claude append system prompt: %q", sysPromptEnv)
	}

	// Wait until final card update delivers all 5200 Zs.
	wantLong := strings.Repeat("Z", 5200)
	longDeadline := time.Now().Add(5 * time.Second)
	var sawLong bool
	for time.Now().Before(longDeadline) {
		for _, op := range gw.snapshotOps() {
			if op.Kind == feishu.OperationUpdateCard && strings.Contains(op.CardBody, wantLong) {
				sawLong = true
				break
			}
		}
		if sawLong {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !sawLong {
		t.Fatalf("expected untruncated 5200-char reply card update, ops=%+v", gw.snapshotOps())
	}

	// Verify dm-sessions.json recorded nativeSessionId & turnCount=1.
	sessPath := filepath.Join(wantRoleHome, roleDMSessionsFilename)
	raw, err := os.ReadFile(sessPath)
	if err != nil {
		t.Fatalf("read dm-sessions.json: %v", err)
	}
	var records map[string]roleDMSessionRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		t.Fatal(err)
	}
	if records["oc_dm_chat"].NativeSessionID != "th-dm-1" || records["oc_dm_chat"].TurnCount != 1 {
		t.Fatalf("unexpected dm session record: %+v", records["oc_dm_chat"])
	}

	// Turn 2: reuses warm slot and responds to /stop via CommandTurnInterrupt.
	app.HandleGatewayAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        role.GatewayID,
		SurfaceSessionID: "feishu:gw-re:user:ou_u1",
		ChatID:           "oc_dm_chat",
		ActorUserID:      "ou_u1",
		MessageID:        "om_dm_2",
		Text:             "长耗时任务",
	})
	select {
	case <-launchCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for turn 2 prompt")
	}

	app.HandleGatewayAction(context.Background(), control.Action{
		Kind:             control.ActionStop,
		GatewayID:        role.GatewayID,
		SurfaceSessionID: "feishu:gw-re:user:ou_u1",
		ChatID:           "oc_dm_chat",
		ActorUserID:      "ou_u1",
		MessageID:        "om_stop_2",
	})
	select {
	case <-interruptCh:
	case <-time.After(5 * time.Second):
		t.Fatal("expected CommandTurnInterrupt after /stop in Role DM")
	}
}

func TestApplyTeamControlEnvPathPrecedence(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	roleHome, err := team.EnsureRoleKitDirs(stateDir, "role-re")
	if err != nil {
		t.Fatal(err)
	}
	teamBin := filepath.Join(stateDir, "team-bin")
	baseEnv := []string{"PATH=/usr/bin:/bin"}

	groupEnv := applyTeamControlEnv(baseEnv, agentproto.BackendCodex, team.CarrierLaunchRequest{
		TeamBinDir:  teamBin,
		ToolBaseURL: "http://127.0.0.1:9999",
		ToolToken:   "tok-1",
		TeamHomeDir: filepath.Join(roleHome, "projects", "proj-1"),
		RoleHomeDir: roleHome,
	})
	groupPath := envLookup(groupEnv, "PATH")
	roleBin := filepath.Join(roleHome, "bin")
	wantGroupPrefix := teamBin + string(os.PathListSeparator) + roleBin + string(os.PathListSeparator)
	if !strings.HasPrefix(groupPath, wantGroupPrefix) {
		t.Fatalf("group PATH = %q, want prefix %q", groupPath, wantGroupPrefix)
	}

	dmEnv := applyTeamControlEnv(baseEnv, agentproto.BackendCodex, team.CarrierLaunchRequest{
		TeamBinDir:   teamBin,
		ToolBaseURL:  "http://127.0.0.1:9999",
		ToolToken:    "tok-1",
		TeamHomeDir:  filepath.Join(roleHome, "projects", "proj-1"),
		RoleHomeDir:  roleHome,
		IsDirectChat: true,
	})
	dmPath := envLookup(dmEnv, "PATH")
	if !strings.HasPrefix(dmPath, roleBin+string(os.PathListSeparator)) {
		t.Fatalf("Role DM PATH = %q, want prefix %q", dmPath, roleBin)
	}
	if strings.Contains(dmPath, teamBin) {
		t.Fatalf("Role DM PATH must not include team-bin: %q", dmPath)
	}
	for _, k := range []string{"TEAMCTL_URL", "TEAMCTL_TOKEN", "CODEX_REMOTE_TEAM_HOME"} {
		if v := envLookup(dmEnv, k); v != "" {
			t.Fatalf("Role DM env must omit %s, got %q", k, v)
		}
	}
}

func TestRoleDMFinalCardRewritesLocalDocsAndSafetyMarkdown(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{BinaryIdentity: agentproto.BinaryIdentity{Version: "test-dm-preview"}})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	previewer := &stubMarkdownPreviewer{
		text: "报告已生成：[report.md](https://feishu.example/docx/dm_1)\n\n无效：[miss](docs/miss.md)",
	}
	app.SetFinalBlockPreviewer(previewer)
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	workDir := t.TempDir()
	roleHome := t.TempDir()
	role := team.Role{ID: "role-re", Name: "逆向专家", GatewayID: "gw-re", DirectChatEnabled: true}
	item := roleDMQueuedItem{
		action:      control.Action{MessageID: "om_user_1"},
		chatID:      "oc_dm_chat",
		actorOpenID: "ou_u1",
		surfaceID:   "feishu:gw-re:user:ou_u1",
	}

	tr.RoleDM.finishTurnCard(role, item, workDir, roleHome, "dmrun_1", "om_prog_1", team.RunDone, "", "报告：`report.md`\n\n[miss](docs/miss.md)")

	if len(previewer.requests) != 1 {
		t.Fatalf("expected 1 previewer request, got %d", len(previewer.requests))
	}
	req := previewer.requests[0]
	if req.WorkspaceRoot != workDir || req.ThreadCWD != workDir || len(req.ExtraRoots) != 1 || req.ExtraRoots[0] != roleHome {
		t.Fatalf("unexpected workspace roots: %+v", req)
	}
	if req.PreviewGrantKey != "team|dm|role-re|dmrun_1" {
		t.Fatalf("unexpected PreviewGrantKey: %q", req.PreviewGrantKey)
	}
	ops := gw.snapshotOps()
	if len(ops) != 1 || ops[0].Kind != feishu.OperationUpdateCard {
		t.Fatalf("expected 1 UpdateCard op, got %+v", ops)
	}
	if !strings.Contains(ops[0].CardBody, "[report.md](https://feishu.example/docx/dm_1)") {
		t.Fatalf("expected rewritten link in Role DM card, got %q", ops[0].CardBody)
	}
	if !strings.Contains(ops[0].CardBody, "miss (`docs/miss.md`)") || strings.Contains(ops[0].CardBody, "[miss](docs/miss.md)") {
		t.Fatalf("expected unresolved link neutralized in Role DM card, got %q", ops[0].CardBody)
	}
}

func TestRoleDMNewAndWorkspaceCancelActiveAndClearPending(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{BinaryIdentity: agentproto.BinaryIdentity{Version: "test-dm-cancel"}})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	role := team.Role{ID: "role-cancel", Name: "工程师", GatewayID: "gw-cancel", DirectChatEnabled: true}
	_, _ = tr.Store.UpsertRole(context.Background(), role)
	sessionKey := "oc_chat"
	qKey := roleDMQueueKey(role.ID, sessionKey)

	cancelledCount := 0
	tr.RoleDM.mu.Lock()
	tr.RoleDM.chats[qKey] = &roleDMChatQueue{
		pending: []roleDMQueuedItem{{content: "queued-1"}},
		active: &roleDMActiveRun{
			cancel: func() { cancelledCount++ },
		},
	}
	tr.RoleDM.mu.Unlock()

	tr.RoleDM.handleNewThreadCommand(context.Background(), role, sessionKey, "oc_chat", "ou_u1", control.Action{MessageID: "m1"})
	tr.RoleDM.mu.Lock()
	q := tr.RoleDM.chats[qKey]
	pendingAfterNew := len(q.pending)
	q.pending = []roleDMQueuedItem{{content: "queued-2"}}
	q.active = &roleDMActiveRun{cancel: func() { cancelledCount++ }}
	tr.RoleDM.mu.Unlock()

	if cancelledCount != 1 || pendingAfterNew != 0 {
		t.Fatalf("expected /new to cancel active and clear pending, got cancelled=%d pending=%d", cancelledCount, pendingAfterNew)
	}

	targetDir := t.TempDir()
	tr.RoleDM.handleWorkspaceCommand(context.Background(), role, sessionKey, "oc_chat", "ou_u1", control.Action{MessageID: "m2"}, targetDir)
	tr.RoleDM.mu.Lock()
	pendingAfterWS := len(tr.RoleDM.chats[qKey].pending)
	tr.RoleDM.mu.Unlock()
	if cancelledCount != 2 || pendingAfterWS != 0 {
		t.Fatalf("expected /workspace to cancel active and clear pending, got cancelled=%d pending=%d", cancelledCount, pendingAfterWS)
	}
}

func TestRoleDMOfflineRemoteNodeRejectsWithoutQueueAndNodeReassignInvalidatesSession(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{BinaryIdentity: agentproto.BinaryIdentity{Version: "test-dm-node"}})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer app.closeTeamRuntime()

	ctx := context.Background()
	if _, err := tr.Store.UpsertNode(ctx, team.NodeRecord{
		ID: "win-offline", OS: "windows", Arch: "amd64", Status: team.NodeOffline,
	}); err != nil {
		t.Fatal(err)
	}
	role, err := tr.Store.UpsertRole(ctx, team.Role{
		ID: "role-win", Name: "Windows 专家", Backend: "codex", GatewayID: "gw-win", NodeID: "win-offline", DirectChatEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-win",
		SurfaceSessionID: "feishu:gw-win:user:ou_u1",
		ChatID:           "oc_p2p_win",
		ActorUserID:      "ou_u1",
		MessageID:        "om_off_1",
		Text:             "build windows target",
	}); !handled {
		t.Fatal("expected offline remote role DM to be handled with rejection card")
	}

	tr.RoleDM.mu.Lock()
	q := tr.RoleDM.chats[roleDMQueueKey(role.ID, "oc_p2p_win")]
	tr.RoleDM.mu.Unlock()
	if q != nil && (len(q.pending) > 0 || q.running) {
		t.Fatalf("offline role DM must NOT enqueue or auto-run turns: %+v", q)
	}

	ops := gw.snapshotOps()
	if len(ops) == 0 || !strings.Contains(ops[len(ops)-1].CardBody, "未执行且未入队") {
		t.Fatalf("expected offline rejection card mentioning not executed/queued, got %+v", ops)
	}

	// Verify session invalidation when a role moves between nodes.
	tr.RoleDM.updateSessionRecord(role.ID, "oc_p2p_win", func(r *roleDMSessionRecord) {
		r.NodeID = team.LocalNodeID
		r.Backend = "codex"
		r.NativeSessionID = "sess-linux-old"
		r.WorkDir = "/tmp/linux-old"
	})
	eff := tr.RoleDM.loadEffectiveSessionRecord(role, "oc_p2p_win")
	if eff.NativeSessionID != "" || eff.WorkDir != "" || eff.NodeID != "win-offline" {
		t.Fatalf("expected stale session/workdir invalidated after node move, got %+v", eff)
	}

	// Verify session invalidation when a role switches backend on the same node.
	tr.RoleDM.updateSessionRecord(role.ID, "oc_p2p_win", func(r *roleDMSessionRecord) {
		r.NodeID = "win-offline"
		r.Backend = "claude"
		r.NativeSessionID = "claude-uuid-123"
		r.WorkDir = `C:\work\dir`
	})
	effBackend := tr.RoleDM.loadEffectiveSessionRecord(role, "oc_p2p_win")
	if effBackend.NativeSessionID != "" || effBackend.Backend != "codex" || effBackend.WorkDir != `C:\work\dir` {
		t.Fatalf("expected stale session invalidated (and workDir preserved) after backend switch, got %+v", effBackend)
	}

	// Verify InvalidateRoleSessions clears NativeSessionID cleanly.
	tr.RoleDM.updateSessionRecord(role.ID, "oc_p2p_win", func(r *roleDMSessionRecord) {
		r.NativeSessionID = "codex-uuid-456"
	})
	tr.RoleDM.InvalidateRoleSessions(role.ID, false)
	afterInv := tr.RoleDM.loadSessionRecord(role.ID, "oc_p2p_win")
	if afterInv.NativeSessionID != "" || afterInv.WorkDir != `C:\work\dir` {
		t.Fatalf("expected InvalidateRoleSessions(false) to clear NativeSessionID only, got %+v", afterInv)
	}
}

func TestRoleDMExpiredOldCardEmitsNoticeAndOldInboundStaysSilent(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{BinaryIdentity: agentproto.BinaryIdentity{Version: "test-dm-oldcard"}})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer app.closeTeamRuntime()

	ctx := context.Background()
	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID: "role-dm-old", Name: "逆向专家", Backend: "codex", GatewayID: "gw-old", DirectChatEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Expired historical card click (mismatch CardDaemonLifecycleID) -> explicit notice card.
	if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionShowCommandMenu,
		GatewayID:        "gw-old",
		SurfaceSessionID: "feishu:gw-old:user:ou_u1",
		ChatID:           "oc_p2p_old",
		ActorUserID:      "ou_u1",
		MessageID:        "om_old_card_1",
		Text:             "/menu send_settings",
		Inbound: &control.ActionInboundMeta{
			CardCallback:          true,
			CardDaemonLifecycleID: "stale-lifecycle-id",
		},
	}); !handled {
		t.Fatal("expected RoleDM to intercept stale old card")
	}
	ops := gw.snapshotOps()
	if len(ops) != 1 || !strings.Contains(ops[0].CardTitle, "卡片已过期") {
		t.Fatalf("expected expired-card notice card, got %+v", ops)
	}

	// 2. Old message replay (MessageCreateTime before daemon start window) -> silent drop.
	if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-old",
		SurfaceSessionID: "feishu:gw-old:user:ou_u1",
		ChatID:           "oc_p2p_old",
		ActorUserID:      "ou_u1",
		MessageID:        "om_old_msg_1",
		Text:             "stale replay",
		Inbound: &control.ActionInboundMeta{
			MessageCreateTime: time.Unix(1, 0),
		},
	}); !handled {
		t.Fatal("expected RoleDM to intercept stale old message")
	}
	if opsAfter := gw.snapshotOps(); len(opsAfter) != 1 {
		t.Fatalf("expected old message replay to stay silent, got ops=%+v", opsAfter)
	}
}

func TestRemoteRoleDMStatusMemoryAndStopCancelsRemoteRun(t *testing.T) {
	var (
		mu         sync.Mutex
		seenPrompt string
		startedCh  = make(chan struct{}, 1)
		canceledCh = make(chan struct{}, 1)
	)
	app, tr, gw, _, _ := setupRemoteE2EHubAndNode(t, "linux-dm-node", func(runCtx context.Context, _ node.NodeConfig, req team.RunDispatchRequest, _ *node.MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		mu.Lock()
		seenPrompt = req.Prompt
		mu.Unlock()
		select {
		case startedCh <- struct{}{}:
		default:
		}
		<-runCtx.Done()
		select {
		case canceledCh <- struct{}{}:
		default:
		}
		return &team.RunDispatchResult{
			RunID:  req.RunID,
			Status: string(team.RunCanceled),
			Reason: "canceled_by_stop",
		}, runCtx.Err()
	})

	ctx := context.Background()
	stateDir := tr.RoleDM.resolveStateDir()
	roleID := "role-remote-dm"
	roleHome, err := team.EnsureRoleKitDirs(stateDir, roleID)
	if err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(roleHome, "skills", "cua-helper")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: cua-helper\ndescription: Remote helper skill\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roleHome, "bin", "probe-tool"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roleHome, "MEMORY.md"), []byte("# MEMORY.md\n- Keep remote paths under $CODEX_REMOTE_ROLE_HOME\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	role, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:                roleID,
		Name:              "远端测试员",
		Backend:           "codex",
		GatewayID:         "gw-rem-dm",
		NodeID:            "linux-dm-node",
		DirectChatEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// A completed prepare synchronizes Hub templates. Status must inspect the node,
	// including assets installed there that have no Hub copy.
	manifest, err := team.CollectRoleKitSyncManifest(roleHome)
	if err != nil {
		t.Fatal(err)
	}
	nh := app.activeNodeHub()
	prep, err := nodehub.NewRemoteNodeProvider(role.NodeID, nh.Registry(), nh.BaseURL()).PrepareRunContext(ctx, &team.PrepareRunRequest{RunID: "kit-status-prepare", ProjectID: "dm:oc_p2p_rem", RoleID: role.ID, Mode: "dm", Backend: "codex", RoleKitSyncManifest: manifest})
	if err != nil {
		t.Fatal(err)
	}
	nativeSkillDir := filepath.Join(prep.RoleHome, "skills", "node-installed")
	if err = os.MkdirAll(nativeSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(nativeSkillDir, "SKILL.md"), []byte("---\nname: node-installed\n---\nNode-only skill"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 1. /status must include actual Role Kit skills & tools without leaking Hub local roleHome path.
	if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        role.GatewayID,
		SurfaceSessionID: "feishu:gw-rem-dm:user:ou_u1",
		ChatID:           "oc_p2p_rem",
		ActorUserID:      "ou_u1",
		MessageID:        "om_stat_1",
	}); !handled {
		t.Fatal("expected remote /status to be handled")
	}
	ops := gw.snapshotOps()
	if len(ops) == 0 {
		t.Fatal("expected status reply card")
	}
	statBody := ops[len(ops)-1].CardBody
	for _, want := range []string{"linux-dm-node", "在线", "cua-helper", "probe-tool", "node-installed"} {
		if !strings.Contains(statBody, want) {
			t.Fatalf("expected remote /status card to include %q, got:\n%s", want, statBody)
		}
	}
	if strings.Contains(statBody, roleHome) {
		t.Fatalf("remote /status leaked Hub local roleHome %q:\n%s", roleHome, statBody)
	}

	// 2. Fresh remote turn must include Hub role MEMORY.md startup index, and /stop must cancel the Edge Node run.
	if _, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        role.GatewayID,
		SurfaceSessionID: "feishu:gw-rem-dm:user:ou_u1",
		ChatID:           "oc_p2p_rem",
		ActorUserID:      "ou_u1",
		MessageID:        "om_msg_1",
		Text:             "run long remote task",
	}); !handled {
		t.Fatal("expected remote DM text to be handled")
	}
	select {
	case <-startedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for remote DM executor start")
	}
	mu.Lock()
	promptSnapshot := seenPrompt
	mu.Unlock()
	if !strings.Contains(promptSnapshot, "Keep remote paths under $CODEX_REMOTE_ROLE_HOME") {
		t.Fatalf("expected remote DM fresh turn prompt to include Hub MEMORY.md index, got:\n%s", promptSnapshot)
	}

	// Queue a follow-up message while busy, then issue /stop -> must cancel remote run AND clear queued follow-up.
	tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        role.GatewayID,
		SurfaceSessionID: "feishu:gw-rem-dm:user:ou_u1",
		ChatID:           "oc_p2p_rem",
		ActorUserID:      "ou_u1",
		MessageID:        "om_msg_2",
		Text:             "queued follow-up",
	})
	tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionStop,
		GatewayID:        role.GatewayID,
		SurfaceSessionID: "feishu:gw-rem-dm:user:ou_u1",
		ChatID:           "oc_p2p_rem",
		ActorUserID:      "ou_u1",
		MessageID:        "om_stop_1",
	})
	select {
	case <-canceledCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for remote DM run cancellation via /stop")
	}
	_ = app
}

func TestRoleDMFinishTurnCardSplitsLongFencedMarkdownWithoutBreakingCodeFence(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{BinaryIdentity: agentproto.BinaryIdentity{Version: "test-dm-split"}})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	var bodyBuf strings.Builder
	bodyBuf.WriteString("目录 [`tools/`](file:///workspace/tools) 说明。\n\n```go\n")
	for i := 0; i < 1200; i++ {
		fmt.Fprintf(&bodyBuf, "func item%d() string {\n\treturn %q\n}\n\n", i, "val")
	}
	bodyBuf.WriteString("```\n\n完成。")

	role := team.Role{ID: "role-split", Name: "架构师", GatewayID: "gw-split", DirectChatEnabled: true}
	item := roleDMQueuedItem{
		action:      control.Action{MessageID: "om_user_split"},
		chatID:      "oc_dm_split",
		actorOpenID: "ou_u1",
		surfaceID:   "feishu:gw-split:user:ou_u1",
	}

	tr.RoleDM.finishTurnCard(role, item, t.TempDir(), t.TempDir(), "dmrun_split", "om_prog_split", team.RunDone, "", bodyBuf.String())

	ops := gw.snapshotOps()
	if len(ops) < 2 {
		t.Fatalf("expected >30KB Role DM reply to split into >= 2 cards, got %d", len(ops))
	}
	if ops[0].Kind != feishu.OperationUpdateCard {
		t.Fatalf("expected first chunk to patch progress card, got %+v", ops[0])
	}
	if !strings.Contains(ops[0].CardBody, "`tools/` (`/workspace/tools`)") {
		t.Fatalf("expected sanitized directory link in first card, got %q", ops[0].CardBody)
	}
	for i, op := range ops {
		if strings.Contains(op.CardBody, "file://") {
			t.Fatalf("card %d leaked file:// URI: %q", i, op.CardBody)
		}
		for _, seg := range markdown.SplitFenceSegments(op.CardBody) {
			if !seg.Fenced {
				continue
			}
			lines := strings.Split(strings.TrimRight(seg.Text, "\n"), "\n")
			if len(lines) < 2 {
				t.Fatalf("card %d has malformed fenced block: %q", i, seg.Text)
			}
			if _, _, ok := markdown.FenceMarker(lines[len(lines)-1]); !ok {
				t.Fatalf("card %d has unclosed code fence", i)
			}
		}
	}
}
