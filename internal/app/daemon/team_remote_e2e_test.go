package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/node"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func setupRemoteE2EHubAndNode(t *testing.T, nodeID string, execFn node.RunExecutor) (*App, *TeamRuntime, *teamTestGateway, *node.Agent, context.CancelFunc) {
	t.Helper()
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	cfg := config.DefaultAppConfig()
	cfg.NodeHub.Enabled = true
	cfg.NodeHub.BindHost = "127.0.0.1"
	cfg.NodeHub.Port = 0
	cfg.ModelProviders = []config.ModelProviderConfig{
		{ID: "prov-hub", Name: "Hub Responses", Protocol: config.ModelProviderProtocolOpenAIResponses, BaseURL: "https://hub.example/v1", APIKey: "sk-hub-secret", ExtraModels: []string{"gpt-5-remote"}},
		{ID: "prov-claude", Name: "Hub Anthropic", Protocol: config.ModelProviderProtocolAnthropicMessages, BaseURL: "https://hub.example/v1", APIKey: "sk-hub-secret", ExtraModels: []string{"claude-remote"}},
		{ID: "prov-chat", Name: "Hub Chat", Protocol: config.ModelProviderProtocolOpenAIChat, BaseURL: "https://hub.example/v1", APIKey: "sk-hub-secret", ExtraModels: []string{"deepseek-remote"}},
	}
	configPath := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "config.json")

	app := New(":0", ":0", gw, agentproto.ServerIdentity{BinaryIdentity: agentproto.BinaryIdentity{Version: "test-e2e"}})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadedAppConfig{Path: configPath, Config: cfg}, nil
		},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     stateDir,
		PollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.closeTeamRuntime)

	if err := app.ConfigureNodeHub(cfg.NodeHub); err != nil {
		t.Fatal(err)
	}
	nh := app.activeNodeHub()
	if err := nh.Bind(); err != nil {
		t.Fatal(err)
	}
	hubCtx, hubCancel := context.WithCancel(context.Background())
	go func() { _ = nh.Serve(hubCtx) }()
	t.Cleanup(func() {
		hubCancel()
		_ = nh.Shutdown(context.Background())
	})

	tok, err := nh.Pairing().Issue(time.Minute, nodeID, "Remote Worker")
	if err != nil {
		t.Fatal(err)
	}
	nodeCfgPath := filepath.Join(t.TempDir(), "node-config.json")
	nodeCfg, err := node.Pair(context.Background(), node.PairOptions{
		HubBaseURL:   nh.BaseURL(),
		PairingToken: tok.Token,
		ConfigPath:   nodeCfgPath,
		AgentVersion: "1.0.0-e2e",
	})
	if err != nil {
		t.Fatalf("node.Pair: %v", err)
	}

	ag := node.NewAgent(nodeCfg, "1.0.0-e2e")
	ag.SetExecutor(execFn)
	agCtx, agCancel := context.WithCancel(context.Background())
	agDone := make(chan struct{})
	go func() {
		defer close(agDone)
		_ = ag.Run(agCtx)
	}()
	t.Cleanup(func() {
		agCancel()
		<-agDone
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if nh.Registry().IsOnline(nodeID) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !nh.Registry().IsOnline(nodeID) {
		t.Fatalf("timed out waiting for node %s online", nodeID)
	}
	return app, tr, gw, ag, agCancel
}

func TestRemoteRoleDMBackendMatrixE2E(t *testing.T) {
	var seenMu sync.Mutex
	seenBackends := map[string]string{}

	app, tr, gw, _, _ := setupRemoteE2EHubAndNode(t, "win-matrix-01", func(_ context.Context, _ node.NodeConfig, req team.RunDispatchRequest, mat *node.MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		seenMu.Lock()
		seenBackends[mat.Backend] = strings.Join(mat.Env, "\n")
		seenMu.Unlock()
		emit(team.RunStreamEvent{RunID: req.RunID, Kind: "phase", Text: "executing on edge"})
		return &team.RunDispatchResult{
			RunID:     req.RunID,
			SessionID: "remote-sess-" + mat.Backend,
			FinalText: "REMOTE_OK_" + strings.ToUpper(mat.Backend),
			Status:    string(team.RunDone),
		}, nil
	})
	_ = app

	ctx := context.Background()
	cases := []struct {
		id           string
		backend      string
		modelSource  string
		hubProvider  string
		wantEnvCheck string
	}{
		{"r-codex", "codex", team.ModelSourceHubDispatch, "prov-hub", "CODEX_HOME="},
		{"r-claude", "claude", team.ModelSourceHubDispatch, "prov-claude", "ANTHROPIC_AUTH_TOKEN=sk-hub-secret"},
		{"r-ds", "deepseek", team.ModelSourceHubDispatch, "prov-chat", config.DeepSeekProfileAPIKeyEnv + "=sk-hub-secret"},
		{"r-agy", "antigravity", team.ModelSourceNodeLocal, "", "CODEX_REMOTE_ROLE_HOME="},
	}

	for _, tc := range cases {
		gwID := "gw-" + tc.id
		if _, err := tr.Store.UpsertRole(ctx, team.Role{
			ID:                tc.id,
			Name:              "Remote-" + tc.backend,
			Backend:           tc.backend,
			NodeID:            "win-matrix-01",
			ModelSource:       tc.modelSource,
			HubProviderID:     tc.hubProvider,
			GatewayID:         gwID,
			DirectChatEnabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		_, handled := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
			Kind:             control.ActionTextMessage,
			GatewayID:        gwID,
			SurfaceSessionID: "feishu:" + gwID + ":user:ou_1",
			ChatID:           "oc_dm_" + tc.id,
			ActorUserID:      "ou_1",
			MessageID:        "om_" + tc.id,
			Text:             "hello edge",
		})
		if !handled {
			t.Fatalf("expected handled=true for %s", tc.id)
		}

		wantText := "REMOTE_OK_" + strings.ToUpper(tc.backend)
		deadline := time.Now().Add(5 * time.Second)
		found := false
		for time.Now().Before(deadline) {
			for _, op := range gw.snapshotOps() {
				if strings.Contains(op.CardBody, wantText) {
					found = true
					break
				}
			}
			if found {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if !found {
			t.Fatalf("timed out waiting for DM reply %q for %s", wantText, tc.id)
		}

		seenMu.Lock()
		gotEnv := seenBackends[tc.backend]
		seenMu.Unlock()
		if !strings.Contains(gotEnv, tc.wantEnvCheck) {
			t.Fatalf("backend %s missing env %q in:\n%s", tc.backend, tc.wantEnvCheck, gotEnv)
		}

		rec := tr.RoleDM.loadSessionRecord(tc.id, "oc_dm_"+tc.id)
		if rec.NodeID != "win-matrix-01" || rec.NativeSessionID != "remote-sess-"+tc.backend {
			t.Fatalf("unexpected persisted remote session record: %+v", rec)
		}
	}

	// Verify Exchange admin stats endpoint reports healthy local CAS driver.
	recStats := doAdminTeamRequest(app, http.MethodGet, "/api/admin/exchange/stats", "")
	if recStats.Code != http.StatusOK || !strings.Contains(recStats.Body.String(), `"driver":"local"`) {
		t.Fatalf("unexpected /api/admin/exchange/stats: %d (%s)", recStats.Code, recStats.Body.String())
	}
	recGC := doAdminTeamRequest(app, http.MethodPost, "/api/admin/exchange/gc", "")
	if recGC.Code != http.StatusOK {
		t.Fatalf("unexpected /api/admin/exchange/gc: %d (%s)", recGC.Code, recGC.Body.String())
	}
}

func TestRemoteGroupTaskWaitingNodeWakeupAndCancelE2E(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	cfg := config.DefaultAppConfig()
	cfg.NodeHub.Enabled = true
	cfg.NodeHub.BindHost = "127.0.0.1"
	cfg.NodeHub.Port = 0

	app := New(":0", ":0", gw, agentproto.ServerIdentity{BinaryIdentity: agentproto.BinaryIdentity{Version: "test-e2e-task"}})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadedAppConfig{Config: cfg}, nil
		},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     stateDir,
		PollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.closeTeamRuntime)
	if err := app.ConfigureNodeHub(cfg.NodeHub); err != nil {
		t.Fatal(err)
	}
	nh := app.activeNodeHub()
	if err := nh.Bind(); err != nil {
		t.Fatal(err)
	}
	hubCtx, hubCancel := context.WithCancel(context.Background())
	go func() { _ = nh.Serve(hubCtx) }()
	t.Cleanup(func() {
		hubCancel()
		_ = nh.Shutdown(context.Background())
	})

	ctx := context.Background()
	tok, _ := nh.Pairing().Issue(time.Minute, "mac-offline-01", "Mac Mini")
	nodeCfgPath := filepath.Join(t.TempDir(), "node-config.json")
	nodeCfg, err := node.Pair(ctx, node.PairOptions{
		HubBaseURL:   nh.BaseURL(),
		PairingToken: tok.Token,
		ConfigPath:   nodeCfgPath,
		AgentVersion: "1.0.0",
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID: "mac-eng", Name: "Mac Engineer", Backend: "codex", NodeID: "mac-offline-01", GatewayID: "gw-mac",
	}); err != nil {
		t.Fatal(err)
	}
	proj, err := tr.Store.CreateProject(ctx, team.Project{
		ID: "proj-mac", Name: "MacApp", ChatID: "oc_mac", LeaderRoleID: "mac-eng",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Store.UpsertProjectMember(ctx, team.ProjectMember{ProjectID: proj.ID, RoleID: "mac-eng", Status: team.MemberActive}); err != nil {
		t.Fatal(err)
	}

	// Delegate task while node is still OFFLINE -> Coordinator defers into waiting_node.
	task, _, err := tr.Store.DelegateTask(ctx, team.DelegateTaskRequest{
		ProjectID:   proj.ID,
		Title:       "Compile Xcode build",
		Description: "Run xcodebuild test",
		OwnerRoleID: "mac-eng",
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := tr.Coordinator.DispatchOnce(ctx); err != nil || n != 0 {
		t.Fatalf("expected 0 dispatched while node offline, got n=%d err=%v", n, err)
	}
	gotTask, err := tr.Store.GetTask(ctx, task.ID)
	if err != nil || gotTask.Status != team.TaskWaitingNode {
		t.Fatalf("expected TaskWaitingNode while offline, got %+v err=%v", gotTask, err)
	}

	// Now connect mac-offline-01 agent and start coordinator loop -> wakes waiting_node and executes!
	startedCh := make(chan string, 1)
	cancelWaitCh := make(chan struct{})
	ag := node.NewAgent(nodeCfg, "1.0.0")
	ag.SetExecutor(func(runCtx context.Context, _ node.NodeConfig, req team.RunDispatchRequest, _ *node.MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		startedCh <- req.RunID
		select {
		case <-cancelWaitCh:
			return &team.RunDispatchResult{RunID: req.RunID, Status: string(team.RunDone), FinalText: "ok"}, nil
		case <-runCtx.Done():
			return &team.RunDispatchResult{RunID: req.RunID, Status: string(team.RunCanceled), Reason: "cancelled_by_hub"}, runCtx.Err()
		}
	})
	if _, err := tr.Coordinator.Start(hubCtx); err != nil {
		t.Fatal(err)
	}
	agCtx, agCancel := context.WithCancel(context.Background())
	agDone := make(chan struct{})
	go func() {
		defer close(agDone)
		_ = ag.Run(agCtx)
	}()
	defer func() {
		close(cancelWaitCh)
		agCancel()
		<-agDone
	}()

	var launchedRunID string
	select {
	case launchedRunID = <-startedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for TaskWaitingNode task to wake and launch after node connected")
	}

	// Test remote cancel via Coordinator.StopRoleRuns -> sends WS node.run.cancel -> run transitions to RunCanceled.
	if err := tr.Coordinator.StopRoleRuns(ctx, proj.ID, "mac-eng", "user_stop"); err != nil {
		t.Fatalf("StopRoleRuns: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, gErr := tr.Store.GetRun(ctx, launchedRunID)
		if gErr == nil && r.Status == team.RunCanceled {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	r, _ := tr.Store.GetRun(ctx, launchedRunID)
	t.Fatalf("expected remote run %s canceled cleanly, got status=%s", launchedRunID, r.Status)
}

var _ = (*os.File)(nil)
var _ = (*json.Decoder)(nil)
var _ = (*nodehub.Server)(nil)
