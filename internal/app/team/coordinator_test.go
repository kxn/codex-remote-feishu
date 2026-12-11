package team

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeCarrierRuntime struct {
	mu          sync.Mutex
	launches    []CarrierLaunchRequest
	prompts     []string
	interrupted []string
	stopped     []string
	nextPID     int
	turnSeq     int
}

func (f *fakeCarrierRuntime) Launch(_ context.Context, req CarrierLaunchRequest) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextPID++
	f.launches = append(f.launches, req)
	return 1000 + f.nextPID, nil
}

func (f *fakeCarrierRuntime) SendPrompt(_ context.Context, _, _, _, prompt string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turnSeq++
	f.prompts = append(f.prompts, prompt)
	return "turn-" + string(rune('0'+f.turnSeq)), nil
}

func (f *fakeCarrierRuntime) Interrupt(_ context.Context, instanceID, _, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.interrupted = append(f.interrupted, instanceID)
	return nil
}

func (f *fakeCarrierRuntime) Stop(_ context.Context, instanceID string, _ int, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, instanceID)
	return nil
}

func TestCoordinatorDispatchAndTurnCompletion(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	tokens := NewTokenRegistry()
	runtime := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, wsMgr, tokens, runtime, CoordinatorConfig{
		ToolBaseURL: "http://127.0.0.1:9999",
		TeamctlPath: "/usr/local/bin/codex-remote",
	})
	ctx := context.Background()

	if _, err := store.PutMemory(ctx, Memory{
		Scope: MemoryScopeProject, ScopeID: proj.ID, Key: "rule", Content: "always add unit tests",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Login API", Description: "Add session cookie auth", OwnerRoleID: eng.ID,
	}); err != nil {
		t.Fatal(err)
	}

	n, err := coord.DispatchOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("DispatchOnce = (%d,%v)", n, err)
	}
	runtime.mu.Lock()
	launch := runtime.launches[0]
	runtime.mu.Unlock()

	if !strings.HasPrefix(launch.InstanceID, "team-") || !strings.Contains(launch.Prompt, "always add unit tests") {
		t.Fatalf("unexpected launch: %+v", launch)
	}
	auth, ok := tokens.Validate(launch.ToolToken)
	if !ok || auth.Revoked || auth.SpecVersion != 1 {
		t.Fatalf("expected active v1 token, got %+v ok=%v", auth, ok)
	}

	if err := coord.HandleCarrierTurnCompleted(ctx, launch.RunID, "sess-eng-1", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}
	authAfter, _ := tokens.Validate(launch.ToolToken)
	if !authAfter.Revoked {
		t.Fatalf("token must be revoked after completion")
	}
	member, err := store.GetProjectMember(ctx, proj.ID, eng.ID)
	if err != nil || member.NativeSessionID != "sess-eng-1" {
		t.Fatalf("member = %+v err=%v", member, err)
	}
	run, err := store.GetRun(ctx, launch.RunID)
	if err != nil || run.Status != RunDone {
		t.Fatalf("run = %+v err=%v", run, err)
	}
}

func TestCoordinatorSpecChangeInterruptsOldRunAndRevokesToken(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	tokens := NewTokenRegistry()
	runtime := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, wsMgr, tokens, runtime, CoordinatorConfig{
		StopTimeout: 30 * time.Millisecond,
	})
	ctx := context.Background()

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Export", Description: "CSV and Excel", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("dispatch v1 = (%d,%v)", n, err)
	}
	runtime.mu.Lock()
	launchV1 := runtime.launches[0]
	runtime.mu.Unlock()

	updated, err := coord.UpdateTaskSpec(ctx, UpdateTaskSpecRequest{
		TaskID: task.ID, Description: "CSV only", FromActor: "user", Restart: true,
	})
	if err != nil || updated.SpecVersion != 2 {
		t.Fatalf("UpdateTaskSpec = (%+v, %v)", updated, err)
	}
	authV1, ok := tokens.Validate(launchV1.ToolToken)
	if !ok || !authV1.Revoked || authV1.RevokeReason != "superseded_by_spec_change" {
		t.Fatalf("v1 token should be revoked immediately: %+v ok=%v", authV1, ok)
	}
	runV1, err := store.GetRun(ctx, launchV1.RunID)
	if err != nil || runV1.Status != RunCanceled {
		t.Fatalf("v1 run should be canceled: %+v err=%v", runV1, err)
	}
	runtime.mu.Lock()
	if len(runtime.interrupted) != 1 || len(runtime.stopped) != 1 {
		t.Fatalf("expected interrupt+force stop for unresponsive old run: interrupted=%v stopped=%v", runtime.interrupted, runtime.stopped)
	}
	runtime.mu.Unlock()

	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("dispatch v2 = (%d,%v)", n, err)
	}
	runtime.mu.Lock()
	launchV2 := runtime.launches[1]
	runtime.mu.Unlock()
	if !strings.Contains(launchV2.Prompt, "Spec v2") || !strings.Contains(launchV2.Prompt, "CSV only") {
		t.Fatalf("v2 prompt missing updated spec: %s", launchV2.Prompt)
	}
}

type steerableFakeCarrierRuntime struct {
	fakeCarrierRuntime
	steers []string
}

func (f *steerableFakeCarrierRuntime) SteerActiveTurn(_ context.Context, _, _, prompt string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steers = append(f.steers, prompt)
	return true, nil
}

func (f *steerableFakeCarrierRuntime) SteerActiveTurnForTask(ctx context.Context, projID, roleID, _, prompt string) (bool, error) {
	return f.SteerActiveTurn(ctx, projID, roleID, prompt)
}

func TestCoordinatorSpecChangeSteersActiveRunWithoutInterrupt(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	tokens := NewTokenRegistry()
	runtime := &steerableFakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, wsMgr, tokens, runtime, CoordinatorConfig{
		StopTimeout:         30 * time.Millisecond,
		SteerDebounceWindow: 5 * time.Millisecond,
	})
	ctx := context.Background()

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Export", Description: "CSV and Excel", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("dispatch v1 = (%d,%v)", n, err)
	}
	runtime.mu.Lock()
	launchV1 := runtime.launches[0]
	runtime.mu.Unlock()

	updated, err := coord.UpdateTaskSpec(ctx, UpdateTaskSpecRequest{
		TaskID: task.ID, Description: "CSV and JSON", FromActor: "user:u1",
	})
	if err != nil || updated.SpecVersion != 2 {
		t.Fatalf("UpdateTaskSpec = (%+v, %v)", updated, err)
	}
	authV1, ok := tokens.Validate(launchV1.ToolToken)
	if !ok || authV1.Revoked || authV1.SpecVersion != 2 {
		t.Fatalf("active token should stay valid and advance to SpecVersion 2: %+v ok=%v", authV1, ok)
	}
	runV1, err := store.GetRun(ctx, launchV1.RunID)
	if err != nil || runV1.Status != RunRunning || runV1.SpecVersion != 2 {
		t.Fatalf("active run should stay running on v2: %+v err=%v", runV1, err)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		runtime.mu.Lock()
		nSteers := len(runtime.steers)
		runtime.mu.Unlock()
		if nSteers == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	runtime.mu.Lock()
	if len(runtime.interrupted) != 0 || len(runtime.stopped) != 0 || len(runtime.steers) != 1 {
		t.Fatalf("expected live steer without interrupt/stop: interrupted=%v stopped=%v steers=%v", runtime.interrupted, runtime.stopped, runtime.steers)
	}
	runtime.mu.Unlock()
	msgs, err := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group:#1"})
	if err != nil || len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1].Body, "要求更新 v2") {
		t.Fatalf("expected workroom spec update notice, got %+v err=%v", msgs, err)
	}
}

func TestCoordinatorRestartRecoveryAndPauseResume(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "team.db")
	store1, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	proj, _, eng := seedTestProject(t, store1)
	ctx := context.Background()
	wsDir := t.TempDir()

	task, _, err := store1.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Crash recovery", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store1.ClaimNextInbox(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store1.CreateRun(ctx, AgentRun{
		ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: 1, Status: RunRunning,
	}); err != nil {
		t.Fatal(err)
	}
	sendingOut, err := store1.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: "gw-eng", ChatID: proj.ChatID, MsgKind: OutboxKindText, PayloadJSON: `{"text":"uncertain"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	pendingOut, err := store1.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: "gw-eng", ChatID: proj.ChatID, MsgKind: OutboxKindText, PayloadJSON: `{"text":"queued"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store1.DB().Exec(`UPDATE outbox SET status = 'sending' WHERE id = ?`, sendingOut.ID); err != nil {
		t.Fatal(err)
	}
	_ = store1.Close()

	store2, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()

	var sentCount atomic.Int32
	outbox := NewOutboxWorker(store2, OutboxSenderFunc(func(_ context.Context, it OutboxItem) (string, bool, error) {
		sentCount.Add(1)
		return "om_" + it.ID, false, nil
	}), OutboxConfig{
		PollInterval: 5 * time.Millisecond,
	})
	runtime := &fakeCarrierRuntime{}
	coord := NewCoordinator(store2, outbox, NewWorkspaceManager(wsDir), NewTokenRegistry(), runtime, CoordinatorConfig{
		StopTimeout:  20 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
	})

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rep, err := coord.Start(runCtx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.FailedRuns != 1 || rep.RequeuedInbox != 1 || rep.FailedSendingOutbox != 1 {
		t.Fatalf("unexpected startup recovery report: %+v", rep)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		gotPending, _ := store2.GetOutboxItem(ctx, pendingOut.ID)
		runtime.mu.Lock()
		nLaunches := len(runtime.launches)
		runtime.mu.Unlock()
		if gotPending.Status == OutboxSent && nLaunches == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()

	gotSending, _ := store2.GetOutboxItem(ctx, sendingOut.ID)
	gotPending, _ := store2.GetOutboxItem(ctx, pendingOut.ID)
	if gotSending.Status != OutboxFailed || gotPending.Status != OutboxSent || sentCount.Load() != 1 {
		t.Fatalf("outbox recovery wrong: sending=%+v pending=%+v sentCount=%d", gotSending, gotPending, sentCount.Load())
	}

	if err := coord.PauseProject(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store2.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "msg:paused:1", ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "do while paused",
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 0 {
		t.Fatalf("paused project must not dispatch, got (%d,%v)", n, err)
	}
	if err := coord.ResumeProject(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n == 0 {
		t.Fatalf("resumed project should dispatch retained work, got (%d,%v)", n, err)
	}

	active, err := store2.ListActiveRuns(ctx, proj.ID)
	if err != nil || len(active) != 1 {
		t.Fatalf("expected 1 active run after resume, got %+v err=%v", active, err)
	}
	if err := coord.HandleCarrierDisconnect(ctx, active[0].CarrierInstanceID); err != nil {
		t.Fatal(err)
	}
	afterDisconnect, err := store2.GetRun(ctx, active[0].ID)
	if err != nil || afterDisconnect.Status != RunFailed || afterDisconnect.ExitReason != "carrier_disconnected" {
		t.Fatalf("disconnected run should be failed, got %+v err=%v", afterDisconnect, err)
	}
}

type upgradeBlockedCarrierRuntime struct {
	fakeCarrierRuntime
	blockOnce atomic.Bool
}

func (u *upgradeBlockedCarrierRuntime) Launch(ctx context.Context, req CarrierLaunchRequest) (int, error) {
	if u.blockOnce.CompareAndSwap(true, false) {
		return 0, ErrBackendUpgradeInProgress
	}
	return u.fakeCarrierRuntime.Launch(ctx, req)
}

func TestCoordinatorRequeuesInboxWithoutCrashBreakerOnUpgrade(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	tokens := NewTokenRegistry()
	rt := &upgradeBlockedCarrierRuntime{}
	rt.blockOnce.Store(true)
	coord := NewCoordinator(store, nil, wsMgr, tokens, rt, CoordinatorConfig{
		ToolBaseURL: "http://127.0.0.1:9999",
		TeamctlPath: "/usr/local/bin/codex-remote",
	})
	ctx := context.Background()

	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "msg:upgrade-defer:1", ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "wait for upgrade",
	}); err != nil {
		t.Fatal(err)
	}
	n, err := coord.DispatchOnce(ctx)
	if err != nil || n != 0 {
		t.Fatalf("expected deferred dispatch (0, nil), got (%d, %v)", n, err)
	}
	if blocked, _ := coord.crashBreaker.IsBlocked(proj.ID, eng.ID); blocked {
		t.Fatal("upgrade deferral must not trip wake crash-loop breaker")
	}
	if pending := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); pending != 1 {
		t.Fatalf("expected message requeued back to pending, got count=%d", pending)
	}
	// Next dispatch after upgrade finishes succeeds cleanly.
	n, err = coord.DispatchOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("expected dispatch to succeed after upgrade finishes, got (%d, %v)", n, err)
	}
}

func TestStopAllActiveRunsRequeuesInterruptedWorkForRestart(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	tokens := NewTokenRegistry()
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, wsMgr, tokens, rt, CoordinatorConfig{
		ToolBaseURL: "http://127.0.0.1:9999",
		TeamctlPath: "/usr/local/bin/codex-remote",
	})
	ctx := context.Background()

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID:   proj.ID,
		Title:       "Graceful restart requeue",
		Description: "continue interrupted work",
		OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("expected initial dispatch (1, nil), got (%d, %v)", n, err)
	}

	coord.StopAllActiveRuns(ctx, "daemon_shutdown")

	if pending := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); pending != 1 {
		t.Fatalf("expected interrupted inbox requeued to pending after StopAllActiveRuns, got %d", pending)
	}
	rep, err := store.RecoverOnStartup(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if rep.RequeuedTasks != 1 {
		t.Fatalf("expected RecoverOnStartup to reset running task with requeued inbox, got %+v", rep)
	}
	gotTask, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotTask.Status != TaskPending {
		t.Fatalf("expected task reset to pending after restart, got %s", gotTask.Status)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("expected interrupted work to re-dispatch immediately after restart, got (%d, %v)", n, err)
	}
}

func TestClaimNextInboxBlocksTaskRunWhileUnscopedRoleRunActive(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	eng.MaxConcurrency = 3
	if _, err := store.UpsertRole(context.Background(), eng); err != nil {
		t.Fatal(err)
	}
	wsMgr := NewWorkspaceManager(t.TempDir())
	tokens := NewTokenRegistry()
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, wsMgr, tokens, rt, CoordinatorConfig{
		ToolBaseURL: "http://127.0.0.1:9999",
		TeamctlPath: "/usr/local/bin/codex-remote",
	})
	ctx := context.Background()

	// 1. Dispatch an unscoped (task_id="") run for eng first.
	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "msg:unscoped:1",
		ProjectID:    proj.ID,
		TargetRoleID: eng.ID,
		Content:      "general reply",
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("expected unscoped run launch (1, nil), got (%d, %v)", n, err)
	}
	rt.mu.Lock()
	unscopedRun := rt.launches[0]
	rt.mu.Unlock()

	// 2. While unscoped run is still running, taskA and taskB for the same role must NOT launch concurrently.
	taskA, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Task A", Description: "A", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	taskB, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Task B", Description: "B", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 0 {
		t.Fatalf("expected active unscoped run to block task runs, got (%d, %v)", n, err)
	}

	// 3. Complete unscoped run -> taskA and taskB still launch concurrently (MaxConcurrency=3).
	if err := coord.HandleCarrierTurnCompleted(ctx, unscopedRun.RunID, "sess-unscoped", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 2 {
		t.Fatalf("expected taskA=%s and taskB=%s to dispatch concurrently after unscoped exit, got (%d, %v)", taskA.ID, taskB.ID, n, err)
	}
}
