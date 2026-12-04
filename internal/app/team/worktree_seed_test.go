package team

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func writeWorkspaceSeedArchive(t *testing.T, path string, files map[string]string) error {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for rel, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: rel, Mode: 0644, Size: int64(len(body))}); err != nil {
			return err
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return f.Close()
}

func TestLocalAndRemoteNonGitRolesShareSnapshotIsolationContract(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "input.txt"), []byte("source"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, nodeID := range []string{LocalNodeID, "remote-source"} {
		t.Run(nodeID, func(t *testing.T) {
			manager := NewWorkspaceManager(t.TempDir())
			manager.SetSeedLoader(func(_ context.Context, _, path string) error {
				return writeWorkspaceSeedArchive(t, path, map[string]string{"input.txt": "source"})
			})
			project := Project{ID: "snapshot-project", WorkspaceRoot: source, PrimaryWorkspaceNodeID: nodeID, SeedObjectID: "source-snapshot"}
			a, err := manager.EnsureMemberWorkspace(ctx, project, "role-a")
			if err != nil {
				t.Fatal(err)
			}
			b, err := manager.EnsureMemberWorkspace(ctx, project, "role-b")
			if err != nil {
				t.Fatal(err)
			}
			if a == b || a == source || b == source {
				t.Fatalf("roles share the source or each other's workspace: %q %q", a, b)
			}
			if err = os.WriteFile(filepath.Join(a, "input.txt"), []byte("role-a edit"), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err = manager.EnsureMemberWorkspace(ctx, project, "role-a"); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct{ dir, want string }{{a, "role-a edit"}, {b, "source"}, {source, "source"}} {
				body, err := os.ReadFile(filepath.Join(tc.dir, "input.txt"))
				if err != nil || string(body) != tc.want {
					t.Fatalf("role edits leaked or were lost: %s %q %v", tc.dir, body, err)
				}
			}
			one, _, err := manager.EnsureTaskWorkspace(ctx, project, Task{ID: "task-a", TaskNumber: 1})
			if err != nil {
				t.Fatal(err)
			}
			two, _, err := manager.EnsureTaskWorkspace(ctx, project, Task{ID: "task-b", TaskNumber: 2})
			if err != nil {
				t.Fatal(err)
			}
			if one == two || one == source || two == source {
				t.Fatal("concurrent non-Git tasks must have independent snapshots")
			}
		})
	}
}

func TestRemoteNonGitSeedMaterializedForHubMembersAndTasks(t *testing.T) {
	mgr := NewWorkspaceManager(t.TempDir())
	ctx := context.Background()
	mgr.SetSeedLoader(func(_ context.Context, id, path string) error {
		if id != "source-snapshot" {
			return fmt.Errorf("unexpected seed %s", id)
		}
		return writeWorkspaceSeedArchive(t, path, map[string]string{"brief.md": "remote source", "assets/style.css": "body {}"})
	})
	project := Project{ID: "remote-project", WorkspaceRoot: `D:\research`, PrimaryWorkspaceNodeID: "windows", SeedObjectID: "source-snapshot"}
	member, err := mgr.EnsureMemberWorkspace(ctx, project, "leader")
	if err != nil {
		t.Fatal(err)
	}
	task, _, err := mgr.EnsureTaskWorkspace(ctx, project, Task{ID: "task", TaskNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	if member == task {
		t.Fatal("member and task workspace shared")
	}
	for _, dir := range []string{member, task} {
		raw, err := os.ReadFile(filepath.Join(dir, "brief.md"))
		if err != nil || string(raw) != "remote source" {
			t.Fatalf("Hub seed contents=%q err=%v", raw, err)
		}
	}
}
