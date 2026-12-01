package daemon

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestSameWorktreeDirDetectsDeletedAndRecreatedInode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "role-wt")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	info := statOptionalDir(dir)
	if info == nil {
		t.Fatal("expected non-nil FileInfo for existing directory")
	}
	if !sameWorktreeDir(dir, info, dir) {
		t.Fatal("expected sameWorktreeDir=true for unchanged directory")
	}
	if sameWorktreeDir(dir, info, dir+"-other") {
		t.Fatal("expected sameWorktreeDir=false for mismatched path")
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if sameWorktreeDir(dir, info, dir) {
		t.Fatal("expected sameWorktreeDir=false when directory was removed")
	}

	// Recreate directory at the exact same path -> different inode!
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if sameWorktreeDir(dir, info, dir) {
		t.Fatal("expected sameWorktreeDir=false when directory was recreated with a new inode")
	}
	if statOptionalDir(filepath.Join(dir, "missing")) != nil {
		t.Fatal("expected nil FileInfo for missing dir")
	}
}

func TestDaemonLogWriterAvoidsDuplicateWriteWhenStderrMatchesLogFile(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "daemon.log")
	f1, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f1.Close()

	f2, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()

	w := daemonLogWriter(f1, f2)
	if _, err := io.WriteString(w, "hello\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello\n" {
		t.Fatalf("expected single log write when stderr and logFile point to same file, got %q", string(data))
	}
}
