package team

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type trackTaskAwareSteerMock struct {
	muSteer    sync.Mutex
	steered    []steerCallRecord
	compacting bool
	launches   []CarrierLaunchRequest
	interrupts []string
}

type steerCallRecord struct {
	projectID string
	roleID    string
	taskID    string
	prompt    string
}

func (m *trackTaskAwareSteerMock) Launch(_ context.Context, req CarrierLaunchRequest) (int, error) {
	m.muSteer.Lock()
	m.launches = append(m.launches, req)
	m.muSteer.Unlock()
	return 1001, nil
}

func (m *trackTaskAwareSteerMock) SendPrompt(_ context.Context, _, _, _, _ string) (string, error) {
	return "tcmd_mock_1", nil
}

func (m *trackTaskAwareSteerMock) Interrupt(_ context.Context, instanceID, sessionID, turnID string) error {
	m.muSteer.Lock()
	m.interrupts = append(m.interrupts, instanceID+":"+sessionID+":"+turnID)
	m.muSteer.Unlock()
	return nil
}

func (m *trackTaskAwareSteerMock) Stop(_ context.Context, _ string, _ int, _ time.Duration) error {
	return nil
}

func (m *trackTaskAwareSteerMock) SteerActiveTurn(_ context.Context, run AgentRun, prompt string) (bool, error) {
	m.muSteer.Lock()
	defer m.muSteer.Unlock()
	if m.compacting {
		return false, ErrCarrierCompacting
	}
	m.steered = append(m.steered, steerCallRecord{projectID: run.ProjectID, roleID: run.RoleID, taskID: run.TaskID, prompt: prompt})
	return true, nil
}

func (m *trackTaskAwareSteerMock) snapshotSteers() []steerCallRecord {
	m.muSteer.Lock()
	defer m.muSteer.Unlock()
	out := make([]steerCallRecord, len(m.steered))
	copy(out, m.steered)
	return out
}

func TestTrack1ImmediateBindingAndProgressStallRecovery(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "Leader", IsLeader: true, Backend: "codex"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "Dev", Backend: "codex"})
	proj, _ := store.CreateProject(ctx, Project{Name: "StallProj", ChatID: "oc_stall", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})
	task, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "LongTask", OwnerRoleID: eng.ID})

	claimed, err := store.ClaimNextInbox(ctx, time.Now().UTC())
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNextInbox = (%+v, %v)", claimed, err)
	}

	rt := &trackTaskAwareSteerMock{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:            t.TempDir(),
		StopTimeout:         25 * time.Millisecond,
		StallTimeout:        120 * time.Millisecond,
		StallPollInterval:   15 * time.Millisecond,
		SteerConsumeTimeout: 90 * time.Millisecond,
	})
	if coord.cfg.RunTimeout != 0 {
		t.Fatalf("expected default RunTimeout disabled (0), got %v", coord.cfg.RunTimeout)
	}

	// Register an active worker handle and test RecordRunBinding immediate session persistence.
	run, err := store.CreateRun(ctx, AgentRun{
		ID: "run-stall-1", ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: task.SpecVersion, Status: RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Now().UTC()
	handle := &activeRunHandle{
		run:               run,
		backend:           "codex",
		inboxID:           claimed.ID,
		workspaceIdentity: ProjectWorkspaceIdentity(proj),
		startedAt:         now,
		lastEventAt:       now,
		cancel:            cancel,
		doneCh:            make(chan struct{}),
	}
	coord.mu.Lock()
	coord.activeRuns[run.ID] = handle
	coord.mu.Unlock()

	// Immediate RecordRunBinding writes native_session_id and native_turn_id while running.
	coord.RecordRunBinding(ctx, run.ID, "th_live_99", "turn_live_88")
	gotRun, _ := store.GetRun(ctx, run.ID)
	if gotRun.NativeSessionID != "th_live_99" || gotRun.NativeTurnID != "turn_live_88" {
		t.Fatalf("expected immediate binding persisted on agent_runs, got %+v", gotRun)
	}
	gotMember, _ := store.GetProjectMember(ctx, proj.ID, eng.ID)
	if gotMember.NativeSessionID != "th_live_99" {
		t.Fatalf("expected immediate native_session_id on project_members, got %+v", gotMember)
	}

	// While compacting, tick must NOT warn or kill past StallTimeout.
	coord.RecordRunCompacting(run.ID, true)
	coord.mu.Lock()
	handle.lastEventAt = coord.cfg.Now().UTC().Add(-time.Second)
	coord.mu.Unlock()
	if stopped := coord.evaluateRunWatchTick(handle); stopped {
		t.Fatal("expected watch tick to exempt active compaction from stall termination")
	}

	// End compaction and start watchRunProgress -> should fire run_stalled without 0s worker requeue.
	coord.RecordRunCompacting(run.ID, false)
	go coord.watchRunProgress(runCtx, handle)
	select {
	case <-handle.doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watchRunProgress to stop stalled run")
	}

	waitForCondition(t, time.Second, "task marked failed and leader notified", func() bool {
		curTask, err := store.GetTask(ctx, task.ID)
		return err == nil && curTask.Status == TaskFailed && store.CountPendingInboxForRole(ctx, proj.ID, lead.ID) == 1
	})
	finishedRun, _ := store.GetRun(ctx, run.ID)
	if finishedRun.ExitReason != "run_stalled" || finishedRun.NativeSessionID != "th_live_99" {
		t.Fatalf("expected run_stalled preserving th_live_99, got %+v", finishedRun)
	}
	// Worker inbox must stay DONE (zero 0s auto-relaunch race).
	if cnt := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); cnt != 0 {
		t.Fatalf("expected 0 worker pending inbox items after stall recovery, got %d", cnt)
	}
	finishedInb, _ := store.GetInboxMessage(ctx, claimed.ID)
	if finishedInb.Status != InboxDone {
		t.Fatalf("expected worker inbox settled as done (not requeued), got %s", finishedInb.Status)
	}
}

func TestTrack1DeliveryConsumptionWatchRetryAndStop(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "Leader", IsLeader: true, Backend: "codex"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "Dev", Backend: "codex"})
	proj, _ := store.CreateProject(ctx, Project{Name: "WatchSteer", ChatID: "oc_ws", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})

	rt := &trackTaskAwareSteerMock{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:            t.TempDir(),
		StopTimeout:         25 * time.Millisecond,
		StallTimeout:        5 * time.Second,
		SteerConsumeTimeout: 60 * time.Millisecond,
		StallPollInterval:   15 * time.Millisecond,
	})
	run, _ := store.CreateRun(ctx, AgentRun{ID: "run-watch-steer", ProjectID: proj.ID, RoleID: eng.ID, Status: RunRunning})
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := coord.cfg.Now().UTC()
	handle := &activeRunHandle{
		run:               run,
		backend:           "codex",
		workspaceIdentity: ProjectWorkspaceIdentity(proj),
		startedAt:         now,
		lastEventAt:       now,
		pendingSteers:     map[string]*steerDelivery{"#group:#1": {sentAt: now, senders: []string{"Test"}, unread: map[int64]struct{}{1: {}}}},
		cancel:            cancel,
		doneCh:            make(chan struct{}),
	}
	coord.mu.Lock()
	coord.activeRuns[run.ID] = handle
	coord.mu.Unlock()

	go coord.watchRunProgress(runCtx, handle)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(rt.snapshotSteers()) >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if steers := rt.snapshotSteers(); len(steers) != 1 || !strings.Contains(steers[0].prompt, "#group:#1") {
		t.Fatalf("expected 1 automatic steer retry without killing run, got %+v", steers)
	}
	// Even after another SteerConsumeTimeout window, active run must NOT be killed for unconsumed steer alone.
	time.Sleep(120 * time.Millisecond)
	fin, _ := store.GetRun(ctx, run.ID)
	if fin.Status != RunRunning {
		t.Fatalf("unconsumed steer alone must never kill active run (Raft DeliveryConsumptionWatch): %+v", fin)
	}
	cancel()
}

func TestTrack1OpenToolsProtectFromStallTimeout(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "Leader", IsLeader: true, Backend: "codex"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "Dev", Backend: "codex"})
	proj, _ := store.CreateProject(ctx, Project{Name: "OpenToolsStall", ChatID: "oc_ots", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})

	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &trackTaskAwareSteerMock{}, CoordinatorConfig{
		StateDir:          t.TempDir(),
		StopTimeout:       25 * time.Millisecond,
		StallTimeout:      50 * time.Millisecond,
		StallPollInterval: 10 * time.Millisecond,
	})
	run, _ := store.CreateRun(ctx, AgentRun{ID: "run-open-tool", ProjectID: proj.ID, RoleID: eng.ID, Status: RunRunning})
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	old := coord.cfg.Now().UTC().Add(-2 * time.Second)
	handle := &activeRunHandle{
		run:               run,
		backend:           "codex",
		workspaceIdentity: ProjectWorkspaceIdentity(proj),
		startedAt:         old,
		lastEventAt:       old,
		openTools:         map[string]struct{}{"call_gradle": {}},
		cancel:            cancel,
		doneCh:            make(chan struct{}),
	}
	coord.mu.Lock()
	coord.activeRuns[run.ID] = handle
	coord.mu.Unlock()

	go coord.watchRunProgress(runCtx, handle)
	time.Sleep(110 * time.Millisecond)
	fin, _ := store.GetRun(ctx, run.ID)
	if fin.Status != RunRunning {
		t.Fatalf("active run with openTools > 0 must not be killed by StallTimeout: %+v", fin)
	}
	cancel()
}

func TestTrack2ContentFreeAgentSteerDebounceCompactionAndZeroDrop(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "统筹官", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "工程师", Backend: "codex", GatewayID: "gw-eng", MaxConcurrency: 2})
	proj, _ := store.CreateProject(ctx, Project{Name: "SteerTrack2", ChatID: "oc_t2", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})
	t1, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "TaskOne", OwnerRoleID: eng.ID})
	_, _ = store.UpdateTaskStatus(ctx, t1.ID, TaskRunning, "")

	rt := &trackTaskAwareSteerMock{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:            t.TempDir(),
		SteerDebounceWindow: 50 * time.Millisecond,
		StallTimeout:        5 * time.Minute,
	})
	h := NewToolHandler(coord)

	run1, _ := store.CreateRun(ctx, AgentRun{ID: "run-steer-1", ProjectID: proj.ID, RoleID: eng.ID, TaskID: t1.ID, SpecVersion: t1.SpecVersion, Status: RunRunning})
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := coord.cfg.Now().UTC()
	handle := &activeRunHandle{
		run:               run1,
		backend:           "codex",
		taskIsolated:      true,
		workspaceIdentity: ProjectWorkspaceIdentity(proj),
		startedAt:         now,
		lastEventAt:       now,
		cancel:            cancel,
		doneCh:            make(chan struct{}),
	}
	coord.mu.Lock()
	coord.activeRuns[run1.ID] = handle
	coord.mu.Unlock()

	// Coalesce two rapid messages while compacting -> held until compaction ends, then injected ONCE.
	send := func(sender string) bool {
		t.Helper()
		msg, _, err := store.AppendMessage(ctx, TeamMessage{ProjectID: proj.ID, Target: "#group:#1", SenderID: lead.ID, SenderType: "role", Body: "new"})
		if err != nil {
			t.Fatal(err)
		}
		return coord.scheduleAgentSteer(eng.ID, t1.ID, msg, sender)
	}
	coord.RecordRunCompacting(run1.ID, true)
	if !send("统筹官") {
		t.Fatal("expected scheduler to accept active steerable handle")
	}
	if !send("测试验收") {
		t.Fatal("expected second rapid steer coalesced cleanly")
	}
	time.Sleep(80 * time.Millisecond)
	if got := rt.snapshotSteers(); len(got) != 0 {
		t.Fatalf("expected 0 steers dispatched while compacting, got %+v", got)
	}

	// End compaction -> held steer flushes immediately as ONE Content-free Notice targeted at t1.ID.
	coord.RecordRunCompacting(run1.ID, false)
	waitForCondition(t, time.Second, "coalesced content-free steer flushed after compaction", func() bool {
		return len(rt.snapshotSteers()) == 1
	})
	steers := rt.snapshotSteers()
	if steers[0].taskID != t1.ID || !strings.Contains(steers[0].prompt, "teamctl msg read --target '#group:#1' --unread") {
		t.Fatalf("unexpected content-free steer payload: %+v", steers[0])
	}

	// Snapshot reports SteerPending=true until worker reads #group:#1.
	snapBefore := coord.SnapshotActiveRuns(proj.ID)
	if len(snapBefore) != 1 || !snapBefore[0].SteerPending {
		t.Fatalf("expected SteerPending=true before msg read, got %+v", snapBefore)
	}
	engTok := coord.Tokens().Issue(RunAuth{RunID: run1.ID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: t1.ID, SpecVersion: t1.SpecVersion})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/team/v1/msg/read?target=%23group%3A%231&unread=1", nil)
	req.Header.Set("Authorization", "Bearer "+engTok)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("msg/read failed: %d %s", rec.Code, rec.Body.String())
	}
	snapAfter := coord.SnapshotActiveRuns(proj.ID)
	if len(snapAfter) != 1 || snapAfter[0].SteerPending {
		t.Fatalf("expected SteerPending cleared after msg read, got %+v", snapAfter)
	}

	// Zero-drop guarantee: if a new steer is pending consumption when run finishes, fallback inbox is queued.
	before := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID)
	if !send("统筹官") {
		t.Fatal("expected accepted steer")
	}
	coord.finalizeActiveRun(ctx, run1, handle, runFinalizeOptions{Status: RunDone, Reason: "completed", SkipGuards: true, SkipCrashBreaker: true})
	if pending := listTestPendingInboxForRole(t, store, proj.ID, eng.ID); len(pending) != before+1 || pending[before].FromActor != "system:steer-fallback" || !strings.Contains(pending[before].Content, "#group:#1") {
		t.Fatalf("missing fallback for #group:#1 after finalization: %+v", pending)
	}
}

func TestTrack2StartupWindowSteerBuffering(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "统筹官", IsLeader: true, Backend: "codex"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "开发", Backend: "codex"})
	proj, _ := store.CreateProject(ctx, Project{Name: "StartupSteer", ChatID: "oc_ss", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})
	t1, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "StartWindow", OwnerRoleID: eng.ID})

	rt := &trackTaskAwareSteerMock{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:            t.TempDir(),
		SteerDebounceWindow: 0,
	})

	run1, _ := store.CreateRun(ctx, AgentRun{ID: "run-starting-1", ProjectID: proj.ID, RoleID: eng.ID, TaskID: t1.ID, SpecVersion: t1.SpecVersion, Status: RunStarting})
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := coord.cfg.Now().UTC()
	handle := &activeRunHandle{
		run:               run1,
		backend:           "codex",
		workspaceIdentity: ProjectWorkspaceIdentity(proj),
		startedAt:         now,
		lastEventAt:       now,
		cancel:            cancel,
		doneCh:            make(chan struct{}),
	}
	coord.mu.Lock()
	coord.activeRuns[run1.ID] = handle
	coord.mu.Unlock()

	msg, _, err := store.AppendMessage(ctx, TeamMessage{ProjectID: proj.ID, Target: "#group:#1", SenderID: lead.ID, SenderType: "role", Body: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if !coord.scheduleAgentSteer(eng.ID, t1.ID, msg, "统筹官") {
		t.Fatal("expected steer to buffer message while run is RunStarting")
	}
	if got := rt.snapshotSteers(); len(got) != 0 {
		t.Fatalf("expected 0 immediate steers before turn starts, got %+v", got)
	}
	coord.RecordRunBinding(ctx, run1.ID, "sess-start", "turn-1")
	waitForCondition(t, time.Second, "startup-buffered steer flushed once turn bound", func() bool {
		return len(rt.snapshotSteers()) == 1
	})
}

func TestTrack3ReopenFailedTaskAndDecoupledWorkroomWakeup(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "统筹官", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "后端开发", Backend: "codex", GatewayID: "gw-eng"})
	qa, _ := store.UpsertRole(ctx, Role{ID: "qa", Name: "测试验收", Backend: "codex", GatewayID: "gw-qa"})
	obs, _ := store.UpsertRole(ctx, Role{ID: "obs", Name: "旁观设计", Backend: "codex", GatewayID: "gw-obs"})
	proj, _ := store.CreateProject(ctx, Project{Name: "Track3Proj", ChatID: "oc_t3", LeaderRoleID: lead.ID})
	for _, r := range []Role{lead, eng, qa, obs} {
		_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: r.ID, Status: MemberActive})
	}
	task, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "FixBug", OwnerRoleID: eng.ID})
	// Clear initial assign inbox.
	for {
		c, _ := store.ClaimNextInbox(ctx, time.Now().UTC())
		if c == nil {
			break
		}
		_ = store.MarkInboxDone(ctx, c.ID)
	}

	// 1. TaskFailed is reopenable via UpdateTaskStatus & AssignTask, and review -> running increments RejectCount.
	if IsTerminalTaskStatus(TaskFailed) {
		t.Fatal("expected TaskFailed NOT to be terminal")
	}
	if _, err := store.UpdateTaskStatus(ctx, task.ID, TaskFailed, "env down"); err != nil {
		t.Fatal(err)
	}
	reopened, _, err := store.AssignTask(ctx, proj.ID, "#1", eng.ID, "retry after fix", lead.ID)
	if err != nil || reopened.Status != TaskPending {
		t.Fatalf("expected failed task reopened to pending via AssignTask, got %+v err=%v", reopened, err)
	}
	_, _ = store.UpdateTaskStatus(ctx, task.ID, TaskReview, "submitted")
	reworked, err := store.UpdateTaskStatus(ctx, task.ID, TaskRunning, "rework")
	if err != nil || reworked.RejectCount != 1 {
		t.Fatalf("expected review -> running rework to increment RejectCount=1, got %+v err=%v", reworked, err)
	}

	// Clear inboxes before workroom broadcast test.
	for {
		c, _ := store.ClaimNextInbox(ctx, time.Now().UTC())
		if c == nil {
			break
		}
		_ = store.MarkInboxDone(ctx, c.ID)
	}

	// 2. Passive follower on #group:#1 must NOT be woken when QA sends message without @mention.
	_ = store.SetTargetFollowing(ctx, proj.ID, obs.ID, "#group:#1", true)
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{StateDir: t.TempDir()})
	h := NewToolHandler(coord)
	qaRun, _ := store.CreateRun(ctx, AgentRun{ID: "r-qa-w", ProjectID: proj.ID, RoleID: qa.ID, TaskID: task.ID, SpecVersion: reworked.SpecVersion, Status: RunRunning})
	qaTok := coord.Tokens().Issue(RunAuth{RunID: qaRun.ID, ProjectID: proj.ID, RoleID: qa.ID, TaskID: task.ID, SpecVersion: reworked.SpecVersion})

	code, resp := postToolJSON(t, httptestServerURL(t, h, "/api/team/v1/msg/send"), qaTok, map[string]any{
		"to":   "#group:#1",
		"text": "请继续检查一下边界情况",
	})
	if code != http.StatusOK {
		t.Fatalf("msg send failed: %d %+v", code, resp)
	}
	if cnt := store.CountPendingInboxForRole(ctx, proj.ID, obs.ID); cnt != 0 {
		t.Fatalf("passive follower obs must NOT be woken without @mention, got %d", cnt)
	}
	engInbox := listTestPendingInboxForRole(t, store, proj.ID, eng.ID)
	if len(engInbox) != 1 || engInbox[0].TaskID != task.ID {
		t.Fatalf("expected current owner eng woken with preserved TaskID=%s, got %+v", task.ID, engInbox)
	}

	// Explicit @mention to non-owner advisor wakes ONLY obs (advisory TaskID="") and NOT owner eng again.
	_ = store.MarkInboxDone(ctx, engInbox[0].ID)
	code2, _ := postToolJSON(t, httptestServerURL(t, h, "/api/team/v1/msg/send"), qaTok, map[string]any{
		"to":   "#group:#1",
		"text": "@旁观设计 请帮看下接口命名",
	})
	if code2 != http.StatusOK {
		t.Fatalf("explicit mention msg send failed: %d", code2)
	}
	obsInbox := listTestPendingInboxForRole(t, store, proj.ID, obs.ID)
	if len(obsInbox) != 1 || obsInbox[0].TaskID != "" || !strings.Contains(obsInbox[0].Content, "协查通知") {
		t.Fatalf("expected non-owner explicit mention with TaskID=\"\" and advisory prefix, got %+v", obsInbox)
	}
	if cnt := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); cnt != 0 {
		t.Fatalf("explicit mention to @旁观设计 must not spam unmentioned owner eng, got %d", cnt)
	}
}

func httptestServerURL(t *testing.T, handler http.Handler, path string) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.URL + path
}

type localPathMemExchange struct {
	*memExchangeBackend
	localDir string
}

func (l *localPathMemExchange) ResolveLocalPath(_ context.Context, objectID string) (string, *ExchangeObjectView, error) {
	l.mu.Lock()
	entry, ok := l.items[objectID]
	l.mu.Unlock()
	if !ok {
		return "", nil, ErrExchangeNotFound
	}
	p := filepath.Join(l.localDir, objectID)
	if err := os.WriteFile(p, entry.data, 0o644); err != nil {
		return "", nil, err
	}
	cp := entry.view
	return p, &cp, nil
}

func TestTrack4WorkspaceEnableGitAuthAndExchangeFastLocalPath(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "Lead", IsLeader: true, Backend: "codex"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "Eng", Backend: "codex"})
	proj, _ := store.CreateProject(ctx, Project{Name: "Track4Proj", ChatID: "oc_t4", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})

	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), nil, CoordinatorConfig{StateDir: t.TempDir()})
	exBackend := &localPathMemExchange{memExchangeBackend: newMemExchangeBackend(1024 * 1024), localDir: t.TempDir()}
	coord.SetExchangeBackend(exBackend)
	calledEnable := false
	coord.SetWorkspaceGitEnabler(func(_ context.Context, projectID, rawPath string) (Project, string, error) {
		calledEnable = true
		proj.WorkspaceRoot = rawPath
		proj.GitRelayBareDir = filepath.Join(t.TempDir(), "bare.git")
		return proj, "enabled", nil
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	_, _ = store.CreateRun(ctx, AgentRun{ID: "r-lead-4", ProjectID: proj.ID, RoleID: lead.ID, Status: RunRunning})
	_, _ = store.CreateRun(ctx, AgentRun{ID: "r-eng-4", ProjectID: proj.ID, RoleID: eng.ID, Status: RunRunning})
	leadTok := coord.Tokens().Issue(RunAuth{RunID: "r-lead-4", ProjectID: proj.ID, RoleID: lead.ID})
	engTok := coord.Tokens().Issue(RunAuth{RunID: "r-eng-4", ProjectID: proj.ID, RoleID: eng.ID})

	// Non-leader must get 403.
	cNon, _ := postToolJSON(t, srv.URL+"/api/team/v1/workspace/enable-git", engTok, map[string]any{"path": "/tmp/foo"})
	if cNon != http.StatusForbidden {
		t.Fatalf("expected 403 for non-leader workspace enable-git, got %d", cNon)
	}
	// Leader runs CLI `teamctl workspace enable-git --path ...`.
	outEnable := runTeamCLITest(t, srv.URL, leadTok, "workspace", "enable-git", "--path", t.TempDir())
	if !calledEnable || !strings.Contains(outEnable, `"ok":true`) {
		t.Fatalf("expected workspace enable-git to succeed for leader, got called=%v out=%s", calledEnable, outEnable)
	}

	// Put artifact via exchange and verify same-node local_copy (no hardlink), --path-only, and remote http_stream.
	srcFile := filepath.Join(t.TempDir(), "bundle.apk")
	_ = os.WriteFile(srcFile, []byte("apk-binary-payload-123"), 0o644)
	putOut := runTeamCLITest(t, srv.URL, leadTok, "exchange", "put", srcFile)
	var putResp struct {
		Object ExchangeObjectView `json:"object"`
	}
	if err := json.Unmarshal([]byte(putOut), &putResp); err != nil || putResp.Object.URI == "" {
		t.Fatalf("exchange put failed: %s (%v)", putOut, err)
	}

	localCopyDest := filepath.Join(t.TempDir(), "copied.apk")
	getLocalOut := runTeamCLITest(t, srv.URL, leadTok, "exchange", "get", putResp.Object.URI, "--out", localCopyDest)
	if !strings.Contains(getLocalOut, `"transport":"local_copy"`) {
		t.Fatalf("expected local_copy transport on same node, got %s", getLocalOut)
	}
	srcCASPath := filepath.Join(exBackend.localDir, putResp.Object.ID)
	srcInfo, _ := os.Stat(srcCASPath)
	dstInfo, _ := os.Stat(localCopyDest)
	if os.SameFile(srcInfo, dstInfo) {
		t.Fatal("exchange get must copy locally and NEVER create a hardlink")
	}

	pathOnlyOut := runTeamCLITest(t, srv.URL, leadTok, "exchange", "get", putResp.Object.URI, "--path-only")
	if !strings.Contains(pathOnlyOut, `"transport":"local_direct"`) {
		t.Fatalf("expected local_direct with --path-only on same node, got %s", pathOnlyOut)
	}

	// Remote caller falls back to http_stream cleanly.
	remoteDest := filepath.Join(t.TempDir(), "remote.apk")
	var remoteStdout, remoteStderr strings.Builder
	err := RunCLI(ctx, []string{"--url", srv.URL, "--token", leadTok, "exchange", "get", putResp.Object.URI, "--out", remoteDest}, []string{
		"TEAMCTL_NODE_ID=edge-win",
	}, &remoteStdout, &remoteStderr)
	if err != nil {
		t.Fatalf("remote exchange get failed: %v stderr=%s", err, remoteStderr.String())
	}
	if !strings.Contains(remoteStdout.String(), `"transport":"http_stream"`) {
		t.Fatalf("expected http_stream fallback on remote node, got %s", remoteStdout.String())
	}
}

func TestTrack5AndTrack6PromptsAndLiveActivityStatusCard(t *testing.T) {
	lead := Role{ID: "lead", Name: "统筹官", Archetype: "pa-coordinator", IsLeader: true, Backend: "codex"}
	dev := Role{ID: "dev", Name: "开发", Archetype: "operator", Backend: "codex"}
	proj := Project{ID: "p56", Name: "Redesign", ChatID: "oc_56", LeaderRoleID: lead.ID}
	roster := []RosterMemberInfo{{Role: lead, MemberStatus: MemberActive}, {Role: dev, MemberStatus: MemberActive}}

	leadPrompt := BuildStandingPrompt(proj, lead, roster, "/tmp/lead")
	for _, want := range []string{
		"Important Decisions",
		"teamctl workspace enable-git",
		"谁写的不自证通过",
		"内部自检",
		"真实验收面",
		"Active Context",
		"2 轮",
	} {
		if !strings.Contains(leadPrompt, want) {
			t.Fatalf("expected Track 5 principle %q in leader standing prompt", want)
		}
	}
	rec, ok := GetManualRecipe("group-chat-debug")
	if !ok || !strings.Contains(rec.Body, "turn/steer") {
		t.Fatalf("expected fixed group-chat-debug recipe mentioning turn/steer, got %+v", rec)
	}

	// Track 6: status card shows recent 2 actions, steer-pending, compacting, stall yellow indicator, NO extra buttons/web log links.
	now := time.Now().UTC()
	snap := ProjectStatusSnapshot{
		Project: proj,
		Roles:   map[string]Role{lead.ID: lead, dev.ID: dev},
		Members: []ProjectMember{{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive}, {ProjectID: proj.ID, RoleID: dev.ID, Status: MemberActive}},
		Tasks:   []Task{{ID: "t1", TaskNumber: 1, Title: "Core", Status: TaskRunning, OwnerRoleID: dev.ID}},
		ActiveRuns: []ActiveRunSnapshot{{
			RunID:         "r1",
			RoleID:        dev.ID,
			TaskID:        "t1",
			Phase:         "跑命令",
			RecentActions: []string{"修改 main.go", "执行测试验证", "更新任务状态"},
			Compacting:    true,
			SteerPending:  true,
			StallWarning:  true,
			SilentFor:     8 * time.Minute,
			StartedAt:     now.Add(-12 * time.Minute),
		}},
		GatewayID:   "gw-lead",
		GeneratedAt: now,
	}
	op, _ := BuildProjectStatusCardOperation(snap, true)
	for _, want := range []string{"🗜️ 上下文压缩中", "📩 新指令待读", "🟡 静默 8m，监控中", "▸ 最近：执行测试验证 → 更新任务状态", "🟡 存在静默提醒"} {
		if !strings.Contains(op.CardBody+op.CardSubtitle, want) {
			t.Fatalf("expected status card to contain %q, got subtitle=%q body=\n%s", want, op.CardSubtitle, op.CardBody)
		}
	}
	if strings.Contains(op.CardBody, "修改 main.go") {
		t.Fatalf("expected only last 2 recent actions rendered, body=\n%s", op.CardBody)
	}
	if op.CardThemeKey != "warn" {
		t.Fatalf("expected stall warning to set warn theme, got %q", op.CardThemeKey)
	}
	if strings.Contains(op.CardBody, "http://") {
		t.Fatalf("status card must NOT embed web log URLs, body=\n%s", op.CardBody)
	}
	rawElems, _ := json.Marshal(op.CardElements)
	if strings.Contains(string(rawElems), "同步进度") || strings.Contains(string(rawElems), "叫停") {
		t.Fatalf("status card must NOT add new interactive buttons, elements=%s", string(rawElems))
	}
}
