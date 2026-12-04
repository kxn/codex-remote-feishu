package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestProjectSourceRebindUsesNewHistoryAndPreservesRunningWorktrees(t *testing.T) {
	for _, remoteBootstrap := range []bool{false, true} {
		t.Run(map[bool]string{false: "hub-seed", true: "remote-bootstrap"}[remoteBootstrap], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tmp, store, srv, _, relay := setupNodeTestHub(t, ctx)
			cfg := registerTestNodeConfig(t, ctx, store, srv, tmp, "rebind-node")
			bare, err := relay.EnsureBareRepo(ctx, "project")
			if err != nil {
				t.Fatal(err)
			}
			seed := func(repo string) {
				t.Helper()
				if remoteBootstrap {
					if _, err := BootstrapRemoteGitRepo(ctx, cfg, team.GitBootstrapRequest{ProjectID: "project", LocalPath: repo}); err != nil {
						t.Fatal(err)
					}
				} else {
					if _, err := relay.SeedLocalRepoToRelay(ctx, repo, bare); err != nil {
						t.Fatal(err)
					}
				}
			}
			first := remoteGitTestSource(t, ctx, tmp)
			seed(first)
			oldBase, _ := runGitCmd(ctx, first, "rev-parse", "HEAD")
			req := team.PrepareRunRequest{ProjectID: "project", RoleID: "dev"}
			oldNode, _, err := SyncProjectGitWorktree(ctx, cfg, req)
			if err != nil {
				t.Fatal(err)
			}
			_ = os.WriteFile(filepath.Join(oldNode, "old-result.txt"), []byte("prior result"), 0644)
			_, _ = runGitCmd(ctx, oldNode, "add", "old-result.txt")
			if _, err := runGitCmd(ctx, oldNode, "-c", "user.name=Audit", "-c", "user.email=audit@example.com", "commit", "-m", "prior result"); err != nil {
				t.Fatal(err)
			}
			oldSHA, _ := runGitCmd(ctx, oldNode, "rev-parse", "HEAD")
			const logical = "team/project/dev"
			if err := PushWorktreeBranchToRelay(ctx, cfg, "project", oldNode, logical); err != nil {
				t.Fatal(err)
			}
			mgr := team.NewWorkspaceManager(filepath.Join(tmp, "hub-state"))
			project := team.Project{ID: "project", WorkspaceRoot: `D:\remote-source-a`, PrimaryWorkspaceNodeID: "node-other", GitRelayBareDir: bare}
			oldHub, err := mgr.EnsureMemberWorkspace(ctx, project, "dev")
			if err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{oldNode, oldHub} {
				_ = os.WriteFile(filepath.Join(dir, "ongoing.txt"), []byte("unfinished"), 0644)
			}
			second := filepath.Join(t.TempDir(), "new-source")
			if _, err := runGitCmd(ctx, "", "init", second); err != nil {
				t.Fatal(err)
			}
			_ = os.WriteFile(filepath.Join(second, "new-source.txt"), []byte("new project"), 0644)
			_, _ = runGitCmd(ctx, second, "add", "new-source.txt")
			if _, err := runGitCmd(ctx, second, "-c", "user.name=Other", "-c", "user.email=other@example.com", "commit", "-m", "unrelated new source"); err != nil {
				t.Fatal(err)
			}
			seed(second)
			project.WorkspaceRoot = `D:\remote-source-b`
			for _, ref := range []string{"refs/team/archive/" + oldBase + "/base", "refs/team/archive/" + oldSHA + "/" + logical} {
				if _, err := runGitCmd(ctx, "", "--git-dir", bare, "rev-parse", "--verify", ref); err != nil {
					t.Fatalf("old source/result not archived: %s %v", ref, err)
				}
			}
			archiveBefore, _ := runGitCmd(ctx, "", "--git-dir", bare, "for-each-ref", "--format=%(refname)", "refs/team/archive/")
			seed(second)
			archiveAfter, _ := runGitCmd(ctx, "", "--git-dir", bare, "for-each-ref", "--format=%(refname)", "refs/team/archive/")
			if archiveAfter != archiveBefore {
				t.Fatalf("archives recursively changed on same-source seed: %s", archiveAfter)
			}
			// An old run may finish after rebind, before the first new-source publication.
			// Keep that result under archives, never as the current project's role branch.
			if err := PushWorktreeBranchToRelay(ctx, cfg, "project", oldNode, logical); err != nil {
				t.Fatal(err)
			}
			if _, err := runGitCmd(ctx, "", "--git-dir", bare, "rev-parse", "--verify", "refs/team/"+logical); err == nil {
				t.Fatal("late old-source result became the active role ref")
			}
			newNode, _, err := SyncProjectGitWorktree(ctx, cfg, req)
			if err != nil {
				t.Fatal(err)
			}
			newHub, err := mgr.EnsureMemberWorkspace(ctx, project, "dev")
			if err != nil {
				t.Fatal(err)
			}
			for kind, dir := range map[string]string{"Hub": newHub, "Edge": newNode} {
				raw, err := os.ReadFile(filepath.Join(dir, "new-source.txt"))
				if err != nil || string(raw) != "new project" {
					t.Fatalf("%s resumed old source at %s: %q %v", kind, dir, raw, err)
				}
				if _, err := os.Stat(filepath.Join(dir, "old-result.txt")); !os.IsNotExist(err) {
					t.Fatalf("%s mixed old project into new source: %v", kind, err)
				}
				if _, err := runGitCmd(ctx, dir, "merge-base", "HEAD", oldSHA); err == nil {
					t.Fatalf("%s merged unrelated sources", kind)
				}
			}
			for _, dir := range []string{oldNode, oldHub} {
				raw, err := os.ReadFile(filepath.Join(dir, "ongoing.txt"))
				if err != nil || string(raw) != "unfinished" {
					t.Fatalf("old run work lost: %q %v", raw, err)
				}
				branch, _ := runGitCmd(ctx, dir, "symbolic-ref", "--short", "HEAD")
				if branch != logical {
					t.Fatalf("running old worktree branch changed: %s", branch)
				}
				head, _ := runGitCmd(ctx, dir, "rev-parse", "HEAD")
				if head != oldSHA {
					t.Fatalf("old run commit changed: %s", head)
				}
			}
			resumed, _, err := SyncProjectGitWorktree(ctx, cfg, req)
			if err != nil || resumed != newNode {
				t.Fatalf("new-source second turn cannot continue: %s %v", resumed, err)
			}
			_ = os.WriteFile(filepath.Join(newNode, "new-result.txt"), []byte("new implementation"), 0644)
			_, _ = runGitCmd(ctx, newNode, "add", "new-result.txt")
			if _, err := runGitCmd(ctx, newNode, "-c", "user.name=Audit", "-c", "user.email=audit@example.com", "commit", "-m", "new result"); err != nil {
				t.Fatal(err)
			}
			physical, _ := runGitCmd(ctx, newNode, "symbolic-ref", "--short", "HEAD")
			if !strings.HasPrefix(physical, "team-source/") {
				t.Fatalf("new source did not isolate physical branch: %s", physical)
			}
			if err := PushWorktreeBranchToRelay(ctx, cfg, "project", newNode, physical); err != nil {
				t.Fatal(err)
			}
			activeSHA, _ := runGitCmd(ctx, "", "--git-dir", bare, "rev-parse", "refs/team/"+logical)
			newSHA, _ := runGitCmd(ctx, newNode, "rev-parse", "HEAD")
			if activeSHA != newSHA {
				t.Fatalf("source-qualified branch changed public handoff name: %s want %s", activeSHA, newSHA)
			}
			newHub, err = mgr.EnsureMemberWorkspace(ctx, project, "dev")
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(newHub, "new-result.txt"))
			if err != nil || string(raw) != "new implementation" {
				t.Fatalf("new-source cross-node handoff broken: %q %v", raw, err)
			}
			report := team.CollectTaskGitReport(ctx, project, team.Task{GitBranch: logical, AssignedNodeID: cfg.NodeID}, nil)
			if !strings.Contains(report, "new-result.txt") || strings.Contains(report, "old-result.txt") {
				t.Fatalf("new-source task report used prior-source local branch: %s", report)
			}

		})
	}
}
