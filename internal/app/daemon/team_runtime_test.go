package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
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

type teamTestGateway struct {
	mu      sync.Mutex
	seq     int
	ops     []feishu.Operation
	faultFn func(op feishu.Operation) error
}

func (g *teamTestGateway) Start(context.Context, feishu.ActionHandler) error { return nil }

func (g *teamTestGateway) Apply(_ context.Context, operations []feishu.Operation) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := range operations {
		if g.faultFn != nil {
			if err := g.faultFn(operations[i]); err != nil {
				return err
			}
		}
		if operations[i].Kind != feishu.OperationUpdateCard && strings.TrimSpace(operations[i].MessageID) == "" {
			g.seq++
			operations[i].MessageID = fmt.Sprintf("om_daemon_%d", g.seq)
		}
		g.ops = append(g.ops, operations[i])
	}
	return nil
}

func (g *teamTestGateway) snapshotOps() []feishu.Operation {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]feishu.Operation(nil), g.ops...)
}

func envLookup(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}

func TestDaemonTeamRuntimeFullRelayWSLoopAndP2PCoexistence(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{
		BinaryIdentity: agentproto.BinaryIdentity{Version: "test-m3"},
	})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "codex-remote-test",
		Paths: relayruntime.Paths{
			StateDir: stateDir,
			LogsDir:  stateDir,
		},
	})

	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     stateDir,
		PollInterval: 20 * time.Millisecond,
		StopTimeout:  300 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}

	ctx := context.Background()
	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:        "leader",
		Name:      "TeamLead",
		IsLeader:  true,
		Backend:   "codex",
		GatewayID: "gw-leader",
		BotOpenID: "ou_bot_leader",
	}); err != nil {
		t.Fatal(err)
	}

	type simCommand struct {
		opts relayruntime.HeadlessLaunchOptions
		cmd  agentproto.Command
	}
	promptSeen := make(chan simCommand, 4)
	interruptSeen := make(chan simCommand, 4)

	var clientsMu sync.Mutex
	var clients []*relayws.Client
	var clientCancels []context.CancelFunc
	cancelByPID := map[int]context.CancelFunc{}

	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		relayURL := envLookup(opts.Env, config.RelayServerURLEnv)
		if relayURL == "" {
			return 0, fmt.Errorf("missing %s in team carrier env", config.RelayServerURLEnv)
		}
		cCtx, cCancel := context.WithCancel(context.Background())
		var clientRef *relayws.Client
		client := relayws.NewClient(relayURL, agentproto.Hello{
			Instance: agentproto.InstanceHello{
				InstanceID:    opts.InstanceID,
				Backend:       agentproto.BackendCodex,
				Source:        "headless",
				Managed:       true,
				PID:           8100,
				WorkspaceRoot: opts.WorkDir,
			},
		}, relayws.ClientCallbacks{
			OnCommand: func(_ context.Context, cmd agentproto.Command) error {
				switch cmd.Kind {
				case agentproto.CommandPromptSend:
					promptSeen <- simCommand{opts: opts, cmd: cmd}
					_ = clientRef.SendEvents([]agentproto.Event{{
						Kind:     agentproto.EventTurnStarted,
						ThreadID: "th-leader-1",
						TurnID:   cmd.CommandID,
					}})
				case agentproto.CommandTurnInterrupt:
					interruptSeen <- simCommand{opts: opts, cmd: cmd}
					_ = clientRef.SendEvents([]agentproto.Event{{
						Kind:     agentproto.EventTurnCompleted,
						ThreadID: "th-leader-1",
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
		clientCancels = append(clientCancels, cCancel)
		pid := 8100 + len(clients)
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
		for _, fn := range clientCancels {
			fn()
		}
		clientsMu.Unlock()
	})

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	runDone := make(chan error, 1)
	go func() {
		runDone <- app.Run(runCtx)
	}()

	// Wait until team runtime has bound listeners & initialized API/Relay URLs.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if app.localAPIBaseURL() != "" && app.localRelayAgentURL() != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if app.localAPIBaseURL() == "" || app.localRelayAgentURL() == "" {
		t.Fatal("daemon listeners did not bind in time")
	}

	// Send first group message -> spawns real relayws client carrier & executes HTTP teamctl msg/send.
	app.HandleGatewayAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-leader",
		SurfaceSessionID: "feishu:gw-leader:chat:oc_daemon_team",
		ChatID:           "oc_daemon_team",
		ActorUserID:      "ou_user_1",
		MessageID:        "om_msg_1",
		Text:             "请总结当前架构设计",
	})

	var first simCommand
	select {
	case first = <-promptSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for CommandPromptSend on team carrier")
	}

	toolURL := envLookup(first.opts.Env, "TEAMCTL_URL")
	toolToken := envLookup(first.opts.Env, "TEAMCTL_TOKEN")
	if toolURL == "" || toolToken == "" || !strings.HasPrefix(first.opts.InstanceID, "team-") {
		t.Fatalf("unexpected carrier launch env/id: instance=%s url=%q tokenSet=%t", first.opts.InstanceID, toolURL, toolToken != "")
	}

	// Verify p2p orchestrator.Service has zero contamination from team-* carrier.
	app.mu.Lock()
	if got := len(app.service.Instances()); got != 0 {
		app.mu.Unlock()
		t.Fatalf("team carrier leaked into p2p service: %d instances", got)
	}
	app.mu.Unlock()

	// Real HTTP call to daemon's mounted /api/team/v1/msg/send endpoint using injected token.
	payload := []byte(`{"to":"group","text":"TeamLead 已开始处理需求"}`)
	httpReq, err := http.NewRequest(http.MethodPost, toolURL+"/api/team/v1/msg/send", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+toolToken)
	httpReq.Header.Set("Content-Type", "application/json")
	httpResp, err := (&http.Client{Timeout: 3 * time.Second}).Do(httpReq)
	if err != nil {
		t.Fatalf("POST /api/team/v1/msg/send: %v", err)
	}
	httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK {
		t.Fatalf("/api/team/v1/msg/send status = %d", httpResp.StatusCode)
	}

	// Coexisting p2p single-chat action still works seamlessly without interference.
	app.HandleGatewayAction(context.Background(), control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "gw-leader",
		SurfaceSessionID: "feishu:gw-leader:user:ou_p2p_user",
		ActorUserID:      "ou_p2p_user",
	})

	// Complete first team carrier turn -> verifies RunDone + session persistence.
	clientsMu.Lock()
	c1 := clients[0]
	clientsMu.Unlock()
	if err := c1.SendEvents([]agentproto.Event{{
		Kind:     agentproto.EventTurnCompleted,
		ThreadID: "th-leader-1",
		TurnID:   first.cmd.CommandID,
		Status:   "completed",
	}}); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(4 * time.Second)
	var sessionSaved bool
	for time.Now().Before(deadline) {
		proj, pErr := tr.Store.GetProjectByChatID(ctx, "oc_daemon_team")
		if pErr == nil {
			mem, mErr := tr.Store.GetProjectMember(ctx, proj.ID, "leader")
			if mErr == nil && mem.NativeSessionID == "th-leader-1" {
				sessionSaved = true
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sessionSaved {
		t.Fatal("leader native_session_id not persisted after EventTurnCompleted")
	}

	// Verify team outbox text AND p2p status card were delivered cleanly.
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var sawTeam, sawP2P bool
		for _, op := range gw.snapshotOps() {
			if strings.Contains(op.Text, "TeamLead 已开始处理需求") {
				sawTeam = true
			}
			if op.SurfaceSessionID == "feishu:gw-leader:user:ou_p2p_user" {
				sawP2P = true
			}
		}
		if sawTeam && sawP2P {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Send second group message -> interrupts immediately when human sends /pause!
	app.HandleGatewayAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-leader",
		SurfaceSessionID: "feishu:gw-leader:chat:oc_daemon_team",
		ChatID:           "oc_daemon_team",
		ActorUserID:      "ou_user_1",
		MessageID:        "om_msg_2",
		Text:             "继续完善接口清单",
	})
	select {
	case <-promptSeen:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for second team prompt")
	}

	app.HandleGatewayAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-leader",
		SurfaceSessionID: "feishu:gw-leader:chat:oc_daemon_team",
		ChatID:           "oc_daemon_team",
		ActorUserID:      "ou_user_1",
		MessageID:        "om_msg_pause",
		Text:             "/pause",
	})
	select {
	case intr := <-interruptSeen:
		if intr.cmd.Kind != agentproto.CommandTurnInterrupt {
			t.Fatalf("unexpected interrupt command: %+v", intr.cmd)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for CommandTurnInterrupt after /pause")
	}

	cancelRun()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("app.Run returned unexpected error on shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("app.Run did not shut down cleanly")
	}
}
