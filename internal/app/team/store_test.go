package team

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedTestProject(t *testing.T, store *Store) (Project, Role, Role) {
	t.Helper()
	ctx := context.Background()
	leader, err := store.UpsertRole(ctx, Role{
		ID: "leader", Name: "Tech Lead", IsLeader: true, Responsibilities: "Coordinate team",
		Backend: "codex", GatewayID: "gw-lead",
	})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := store.UpsertRole(ctx, Role{
		ID: "eng", Name: "Engineer", Responsibilities: "Implement features",
		Backend: "codex", GatewayID: "gw-eng",
	})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := store.CreateProject(ctx, Project{
		ID: "proj-1", Name: "Portal", ChatID: "oc_chat_1", LeaderRoleID: leader.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: leader.ID, Status: MemberActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive}); err != nil {
		t.Fatal(err)
	}
	return proj, leader, eng
}

func TestSchemaTableCountAtMostFifteen(t *testing.T) {
	store := openTestStore(t)
	var count int
	if err := store.DB().QueryRow(`
		SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'
	`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 15 {
		t.Fatalf("expected 15 tables in team.db (<=15 ceiling), got %d", count)
	}
	localNode, err := store.GetNode(context.Background(), LocalNodeID)
	if err != nil {
		t.Fatalf("expected seeded node:local row: %v", err)
	}
	if !localNode.IsLocal || localNode.Status != NodeOnline {
		t.Fatalf("unexpected local node record: %+v", localNode)
	}
	var journalMode string
	if err := store.DB().QueryRow(`PRAGMA journal_mode;`).Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if journalMode != "wal" {
		t.Fatalf("expected WAL journal_mode, got %q", journalMode)
	}
	var fk int
	if err := store.DB().QueryRow(`PRAGMA foreign_keys;`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Fatalf("expected foreign_keys=1, got %d", fk)
	}
}

func TestInboxDedupAndDelegateValidation(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	ctx := context.Background()

	first, inserted, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "msg:chat:om_1", ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "hello",
	})
	if err != nil || !inserted {
		t.Fatalf("first enqueue = (%+v, %v, %v)", first, inserted, err)
	}
	dup, inserted, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "msg:chat:om_1", ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "hello again",
	})
	if err != nil || inserted || dup.ID != first.ID {
		t.Fatalf("dup enqueue = (%+v, %v, %v), want existing %s", dup, inserted, err, first.ID)
	}

	if _, err := store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberPaused}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Build export", OwnerRoleID: eng.ID,
	}); err != ErrInactiveMember {
		t.Fatalf("expected ErrInactiveMember for paused role, got %v", err)
	}
	if _, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Build export", OwnerRoleID: "ghost",
	}); err != ErrInactiveMember {
		t.Fatalf("expected ErrInactiveMember for missing role, got %v", err)
	}
}

func TestUpdateTaskSpecIncrementsVersionAndCancelsStaleInbox(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	ctx := context.Background()

	task, inboxV1, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Export", Description: "CSV and Excel", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := store.CreateRun(ctx, AgentRun{
		ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: 1, Status: RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimTask(ctx, proj.ID, task.ID, eng.ID); err != nil {
		t.Fatal(err)
	}

	// Default non-restart amendment preserves task status/active run and bumps spec_version.
	amended, activeRuns, err := store.UpdateTaskSpec(ctx, UpdateTaskSpecRequest{
		TaskID: task.ID, Description: "CSV + TSV", FromActor: "user",
	})
	if err != nil {
		t.Fatal(err)
	}
	if amended.SpecVersion != 2 || amended.Status != TaskRunning {
		t.Fatalf("amended task = %+v", amended)
	}
	if len(activeRuns) != 1 || activeRuns[0].ID != run.ID {
		t.Fatalf("activeRuns = %+v, want [%s]", activeRuns, run.ID)
	}
	updatedRun, err := store.GetRun(ctx, run.ID)
	if err != nil || updatedRun.SpecVersion != 2 {
		t.Fatalf("expected active run spec_version bumped to 2, got %+v err=%v", updatedRun, err)
	}
	oldMsg, err := store.GetInboxMessage(ctx, inboxV1.ID)
	if err != nil || oldMsg.Status == InboxCanceled {
		t.Fatalf("non-restart spec update should not cancel inbox, got %+v err=%v", oldMsg, err)
	}

	// Explicit Restart: true resets status to TaskPending and cancels pending inbox.
	updated, activeRuns, err := store.UpdateTaskSpec(ctx, UpdateTaskSpecRequest{
		TaskID: task.ID, Description: "CSV only for now", FromActor: "user", Restart: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.SpecVersion != 3 || updated.Status != TaskPending {
		t.Fatalf("updated task = %+v", updated)
	}
	if len(activeRuns) != 1 || activeRuns[0].ID != run.ID {
		t.Fatalf("activeRuns = %+v, want [%s]", activeRuns, run.ID)
	}
	oldMsg, err = store.GetInboxMessage(ctx, inboxV1.ID)
	if err != nil || oldMsg.Status != InboxCanceled {
		t.Fatalf("old inbox should be canceled on restart, got %+v err=%v", oldMsg, err)
	}
}

func TestArtifactsMemoriesAndDecisionsLifecycle(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	ctx := context.Background()
	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Design API", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	a1, err := store.PublishArtifact(ctx, Artifact{
		ProjectID: proj.ID, TaskID: task.ID, AuthorRoleID: eng.ID,
		Kind: ArtifactDoc, Title: "API Spec", DocToken: "doc_tok_1", Summary: "v1",
	})
	if err != nil || a1.Version != 1 {
		t.Fatalf("a1 = %+v err=%v", a1, err)
	}
	a2, err := store.PublishArtifact(ctx, Artifact{
		ProjectID: proj.ID, TaskID: task.ID, AuthorRoleID: eng.ID,
		Kind: ArtifactDoc, Title: "API Spec Renamed", DocToken: "doc_tok_1", Summary: "v2",
	})
	if err != nil || a2.Version != 2 {
		t.Fatalf("a2 should bump version by doc_token, got %+v err=%v", a2, err)
	}

	m1, err := store.PutMemory(ctx, Memory{
		Scope: MemoryScopeProject, ScopeID: proj.ID, Key: "export_fmt", Content: "CSV+XLSX", SourceMsgID: "om_1",
	})
	if err != nil || m1.Version != 1 {
		t.Fatal(err)
	}
	m2, err := store.PutMemory(ctx, Memory{
		Scope: MemoryScopeProject, ScopeID: proj.ID, Key: "export_fmt", Content: "CSV only", SourceMsgID: "om_2",
	})
	if err != nil || m2.Version != 2 {
		t.Fatal(err)
	}
	activeMems, err := store.ListActiveMemories(ctx, MemoryScopeProject, proj.ID, "")
	if err != nil || len(activeMems) != 1 || activeMems[0].ID != m2.ID {
		t.Fatalf("activeMems = %+v err=%v", activeMems, err)
	}
	if err := store.RevokeMemory(ctx, "", MemoryScopeProject, proj.ID, "export_fmt"); err != nil {
		t.Fatal(err)
	}
	activeMems, err = store.ListActiveMemories(ctx, MemoryScopeProject, proj.ID, "")
	if err != nil || len(activeMems) != 0 {
		t.Fatalf("expected 0 active memories after revoke, got %+v", activeMems)
	}

	dec, err := store.CreateDecision(ctx, HumanDecision{
		ProjectID: proj.ID, TaskID: task.ID, RequestedByRoleID: eng.ID,
		Question: "Include canceled orders?", OptionsJSON: `["yes","no"]`,
	}, OutboxItem{
		GatewayID: "gw-lead", ChatID: proj.ChatID, MsgKind: OutboxKindCard, PayloadJSON: `{"title":"Decision"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := store.ClaimNextInbox(ctx, time.Now()); err != nil {
		t.Fatal(err)
	} else if claimed != nil {
		t.Fatalf("expected no claim while task is waiting_human, got %+v", claimed)
	}
	resolved, err := store.ResolveDecision(ctx, dec.ID, "no", "ou_user_1")
	if err != nil || resolved.Status != DecisionDecided {
		t.Fatalf("resolved = %+v err=%v", resolved, err)
	}
	taskAfter, err := store.GetTask(ctx, task.ID)
	if err != nil || taskAfter.Status != TaskPending {
		t.Fatalf("taskAfter = %+v err=%v", taskAfter, err)
	}
}

func TestRecoverOnStartup(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Build", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimNextInbox(ctx, now)
	if err != nil || claimed == nil {
		t.Fatalf("claim = %+v err=%v", claimed, err)
	}
	run, err := store.CreateRun(ctx, AgentRun{
		ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: 1, Status: RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	sendingOut, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: "gw-eng", ChatID: proj.ChatID, MsgKind: OutboxKindText, PayloadJSON: `{"text":"in flight"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	pendingOut, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: "gw-eng", ChatID: proj.ChatID, MsgKind: OutboxKindText, PayloadJSON: `{"text":"queued"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE outbox SET status = 'sending' WHERE id = ?`, sendingOut.ID); err != nil {
		t.Fatal(err)
	}

	rep, err := store.RecoverOnStartup(ctx, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if rep.FailedRuns != 1 || rep.RequeuedTasks != 1 || rep.RequeuedInbox != 1 || rep.FailedSendingOutbox != 1 {
		t.Fatalf("unexpected recovery report: %+v", rep)
	}

	gotRun, err := store.GetRun(ctx, run.ID)
	if err != nil || gotRun.Status != RunFailed || gotRun.ExitReason != "daemon_restarted" {
		t.Fatalf("gotRun = %+v err=%v", gotRun, err)
	}
	gotSending, err := store.GetOutboxItem(ctx, sendingOut.ID)
	if err != nil || gotSending.Status != OutboxFailed {
		t.Fatalf("sending outbox should fail without blind resend: %+v err=%v", gotSending, err)
	}
	gotPending, err := store.GetOutboxItem(ctx, pendingOut.ID)
	if err != nil || gotPending.Status != OutboxPending {
		t.Fatalf("pending outbox should stay pending: %+v err=%v", gotPending, err)
	}
	reclaimed, err := store.ClaimNextInbox(ctx, now.Add(2*time.Minute))
	if err != nil || reclaimed == nil || reclaimed.ID != claimed.ID {
		t.Fatalf("expected claimed inbox %s to be reclaimed after recovery, got %+v err=%v", claimed.ID, reclaimed, err)
	}
}

func TestDeleteRoleLifecycleAndActiveRunGuard(t *testing.T) {
	store := openTestStore(t)
	proj, leader, eng := seedTestProject(t, store)
	ctx := context.Background()

	// Missing role returns ErrNotFound.
	if err := store.DeleteRole(ctx, "no-such-role"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteRole(missing) = %v, want ErrNotFound", err)
	}

	// Active run blocks DeleteRole.
	run, err := store.CreateRun(ctx, AgentRun{
		ProjectID: proj.ID, RoleID: eng.ID, Status: RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteRole(ctx, eng.ID); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("DeleteRole(active) = %v, want ErrInvalidArgument", err)
	}
	if err := store.FinishRun(ctx, run.ID, RunDone, "", "done"); err != nil {
		t.Fatal(err)
	}

	// Idle role deletion removes role + membership and clears project leader if applicable.
	if err := store.DeleteRole(ctx, eng.ID); err != nil {
		t.Fatalf("DeleteRole(idle eng): %v", err)
	}
	if _, err := store.GetRole(ctx, eng.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected eng deleted, got err=%v", err)
	}
	if _, err := store.GetProjectMember(ctx, proj.ID, eng.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected eng membership deleted, got err=%v", err)
	}

	if err := store.DeleteRole(ctx, leader.ID); err != nil {
		t.Fatalf("DeleteRole(leader): %v", err)
	}
	gotProj, err := store.GetProject(ctx, proj.ID)
	if err != nil || gotProj.LeaderRoleID != "" {
		t.Fatalf("expected project leader cleared after leader delete, got %+v err=%v", gotProj, err)
	}
}
