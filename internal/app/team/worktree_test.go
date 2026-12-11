package team

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	ctx := context.Background()
	for _, args := range [][]string{
		{"init"},
		{"config", "user.name", "team-test"},
		{"config", "user.email", "team-test@example.invalid"},
	} {
		if _, stderr, err := runGit(ctx, repo, args...); err != nil {
			t.Fatalf("git %v: %s (%v)", args, stderr, err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# Portal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runGit(ctx, repo, "add", "README.md"); err != nil {
		t.Fatalf("git add: %s (%v)", stderr, err)
	}
	if _, stderr, err := runGit(ctx, repo, "commit", "-m", "initial commit"); err != nil {
		t.Fatalf("git commit: %s (%v)", stderr, err)
	}
	return repo
}

func TestWorkspaceManagerNonCodeProject(t *testing.T) {
	mgr := NewWorkspaceManager(t.TempDir())
	ws, err := mgr.EnsureMemberWorkspace(context.Background(), Project{ID: "proj-research"}, "analyst")
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(ws); err != nil || !info.IsDir() {
		t.Fatalf("expected dir at %q, stat=(%v,%v)", ws, info, err)
	}
}

func TestWorkspaceManagerGitWorktreeIsolationAndReuse(t *testing.T) {
	repo := initTempGitRepo(t)
	stateDir := t.TempDir()
	mgr := NewWorkspaceManager(stateDir)
	ctx := context.Background()
	proj := Project{ID: "proj-1", WorkspaceRoot: repo}

	engWT, err := mgr.EnsureMemberWorkspace(ctx, proj, "engineer")
	if err != nil {
		t.Fatal(err)
	}
	testWT, err := mgr.EnsureMemberWorkspace(ctx, proj, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if engWT == testWT || engWT == repo || testWT == repo {
		t.Fatalf("expected distinct isolated worktrees: repo=%s eng=%s test=%s", repo, engWT, testWT)
	}

	engWTAgain, err := mgr.EnsureMemberWorkspace(ctx, proj, "engineer")
	if err != nil || engWTAgain != engWT {
		t.Fatalf("idempotent reuse failed: %q vs %q err=%v", engWTAgain, engWT, err)
	}

	if err := os.WriteFile(filepath.Join(engWT, "feature.go"), []byte("package feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(testWT, "feature.go")); !os.IsNotExist(err) {
		t.Fatalf("engineer edit leaked into tester worktree")
	}
	if _, err := os.Stat(filepath.Join(repo, "feature.go")); !os.IsNotExist(err) {
		t.Fatalf("engineer edit leaked into main repo")
	}

	if err := mgr.RemoveMemberWorktree(ctx, proj, engWT); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(engWT); !os.IsNotExist(err) {
		t.Fatalf("expected removed worktree dir %s to be gone", engWT)
	}
	if _, err := os.Stat(filepath.Join(repo, "README.md")); err != nil {
		t.Fatalf("main repo must remain intact: %v", err)
	}
}

func TestTaskWorktreeRespectsExplicitBaseRef(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	stateDir := t.TempDir()
	mgr := NewWorkspaceManager(stateDir)
	proj := Project{ID: "proj_base", Name: "BaseProj", WorkspaceRoot: repo}

	// Simulate task #1 producing a feature commit on its branch (not yet merged into master).
	t1 := Task{ID: "task_1", TaskNumber: 1, ProjectID: proj.ID, GitBranch: "team/proj_base/task-1"}
	wt1, _, err := mgr.EnsureTaskWorkspace(ctx, proj, t1)
	if err != nil {
		t.Fatalf("EnsureTaskWorkspace task1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt1, "feature.txt"), []byte("from-task-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runGit(ctx, wt1, "add", "feature.txt"); err != nil {
		t.Fatalf("git add: %s (%v)", stderr, err)
	}
	if _, stderr, err := runGit(ctx, wt1, "commit", "-m", "feat: task 1 change"); err != nil {
		t.Fatalf("git commit: %s (%v)", stderr, err)
	}

	// Follow-up task #2 with BaseRef referencing task #1's branch must inherit feature.txt.
	t2 := Task{ID: "task_2", TaskNumber: 2, ProjectID: proj.ID, BaseRef: t1.GitBranch}
	wt2, _, err := mgr.EnsureTaskWorkspace(ctx, proj, t2)
	if err != nil {
		t.Fatalf("EnsureTaskWorkspace task2 with BaseRef: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(wt2, "feature.txt"))
	if err != nil || string(got) != "from-task-1\n" {
		t.Fatalf("expected task2 worktree to start from task1 branch, got %q err=%v", string(got), err)
	}
}
