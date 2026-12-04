package node

import (
	"context"
	"fmt"
	"github.com/kxn/codex-remote-feishu/internal/app/workspacestatus"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func remoteGitTestSource(t *testing.T, ctx context.Context, tmp string) string {
	t.Helper()
	repo := filepath.Join(tmp, "source")
	if _, err := runGitCmd(ctx, "", "init", repo); err != nil {
		t.Fatal(err)
	}
	_, _ = runGitCmd(ctx, repo, "config", "user.name", "RelayTest")
	_, _ = runGitCmd(ctx, repo, "config", "user.email", "relay@example.com")
	_ = os.WriteFile(filepath.Join(repo, "base.txt"), []byte("base"), 0644)
	_, _ = runGitCmd(ctx, repo, "add", "base.txt")
	if _, err := runGitCmd(ctx, repo, "commit", "-m", "base"); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestConcurrentNodeRolesInitializeAndSyncSharedMirror(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tmp, store, srv, _, relay := setupNodeTestHub(t, ctx)
	cfg := registerTestNodeConfig(t, ctx, store, srv, tmp, "parallel-node")
	if _, err := relay.EnsureBareRepo(ctx, "project"); err != nil {
		t.Fatal(err)
	}
	repo := remoteGitTestSource(t, ctx, tmp)
	if _, err := BootstrapRemoteGitRepo(ctx, cfg, team.GitBootstrapRequest{ProjectID: "project", LocalPath: repo}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	dirs := make(chan string, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			dir, _, err := SyncProjectGitWorktree(ctx, cfg, team.PrepareRunRequest{ProjectID: "project", RoleID: fmt.Sprintf("dev-%d", index)})
			errs <- err
			dirs <- dir
		}(i)
	}
	wg.Wait()
	close(errs)
	close(dirs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for dir := range dirs {
		if seen[dir] {
			t.Fatalf("roles shared workspace %s", dir)
		}
		seen[dir] = true
		if _, err := os.Stat(filepath.Join(dir, "base.txt")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAutomaticRelayPushDoesNotOverwriteAnotherNode(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tmp, store, srv, _, relay := setupNodeTestHub(t, ctx)
	cfgA := registerTestNodeConfig(t, ctx, store, srv, tmp, "node-a")
	cfgB := registerTestNodeConfig(t, ctx, store, srv, tmp, "node-b")
	bare, err := relay.EnsureBareRepo(ctx, "project")
	if err != nil {
		t.Fatal(err)
	}
	repo := remoteGitTestSource(t, ctx, tmp)
	if _, err := BootstrapRemoteGitRepo(ctx, cfgA, team.GitBootstrapRequest{ProjectID: "project", LocalPath: repo}); err != nil {
		t.Fatal(err)
	}
	branch := "team/project/dev"
	var dirs []string
	for _, cfg := range []NodeConfig{cfgA, cfgB} {
		dir, _, err := SyncProjectGitWorktree(ctx, cfg, team.PrepareRunRequest{ProjectID: "project", RoleID: "dev", WorktreeBranch: branch})
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	for i, dir := range dirs {
		_ = os.WriteFile(filepath.Join(dir, "local.txt"), []byte(fmt.Sprintf("node-%d", i)), 0644)
		_, _ = runGitCmd(ctx, dir, "add", "local.txt")
		if _, err := runGitCmd(ctx, dir, "-c", "user.name=RelayTest", "-c", "user.email=relay@example.com", "commit", "-m", "local"); err != nil {
			t.Fatal(err)
		}
	}
	if err := PushWorktreeBranchToRelay(ctx, cfgA, "project", dirs[0], branch); err != nil {
		t.Fatal(err)
	}
	first, _ := runGitCmd(ctx, dirs[0], "rev-parse", "HEAD")
	if err := PushWorktreeBranchToRelay(ctx, cfgB, "project", dirs[1], branch); err == nil {
		t.Fatal("divergent late push overwrote another node")
	}
	actual, _ := runGitCmd(ctx, "", "--git-dir", bare, "rev-parse", "refs/team/"+branch)
	if actual != first {
		t.Fatalf("relay commit changed: got=%s want=%s", actual, first)
	}
}

func TestNodeGitFetchFailureContinuesCachedWorkspaceAndReportsStaleness(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tmp, store, srv, _, relay := setupNodeTestHub(t, ctx)
	cfg := registerTestNodeConfig(t, ctx, store, srv, tmp, "cached-node")
	if _, err := relay.EnsureBareRepo(ctx, "project"); err != nil {
		t.Fatal(err)
	}
	source := remoteGitTestSource(t, ctx, tmp)
	if _, err := BootstrapRemoteGitRepo(ctx, cfg, team.GitBootstrapRequest{ProjectID: "project", LocalPath: source}); err != nil {
		t.Fatal(err)
	}
	req := team.PrepareRunRequest{ProjectID: "project", RoleID: "dev"}
	dir, head, err := SyncProjectGitWorktree(ctx, cfg, req)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "local.txt"), []byte("unfinished work"), 0644)
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	resumed, resumedHead, err := SyncProjectGitWorktree(ctx, cfg, req)
	if err != nil || resumed != dir || resumedHead != head {
		t.Fatalf("temporary fetch failure blocked valid input: %s %s %v", resumed, resumedHead, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "local.txt"))
	if string(raw) != "unfinished work" {
		t.Fatalf("unfinished work=%q", raw)
	}
	note := workspacestatus.Read(dir)
	if !strings.Contains(note, "缓存提交") || !strings.Contains(note, "teamctl git sync") || strings.Contains(note, cfg.NodeSecret) {
		t.Fatalf("missing safe stale-source briefing: %s", note)
	}
	cfg.WorkspaceRootDir = filepath.Join(t.TempDir(), "no-cache")
	if _, _, err := SyncProjectGitWorktree(ctx, cfg, req); err == nil {
		t.Fatal("first run without source or cache should fail")
	}
}

func TestExplicitSerialIsolationKeepsRoleWorktreeAcrossTaskIDs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tmp, store, srv, _, relay := setupNodeTestHub(t, ctx)
	cfg := registerTestNodeConfig(t, ctx, store, srv, tmp, "serial-workspace-node")
	if _, err := relay.EnsureBareRepo(ctx, "project"); err != nil {
		t.Fatal(err)
	}
	source := remoteGitTestSource(t, ctx, tmp)
	if _, err := BootstrapRemoteGitRepo(ctx, cfg, team.GitBootstrapRequest{ProjectID: "project", LocalPath: source}); err != nil {
		t.Fatal(err)
	}
	serial := false
	req := team.PrepareRunRequest{ProjectID: "project", RoleID: "dev", TaskID: "first", TaskIsolated: &serial, WorktreeBranch: "team/project/retained-work"}
	first, _, err := SyncProjectGitWorktree(ctx, cfg, req)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(first, "unfinished.txt"), []byte("keep next turn"), 0644)
	req.TaskID = "second"
	second, _, err := SyncProjectGitWorktree(ctx, cfg, req)
	if err != nil || second != first {
		t.Fatalf("serial task changed role workspace: %s %s %v", first, second, err)
	}
	assertDefaultFile(t, second, "unfinished.txt", "keep next turn")
	parallel := true
	req.TaskIsolated = &parallel
	req.TaskID = "parallel"
	req.WorktreeBranch = "team/project/parallel"
	isolated, _, err := SyncProjectGitWorktree(ctx, cfg, req)
	if err != nil || isolated == first {
		t.Fatalf("parallel task did not isolate: %s %v", isolated, err)
	}
}

func TestExplicitTaskIsolationWithoutBranchCreatesIndependentGitScopes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tmp, store, srv, _, relay := setupNodeTestHub(t, ctx)
	cfg := registerTestNodeConfig(t, ctx, store, srv, tmp, "missing-task-branch-node")
	if _, err := relay.EnsureBareRepo(ctx, "project"); err != nil {
		t.Fatal(err)
	}
	source := remoteGitTestSource(t, ctx, tmp)
	if _, err := BootstrapRemoteGitRepo(ctx, cfg, team.GitBootstrapRequest{ProjectID: "project", LocalPath: source}); err != nil {
		t.Fatal(err)
	}
	yes := true
	req := team.PrepareRunRequest{ProjectID: "project", RoleID: "dev", TaskID: "first", TaskIsolated: &yes}
	first, _, err := SyncProjectGitWorktree(ctx, cfg, req)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(first, "private.txt"), []byte("first task work"), 0644)
	req.TaskID = "second"
	second, _, err := SyncProjectGitWorktree(ctx, cfg, req)
	if err != nil || second == first {
		t.Fatalf("explicit tasks without branches shared workspace: %s %s %v", first, second, err)
	}
	a, _ := runGitCmd(ctx, first, "symbolic-ref", "--short", "HEAD")
	b, _ := runGitCmd(ctx, second, "symbolic-ref", "--short", "HEAD")
	if a == b || a == "" || b == "" {
		t.Fatalf("tasks without branches shared/detached Git branch: %s %s", a, b)
	}
	if _, err := os.Stat(filepath.Join(second, "private.txt")); !os.IsNotExist(err) {
		t.Fatalf("task saw another task's uncommitted output: %v", err)
	}
	req.TaskID = "third"
	req.WorktreeBranch = "team/project/dev"
	third, _, err := SyncProjectGitWorktree(ctx, cfg, req)
	if err != nil || third == first || third == second {
		t.Fatalf("role branch accidentally disabled explicit task isolation: %s %v", third, err)
	}
	c, _ := runGitCmd(ctx, third, "symbolic-ref", "--short", "HEAD")
	if c == "team/project/dev" || c == a || c == b {
		t.Fatalf("task retained shared role branch: %s", c)
	}
	// Older peers missing the field retain their historical role-branch default.
	req.TaskIsolated = nil
	req.WorktreeBranch = ""
	req.TaskID = "legacy-one"
	legacyFirst, _, err := SyncProjectGitWorktree(ctx, cfg, req)
	if err != nil {
		t.Fatal(err)
	}
	req.TaskID = "legacy-two"
	legacySecond, _, err := SyncProjectGitWorktree(ctx, cfg, req)
	if err != nil || legacyFirst != legacySecond {
		t.Fatalf("old peer compatibility changed: %s %s %v", legacyFirst, legacySecond, err)
	}
}
