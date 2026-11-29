package gitmeta

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestProbeWorkspacePreservesChinesePorcelainLine1Filename(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("config", "core.quotepath", "true")

	cnFile := filepath.Join(repo, "需求文档.txt")
	if err := os.WriteFile(cnFile, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "需求文档.txt")
	run("commit", "-m", "init")
	// Modify worktree file so `git status --porcelain` emits leading-space `" M 需求文档.txt"` on line 1.
	if err := os.WriteFile(cnFile, []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	info, err := InspectWorkspace(repo, InspectOptions{IncludeStatus: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("InspectWorkspace: %v", err)
	}
	if !slices.Contains(info.Status.Files, "需求文档.txt") {
		t.Fatalf("Status.Files = %#v, want 需求文档.txt (without quotepath octal escape or leading-char crop)", info.Status.Files)
	}
}
