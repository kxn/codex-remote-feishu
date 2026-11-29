package team

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureWindowsTeamctlBinaryReplacesLegacyCmdAndHardlinks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	binDir := filepath.Join(dir, "team-bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyCmd := filepath.Join(binDir, "teamctl.cmd")
	if err := os.WriteFile(legacyCmd, []byte("@echo off\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "codex-remote.exe")
	if err := os.WriteFile(src, []byte("MZ-v1"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := ensureWindowsTeamctlBinary(binDir, src); err != nil {
		t.Fatalf("ensureWindowsTeamctlBinary: %v", err)
	}
	if _, err := os.Stat(legacyCmd); !os.IsNotExist(err) {
		t.Fatalf("expected legacy teamctl.cmd to be removed, stat err=%v", err)
	}
	target := filepath.Join(binDir, "teamctl.exe")
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read teamctl.exe: %v", err)
	}
	if string(got) != "MZ-v1" {
		t.Fatalf("teamctl.exe content = %q, want MZ-v1", string(got))
	}

	// Replace source with new file (distinct inode) and confirm update propagates.
	src2 := filepath.Join(dir, "codex-remote-v2.exe")
	if err := os.WriteFile(src2, []byte("MZ-v2-longer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensureWindowsTeamctlBinary(binDir, src2); err != nil {
		t.Fatalf("ensureWindowsTeamctlBinary update: %v", err)
	}
	got2, err := os.ReadFile(target)
	if err != nil || string(got2) != "MZ-v2-longer" {
		t.Fatalf("updated teamctl.exe = %q, err=%v", string(got2), err)
	}
}
