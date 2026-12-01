package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestTeamCarrierAckTurnFenceAndWarmParkOrder(t *testing.T) {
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

	urlDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(urlDeadline) {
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
	eng, err := tr.Store.UpsertRole(ctx, team.Role{ID: "eng", Name: "Eng", Backend: "codex", GatewayID: "gw-eng"})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := tr.Store.CreateProject(ctx, team.Project{Name: "FenceProj", ChatID: "oc_fence_1", LeaderRoleID: eng.ID})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = tr.Store.UpsertProjectMember(ctx, team.ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: team.MemberActive})

	run, err := tr.Store.CreateRun(ctx, team.AgentRun{
		ID: "run-fence-1", ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "team-fence-1", Status: team.RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	helloCh := make(chan struct{})
	slot := &teamCarrierSlot{
		runID:             run.ID,
		projectID:         proj.ID,
		roleID:            eng.ID,
		instanceID:        "team-fence-1",
		carrierInstanceID: "team-fence-1",
		backend:           agentproto.BackendCodex,
		tokenFilePath:     "/tmp/tok-fence",
		turnID:            "turn-active",
		promptCommandID:   "tcmd_active",
		helloCh:           helloCh,
	}
	tr.Carrier.mu.Lock()
	tr.Carrier.slots["team-fence-1"] = slot
	tr.Carrier.carrierSlots["team-fence-1"] = slot
	tr.Carrier.mu.Unlock()

	var connMu sync.Mutex
	var recordedConn uint64
	app.SetTeamCarrierHandler(tr.Carrier)
	clientCtx, clientCancel := context.WithCancel(ctx)
	defer clientCancel()
	client := relayws.NewClient(wsURL, agentproto.Hello{
		Instance: agentproto.InstanceHello{InstanceID: "team-fence-1", Source: "headless", Managed: true},
	}, relayws.ClientCallbacks{})
	go func() { _ = client.Run(clientCtx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tr.Carrier.mu.Lock()
		cID := slot.connID
		tr.Carrier.mu.Unlock()
		if cID != 0 {
			connMu.Lock()
			recordedConn = cID
			connMu.Unlock()
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if recordedConn == 0 {
		t.Fatal("relay connection did not register connID on slot")
	}
	if !app.hasCarrierConnection("team-fence-1", recordedConn) {
		t.Fatal("expected hasCarrierConnection true for active relay socket")
	}
	meta := relayws.ConnectionMeta{ConnectionID: recordedConn}

	// 1. Rejected steer command or mismatched command ack must NOT kill the active run.
	tr.Carrier.OnCarrierCommandAck(ctx, meta, "team-fence-1", agentproto.CommandAck{
		CommandID: "tsteer_99", Accepted: false, Error: "turn already completing",
	})
	tr.Carrier.OnCarrierCommandAck(ctx, meta, "team-fence-1", agentproto.CommandAck{
		CommandID: "tcmd_stale", Accepted: false, Error: "stale cmd",
	})
	if cur, err := tr.Store.GetRun(ctx, run.ID); err != nil || cur.Status != team.RunRunning {
		t.Fatalf("non-matching/steer ack should keep run active, got %+v err=%v", cur, err)
	}

	// 2. Stale TurnCompleted with different TurnID must NOT finalize the active run.
	tr.Carrier.OnCarrierEvents(ctx, meta, "team-fence-1", []agentproto.Event{{
		Kind: agentproto.EventTurnCompleted, ThreadID: "th-old", TurnID: "turn-old", Status: "completed",
	}})
	if cur, err := tr.Store.GetRun(ctx, run.ID); err != nil || cur.Status != team.RunRunning {
		t.Fatalf("mismatched turn_id should be ignored, got %+v err=%v", cur, err)
	}

	// 3. Valid TurnCompleted saves new sessionID on warm slot and parks it after callback.
	tr.Carrier.OnCarrierEvents(ctx, meta, "team-fence-1", []agentproto.Event{{
		Kind: agentproto.EventTurnCompleted, ThreadID: "th-new-99", TurnID: "turn-active", Status: "completed",
	}})
	if cur, err := tr.Store.GetRun(ctx, run.ID); err != nil || cur.Status != team.RunDone {
		t.Fatalf("expected active run finished RunDone, got %+v err=%v", cur, err)
	}
	key := warmSlotKey(proj.ID, eng.ID, "", false)
	tr.Carrier.mu.Lock()
	parked := tr.Carrier.idleSlots[key]
	tr.Carrier.mu.Unlock()
	if parked == nil || parked.sessionID != "th-new-99" || !parked.awaitingPrompt {
		t.Fatalf("expected warm slot parked with sessionID=th-new-99 & awaitingPrompt=true, got %+v", parked)
	}

	// 4. Stale/disconnected relay connection causes tryAcquireWarmSlot to retire the dead slot instead of reusing it.
	clientCancel()
	_ = app.CloseCarrierConnection("team-fence-1", recordedConn)
	closeDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(closeDeadline) {
		if !app.hasCarrierConnection("team-fence-1", recordedConn) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if app.hasCarrierConnection("team-fence-1", recordedConn) {
		t.Fatal("expected relay connection closed")
	}
	if _, reused := tr.Carrier.tryAcquireWarmSlot(team.CarrierLaunchRequest{
		ProjectID:     proj.ID,
		RoleID:        eng.ID,
		InstanceID:    "team-fence-2",
		Backend:       agentproto.BackendCodex,
		SessionID:     "th-new-99",
		TokenFilePath: "/tmp/tok-fence",
	}, agentproto.BackendCodex, nil); reused {
		t.Fatal("expected dead relay warm slot NOT to be reused")
	}
}
