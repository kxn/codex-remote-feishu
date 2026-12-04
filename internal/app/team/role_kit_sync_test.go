package team

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeKitTestFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestRoleKitSyncPropagatesExecutableModeWithoutBlockingLocalEdits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose POSIX execute bits")
	}
	home := t.TempDir()
	items := []RoleKitSyncItem{{RelPath: "bin/tool", Content: []byte("#!/bin/sh\necho ok\n"), Mode: 0o644}}
	if err := MaterializeRoleKit(home, items); err != nil {
		t.Fatal(err)
	}
	items[0].Mode = 0o755
	if err := MaterializeRoleKit(home, items); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(home, "bin", "tool"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("chmod-only source update was lost: %v", info.Mode())
	}
}

func TestRoleKitPartialSyncPreservesUsableDependencies(t *testing.T) {
	home := t.TempDir()
	items := []RoleKitSyncItem{{RelPath: "tools/native.bin", Content: []byte("installed dependency")}}
	if err := MaterializeRoleKit(home, items); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileRoleKit(home, nil, true, []string{"dependency needs installation on this node"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "tools", "native.bin")); err != nil {
		t.Fatalf("partial snapshot deleted usable dependency: %v", err)
	}
	if len(ReadRoleKitSyncWarnings(home)) != 1 {
		t.Fatal("dependency recovery guidance missing")
	}
}

func TestRoleKitPathEntriesIncludeWindowsVirtualEnvironment(t *testing.T) {
	home := t.TempDir()
	for _, dir := range []string{"venv/Scripts", ".venv/Scripts"} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(dir)), 0755); err != nil {
			t.Fatal(err)
		}
	}
	paths := RoleKitPathEntries(home)
	if len(paths) != 3 || paths[1] != filepath.Join(home, "venv", "Scripts") || paths[2] != filepath.Join(home, ".venv", "Scripts") {
		t.Fatalf("Windows venv paths missing: %v", paths)
	}
}

func TestRoleKitSyncDependenciesDeletionAndNodeOwnedAssets(t *testing.T) {
	hub, edge := t.TempDir(), t.TempDir()
	writeKitTestFile(t, hub, "skills/demo/SKILL.md", "demo skill")
	writeKitTestFile(t, hub, "bin/demo", "python $CODEX_REMOTE_ROLE_HOME/tools/demo.py")
	writeKitTestFile(t, hub, "tools/demo.py", "print(42)")
	writeKitTestFile(t, hub, "bin/teamctl", "host-specific generated launcher")
	items, err := CollectRoleKitSyncManifest(hub)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("expected skill, launcher and dependency, got %d items", len(items))
	}
	if err := MaterializeRoleKit(edge, items); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(edge, "tools", "demo.py")); err != nil || string(body) != "print(42)" {
		t.Fatalf("missing dependency: %s, %v", body, err)
	}
	writeKitTestFile(t, edge, "skills/native/SKILL.md", "installed in role DM")
	if err := os.RemoveAll(filepath.Join(hub, "skills", "demo")); err != nil {
		t.Fatal(err)
	}
	items, err = CollectRoleKitSyncManifest(hub)
	if err != nil {
		t.Fatal(err)
	}
	if err := MaterializeRoleKit(edge, items); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(edge, "skills", "demo", "SKILL.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted skill survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(edge, "skills", "native", "SKILL.md")); err != nil {
		t.Fatalf("node-installed skill was lost: %v", err)
	}
}

func TestRoleKitSyncProtectsNodeEditsAndReportsConflicts(t *testing.T) {
	home := t.TempDir()
	items := []RoleKitSyncItem{{RelPath: "tools/demo.py", Content: []byte("v1")}}
	if err := MaterializeRoleKit(home, items); err != nil {
		t.Fatal(err)
	}
	writeKitTestFile(t, home, "tools/demo.py", "node edit")
	if err := MaterializeRoleKit(home, items); err != nil {
		t.Fatal(err)
	}
	items[0].Content = []byte("hub v2")
	if err := MaterializeRoleKit(home, items); err != nil {
		t.Fatalf("valid work must continue using the current toolkit: %v", err)
	}
	if len(ReadRoleKitSyncWarnings(home)) == 0 {
		t.Fatal("conflict must be visible to the role")
	}
	if body, err := os.ReadFile(filepath.Join(home, roleKitPendingDir, "tools", "demo.py")); err != nil || string(body) != "hub v2" {
		t.Fatalf("incoming source missing: %s, %v", body, err)
	}
	if err := MaterializeRoleKit(home, nil); err != nil {
		t.Fatalf("local edits must remain usable after source deletion: %v", err)
	}
	if body, _ := os.ReadFile(filepath.Join(home, "tools", "demo.py")); string(body) != "node edit" {
		t.Fatalf("node edit lost: %s", body)
	}
}

func TestRoleKitSyncValidatesBeforeWriting(t *testing.T) {
	home := t.TempDir()
	items := []RoleKitSyncItem{{RelPath: "bin/valid", Content: []byte("valid")}, {RelPath: "tools/../../escape", Content: []byte("escape")}}
	if err := MaterializeRoleKit(home, items); err == nil {
		t.Fatal("expected invalid path")
	}
	if _, err := os.Stat(filepath.Join(home, "bin", "valid")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid manifest was partially applied")
	}
}
