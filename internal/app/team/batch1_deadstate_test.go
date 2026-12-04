package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTeam1FailedTaskMutationPreservesPendingDecision(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, leader, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	rt := &stage2CarrierMock{}
	coord := NewCoordinator(store, nil, wsMgr, NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:     t.TempDir(),
		StopTimeout:  10 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Decision Gate", Description: "d1", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(ctx, task.ID, TaskWaitingHuman, ""); err != nil {
		t.Fatal(err)
	}
	dec, err := store.CreateDecision(ctx, HumanDecision{
		ProjectID:         proj.ID,
		TaskID:            task.ID,
		RequestedByRoleID: eng.ID,
		DecisionKind:      "decision",
		Question:          "Proceed with migration?",
	}, OutboxItem{GatewayID: eng.GatewayID, ChatID: proj.ChatID, MsgKind: OutboxKindCard, PayloadJSON: "{}"})
	if err != nil {
		t.Fatal(err)
	}

	engTok := coord.tokens.Issue(RunAuth{RunID: "run-eng", ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID})
	leadTok := coord.tokens.Issue(RunAuth{RunID: "run-lead", ProjectID: proj.ID, RoleID: leader.ID})
	callAPI := func(tok, path string, body any) int {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(string(b)))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if code := callAPI(leadTok, "/api/team/v1/task/claim", map[string]any{"task": "#1"}); code < 400 {
		t.Fatalf("expected non-owner claim failure, got %d", code)
	}
	if code := callAPI(engTok, "/api/team/v1/task/assign", map[string]any{"task": "#1", "to_role_id": "nonexistent-role", "reason": "handoff"}); code < 400 {
		t.Fatalf("expected invalid assignee failure, got %d", code)
	}
	if code := callAPI(leadTok, "/api/team/v1/task/update", map[string]any{"task": "#1", "status": "bogus_status"}); code < 400 {
		t.Fatalf("expected invalid status failure, got %d", code)
	}
	if code := callAPI(engTok, "/api/team/v1/task/unclaim", map[string]any{"task": "missing-task"}); code < 400 {
		t.Fatalf("expected missing task unclaim failure, got %d", code)
	}
	if code := callAPI(engTok, "/api/team/v1/task/unassign", map[string]any{"task": "missing-task"}); code < 400 {
		t.Fatalf("expected missing task unassign failure, got %d", code)
	}
	if code := callAPI(engTok, "/api/team/v1/task/delete", map[string]any{"task": "missing-task"}); code < 400 {
		t.Fatalf("expected missing task delete failure, got %d", code)
	}

	gotDec, err := store.GetDecision(ctx, dec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotDec.Status != DecisionPending {
		t.Fatalf("decision status = %s, want pending after failed mutations", gotDec.Status)
	}
	gotTask, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotTask.Status != TaskWaitingHuman {
		t.Fatalf("task status = %s, want waiting_human", gotTask.Status)
	}
}

func TestTeam2DispatchOnceSkips20ParkedMessages(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, leader, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	rt := &stage2CarrierMock{}
	coord := NewCoordinator(store, nil, wsMgr, NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:     t.TempDir(),
		StopTimeout:  10 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
		Guards:       GuardConfig{MaxNoProgressRun: 2, WakeLoopBackoff: time.Minute},
	})

	// Enqueue 20 parked inbox items for eng ahead of 1 runnable message for leader.
	for i := 0; i < 20; i++ {
		msg, _, err := store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     fmt.Sprintf("parked-%d", i),
			ProjectID:    proj.ID,
			TargetRoleID: eng.ID,
			FromActor:    "system:test",
			Content:      "parked msg",
		})
		if err != nil {
			t.Fatal(err)
		}
		key := InboxMsgGuardKey(msg)
		for round := 0; round < 2; round++ {
			runID := fmt.Sprintf("r-%d-%d", i, round)
			coord.guards.StartRun(RunTelemetry{RunID: runID, ProjectID: proj.ID, RoleID: eng.ID, MsgKey: key})
			coord.guards.FinishRun(runID, RunDone, time.Now().UTC())
		}
	}
	_, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "runnable-leader",
		ProjectID:    proj.ID,
		TargetRoleID: leader.ID,
		FromActor:    "user:test",
		Content:      "leader runnable msg",
	})
	if err != nil {
		t.Fatal(err)
	}

	dispatched, err := coord.DispatchOnce(ctx)
	if err != nil {
		t.Fatalf("DispatchOnce: %v", err)
	}
	if dispatched != 1 {
		t.Fatalf("dispatched = %d, want 1 runnable message beyond 20 parked items", dispatched)
	}
}

func TestTeam3FailLaunchRequeuesInboxAndTripsBreaker(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	rt := &stage2CarrierMock{
		onLaunch: func(CarrierLaunchRequest) (int, error) {
			return 0, errors.New("boom launch error")
		},
	}
	coord := NewCoordinator(store, nil, wsMgr, NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:     t.TempDir(),
		StopTimeout:  10 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
		CrashBreaker: CrashBreakerConfig{MaxStartFailures: 2, Cooldown: time.Minute},
	})
	msg, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "msg-requeue",
		ProjectID:    proj.ID,
		TargetRoleID: eng.ID,
		FromActor:    "user:human",
		Content:      "hello",
	})
	if err != nil {
		t.Fatal(err)
	}

	_, _ = coord.DispatchOnce(ctx)
	_, _ = coord.DispatchOnce(ctx)

	got, err := store.GetInboxMessage(ctx, msg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != InboxPending {
		t.Fatalf("inbox status = %s, want pending after failLaunch", got.Status)
	}
	if blocked, _ := coord.crashBreaker.IsBlockedAt(proj.ID, eng.ID, time.Now().UTC()); !blocked {
		t.Fatal("expected WakeCrashLoopBreaker to trip after repeated launch failures")
	}
}

func TestTeam4PauseResumeEpochPreventsStaleDrain(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	var mu sync.Mutex
	stopped := 0
	rt := &stage2CarrierMock{
		onSendPrompt: func(string, string, string, string) (string, error) {
			return "turn-1", nil
		},
	}
	coord := NewCoordinator(store, nil, wsMgr, NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:     t.TempDir(),
		StopTimeout:  10 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
	})
	_, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "active-run",
		ProjectID:    proj.ID,
		TargetRoleID: eng.ID,
		FromActor:    "user:human",
		Content:      "work",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}

	epoch, err := coord.BeginPauseProject(ctx, proj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := coord.ResumeProject(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	if err := coord.DrainPausedProject(ctx, proj.ID, epoch); err != nil {
		t.Fatal(err)
	}

	gotProj, err := store.GetProject(ctx, proj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotProj.Status != ProjectActive {
		t.Fatalf("project status = %s, want active after resume", gotProj.Status)
	}
	runs, err := store.ListActiveRuns(ctx, proj.ID)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	_ = stopped
	mu.Unlock()
	if len(runs) != 1 || len(rt.stoppedIDs) != 0 {
		t.Fatalf("stale DrainPausedProject must not stop resumed runs: active=%d stopped=%v", len(runs), rt.stoppedIDs)
	}
}

func TestTeam5CleanupRemovedRoleWorkAndStalledReviewPending(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, leader, eng := seedTestProject(t, store)

	task, inbox, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Owned Task", Description: "v1", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(ctx, task.ID, TaskWaitingHuman, ""); err != nil {
		t.Fatal(err)
	}
	dec, err := store.CreateDecision(ctx, HumanDecision{
		ProjectID:         proj.ID,
		TaskID:            task.ID,
		RequestedByRoleID: eng.ID,
		DecisionKind:      "decision",
		Question:          "Continue?",
	}, OutboxItem{GatewayID: eng.GatewayID, ChatID: proj.ChatID, MsgKind: OutboxKindCard, PayloadJSON: "{}"})
	if err != nil {
		t.Fatal(err)
	}

	orphaned, canceled, err := store.CleanupRemovedRoleWork(ctx, proj.ID, eng.ID, "removed")
	if err != nil {
		t.Fatal(err)
	}
	if len(orphaned) != 1 || len(canceled) != 1 {
		t.Fatalf("unexpected cleanup result: orphaned=%d canceled=%d", len(orphaned), len(canceled))
	}
	gotTask, _ := store.GetTask(ctx, task.ID)
	if gotTask.OwnerRoleID != "" || gotTask.Status != TaskPending {
		t.Fatalf("expected unassigned pending task, got owner=%q status=%s", gotTask.OwnerRoleID, gotTask.Status)
	}
	gotInbox, _ := store.GetInboxMessage(ctx, inbox.ID)
	if gotInbox.Status != InboxCanceled {
		t.Fatalf("inbox status = %s, want canceled", gotInbox.Status)
	}
	gotDec, _ := store.GetDecision(ctx, dec.ID)
	if gotDec.Status != DecisionCanceled {
		t.Fatalf("decision status = %s, want canceled", gotDec.Status)
	}

	tracker := NewGuardTracker(GuardConfig{StallThreshold: 50 * time.Millisecond, MaxStallRestarts: 2})
	future := time.Now().UTC().Add(5 * time.Second)
	acts := tracker.EvaluateStalledTask(ctx, store, future)
	if len(acts) != 1 || acts[0].RoleID != leader.ID || acts[0].Task.ID != task.ID {
		t.Fatalf("expected orphaned TaskPending escalated to leader %s, got %+v", leader.ID, acts)
	}

	_, _, err = store.AssignTask(ctx, proj.ID, task.ID, leader.ID, "review", eng.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(ctx, task.ID, TaskReview, ""); err != nil {
		t.Fatal(err)
	}
	actsReview := tracker.EvaluateStalledTask(ctx, store, future.Add(time.Second))
	if len(actsReview) != 1 || actsReview[0].RoleID != leader.ID || actsReview[0].Task.Status != TaskReview {
		t.Fatalf("expected stalled TaskReview detection for leader, got %+v", actsReview)
	}
}

func TestTeam7OutboxFailedDecisionCardEmitsTextFallback(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, leader, _ := seedTestProject(t, store)

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Decision Card", OwnerRoleID: leader.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	decID := NewID("dec")
	payload := marshalOutboxCardPayload(outboxCardPayload{
		DecisionID: decID,
		TaskID:     task.ID,
		RoleID:     leader.ID,
		Question:   "Approve release?",
		Options:    []string{"Yes", "No"},
	})
	_, err = store.CreateDecision(ctx, HumanDecision{
		ID:                decID,
		ProjectID:         proj.ID,
		TaskID:            task.ID,
		RequestedByRoleID: leader.ID,
		DecisionKind:      "decision",
		Question:          "Approve release?",
	}, OutboxItem{
		GatewayID:   leader.GatewayID,
		ChatID:      proj.ChatID,
		MsgKind:     OutboxKindCard,
		PayloadJSON: payload,
	})
	if err != nil {
		t.Fatal(err)
	}

	var sent []OutboxItem
	worker := NewOutboxWorker(store, OutboxSenderFunc(func(_ context.Context, it OutboxItem) (string, bool, error) {
		sent = append(sent, it)
		if it.MsgKind == OutboxKindCard {
			return "", false, errors.New("card rejected")
		}
		return "om_fallback_1", false, nil
	}), OutboxConfig{
		OnFailed: NewTeamOutboxFailedHook(store),
	})
	if _, err := worker.DrainOnce(ctx); err != nil {
		t.Fatalf("DrainOnce: %v", err)
	}

	if len(sent) != 2 || sent[1].MsgKind != OutboxKindText || !strings.Contains(sent[1].PayloadJSON, "Approve release?") {
		t.Fatalf("expected plain-text fallback outbox delivery after card failure, got %+v", sent)
	}
}

func TestTeam7OutboxFailedMediaEmitsTextFallback(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, leader, _ := seedTestProject(t, store)

	if _, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID:   leader.GatewayID,
		ChatID:      proj.ChatID,
		MsgKind:     OutboxKindFile,
		PayloadJSON: `{"localPath":"/tmp/release.zip","path":"/tmp/release.zip","roleId":"` + leader.ID + `"}`,
	}); err != nil {
		t.Fatal(err)
	}

	var sent []OutboxItem
	worker := NewOutboxWorker(store, OutboxSenderFunc(func(_ context.Context, it OutboxItem) (string, bool, error) {
		sent = append(sent, it)
		if it.MsgKind == OutboxKindFile {
			return "", false, errors.New("code=234006 size exceed")
		}
		return "om_media_fallback", false, nil
	}), OutboxConfig{
		OnFailed: NewTeamOutboxFailedHook(store),
	})
	if _, err := worker.DrainOnce(ctx); err != nil {
		t.Fatalf("DrainOnce: %v", err)
	}

	if len(sent) != 2 || sent[1].MsgKind != OutboxKindText || !strings.Contains(sent[1].PayloadJSON, "release.zip") || !strings.Contains(sent[1].PayloadJSON, "234006") {
		t.Fatalf("expected plain-text fallback notice after permanent file outbox failure, got %+v", sent)
	}
}
