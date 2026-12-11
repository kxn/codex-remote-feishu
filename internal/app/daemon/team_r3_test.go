package daemon

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestWarmCarrierReuseTokenFileAndIdleRelease(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{
		BinaryIdentity: agentproto.BinaryIdentity{Version: "test-r3"},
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
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  30 * time.Millisecond,
		RecyclePolicy: team.SessionRecyclePolicy{
			MaxContextPct: 80,
		},
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	tr.Carrier.SetWarmIdleTTL(agentproto.BackendCodex, 5*time.Second)

	ctx := context.Background()
	leader, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:        "leader",
		Name:      "TeamLead",
		IsLeader:  true,
		Backend:   "codex",
		GatewayID: "gw-leader",
		BotOpenID: "ou_bot_leader",
	})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := tr.Store.CreateProject(ctx, team.Project{
		Name:         "WarmPoolProj",
		ChatID:       "oc_warm_test",
		LeaderRoleID: leader.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Store.UpsertProjectMember(ctx, team.ProjectMember{
		ProjectID: proj.ID, RoleID: leader.ID, Status: team.MemberActive,
	}); err != nil {
		t.Fatal(err)
	}

	type simProc struct {
		opts       relayruntime.HeadlessLaunchOptions
		client     *relayws.Client
		cmds       []agentproto.Command
		exitCalled chan struct{}
	}
	var mu sync.Mutex
	var procs []*simProc
	promptCh := make(chan agentproto.Command, 8)
	var cancels []context.CancelFunc

	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		relayURL := envLookup(opts.Env, config.RelayServerURLEnv)
		cCtx, cCancel := context.WithCancel(context.Background())
		sp := &simProc{
			opts:       opts,
			exitCalled: make(chan struct{}),
		}
		client := relayws.NewClient(relayURL, agentproto.Hello{
			Instance: agentproto.InstanceHello{
				InstanceID: opts.InstanceID,
				Source:     "headless",
				Managed:    true,
			},
		}, relayws.ClientCallbacks{
			OnCommand: func(_ context.Context, cmd agentproto.Command) error {
				mu.Lock()
				sp.cmds = append(sp.cmds, cmd)
				mu.Unlock()
				switch cmd.Kind {
				case agentproto.CommandPromptSend:
					promptCh <- cmd
					_ = sp.client.SendEvents([]agentproto.Event{{
						Kind:     agentproto.EventTurnStarted,
						ThreadID: "th-warm-codex",
						TurnID:   cmd.CommandID,
					}})
				case agentproto.CommandProcessExit:
					select {
					case <-sp.exitCalled:
					default:
						close(sp.exitCalled)
					}
					go cCancel()
				}
				return nil
			},
		})
		sp.client = client
		mu.Lock()
		procs = append(procs, sp)
		cancels = append(cancels, cCancel)
		pid := 9400 + len(procs)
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

	// Turn 1: enqueue work -> cold launch -> verify TEAMCTL_TOKEN_FILE works -> complete turn 1.
	_, _, err = tr.Store.EnqueueInbox(ctx, team.InboxMessage{
		DedupKey:     "warm:1",
		ProjectID:    proj.ID,
		TargetRoleID: leader.ID,
		Content:      "Turn 1 调研",
	})
	if err != nil {
		t.Fatal(err)
	}

	var cmd1 agentproto.Command
	select {
	case cmd1 = <-promptCh:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for Turn 1 prompt")
	}

	mu.Lock()
	proc1 := procs[0]
	startCount1 := len(procs)
	mu.Unlock()
	if startCount1 != 1 {
		t.Fatalf("expected 1 headless start on Turn 1, got %d", startCount1)
	}
	tokenFile := envLookup(proc1.opts.Env, "TEAMCTL_TOKEN_FILE")
	if tokenFile == "" {
		t.Fatal("expected TEAMCTL_TOKEN_FILE env on cold carrier")
	}
	tok1Raw, err := os.ReadFile(tokenFile)
	if err != nil || strings.TrimSpace(string(tok1Raw)) == "" {
		t.Fatalf("expected readable token file on Turn 1, err=%v", err)
	}

	// Simulate low token usage (25% -> below 80% threshold) + assistant text, then finish Turn 1.
	ctxWindow := 100000
	if err := proc1.client.SendEvents([]agentproto.Event{
		{
			Kind: agentproto.EventThreadTokenUsageUpdated,
			TokenUsage: &agentproto.ThreadTokenUsage{
				Last:               agentproto.TokenUsageBreakdown{TotalTokens: 25000},
				ModelContextWindow: &ctxWindow,
			},
		},
		{
			Kind:     agentproto.EventTurnCompleted,
			ThreadID: "th-warm-codex",
			TurnID:   cmd1.CommandID,
			Status:   "completed",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Wait until member session is saved and no active runs remain -> carrier is parked warm.
	waitTeamR3Condition(t, 3*time.Second, "turn 1 parked warm", func() bool {
		runs, _ := tr.Store.ListActiveRuns(ctx, proj.ID)
		m, mErr := tr.Store.GetProjectMember(ctx, proj.ID, leader.ID)
		return len(runs) == 0 && mErr == nil && m.NativeSessionID == "th-warm-codex"
	})
	if pct := tr.Coordinator.Guards().ContextUtilization(proj.ID, leader.ID); pct != 25 {
		t.Fatalf("expected context utilization 25%%, got %d%%", pct)
	}
	select {
	case <-proc1.exitCalled:
		t.Fatal("expected warm carrier NOT to receive CommandProcessExit right after Turn 1")
	default:
	}

	// Turn 2: enqueue follow-up -> MUST reuse warm proc1 without calling startHeadless again!
	_, _, err = tr.Store.EnqueueInbox(ctx, team.InboxMessage{
		DedupKey:     "warm:2",
		ProjectID:    proj.ID,
		TargetRoleID: leader.ID,
		Content:      "Turn 2 继续",
	})
	if err != nil {
		t.Fatal(err)
	}

	var cmd2 agentproto.Command
	select {
	case cmd2 = <-promptCh:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for Turn 2 prompt on warm carrier")
	}

	mu.Lock()
	startCount2 := len(procs)
	mu.Unlock()
	if startCount2 != 1 {
		t.Fatalf("expected Turn 2 to reuse warm carrier (startCount=1), got startCount=%d", startCount2)
	}
	tok2Raw, err := os.ReadFile(tokenFile)
	if err != nil || strings.TrimSpace(string(tok2Raw)) == "" || strings.TrimSpace(string(tok2Raw)) == strings.TrimSpace(string(tok1Raw)) {
		t.Fatalf("expected rotated .teamctl-token for Turn 2: tok1=%q tok2=%q err=%v", string(tok1Raw), string(tok2Raw), err)
	}

	// Verify rotated token inside the same token file authenticates Turn 2 AND posts progress (resetting wake-loop streak)!
	cliEnv := []string{
		"TEAMCTL_URL=" + app.localAPIBaseURL(),
		"TEAMCTL_TOKEN=" + strings.TrimSpace(string(tok1Raw)),
		"TEAMCTL_TOKEN_FILE=" + tokenFile,
	}
	var outBuf, errBuf bytes.Buffer
	if err := team.RunCLIWithIO(ctx, []string{"msg", "send", "--to", "#group", "--text", "Turn 2 已响应"}, cliEnv, strings.NewReader(""), &outBuf, &errBuf); err != nil {
		t.Fatalf("warm carrier rotated token file CLI failed: %v stderr=%s", err, errBuf.String())
	}

	// Report 85% context usage on Turn 2, finish Turn 2, then reduce idle TTL & verify recycle / exit.
	if err := proc1.client.SendEvents([]agentproto.Event{
		{
			Kind: agentproto.EventThreadTokenUsageUpdated,
			TokenUsage: &agentproto.ThreadTokenUsage{
				Last:               agentproto.TokenUsageBreakdown{TotalTokens: 85000},
				ModelContextWindow: &ctxWindow,
			},
		},
		{
			Kind:     agentproto.EventTurnCompleted,
			ThreadID: "th-warm-codex",
			TurnID:   cmd2.CommandID,
			Status:   "completed",
		},
	}); err != nil {
		t.Fatal(err)
	}
	waitTeamR3Condition(t, 3*time.Second, "turn 2 completed", func() bool {
		runs, _ := tr.Store.ListActiveRuns(ctx, proj.ID)
		return len(runs) == 0 && tr.Coordinator.Guards().ContextUtilization(proj.ID, leader.ID) >= 85
	})

	// Turn 3 hits context_pct >= 80% recycle -> must evict proc1 & cold-launch proc2!
	tr.Carrier.SetWarmIdleTTL(agentproto.BackendCodex, 40*time.Millisecond)
	_, _, err = tr.Store.EnqueueInbox(ctx, team.InboxMessage{
		DedupKey:     "warm:3",
		ProjectID:    proj.ID,
		TargetRoleID: leader.ID,
		Content:      "Turn 3 触发上下文回收",
	})
	if err != nil {
		t.Fatal(err)
	}
	var cmd3 agentproto.Command
	select {
	case cmd3 = <-promptCh:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for Turn 3 recycled prompt")
	}
	select {
	case <-proc1.exitCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("expected proc1 to exit when context >= 80% forced session recycle")
	}
	mu.Lock()
	if len(procs) != 2 {
		mu.Unlock()
		t.Fatalf("expected cold replacement proc2 after recycle, got %d procs", len(procs))
	}
	proc2 := procs[1]
	mu.Unlock()

	// Complete Turn 3 with short 40ms idle TTL -> proc2 should exit automatically on idle expiry!
	if err := proc2.client.SendEvents([]agentproto.Event{{
		Kind:     agentproto.EventTurnCompleted,
		ThreadID: "th-warm-codex-2",
		TurnID:   cmd3.CommandID,
		Status:   "completed",
	}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-proc2.exitCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("expected proc2 to exit cleanly after warm idle TTL expiry")
	}

	cancelRun()
	<-runDone
}

func waitTeamR3Condition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}
