package issueworkflow

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestGitCLITrackedDirtyFilesPreservesChineseFilenameOnLine1(t *testing.T) {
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

	cnFile := filepath.Join(repo, "需求评审.txt")
	if err := os.WriteFile(cnFile, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "需求评审.txt")
	run("commit", "-m", "init")
	if err := os.WriteFile(cnFile, []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dirty, err := NewGitCLI(repo).TrackedDirtyFiles(context.Background())
	if err != nil {
		t.Fatalf("TrackedDirtyFiles: %v", err)
	}
	if !slices.Contains(dirty, "需求评审.txt") {
		t.Fatalf("TrackedDirtyFiles = %#v, want [需求评审.txt]", dirty)
	}
}
