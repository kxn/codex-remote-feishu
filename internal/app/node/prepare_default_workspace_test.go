package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestPrepareDefaultProjectMigrationAndSerialTasksKeepWork(t *testing.T) {
	cfg := NodeConfig{NodeID: "edge", StateDir: t.TempDir(), WorkspaceRootDir: t.TempDir()}
	legacy := filepath.Join(cfg.StateDir, "roles", "dev", "workspace")
	if err := os.MkdirAll(legacy, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "old.txt"), []byte("all old content"), 0644); err != nil {
		t.Fatal(err)
	}
	isolated := false
	req := team.PrepareRunRequest{RunID: "migrate", ProjectID: "existing", RoleID: "dev", Backend: "codex", ProjectWorkspace: true, PreviousWorktreePath: legacy, PreviousSessionID: "old-cwd-session", PreviousSessionNode: cfg.NodeID, TaskID: "one", TaskIsolated: &isolated}
	first, err := PrepareRunContext(context.Background(), cfg, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.WorkDir == legacy || first.EffectiveSessionID != "" || !strings.Contains(first.WorkspaceNotice, "完整复制") {
		t.Fatalf("migration did not preserve copy/reset cwd context: %+v", first)
	}
	if err := os.WriteFile(filepath.Join(first.WorkDir, "old.txt"), []byte("project edit"), 0644); err != nil {
		t.Fatal(err)
	}
	req.RunID, req.TaskID, req.PreviousWorktreePath, req.PreviousSessionID = "next-task", "two", first.WorkDir, "current-session"
	second, err := PrepareRunContext(context.Background(), cfg, req)
	if err != nil || second.WorkDir != first.WorkDir || second.EffectiveSessionID != "current-session" {
		t.Fatalf("serial task changed workspace/session: %+v %v", second, err)
	}
	for path, want := range map[string]string{filepath.Join(legacy, "old.txt"): "all old content", filepath.Join(second.WorkDir, "old.txt"): "project edit"} {
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != want {
			t.Fatalf("%s=%q %v", path, raw, err)
		}
	}
	// Another existing project receives its own full legacy copy. A genuinely
	// new project must start empty instead of inheriting unrelated projects.
	for _, existing := range []bool{true, false} {
		req.ProjectID, req.RunID, req.PreviousSessionID = "other-existing", "other-run", ""
		req.PreviousWorktreePath = legacy
		if !existing {
			req.ProjectID, req.RunID, req.PreviousWorktreePath = "brand-new", "new-run", ""
		}
		other, err := PrepareRunContext(context.Background(), cfg, req)
		if err != nil || other.WorkDir == first.WorkDir || other.WorkDir == legacy {
			t.Fatalf("project isolation: %+v %v", other, err)
		}
		raw, readErr := os.ReadFile(filepath.Join(other.WorkDir, "old.txt"))
		if existing && (readErr != nil || string(raw) != "all old content") {
			t.Fatalf("old project lost data: %q %v", raw, readErr)
		}
		if !existing && !os.IsNotExist(readErr) {
			t.Fatalf("new project inherited other project data: %q %v", raw, readErr)
		}
	}
	req.Mode, req.ProjectWorkspace, req.RunID = "dm", false, "personal-dm"
	dm, err := PrepareRunContext(context.Background(), cfg, req)
	if err != nil || dm.WorkDir != legacy {
		t.Fatalf("DM personal workspace changed: %+v %v", dm, err)
	}
}
