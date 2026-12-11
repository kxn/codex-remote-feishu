package team

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCompletedWorktreeGCReclaimsOldTerminalTasksSafely(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	stateDir := t.TempDir()
	wsMgr := NewWorkspaceManager(stateDir)
	proj, _, eng := seedTestProject(t, store)

	// Point project workspace root at a temp dir to ensure it is never deleted.
	mainRoot := filepath.Join(stateDir, "main-repo")
	if err := os.MkdirAll(mainRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	proj.WorkspaceRoot = mainRoot
	if _, err := store.db.ExecContext(ctx, `UPDATE projects SET workspace_root = ? WHERE id = ?`, mainRoot, proj.ID); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	mkWT := func(name string) string {
		p := filepath.Join(stateDir, "team-worktrees", proj.ID, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. Old done task -> MUST be reclaimed & worktree_path cleared, preserving git_branch.
	tOldDone, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "OldDone", OwnerRoleID: eng.ID})
	wtOldDone := mkWT("task-old-done")
	_ = store.UpdateTaskWorkspace(ctx, tOldDone.ID, wtOldDone, "team/p/task-1")
	_, _ = store.UpdateTaskStatus(ctx, tOldDone.ID, TaskDone, "ok")
	_, _ = store.db.ExecContext(ctx, `UPDATE tasks SET updated_at = ? WHERE id = ?`, formatTime(now.Add(-48*time.Hour)), tOldDone.ID)

	// 2. Recent done task (< 24h) -> MUST NOT be reclaimed.
	tNewDone, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "NewDone", OwnerRoleID: eng.ID})
	wtNewDone := mkWT("task-new-done")
	_ = store.UpdateTaskWorkspace(ctx, tNewDone.ID, wtNewDone, "team/p/task-2")
	_, _ = store.UpdateTaskStatus(ctx, tNewDone.ID, TaskDone, "ok")
	_, _ = store.db.ExecContext(ctx, `UPDATE tasks SET updated_at = ? WHERE id = ?`, formatTime(now.Add(-2*time.Hour)), tNewDone.ID)

	// 3. Old failed task (reopenable!) -> MUST NOT be reclaimed.
	tOldFailed, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "OldFailed", OwnerRoleID: eng.ID})
	wtOldFailed := mkWT("task-old-failed")
	_ = store.UpdateTaskWorkspace(ctx, tOldFailed.ID, wtOldFailed, "team/p/task-3")
	_, _ = store.UpdateTaskStatus(ctx, tOldFailed.ID, TaskFailed, "needs rework")
	_, _ = store.db.ExecContext(ctx, `UPDATE tasks SET updated_at = ? WHERE id = ?`, formatTime(now.Add(-72*time.Hour)), tOldFailed.ID)

	// 4. Member persistent worktree -> MUST NOT be reclaimed even if referenced nowhere else.
	wtMember := mkWT("member-eng")
	_ = store.UpdateMemberSessionAndWorktree(ctx, proj.ID, eng.ID, "", wtMember)
	tSharedMemberWT, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "MemberWT", OwnerRoleID: eng.ID})
	_ = store.UpdateTaskWorkspace(ctx, tSharedMemberWT.ID, wtMember, "team/p/eng")
	_, _ = store.UpdateTaskStatus(ctx, tSharedMemberWT.ID, TaskDone, "ok")
	_, _ = store.db.ExecContext(ctx, `UPDATE tasks SET updated_at = ? WHERE id = ?`, formatTime(now.Add(-72*time.Hour)), tSharedMemberWT.ID)

	coord := NewCoordinator(store, nil, wsMgr, NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir:           stateDir,
		WorktreeGCAge:      24 * time.Hour,
		WorktreeGCInterval: time.Millisecond,
	})
	coord.checkCompletedWorktreeGC(ctx, now)

	if _, err := os.Stat(wtOldDone); !os.IsNotExist(err) {
		t.Fatalf("expected old done worktree deleted, stat err=%v", err)
	}
	gotOld, _ := store.GetTask(ctx, tOldDone.ID)
	if gotOld.WorktreePath != "" || gotOld.GitBranch != "team/p/task-1" {
		t.Fatalf("expected WorktreePath cleared and GitBranch preserved, got %+v", gotOld)
	}
	for _, keep := range []string{wtNewDone, wtOldFailed, wtMember, mainRoot} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("expected protected dir kept %s, err=%v", keep, err)
		}
	}
}
