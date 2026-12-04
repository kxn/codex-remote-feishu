package team

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	control "github.com/kxn/codex-remote-feishu/internal/core/control"
)

func TestDeletedWorkspaceEmitsFeishuNoticeAndClearsOnRebind(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, _ := seedTestProject(t, store)
	if err := store.UpdateProjectOwnerOpenID(ctx, proj.ID, "ou_owner_ws"); err != nil {
		t.Fatal(err)
	}
	missingDir := filepath.Join(t.TempDir(), "vanished-workspace")
	if _, err := store.UpdateProjectWorkspace(ctx, proj.ID, missingDir, ""); err != nil {
		t.Fatal(err)
	}

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	t.Cleanup(coord.CloseStatusCard)

	msg, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "ws-missing-1",
		ProjectID:    proj.ID,
		TargetRoleID: lead.ID,
		FromActor:    "human:ou_owner_ws",
		Content:      "run check",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, dErr := coord.DispatchOnce(ctx); dErr == nil {
		t.Fatal("expected DispatchOnce error on missing workspace directory")
	}
	gotMsg, err := store.GetInboxMessage(ctx, msg.ID)
	if err != nil || gotMsg.Status != InboxDone {
		t.Fatalf("expected failed workspace inbox marked done, got %+v err=%v", gotMsg, err)
	}
	if _, err := outbox.DrainOnce(ctx); err != nil {
		t.Fatal(err)
	}
	ops := gw.snapshotOps()
	if len(ops) != 1 || !strings.Contains(ops[0].Text, "/workspace") || !strings.Contains(ops[0].Text, "已不可用") {
		t.Fatalf("expected Feishu workspace-unavailable warning with /workspace guidance, got %+v", ops)
	}
	if ops[0].AttentionUserID != "ou_owner_ws" {
		t.Fatalf("expected owner mention ou_owner_ws, got %q", ops[0].AttentionUserID)
	}

	// Cooldown prevents duplicate Feishu spam for consecutive messages within 30s.
	_, _, err = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "ws-missing-2",
		ProjectID:    proj.ID,
		TargetRoleID: lead.ID,
		FromActor:    "human:ou_owner_ws",
		Content:      "second try",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = coord.DispatchOnce(ctx)
	_, _ = outbox.DrainOnce(ctx)
	if len(gw.snapshotOps()) != 1 {
		t.Fatalf("expected cooldown to suppress duplicate workspace notice, got %d ops", len(gw.snapshotOps()))
	}

	// Clearing cooldown on rebind allows a fresh warning if the newly bound dir later disappears.
	coord.ClearWorkspaceUnavailableNotice(proj.ID)
	_, _, err = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "ws-missing-3",
		ProjectID:    proj.ID,
		TargetRoleID: lead.ID,
		FromActor:    "human:ou_owner_ws",
		Content:      "third try after clear",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = coord.DispatchOnce(ctx)
	_, _ = outbox.DrainOnce(ctx)
	if len(gw.snapshotOps()) != 2 {
		t.Fatalf("expected fresh notice after ClearWorkspaceUnavailableNotice, got %d ops", len(gw.snapshotOps()))
	}
}

func TestStopCancelsPendingInboxAndRecordsStopSystemMessage(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)

	task, _, err := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID:   proj.ID,
		Title:       "Generate INVENTORY.md",
		Description: "Inventory files",
		OwnerRoleID: eng.ID,
		FromActor:   "role:" + lead.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	staleInbox, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "stale-before-stop",
		ProjectID:    proj.ID,
		TaskID:       task.ID,
		TargetRoleID: lead.ID,
		FromActor:    "role:" + eng.ID,
		Content:      "pending followup",
	})
	if err != nil {
		t.Fatal(err)
	}

	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	t.Cleanup(coord.CloseStatusCard)

	canceledCount, err := coord.CancelProjectActiveTasks(ctx, proj.ID)
	if err != nil || canceledCount != 1 {
		t.Fatalf("CancelProjectActiveTasks count=%d err=%v, want 1", canceledCount, err)
	}
	gotInbox, err := store.GetInboxMessage(ctx, staleInbox.ID)
	if err != nil || gotInbox.Status != InboxCanceled {
		t.Fatalf("expected pending project inbox canceled on /stop, got %+v err=%v", gotInbox, err)
	}
	msgs, err := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	foundStopSys := false
	for _, m := range msgs {
		if m.Kind == "system" && strings.Contains(m.Body, "/stop") && strings.Contains(m.Body, "请勿自动重建") {
			foundStopSys = true
		}
	}
	if !foundStopSys {
		t.Fatalf("expected #group system notice forbidding auto-rebuild after /stop, got %+v", msgs)
	}

	// Pause must continue preserving pending inbox messages so /resume can replay them.
	pausedMsg, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "kept-across-pause",
		ProjectID:    proj.ID,
		TargetRoleID: lead.ID,
		FromActor:    "human:ou_owner",
		Content:      "resume me later",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := coord.PauseProject(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	gotPaused, err := store.GetInboxMessage(ctx, pausedMsg.ID)
	if err != nil || gotPaused.Status != InboxPending {
		t.Fatalf("expected PauseProject to preserve pending inbox, got %+v err=%v", gotPaused, err)
	}
}

func TestCancelOrDeleteTaskStopsBoundActiveRuns(t *testing.T) {
	store, coord, srv, leaderToken, proj, _, eng := setupToolAPITest(t)
	ctx := context.Background()

	delOut := runCLIOK(t, srv.URL, leaderToken, "delegate", "--to", eng.ID, "--title", "Dup task", "--desc", "To cancel")
	taskPrefix := `"id":"`
	idx := strings.Index(delOut, taskPrefix)
	if idx < 0 {
		t.Fatalf("missing task id in %s", delOut)
	}
	rest := delOut[idx+len(taskPrefix):]
	taskID := rest[:strings.IndexByte(rest, '"')]

	run, err := store.CreateRun(ctx, AgentRun{
		ID:                NewID("run"),
		ProjectID:         proj.ID,
		RoleID:            eng.ID,
		TaskID:            taskID,
		CarrierInstanceID: "inst-bound-cancel",
		Status:            RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Canceling via `teamctl task update --status canceled` must stop the bound active run.
	runCLIOK(t, srv.URL, leaderToken, "task", "update", "--id", taskID, "--status", "canceled", "--summary", "duplicate")
	gotRun, err := store.GetRun(ctx, run.ID)
	if err != nil || gotRun.Status != RunCanceled || gotRun.ExitReason != "task_canceled" {
		t.Fatalf("expected bound run canceled by handleTaskUpdate, got %+v err=%v", gotRun, err)
	}
	if got := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); got != 0 {
		t.Fatalf("expected pending inbox for canceled task cleared, got %d", got)
	}

	// Also verify deleting an idle task cancels its queued pending inbox and notifies cleanly.
	delOut2 := runCLIOK(t, srv.URL, leaderToken, "delegate", "--to", eng.ID, "--title", "Task to delete", "--desc", "Will delete")
	idx2 := strings.Index(delOut2, taskPrefix)
	rest2 := delOut2[idx2+len(taskPrefix):]
	taskID2 := rest2[:strings.IndexByte(rest2, '"')]
	if got := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); got == 0 {
		t.Fatalf("expected queued inbox for task 2 before delete")
	}
	runCLIOK(t, srv.URL, leaderToken, "task", "delete", "--id", taskID2, "--reason", "obsolete")
	if got := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); got != 0 {
		t.Fatalf("expected pending inbox for deleted task cleared, got %d", got)
	}
	_ = coord
}

func TestCrashBreakerNotifiesLeaderInboxUnlessLeaderSelf(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	t.Cleanup(coord.CloseStatusCard)

	coord.postCrashBreakerNotice(ctx, proj.ID, eng.ID, "rapid_exit")
	if n := store.CountPendingInboxForRole(ctx, proj.ID, lead.ID); n != 1 {
		t.Fatalf("expected 1 crash-breaker alert in leader inbox, got %d", n)
	}

	// When the leader itself trips the crash breaker, do not enqueue an alert back into leader's own blocked inbox.
	coord.postCrashBreakerNotice(ctx, proj.ID, lead.ID, "rapid_exit")
	if n := store.CountPendingInboxForRole(ctx, proj.ID, lead.ID); n != 1 {
		t.Fatalf("expected leader self crash breaker not to self-enqueue, got %d", n)
	}
}

func TestEvaluateStalledTaskSkipsReviewParentWithOpenChild(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)
	tester, err := store.UpsertRole(ctx, Role{ID: NewID("role"), Name: "测试", Backend: "codex", GatewayID: "gw-test", Archetype: "verify-gate"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: tester.ID, Status: MemberActive}); err != nil {
		t.Fatal(err)
	}

	parent, _, err := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID:   proj.ID,
		Title:       "Design checklist",
		Description: "Create HTML",
		OwnerRoleID: eng.ID,
		FromActor:   "role:" + lead.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(ctx, parent.ID, TaskReview, "ready for qa"); err != nil {
		t.Fatal(err)
	}
	child, _, err := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID:    proj.ID,
		ParentTaskID: parent.ID,
		Title:        "Verify checklist",
		Description:  "Run QA",
		OwnerRoleID:  tester.ID,
		FromActor:    "role:" + eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(ctx, child.ID, TaskRunning, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRun(ctx, AgentRun{
		ID:                NewID("run"),
		ProjectID:         proj.ID,
		RoleID:            tester.ID,
		TaskID:            child.ID,
		CarrierInstanceID: "inst-qa-child",
		Status:            RunRunning,
	}); err != nil {
		t.Fatal(err)
	}

	tracker := NewGuardTracker(GuardConfig{StallThreshold: 5 * time.Minute, MaxStallRestarts: 2})
	future := time.Now().UTC().Add(10 * time.Minute)
	if acts := tracker.EvaluateStalledTask(ctx, store, future); len(acts) != 0 {
		t.Fatalf("expected parent in review skipped while child QA task is running, got %+v", acts)
	}

	// Once child finishes and no active run remains on parent, stall-guard may wake the parent reviewer.
	if _, err := store.UpdateTaskStatus(ctx, child.ID, TaskDone, "qa ok"); err != nil {
		t.Fatal(err)
	}
	actsAfter := tracker.EvaluateStalledTask(ctx, store, future)
	if len(actsAfter) != 1 || actsAfter[0].Task.ID != parent.ID {
		t.Fatalf("expected parent task flagged after child closed, got %+v", actsAfter)
	}
}

func TestStandingPromptRoutesNonLeaderAckToWorkroom(t *testing.T) {
	proj := Project{ID: "proj-1", Name: "Demo"}
	lead := Role{ID: "r-lead", Name: "负责人", IsLeader: true}
	dev := Role{ID: "r-dev", Name: "开发", IsLeader: false}

	leadPrompt := BuildStandingPrompt(proj, lead, nil, "")
	if !strings.Contains(leadPrompt, "开局 10 秒防跑偏早回执") {
		t.Fatalf("expected leader prompt to keep early #group ack rule")
	}
	devPrompt := BuildStandingPrompt(proj, dev, nil, "")
	if !strings.Contains(devPrompt, "--to #group:#N") || !strings.Contains(devPrompt, "严禁往 `#group` 主群发接单回执") {
		t.Fatalf("expected non-leader prompt to forbid #group acks and route to #group:#N")
	}
}

func TestNormalizeCLIMultilineFlagAndDedicatedHelpText(t *testing.T) {
	in := `需求：持久化方案\n\n1) JSON 原子写\n2) 示例 ` + "`ok\\n`" + ` 或 C:\new\\n`
	got := normalizeCLIMultilineFlag(in)
	want := "需求：持久化方案\n\n1) JSON 原子写\n2) 示例 `ok\\n` 或 C:\\new\\\\n"
	if got != want {
		t.Fatalf("normalizeCLIMultilineFlag:\ngot:  %q\nwant: %q", got, want)
	}
	alreadyMulti := "line1\n\\nkeep"
	if normalizeCLIMultilineFlag(alreadyMulti) != alreadyMulti {
		t.Fatalf("expected multiline input left untouched")
	}

	// Verify /help returns dedicated help text rather than /status block.
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, _ := seedTestProject(t, store)
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	t.Cleanup(coord.CloseStatusCard)
	ingress := NewGroupIngress(coord)

	ingress.handleControlCommand(ctx, control.Action{
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		MessageID:   "om_help_1",
		ActorUserID: "ou_human_1",
	}, "help", "")
	if _, err := outbox.DrainOnce(ctx); err != nil {
		t.Fatal(err)
	}
	ops := gw.snapshotOps()
	if len(ops) != 1 || !strings.Contains(ops[0].Text, "群协作命令帮助") || !strings.Contains(ops[0].Text, "/workspace") {
		t.Fatalf("expected dedicated help text on /help, got %+v", ops)
	}
}

func TestWorktreeUnavailableWrapIncludesOSMessage(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	wm := NewWorkspaceManager(t.TempDir())
	_, err := wm.EnsureMemberWorkspace(context.Background(), Project{ID: "p1", WorkspaceRoot: missing}, "r1")
	if err == nil || !strings.Contains(err.Error(), ErrWorkspaceUnavailable.Error()) {
		t.Fatalf("expected ErrWorkspaceUnavailable error, got %v", err)
	}
	f, err := os.CreateTemp(t.TempDir(), "file-not-dir")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, _, err := wm.EnsureTaskWorkspace(context.Background(), Project{ID: "p1", WorkspaceRoot: f.Name()}, Task{ID: "t1", TaskNumber: 1}); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("expected not a directory ErrWorkspaceUnavailable, got %v", err)
	}
}

func TestEvaluateStalledTaskCooldownAndReadToolsDoNotResetStallRestarts(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)

	task, _, err := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID:   proj.ID,
		Title:       "Android Build",
		Description: "Waiting for review",
		OwnerRoleID: eng.ID,
		FromActor:   "role:" + lead.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(ctx, task.ID, TaskReview, "submitted for review"); err != nil {
		t.Fatal(err)
	}

	tracker := NewGuardTracker(GuardConfig{StallThreshold: 5 * time.Minute, MaxStallRestarts: 2})
	t0 := time.Now().UTC().Add(10 * time.Minute)

	// 1st stall wake fires cleanly.
	acts1 := tracker.EvaluateStalledTask(ctx, store, t0)
	if len(acts1) != 1 || acts1[0].EscalateMax {
		t.Fatalf("expected first stall wake, got %+v", acts1)
	}

	// Simulate woken role checking inbox and replying in workroom without mutating task state.
	runID := NewID("run")
	tracker.StartRun(RunTelemetry{RunID: runID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID})
	tracker.RecordReadToolCall(runID)
	tracker.RecordLocalToolCall(runID)
	tracker.RecordToolActivity(runID, true, false)

	// Re-evaluating within StallThreshold must respect cooldown (0 actions).
	if actsCool := tracker.EvaluateStalledTask(ctx, store, t0.Add(15*time.Second)); len(actsCool) != 0 {
		t.Fatalf("expected cooldown within StallThreshold, got %+v", actsCool)
	}

	// After StallThreshold elapses, streak advances to #2 (was NOT reset by read/chat activity).
	t1 := t0.Add(6 * time.Minute)
	acts2 := tracker.EvaluateStalledTask(ctx, store, t1)
	if len(acts2) != 1 || acts2[0].EscalateMax {
		t.Fatalf("expected second stall wake before escalation, got %+v", acts2)
	}

	// Simulate another read/chat wake without task mutation.
	runID2 := NewID("run")
	tracker.StartRun(RunTelemetry{RunID: runID2, ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID})
	tracker.RecordReadToolCall(runID2)
	tracker.RecordToolActivity(runID2, true, false)

	// Third trigger hits MaxStallRestarts escalation.
	t2 := t1.Add(6 * time.Minute)
	acts3 := tracker.EvaluateStalledTask(ctx, store, t2)
	if len(acts3) != 1 || !acts3[0].EscalateMax {
		t.Fatalf("expected third stall trigger to escalate, got %+v", acts3)
	}

	// Further evaluations without task update do not loop.
	if acts4 := tracker.EvaluateStalledTask(ctx, store, t2.Add(6*time.Minute)); len(acts4) != 0 {
		t.Fatalf("expected 0 actions after escalation, got %+v", acts4)
	}

	// Explicit task mutation resets stall tracking cleanly.
	runID3 := NewID("run")
	tracker.StartRun(RunTelemetry{RunID: runID3, ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID})
	tracker.RecordToolActivity(runID3, false, true)
	actsReset := tracker.EvaluateStalledTask(ctx, store, t2.Add(7*time.Minute))
	if len(actsReset) != 1 || actsReset[0].EscalateMax {
		t.Fatalf("expected stall tracker to reset after task mutation, got %+v", actsReset)
	}
}

func TestStripLeadingMentionLabelsHandlesHyphenatedAndMultiWordBotNames(t *testing.T) {
	inbound := &control.ActionInboundMeta{
		MentionedOpenIDs: []string{"ou_mimo"},
		MentionedLabels:  []string{"@Claude - Mimo", "@Windows CUA测试"},
	}
	content, _, ok := ExtractInboundActionContent(control.Action{
		Kind:    control.ActionTextMessage,
		Text:    "@Claude - Mimo 请确保 Export CSV 正常",
		Inbound: inbound,
	})
	if !ok || content != "请确保 Export CSV 正常" {
		t.Fatalf("expected multi-word mention stripped cleanly, got ok=%v content=%q", ok, content)
	}
	cmd, arg, matched := parseGroupControlCommand(control.Action{
		Kind:    control.ActionTextMessage,
		Text:    "@Windows CUA测试 /workspace /tmp/edgepulse-cs",
		Inbound: inbound,
	})
	if !matched || cmd != "workspace" || arg != "/tmp/edgepulse-cs" {
		t.Fatalf("expected hyphen/multi-word mention command parsed cleanly, got matched=%v cmd=%q arg=%q", matched, cmd, arg)
	}
}
