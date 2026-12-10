package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestDaemonRedesignInterruptUsesRealTurnIDAndImmediateBinding(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "codex-remote-test",
		Paths:      relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     stateDir,
		PollInterval: 10 * time.Millisecond,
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
		time.Sleep(5 * time.Millisecond)
	}
	wsURL := app.localRelayAgentURL()
	if wsURL == "" {
		t.Fatal("app did not expose localRelayAgentURL in time")
	}

	ctx := context.Background()
	eng, _ := tr.Store.UpsertRole(ctx, team.Role{ID: "eng", Name: "Eng", Backend: "codex", GatewayID: "gw-eng"})
	proj, _ := tr.Store.CreateProject(ctx, team.Project{Name: "BindProj", ChatID: "oc_bind", LeaderRoleID: eng.ID})
	_, _ = tr.Store.UpsertProjectMember(ctx, team.ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: team.MemberActive})
	run, _ := tr.Store.CreateRun(ctx, team.AgentRun{
		ID: "run-bind-1", ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "team-inst-1", Status: team.RunStarting,
	})

	helloCh := make(chan struct{})
	tr.Carrier.mu.Lock()
	tr.Carrier.slots["team-inst-1"] = &teamCarrierSlot{
		runID:             run.ID,
		projectID:         proj.ID,
		roleID:            eng.ID,
		instanceID:        "team-inst-1",
		carrierInstanceID: "team-inst-1",
		backend:           agentproto.BackendCodex,
		helloCh:           helloCh,
	}
	tr.Carrier.mu.Unlock()

	var mu sync.Mutex
	var cmds []agentproto.Command
	cCtx, cCancel := context.WithCancel(ctx)
	defer cCancel()
	client := relayws.NewClient(wsURL, agentproto.Hello{
		Instance: agentproto.InstanceHello{InstanceID: "team-inst-1", Source: "headless", Managed: true},
	}, relayws.ClientCallbacks{
		OnCommand: func(_ context.Context, cmd agentproto.Command) error {
			mu.Lock()
			cmds = append(cmds, cmd)
			mu.Unlock()
			return nil
		},
	})
	go func() { _ = client.Run(cCtx) }()
	select {
	case <-helloCh:
	case <-time.After(3 * time.Second):
		t.Fatal("carrier did not complete OnCarrierHello in time")
	}

	tr.Carrier.mu.Lock()
	connID := tr.Carrier.slots["team-inst-1"].connID
	tr.Carrier.mu.Unlock()

	tr.Carrier.OnCarrierEvents(ctx, relayws.ConnectionMeta{ConnectionID: connID}, "team-inst-1", []agentproto.Event{{
		Kind:     agentproto.EventTurnStarted,
		ThreadID: "th_real_42",
		TurnID:   "turn_real_77",
	}})

	updatedRun, _ := tr.Store.GetRun(ctx, run.ID)
	if updatedRun.NativeSessionID != "th_real_42" || updatedRun.NativeTurnID != "turn_real_77" {
		t.Fatalf("expected EventTurnStarted to persist real thread/turn IDs, got %+v", updatedRun)
	}

	// Interrupt passed a fake tcmd_... ID must override it with slot.turnID = turn_real_77.
	if err := tr.Carrier.Interrupt(ctx, "team-inst-1", "", "tcmd_bad_wrapper_id"); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(cmds)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(cmds) == 0 {
		t.Fatal("expected CommandTurnInterrupt sent to carrier")
	}
	last := cmds[len(cmds)-1]
	if last.Kind != agentproto.CommandTurnInterrupt || last.Target.TurnID != "turn_real_77" || last.Target.ThreadID != "th_real_42" {
		t.Fatalf("expected real turn_real_77 and th_real_42, got %+v", last.Target)
	}
}

func TestDaemonRedesignEnableProjectGitWorkspaceAndSummarizeAction(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	nh, err := nodehub.NewServer(config.NodeHubSettings{}, tr.Store, nil)
	if err != nil {
		t.Fatalf("nodehub.NewServer: %v", err)
	}
	nh.AttachGitRelay(nodehub.NewGitRelay(filepath.Join(stateDir, "git-relay"), false))
	app.nodeHubMu.Lock()
	app.nodeHub = nh
	app.nodeHubMu.Unlock()

	ctx := context.Background()
	lead, _ := tr.Store.UpsertRole(ctx, team.Role{ID: "leader", Name: "Lead", IsLeader: true, Backend: "codex"})
	proj, _ := tr.Store.CreateProject(ctx, team.Project{Name: "NonGitToGit", ChatID: "oc_g1", LeaderRoleID: lead.ID})

	nonGitDir := filepath.Join(t.TempDir(), "plain-app")
	if err := os.MkdirAll(nonGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonGitDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	updated, notice, err := app.enableProjectGitWorkspace(ctx, proj.ID, nonGitDir)
	if err != nil {
		t.Fatalf("enableProjectGitWorkspace failed: %v", err)
	}
	if strings.TrimSpace(updated.GitRelayBareDir) == "" || !isLocalDirGitRepo(ctx, nonGitDir) {
		t.Fatalf("expected non-git dir initialized & bound to GitRelay, got proj=%+v notice=%s", updated, notice)
	}
	if out, err := execlaunch.CommandContext(ctx, "git", "-C", nonGitDir, "rev-parse", "--verify", "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("expected initial HEAD commit: %v (%s)", err, string(out))
	}

	// Second call is idempotent.
	updated2, notice2, err := app.enableProjectGitWorkspace(ctx, proj.ID, "")
	if err != nil || updated2.GitRelayBareDir != updated.GitRelayBareDir || !strings.Contains(notice2, "已启用 Git 中继") {
		t.Fatalf("expected idempotent second enable-git call, got proj=%+v notice=%q err=%v", updated2, notice2, err)
	}

	// Activity summarization sanity check.
	if got := summarizeTeamEventAction(agentproto.Event{ItemKind: "command", Metadata: map[string]any{"command": "go test ./..."}}); got != "执行测试验证" {
		t.Fatalf("unexpected summarizeTeamEventAction go test = %q", got)
	}
	if got := summarizeTeamEventAction(agentproto.Event{ItemKind: "fileChange", Metadata: map[string]any{"path": "/secret/dir/handler.go"}}); got != "修改 handler.go" {
		t.Fatalf("unexpected summarizeTeamEventAction file = %q", got)
	}
}
