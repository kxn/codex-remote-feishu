package team

import (
	"context"
	"testing"
	"time"
)

func TestRoleRebindClearsMemberAndTaskSessionsAtomically(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, _, role := seedTestProject(t, store)
	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "implementation", OwnerRoleID: role.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateMemberSessionAndWorktree(ctx, proj.ID, role.ID, "old-codex-session", ""); err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateTaskSession(ctx, task.ID, "old-task-session"); err != nil {
		t.Fatal(err)
	}
	role.Backend = "claude"
	if _, err = store.UpsertRole(ctx, role); err != nil {
		t.Fatal(err)
	}
	member, err := store.GetProjectMember(ctx, proj.ID, role.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, err = store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if member.NativeSessionID != "" || task.NativeSessionID != "" {
		t.Fatal("backend changed but old native sessions survived")
	}
	if err = store.UpdateTaskSession(ctx, task.ID, "claude-session"); err != nil {
		t.Fatal(err)
	}
	if _, err = store.DB().Exec(`CREATE TRIGGER reject_session_clear BEFORE UPDATE OF native_session_id ON tasks BEGIN SELECT RAISE(ABORT, 'test cleanup failure'); END`); err != nil {
		t.Fatal(err)
	}
	role.Backend = "opencode"
	if _, err = store.UpsertRole(ctx, role); err == nil {
		t.Fatal("role update must fail if invalidation fails")
	}
	saved, err := store.GetRole(ctx, role.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Backend != "claude" {
		t.Fatalf("partial role update escaped transaction: %s", saved.Backend)
	}
}

func TestLateRunCompletionCannotRestoreSessionAfterRoleRebind(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	project, _, role := seedTestProject(t, store)
	run := AgentRun{ProjectID: project.ID, RoleID: role.ID, NodeID: LocalNodeID}
	role.Backend = "claude"
	if _, err := store.UpsertRole(ctx, role); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordCompletedRunSession(ctx, run, "codex", false, "late-old-session", time.Now(), ProjectWorkspaceIdentity(project)); err != nil {
		t.Fatal(err)
	}
	member, err := store.GetProjectMember(ctx, project.ID, role.ID)
	if err != nil {
		t.Fatal(err)
	}
	if member.NativeSessionID != "" {
		t.Fatalf("late old backend completion restored session: %s", member.NativeSessionID)
	}
	if err := store.RecordCompletedRunSession(ctx, run, "claude", false, "current-session", time.Now(), ProjectWorkspaceIdentity(project)); err != nil {
		t.Fatal(err)
	}
	member, err = store.GetProjectMember(ctx, project.ID, role.ID)
	if err != nil {
		t.Fatal(err)
	}
	if member.NativeSessionID != "current-session" {
		t.Fatalf("valid current completion lost: %s", member.NativeSessionID)
	}
	role.NodeID = "edge-moved"
	if _, err := store.UpsertRole(ctx, role); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordCompletedRunSession(ctx, run, "claude", false, "late-old-node", time.Now(), ProjectWorkspaceIdentity(project)); err != nil {
		t.Fatal(err)
	}
	member, err = store.GetProjectMember(ctx, project.ID, role.ID)
	if err != nil {
		t.Fatal(err)
	}
	if member.NativeSessionID != "" {
		t.Fatalf("late old node restored session: %s", member.NativeSessionID)
	}
}

func TestRemoteIsolatedTaskResumesUsingItsOwnSessionNode(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	project, _, role := seedTestProject(t, store)
	role.NodeID = "task-edge"
	role.MaxConcurrency = 2
	if _, err := store.UpsertRole(ctx, role); err != nil {
		t.Fatal(err)
	}
	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: project.ID, Title: "continue implementation", OwnerRoleID: role.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateTaskSessionOnNode(ctx, task.ID, "task-edge-session", role.NodeID); err != nil {
		t.Fatal(err)
	}
	runtime := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), runtime, CoordinatorConfig{StateDir: t.TempDir()})
	coord.SetNodeOnlineChecker(func(string) bool { return true })
	t.Cleanup(func() { coord.StopAllActiveRuns(context.Background(), "test_finished") })
	n, err := coord.DispatchOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("resume dispatch: n=%d err=%v", n, err)
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if len(runtime.launches) != 1 {
		t.Fatalf("launches: %d", len(runtime.launches))
	}
	request := runtime.launches[0]
	if request.SessionID != "task-edge-session" || request.PreviousSessionNode != role.NodeID {
		t.Fatalf("valid task session would be reset as cross-node: session=%q source=%q", request.SessionID, request.PreviousSessionNode)
	}
}

func TestWorkspaceRebindClearsOldSessionButSeedRefreshKeepsContext(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	project, _, role := seedTestProject(t, store)
	binding := ProjectWorkspaceBinding{WorkspaceRoot: "source-a", PrimaryWorkspaceNodeID: "source-edge", WorkspaceKind: "non_git", SeedObjectID: "seed-a"}
	if _, err := store.UpsertNode(ctx, NodeRecord{ID: "source-edge", Status: NodeOnline}); err != nil {
		t.Fatal(err)
	}
	var err error
	project, err = store.UpdateProjectWorkspaceBinding(ctx, project.ID, binding)
	if err != nil {
		t.Fatal(err)
	}
	identity := ProjectWorkspaceIdentity(project)
	if err = store.UpdateMemberSessionAndWorktree(ctx, project.ID, role.ID, "source-a-session", ""); err != nil {
		t.Fatal(err)
	}
	binding.SeedObjectID = "seed-a-v2"
	if _, err = store.UpdateProjectWorkspaceBinding(ctx, project.ID, binding); err != nil {
		t.Fatal(err)
	}
	member, err := store.GetProjectMember(ctx, project.ID, role.ID)
	if err != nil {
		t.Fatal(err)
	}
	if member.NativeSessionID != "source-a-session" {
		t.Fatal("ordinary source refresh should preserve conversation context")
	}
	binding.WorkspaceRoot = "source-b"
	binding.SeedObjectID = "seed-b"
	if _, err = store.UpdateProjectWorkspaceBinding(ctx, project.ID, binding); err != nil {
		t.Fatal(err)
	}
	if err = store.RecordCompletedRunSession(ctx, AgentRun{ProjectID: project.ID, RoleID: role.ID, NodeID: LocalNodeID}, role.Backend, false, "late-source-a", time.Now(), identity); err != nil {
		t.Fatal(err)
	}
	member, err = store.GetProjectMember(ctx, project.ID, role.ID)
	if err != nil {
		t.Fatal(err)
	}
	if member.NativeSessionID != "" {
		t.Fatalf("old source session leaked into newly bound source: %s", member.NativeSessionID)
	}
}
