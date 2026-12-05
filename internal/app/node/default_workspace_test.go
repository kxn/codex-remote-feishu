package node

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func defaultWorkspaceFixture(t *testing.T) (NodeConfig, string) {
	t.Helper()
	root, err := os.MkdirTemp("", "node-ws-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	cfg := NodeConfig{StateDir: filepath.Join(root, "state"), WorkspaceRootDir: filepath.Join(root, "projects")}.Normalized("")
	legacy := filepath.Join(cfg.StateDir, "roles", "dev", "workspace")
	if err := os.MkdirAll(filepath.Join(legacy, ".hidden", "drafts"), 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(legacy, "unfinished.txt"), []byte("unfinished role data"), 0644)
	_ = os.WriteFile(filepath.Join(legacy, ".hidden", "drafts", "设计.md"), []byte("完整资料"), 0644)
	_ = os.MkdirAll(filepath.Join(cfg.StateDir, "roles", "dev", "codex-home"), 0700)
	_ = os.WriteFile(filepath.Join(cfg.StateDir, "roles", "dev", "codex-home", "auth.json"), []byte("host credentials outside workspace"), 0600)
	return cfg, legacy
}

func defaultSerialRequest(project, legacy string) team.PrepareRunRequest {
	no := false
	return team.PrepareRunRequest{ProjectID: project, RoleID: "dev", Mode: "team", ProjectWorkspace: true, TaskIsolated: &no, PreviousWorktreePath: legacy}
}

func assertDefaultFile(t *testing.T, root, path, want string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, path))
	if err != nil || string(raw) != want {
		t.Fatalf("%s in %s=%q err=%v want=%q", path, root, raw, err, want)
	}
}

func TestDefaultWorkspaceMigratesKnownProjectsOnceAndKeepsOriginal(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	ctx := context.Background()
	var dirs []string
	for _, project := range []string{"project-a", "project-b"} {
		dir, migrated, notice, err := PrepareDefaultWorkspace(ctx, cfg, defaultSerialRequest(project, legacy), legacy)
		if err != nil || !migrated || dir == legacy || notice == "" {
			t.Fatalf("migration=%s %v %q err=%v", dir, migrated, notice, err)
		}
		dirs = append(dirs, dir)
		assertDefaultFile(t, dir, "unfinished.txt", "unfinished role data")
		assertDefaultFile(t, dir, ".hidden/drafts/设计.md", "完整资料")
		if _, err := os.Stat(filepath.Join(dir, "codex-home", "auth.json")); !os.IsNotExist(err) {
			t.Fatalf("role home credentials crossed into workspace: %v", err)
		}
	}
	if dirs[0] == dirs[1] {
		t.Fatal("projects still share a default workspace")
	}
	_ = os.WriteFile(filepath.Join(dirs[0], "unfinished.txt"), []byte("project A edits"), 0644)
	_ = os.WriteFile(filepath.Join(legacy, "unfinished.txt"), []byte("later personal work"), 0644)
	resumed, migrated, _, err := PrepareDefaultWorkspace(ctx, cfg, defaultSerialRequest("project-a", legacy), legacy)
	if err != nil || migrated || resumed != dirs[0] {
		t.Fatalf("repeated migration=%s %v %v", resumed, migrated, err)
	}
	assertDefaultFile(t, dirs[0], "unfinished.txt", "project A edits")
	assertDefaultFile(t, dirs[1], "unfinished.txt", "unfinished role data")
	assertDefaultFile(t, legacy, "unfinished.txt", "later personal work")
}

func TestDefaultWorkspaceNewProjectDoesNotImportOtherProjectData(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	req := defaultSerialRequest("brand-new", "")
	dir, migrated, _, err := PrepareDefaultWorkspace(context.Background(), cfg, req, legacy)
	if err != nil || migrated || dir == legacy {
		t.Fatalf("new project=%s %v err=%v", dir, migrated, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "unfinished.txt")); !os.IsNotExist(err) {
		t.Fatalf("new project inherited another project's global legacy files: %v", err)
	}
	assertDefaultFile(t, legacy, "unfinished.txt", "unfinished role data")
}

func TestDefaultWorkspaceTasksForkStableProjectBase(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	ctx := context.Background()
	req := defaultSerialRequest("project", legacy)
	yes := true
	req.TaskIsolated = &yes
	req.TaskID = "task-one"
	first, migrated, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil || !migrated {
		t.Fatalf("first task: %v %v", migrated, err)
	}
	_ = os.WriteFile(filepath.Join(first, "unfinished.txt"), []byte("task one private edits"), 0644)
	_ = os.WriteFile(filepath.Join(first, "task-one-only.txt"), []byte("private output"), 0644)
	_ = os.WriteFile(filepath.Join(legacy, "unfinished.txt"), []byte("unrelated later personal task"), 0644)
	req.TaskID = "task-two"
	req.PreviousWorktreePath = first
	second, migrated, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil || migrated || first == second {
		t.Fatalf("second task=%s migrated=%v err=%v", second, migrated, err)
	}
	assertDefaultFile(t, second, "unfinished.txt", "unfinished role data")
	if _, err := os.Stat(filepath.Join(second, "task-one-only.txt")); !os.IsNotExist(err) {
		t.Fatalf("task implicitly inherited another task's private output: %v", err)
	}
	assertDefaultFile(t, first, "unfinished.txt", "task one private edits")
	resumed, _, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil || resumed != second {
		t.Fatalf("task resume=%s %v", resumed, err)
	}
}

func TestDefaultWorkspaceDMAndOldHubKeepPersonalContract(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	for _, req := range []team.PrepareRunRequest{{ProjectID: "old-hub", RoleID: "dev", Mode: "team"}, {ProjectID: "dm", RoleID: "dev", Mode: "dm", ProjectWorkspace: true}} {
		dir, migrated, notice, err := PrepareDefaultWorkspace(context.Background(), cfg, req, legacy)
		if err != nil || migrated || notice != "" || dir != legacy {
			t.Fatalf("compat contract: %s %v %q %v", dir, migrated, notice, err)
		}
	}
}

func TestDefaultWorkspaceIsolationFlagControlsTaskScope(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	ctx := context.Background()
	req := defaultSerialRequest("serial", legacy)
	req.TaskID = "one"
	first, _, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil {
		t.Fatal(err)
	}
	req.TaskID = "two"
	second, _, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil || first != second {
		t.Fatalf("serial role changed workspaces across tasks: %s %s %v", first, second, err)
	}
	req.ProjectID = "legacy-isolation"
	req.TaskIsolated = nil
	req.TaskID = "one"
	a, _, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil {
		t.Fatal(err)
	}
	req.TaskID = "two"
	b, _, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil || a == b {
		t.Fatalf("missing field lost legacy TaskID isolation: %s %s %v", a, b, err)
	}
}

func TestDefaultWorkspaceCopyFailureIsAtomicAndRetryable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket fixture")
	}
	cfg, legacy := defaultWorkspaceFixture(t)
	listener, err := net.Listen("unix", filepath.Join(legacy, "active.sock"))
	if err != nil {
		t.Fatal(err)
	}
	req := defaultSerialRequest("project", legacy)
	dir, migrated, notice, err := PrepareDefaultWorkspace(context.Background(), cfg, req, legacy)
	if err != nil || migrated || dir != legacy || !strings.Contains(notice, "重试") {
		t.Fatalf("recoverable serial migration failure: %s %v %q %v", dir, migrated, notice, err)
	}
	target := filepath.Join(cfg.WorkspaceRootDir, "project", "default", "roles", "dev")
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("half migration was published: %v", err)
	}
	_ = listener.Close()
	_ = os.Remove(filepath.Join(legacy, "active.sock"))
	dir, migrated, _, err = PrepareDefaultWorkspace(context.Background(), cfg, req, legacy)
	if err != nil || !migrated || dir == legacy {
		t.Fatalf("migration did not recover: %s %v %v", dir, migrated, err)
	}
	assertDefaultFile(t, dir, "unfinished.txt", "unfinished role data")
}

func TestDefaultWorkspaceTaskFailureNeverRunsInSharedBase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket fixture")
	}
	cfg, legacy := defaultWorkspaceFixture(t)
	ctx := context.Background()
	req := defaultSerialRequest("project", legacy)
	base, _, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(base, "active.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	yes := true
	req.TaskIsolated = &yes
	req.TaskID = "parallel-task"
	req.PreviousWorktreePath = base
	dir, _, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err == nil || dir != "" || !strings.Contains(err.Error(), "retryable") {
		t.Fatalf("failed task isolation was hidden by shared fallback: dir=%s err=%v", dir, err)
	}
	assertDefaultFile(t, base, "unfinished.txt", "unfinished role data")
	assertDefaultFile(t, legacy, "unfinished.txt", "unfinished role data")
}

func TestDefaultWorkspaceTaskUsesIndependentRecoveryLocation(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	ctx := context.Background()
	req := defaultSerialRequest("project", legacy)
	base, _, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	req.TaskIsolated = &yes
	req.TaskID = "parallel-task"
	req.PreviousWorktreePath = base
	primary := filepath.Join(cfg.WorkspaceRootDir, "project", "default", "tasks", "parallel-task")
	_ = os.MkdirAll(filepath.Dir(primary), 0755)
	_ = os.WriteFile(primary, []byte("do not overwrite"), 0644)
	dir, _, notice, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil || dir == base || dir == legacy || !strings.Contains(notice, "独立恢复") {
		t.Fatalf("private recovery failed: %s %q %v", dir, notice, err)
	}
	assertDefaultFile(t, dir, "unfinished.txt", "unfinished role data")
	_ = os.WriteFile(filepath.Join(dir, "unfinished.txt"), []byte("recovery task edit"), 0644)
	assertDefaultFile(t, base, "unfinished.txt", "unfinished role data")
	resumed, _, _, err := PrepareDefaultWorkspace(ctx, cfg, req, legacy)
	if err != nil || resumed != dir {
		t.Fatalf("independent recovery task did not resume: %s %v", resumed, err)
	}
	assertDefaultFile(t, resumed, "unfinished.txt", "recovery task edit")
}

func TestDefaultWorkspaceConcurrentFirstMigration(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	req := defaultSerialRequest("project", legacy)
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	dirs := make(chan string, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dir, _, _, err := PrepareDefaultWorkspace(context.Background(), cfg, req, legacy)
			errs <- err
			dirs <- dir
		}()
	}
	wg.Wait()
	close(errs)
	close(dirs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var first string
	for dir := range dirs {
		if first == "" {
			first = dir
		}
		if dir != first {
			t.Fatalf("concurrent copy returned different project destinations: %s %s", first, dir)
		}
	}
	assertDefaultFile(t, first, ".hidden/drafts/设计.md", "完整资料")
}

func TestDefaultWorkspaceRebasesInternalLinksWithoutSharingSourceFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires developer mode/admin on Windows")
	}
	cfg, legacy := defaultWorkspaceFixture(t)
	if err := os.Symlink(filepath.Join(legacy, "unfinished.txt"), filepath.Join(legacy, "absolute-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("unfinished.txt", filepath.Join(legacy, "relative-link")); err != nil {
		t.Fatal(err)
	}
	dir, _, _, err := PrepareDefaultWorkspace(context.Background(), cfg, defaultSerialRequest("links", legacy), legacy)
	if err != nil {
		t.Fatal(err)
	}
	assertDefaultFile(t, dir, "absolute-link", "unfinished role data")
	assertDefaultFile(t, dir, "relative-link", "unfinished role data")
	if err := os.WriteFile(filepath.Join(dir, "absolute-link"), []byte("project link edit"), 0644); err != nil {
		t.Fatal(err)
	}
	assertDefaultFile(t, legacy, "unfinished.txt", "unfinished role data")
	assertDefaultFile(t, dir, "unfinished.txt", "project link edit")
}

func TestDefaultWorkspaceDoesNotRecursivelyCopyIntoLegacyThroughSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink privilege fixture")
	}
	cfg, legacy := defaultWorkspaceFixture(t)
	alias := filepath.Join(t.TempDir(), "source-alias")
	if err := os.Symlink(legacy, alias); err != nil {
		t.Fatal(err)
	}
	cfg.WorkspaceRootDir = alias
	dir, migrated, notice, err := PrepareDefaultWorkspace(context.Background(), cfg, defaultSerialRequest("nested", legacy), legacy)
	if err != nil || migrated || dir != legacy || notice == "" {
		t.Fatalf("recursive migration did not preserve a usable legacy directory: %s %v %q %v", dir, migrated, notice, err)
	}
	if _, err := os.Stat(filepath.Join(legacy, "nested")); !os.IsNotExist(err) {
		t.Fatalf("migration created its own staging tree inside legacy input: %v", err)
	}
}

func TestDefaultWorkspaceReusesTaskRecoveryAndRejectsForeignMarker(t *testing.T) {
	cfg, legacy := defaultWorkspaceFixture(t)
	req := defaultSerialRequest("proj-a", legacy)
	req.TaskID = "task-recover"
	isolated := true
	req.TaskIsolated = &isolated

	projectToken := defaultWorkspaceToken(req.ProjectID, "project")
	taskToken := defaultWorkspaceToken(req.TaskID, "task")
	recoveryDir := filepath.Join(cfg.WorkspaceRootDir, projectToken, "default", "task-recovery", taskToken)
	if err := os.MkdirAll(recoveryDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recoveryDir, "work.txt"), []byte("recovered-work"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recoveryDir, defaultWorkspaceMarker), []byte(`{"version":1,"project_id":"proj-a","task_id":"task-recover"}`), 0600); err != nil {
		t.Fatal(err)
	}
	gotDir, _, _, err := PrepareDefaultWorkspace(context.Background(), cfg, req, legacy)
	if err != nil || gotDir != recoveryDir {
		t.Fatalf("expected task-recovery dir %s to be reused, got %s (err=%v)", recoveryDir, gotDir, err)
	}

	// Foreign marker in base directory must not be returned as usable fallback.
	foreignReq := defaultSerialRequest("proj-foreign", legacy)
	foreignBase := filepath.Join(cfg.WorkspaceRootDir, defaultWorkspaceToken(foreignReq.ProjectID, "project"), "default", "roles", defaultWorkspaceToken(foreignReq.RoleID, "role"))
	if err := os.MkdirAll(foreignBase, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreignBase, defaultWorkspaceMarker), []byte(`{"version":1,"project_id":"other-project","role_id":"other-role"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := PrepareDefaultWorkspace(context.Background(), cfg, foreignReq, legacy); err == nil {
		t.Fatal("expected foreign marker error, got nil")
	}
}
