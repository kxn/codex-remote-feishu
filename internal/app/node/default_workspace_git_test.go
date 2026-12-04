package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func defaultGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := defaultWorkspaceGit(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func initializeDefaultGit(t *testing.T, dir string) {
	t.Helper()
	defaultGitTest(t, dir, "init")
	defaultGitTest(t, dir, "config", "user.name", "Workspace Owner")
	defaultGitTest(t, dir, "config", "user.email", "owner@example.invalid")
	_ = os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("committed"), 0644)
	defaultGitTest(t, dir, "add", "tracked.txt")
	defaultGitTest(t, dir, "commit", "-m", "initial workspace")
	defaultGitTest(t, dir, "remote", "add", "origin", "https://example.invalid/original-project.git")
}

func TestDefaultWorkspaceGitDirectoryCopyIsIndependentAndPreservesWork(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	initializeDefaultGit(t, legacy)
	originalHEAD := defaultGitTest(t, legacy, "rev-parse", "HEAD")
	_ = os.WriteFile(filepath.Join(legacy, "tracked.txt"), []byte("uncommitted tracked edits"), 0644)
	_ = os.WriteFile(filepath.Join(legacy, "staged.txt"), []byte("staged bytes"), 0644)
	defaultGitTest(t, legacy, "add", "staged.txt")
	dir, migrated, notice, err := PrepareDefaultWorkspace(context.Background(), cfg, defaultSerialRequest("git-project", legacy), legacy)
	if err != nil || !migrated || dir == legacy {
		t.Fatalf("independent Git migration=%s %v %q %v", dir, migrated, notice, err)
	}
	assertDefaultFile(t, dir, "tracked.txt", "uncommitted tracked edits")
	assertDefaultFile(t, dir, "unfinished.txt", "unfinished role data")
	assertDefaultFile(t, dir, ".hidden/drafts/设计.md", "完整资料")
	if got := defaultGitTest(t, dir, "rev-parse", "HEAD"); got != originalHEAD {
		t.Fatalf("HEAD lost: %s", got)
	}
	if got := defaultGitTest(t, dir, "config", "user.name"); got != "Workspace Owner" {
		t.Fatalf("ordinary local config lost: %s", got)
	}
	if got := defaultGitTest(t, dir, "remote", "get-url", "origin"); got != "https://example.invalid/original-project.git" {
		t.Fatalf("original remote changed: %s", got)
	}
	if got := defaultGitTest(t, dir, "diff", "--cached", "--name-only"); got != "staged.txt" {
		t.Fatalf("staged index was not preserved: %s", got)
	}
	oldInfo, _ := os.Stat(filepath.Join(legacy, ".git", "config"))
	newInfo, _ := os.Stat(filepath.Join(dir, ".git", "config"))
	if os.SameFile(oldInfo, newInfo) {
		t.Fatal("project Git metadata is still hardlinked to the personal workspace")
	}
	defaultGitTest(t, dir, "add", "-A")
	if staged := defaultGitTest(t, dir, "diff", "--cached", "--name-only"); strings.Contains(staged, defaultWorkspaceMarker) {
		t.Fatalf("migration bookkeeping entered source delivery: %s", staged)
	}
	defaultGitTest(t, dir, "commit", "-m", "project-only changes")
	if got := defaultGitTest(t, legacy, "rev-parse", "HEAD"); got != originalHEAD {
		t.Fatalf("project commit changed original repository HEAD: %s", got)
	}
	assertDefaultFile(t, legacy, "tracked.txt", "uncommitted tracked edits")
}

func TestDefaultWorkspaceLinkedGitWorktreeBecomesIndependentRepository(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	_ = os.RemoveAll(legacy)
	origin := t.TempDir()
	initializeDefaultGit(t, origin)
	defaultGitTest(t, origin, "config", "extensions.worktreeConfig", "true")
	defaultGitTest(t, origin, "worktree", "add", "-b", "legacy-role", legacy)
	defaultGitTest(t, legacy, "config", "--worktree", "core.worktree", legacy)
	originalHEAD := defaultGitTest(t, legacy, "rev-parse", "HEAD")
	_ = os.WriteFile(filepath.Join(legacy, "tracked.txt"), []byte("old worktree local edits"), 0644)
	_ = os.WriteFile(filepath.Join(legacy, "staged.txt"), []byte("new staged object"), 0644)
	defaultGitTest(t, legacy, "add", "staged.txt")
	dir, migrated, _, err := PrepareDefaultWorkspace(context.Background(), cfg, defaultSerialRequest("linked-project", legacy), legacy)
	if err != nil || !migrated {
		t.Fatalf("linked worktree migration failed: %s %v %v", dir, migrated, err)
	}
	info, err := os.Lstat(filepath.Join(dir, ".git"))
	if err != nil || !info.IsDir() {
		t.Fatalf("copied .git must be a standalone directory, not a gitfile: %v %v", info, err)
	}
	common := defaultGitTest(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if !sameDefaultWorkspace(common, filepath.Join(dir, ".git")) {
		t.Fatalf("copied worktree still shares metadata: %s", common)
	}
	if got := defaultGitTest(t, dir, "rev-parse", "HEAD"); got != originalHEAD {
		t.Fatalf("worktree HEAD changed: %s", got)
	}
	if got := defaultGitTest(t, dir, "diff", "--cached", "--name-only"); got != "staged.txt" {
		t.Fatalf("worktree index not copied: %s", got)
	}
	assertDefaultFile(t, dir, "tracked.txt", "old worktree local edits")
	defaultGitTest(t, dir, "commit", "-m", "independent staged change")
	if got := defaultGitTest(t, legacy, "rev-parse", "HEAD"); got != originalHEAD {
		t.Fatalf("new project changed linked source branch: %s", got)
	}
	if got := defaultGitTest(t, legacy, "config", "--worktree", "--get", "core.worktree"); got != legacy {
		t.Fatalf("source worktree config was modified: %s", got)
	}
	if got := defaultGitTest(t, dir, "remote", "get-url", "origin"); got != "https://example.invalid/original-project.git" {
		t.Fatalf("source remote lost: %s", got)
	}
}

func TestDefaultWorkspaceGitAlternatesAreMaterializedLocally(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	_ = os.RemoveAll(legacy)
	origin := t.TempDir()
	initializeDefaultGit(t, origin)
	defaultGitTest(t, origin, "clone", "--shared", origin, legacy)
	originalHEAD := defaultGitTest(t, legacy, "rev-parse", "HEAD")
	dir, migrated, _, err := PrepareDefaultWorkspace(context.Background(), cfg, defaultSerialRequest("shared-project", legacy), legacy)
	if err != nil || !migrated {
		t.Fatalf("alternate object store migration: %s %v %v", dir, migrated, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "objects", "info", "alternates")); !os.IsNotExist(err) {
		t.Fatalf("new Git database still depends on old object store: %v", err)
	}
	oldObjects := filepath.Join(origin, ".git", "objects")
	heldObjects := oldObjects + "-held"
	if err := os.Rename(oldObjects, heldObjects); err != nil {
		t.Fatal(err)
	}
	defer os.Rename(heldObjects, oldObjects)
	if got := defaultGitTest(t, dir, "log", "-1", "--format=%H"); got != originalHEAD {
		t.Fatalf("new database cannot read its own history: %s", got)
	}
}

func TestDefaultWorkspaceNestedGitFilesDoNotKeepSharedSubmoduleMetadata(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	initializeDefaultGit(t, legacy)
	submodule := t.TempDir()
	initializeDefaultGit(t, submodule)
	defaultGitTest(t, legacy, "-c", "protocol.file.allow=always", "submodule", "add", submodule, "dependency")
	defaultGitTest(t, legacy, "commit", "-am", "add local dependency")
	_ = os.WriteFile(filepath.Join(legacy, "dependency", "tracked.txt"), []byte("uncommitted dependency work"), 0644)
	dir, migrated, notice, err := PrepareDefaultWorkspace(context.Background(), cfg, defaultSerialRequest("with-submodule", legacy), legacy)
	if err != nil || !migrated {
		t.Fatalf("submodule migration failed: %s %v notice=%q err=%v", dir, migrated, notice, err)
	}
	info, err := os.Lstat(filepath.Join(dir, "dependency", ".git"))
	if err != nil || !info.IsDir() {
		t.Fatalf("nested gitfile kept old shared metadata: %v %v", info, err)
	}
	assertDefaultFile(t, dir, "dependency/tracked.txt", "uncommitted dependency work")
	oldHEAD := defaultGitTest(t, filepath.Join(legacy, "dependency"), "rev-parse", "HEAD")
	defaultGitTest(t, filepath.Join(dir, "dependency"), "-c", "user.name=Workspace Owner", "-c", "user.email=owner@example.invalid", "commit", "-am", "new project dependency work")
	if actual := defaultGitTest(t, filepath.Join(legacy, "dependency"), "rev-parse", "HEAD"); actual != oldHEAD {
		t.Fatalf("new project dependency commit changed the retained source: %s", actual)
	}
}
