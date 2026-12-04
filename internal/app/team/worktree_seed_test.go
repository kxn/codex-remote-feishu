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
