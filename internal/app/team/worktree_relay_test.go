package team

import (
	"context"
	"github.com/kxn/codex-remote-feishu/internal/app/workspacestatus"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHubMemberAndTaskRestoreRelayedCommits(t *testing.T) {
	for _, remotePrimary := range []bool{false, true} {
		t.Run(map[bool]string{false: "local-primary", true: "remote-primary"}[remotePrimary], func(t *testing.T) {
			ctx := context.Background()
			source := initTempGitRepo(t)
			bare := filepath.Join(t.TempDir(), "relay.git")
			runTestGitTeam(t, "", "init", "--bare", bare)
			runTestGitTeam(t, source, "push", bare, "HEAD:refs/team/base")
			_ = os.WriteFile(filepath.Join(source, "implementation.txt"), []byte("remote result"), 0644)
			runTestGitTeam(t, source, "add", "implementation.txt")
			runTestGitTeam(t, source, "commit", "-m", "remote result")
			runTestGitTeam(t, source, "push", bare, "HEAD:refs/team/team/project/dev", "HEAD:refs/team/team/project/task-1")
			root := source
			primary := LocalNodeID
			if remotePrimary {
				root = `D:\source-only-on-node`
				primary = "remote-node"
			}
			project := Project{ID: "project", WorkspaceRoot: root, PrimaryWorkspaceNodeID: primary, GitRelayBareDir: bare}
			mgr := NewWorkspaceManager(t.TempDir())
			member, err := mgr.EnsureMemberWorkspace(ctx, project, "dev")
			if err != nil {
				t.Fatal(err)
			}
			task, _, err := mgr.EnsureTaskWorkspace(ctx, project, Task{ID: "task", TaskNumber: 1, GitBranch: "team/project/task-1"})
			if err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{member, task} {
				raw, err := os.ReadFile(filepath.Join(dir, "implementation.txt"))
				if err != nil || string(raw) != "remote result" {
					t.Fatalf("relayed implementation not restored: %q %v", raw, err)
				}
			}
		})
	}
}

func TestWorkspaceRebindProtectsPreviousDirtyWorktree(t *testing.T) {
	ctx := context.Background()
	mgr := NewWorkspaceManager(t.TempDir())
	first := Project{ID: "project", WorkspaceRoot: initTempGitRepo(t)}
	dir, err := mgr.EnsureMemberWorkspace(ctx, first, "dev")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "uncommitted.txt"), []byte("keep"), 0644)
	second := Project{ID: "project", WorkspaceRoot: initTempGitRepo(t)}
	replacement, err := mgr.EnsureMemberWorkspace(ctx, second, "dev")
	if err != nil || replacement == dir || !sameGitRepo(ctx, replacement, second.WorkspaceRoot) {
		t.Fatalf("new source did not get usable independent workspace: %s %v", replacement, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "uncommitted.txt"))
	if err != nil || string(raw) != "keep" {
		t.Fatalf("old role work lost: %q %v", raw, err)
	}
}

func TestWorkspaceRebindProtectsIgnoredArtifacts(t *testing.T) {
	ctx := context.Background()
	mgr := NewWorkspaceManager(t.TempDir())
	repo := initTempGitRepo(t)
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("output.txt\n"), 0644)
	runTestGitTeam(t, repo, "add", ".gitignore")
	runTestGitTeam(t, repo, "commit", "-m", "ignore outputs")
	dir, err := mgr.EnsureMemberWorkspace(ctx, Project{ID: "project", WorkspaceRoot: repo}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "output.txt"), []byte("role artifact"), 0644)
	replacement, err := mgr.EnsureMemberWorkspace(ctx, Project{ID: "project", WorkspaceRoot: initTempGitRepo(t)}, "dev")
	if err != nil || replacement == dir {
		t.Fatalf("rebind did not continue in a new workspace: %s %v", replacement, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "output.txt"))
	if err != nil || string(raw) != "role artifact" {
		t.Fatalf("ignored artifact=%q err=%v", raw, err)
	}
}

func TestHubWorkspaceContinuesWhenRelayTemporarilyUnavailable(t *testing.T) {
	ctx := context.Background()
	mgr := NewWorkspaceManager(t.TempDir())
	project := Project{ID: "project", WorkspaceRoot: initTempGitRepo(t)}
	dir, err := mgr.EnsureMemberWorkspace(ctx, project, "dev")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "local.txt"), []byte("continue"), 0644)
	project.GitRelayBareDir = filepath.Join(t.TempDir(), "temporarily-unavailable.git")
	resumed, err := mgr.EnsureMemberWorkspace(ctx, project, "dev")
	if err != nil || resumed != dir {
		t.Fatalf("cached Hub role blocked: %s %v", resumed, err)
	}
	if note := workspacestatus.Read(dir); !strings.Contains(note, "本次同步失败") || !strings.Contains(note, "teamctl git sync") {
		t.Fatalf("stale source not visible: %s", note)
	}
}

func TestSyncLocalRepoFromGitRelayPreservesRealOriginRefs(t *testing.T) {
	ctx := context.Background()
	source := initTempGitRepo(t)
	headSHA, stderr, err := runGit(ctx, source, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD: %s (%v)", stderr, err)
	}
	headSHA = strings.TrimSpace(headSHA)
	runTestGitTeam(t, source, "update-ref", "refs/remotes/origin/main", headSHA)

	bare := filepath.Join(t.TempDir(), "relay.git")
	runTestGitTeam(t, "", "init", "--bare", bare)
	runTestGitTeam(t, source, "push", bare, "HEAD:refs/team/base", "HEAD:refs/team/team/project/dev")

	wm := NewWorkspaceManager(t.TempDir())
	if err := wm.syncLocalRepoFromGitRelay(ctx, Project{ID: "project", GitRelayBareDir: bare}, source); err != nil {
		t.Fatalf("syncLocalRepoFromGitRelay: %v", err)
	}
	gotMain, stderr, err := runGit(ctx, source, "rev-parse", "--verify", "refs/remotes/origin/main")
	if err != nil || strings.TrimSpace(gotMain) != headSHA {
		t.Fatalf("real origin/main ref was clobbered: got=%q want=%q stderr=%s err=%v", gotMain, headSHA, stderr, err)
	}
	gotDev, stderr, err := runGit(ctx, source, "rev-parse", "--verify", "refs/remotes/origin/team/project/dev")
	if err != nil || strings.TrimSpace(gotDev) != headSHA {
		t.Fatalf("missing synced origin/team/project/dev ref: got=%q want=%q stderr=%s err=%v", gotDev, headSHA, stderr, err)
	}
}
