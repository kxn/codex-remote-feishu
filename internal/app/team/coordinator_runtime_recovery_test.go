package team

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInterruptedNativeTurnResumesSameSessionWithDurableInboxBudget(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		name := "role-session"
		if isolated {
			name = "task-session"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := openTestStore(t)
			project, _, role := seedTestProject(t, store)
			if isolated {
				role.MaxConcurrency = 2
				if _, err := store.UpsertRole(ctx, role); err != nil {
					t.Fatal(err)
				}
			}
			task, inbox, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: project.ID, Title: "Continue partial work", Description: "Preserve outputs and external action receipts", OwnerRoleID: role.ID})
			if err != nil {
				t.Fatal(err)
			}
			stateDir := t.TempDir()
			var workDir string
			for attempt := 0; attempt <= maxInterruptedTurnRetries; attempt++ {
				// A fresh coordinator every attempt proves the retry budget survives restart.
				runtime := &fakeCarrierRuntime{}
				coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), nil, runtime, CoordinatorConfig{StateDir: stateDir})
				t.Cleanup(coord.CloseStatusCard)
				if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
					t.Fatalf("dispatch attempt %d: n=%d err=%v", attempt+1, n, err)
				}
				runtime.mu.Lock()
				launch := runtime.launches[0]
				runtime.mu.Unlock()
				if attempt == 0 {
					workDir = launch.WorktreePath
					if err := os.WriteFile(filepath.Join(workDir, "external-action-receipt.txt"), []byte("ALREADY_PUBLISHED"), 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					if launch.SessionID != "partial-native-session" || launch.IsFreshSession || launch.WorktreePath != workDir {
						t.Fatalf("retry discarded the original session/workspace: %+v", launch)
					}
					if !strings.Contains(launch.Prompt, "不要重做已确认完成的发送") {
						t.Fatal("retry lacks instruction to verify prior external side effects")
					}
				}
				if err := coord.HandleCarrierTurnCompleted(ctx, launch.RunID, "partial-native-session", RunFailed, interruptedTurnCode+": native process exited"); err != nil {
					t.Fatal(err)
				}
				failed, err := store.GetRun(ctx, launch.RunID)
				if err != nil || failed.Status != RunFailed || failed.NativeSessionID != "partial-native-session" || !strings.Contains(failed.ExitReason, "[recovery-inbox-sha256:") {
					t.Fatalf("failure evidence was lost or fabricated as success: %+v err=%v", failed, err)
				}
				if auth, ok := coord.Tokens().Validate(launch.ToolToken); !ok || !auth.Revoked {
					t.Fatal("failed execution retained its write token")
				}
				currentInbox, err := store.GetInboxMessage(ctx, inbox.ID)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Count(currentInbox.Content, "<runtime-interrupted-recovery>") != 1 {
					t.Fatalf("recovery context accumulated or vanished: %q", currentInbox.Content)
				}
				want := InboxPending
				if attempt == maxInterruptedTurnRetries {
					want = InboxDone
				}
				if currentInbox.Status != want {
					t.Fatalf("attempt %d inbox status=%s want=%s", attempt+1, currentInbox.Status, want)
				}
				if content, err := os.ReadFile(filepath.Join(workDir, "external-action-receipt.txt")); err != nil || string(content) != "ALREADY_PUBLISHED" {
					t.Fatalf("recovery changed existing outputs: content=%q err=%v", content, err)
				}
				if attempt == maxInterruptedTurnRetries {
					blocked, err := store.GetTask(ctx, task.ID)
					if err != nil || blocked.Status != TaskWaitingHuman || blocked.BlockedReason != "runtime_exit_recovery_exhausted" {
						t.Fatalf("exhausted task can be silently reawakened: %+v err=%v", blocked, err)
					}
					if actions := coord.Guards().EvaluateStalledTask(ctx, store, time.Now().Add(24*time.Hour)); len(actions) != 0 {
						t.Fatalf("stall guard bypassed the recovery budget: %+v", actions)
					}
					if n, err := coord.DispatchOnce(ctx); err != nil || n != 0 {
						t.Fatalf("exhausted input retried forever: n=%d err=%v", n, err)
					}
				}
			}
		})
	}
}

func TestInterruptedTurnBudgetIsPerExactInboxAndCanFinishNormally(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	project, _, role := seedTestProject(t, store)
	stateDir := t.TempDir()
	newCoordinator := func() (*Coordinator, *fakeCarrierRuntime) {
		runtime := &fakeCarrierRuntime{}
		coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), nil, runtime, CoordinatorConfig{StateDir: stateDir})
		t.Cleanup(coord.CloseStatusCard)
		return coord, runtime
	}
	for _, inboxID := range []string{"inbox_%_first", "inbox_%_second"} {
		if _, _, err := store.EnqueueInbox(ctx, InboxMessage{ID: inboxID, DedupKey: inboxID, ProjectID: project.ID, TargetRoleID: role.ID, FromActor: "human:user", Content: "Continue this distinct request"}); err != nil {
			t.Fatal(err)
		}
		for attempt := 0; attempt <= maxInterruptedTurnRetries; attempt++ {
			coord, runtime := newCoordinator()
			if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
				t.Fatalf("dispatch %s attempt %d: n=%d err=%v", inboxID, attempt, n, err)
			}
			launch := runtime.launches[0]
			status, reason := RunFailed, interruptedTurnCode
			if inboxID == "inbox_%_second" && attempt == 1 {
				status, reason = RunDone, "completed"
				coord.RecordRunActivity(launch.RunID, true, false)
			}
			if err := coord.HandleCarrierTurnCompleted(ctx, launch.RunID, "session-"+inboxID, status, reason); err != nil {
				t.Fatal(err)
			}
			got, _ := store.GetInboxMessage(ctx, inboxID)
			if attempt == 0 && got.Status != InboxPending {
				t.Fatalf("distinct inbox inherited another inbox's exhausted budget: %+v", got)
			}
			if status == RunDone {
				if got.Status != InboxDone {
					t.Fatal("successful continuation was not settled")
				}
				break
			}
		}
	}
}

func TestInterruptedTurnDoesNotResumeCanceledReassignedOrUntrustedFailures(t *testing.T) {
	for _, change := range []string{"untrusted_text", "canceled", "stopping", "reassigned", "review", "backend_changed", "workspace_changed"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			store := openTestStore(t)
			project, leader, role := seedTestProject(t, store)
			_, inbox, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: project.ID, Title: "Respect current ownership", OwnerRoleID: role.ID})
			if err != nil {
				t.Fatal(err)
			}
			runtime := &fakeCarrierRuntime{}
			coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), nil, runtime, CoordinatorConfig{StateDir: t.TempDir()})
			t.Cleanup(coord.CloseStatusCard)
			if _, err := coord.DispatchOnce(ctx); err != nil {
				t.Fatal(err)
			}
			launch := runtime.launches[0]
			status, reason := RunFailed, interruptedTurnCode+": process exit"
			switch change {
			case "untrusted_text":
				reason = "ordinary_failure: model mentioned " + interruptedTurnCode
			case "canceled":
				status = RunCanceled
			case "stopping":
				if err := store.MarkRunStopping(ctx, launch.RunID, "user_stop"); err != nil {
					t.Fatal(err)
				}
			case "reassigned":
				if _, _, err := store.AssignTask(ctx, project.ID, launch.TaskID, leader.ID, "handoff", leader.ID); err != nil {
					t.Fatal(err)
				}
			case "review":
				if _, err := store.UpdateTaskStatus(ctx, launch.TaskID, TaskReview, "ready for review"); err != nil {
					t.Fatal(err)
				}
			case "backend_changed":
				role.Backend = "claude"
				if _, err := store.UpsertRole(ctx, role); err != nil {
					t.Fatal(err)
				}
			case "workspace_changed":
				workspaceRoot, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.UpdateProjectWorkspaceBinding(ctx, project.ID, ProjectWorkspaceBinding{WorkspaceRoot: workspaceRoot}); err != nil {
					t.Fatal(err)
				}
			}
			if err := coord.HandleCarrierTurnCompleted(ctx, launch.RunID, "obsolete-session", status, reason); err != nil {
				t.Fatal(err)
			}
			got, _ := store.GetInboxMessage(ctx, inbox.ID)
			if got.Status == InboxPending || strings.Contains(got.Content, "<runtime-interrupted-recovery>") {
				t.Fatalf("recovery replayed obsolete/stopped input: %+v", got)
			}
		})
	}
}

func TestInterruptedTurnDoesNotReplayNonTaskRunWithOutboundActivity(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	project, _, role := seedTestProject(t, store)
	inbox, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "nontask-outbound-1",
		ProjectID:    project.ID,
		TargetRoleID: role.ID,
		FromActor:    "human:user",
		Content:      "Post update",
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), nil, runtime, CoordinatorConfig{StateDir: t.TempDir()})
	t.Cleanup(coord.CloseStatusCard)
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce: %d %v", n, err)
	}
	launch := runtime.launches[0]
	coord.RecordRunActivity(launch.RunID, true, false)
	if err := coord.HandleCarrierTurnCompleted(ctx, launch.RunID, "partial-session", RunFailed, interruptedTurnCode+": exit"); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetInboxMessage(ctx, inbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != InboxDone {
		t.Fatalf("expected non-task inbox with outbound activity to stay done, got %+v", got)
	}
}
