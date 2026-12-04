package gitworkspace

import (
	"context"
	"github.com/kxn/codex-remote-feishu/internal/app/workspacestatus"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTeamCommit(t *testing.T, repo, name, body string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	runGitWorkspaceTestOutput(t, repo, "add", name)
	runGitWorkspaceTestOutput(t, repo, "-c", "user.name=Audit", "-c", "user.email=audit@example.com", "commit", "-m", body)
	return strings.TrimSpace(runGitWorkspaceTestOutput(t, repo, "rev-parse", "HEAD"))
}

func TestTeamWorktreeRestoresRelayAndFastForwardsWithoutReset(t *testing.T) {
	for _, bare := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "bare"}[bare], func(t *testing.T) {
			ctx := context.Background()
			source := createGitWorkspaceTestRepo(t)
			base := strings.TrimSpace(runGitWorkspaceTestOutput(t, source, "rev-parse", "HEAD"))
			repo := source
			if bare {
				repo = filepath.Join(t.TempDir(), "mirror.git")
				runGitWorkspaceTestOutput(t, source, "clone", "--bare", source, repo)
			}
			runGitWorkspaceTestOutput(t, repo, "update-ref", "refs/team/base", base)
			remote := writeTeamCommit(t, source, "feature.txt", "remote v1")
			runGitWorkspaceTestOutput(t, source, "push", repo, "HEAD:refs/team/team/project/dev")
			dest := filepath.Join(t.TempDir(), "member")
			got, err := TeamWorktree(ctx, repo, dest, "team/project/dev", base)
			if err != nil || got != remote {
				t.Fatalf("restored=%s want=%s err=%v", got, remote, err)
			}
			remote = writeTeamCommit(t, source, "feature.txt", "remote v2")
			runGitWorkspaceTestOutput(t, source, "push", repo, "HEAD:refs/team/team/project/dev")
			got, err = TeamWorktree(ctx, repo, dest, "team/project/dev", base)
			if err != nil || got != remote {
				t.Fatalf("refreshed=%s want=%s err=%v", got, remote, err)
			}
			// Continued local work remains usable when the relay is merely behind.
			local := writeTeamCommit(t, dest, "local.txt", "unpushed local")
			got, err = TeamWorktree(ctx, repo, dest, "team/project/dev", base)
			if err != nil || got != local {
				t.Fatalf("local commit lost: %s want=%s err=%v", got, local, err)
			}
		})
	}
}

func TestTeamWorktreeContinuesDirtyWorkAndIntegratesNonConflictingUpdates(t *testing.T) {
	ctx := context.Background()
	repo := createGitWorkspaceTestRepo(t)
	base := strings.TrimSpace(runGitWorkspaceTestOutput(t, repo, "rev-parse", "HEAD"))
	runGitWorkspaceTestOutput(t, repo, "update-ref", "refs/team/base", base)
	dest := filepath.Join(t.TempDir(), "member")
	if _, err := TeamWorktree(ctx, repo, dest, "team/project/dev", ""); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dest, "local.txt"), []byte("uncommitted"), 0644)
	if _, err := TeamWorktree(ctx, repo, dest, "team/project/dev", ""); err != nil {
		t.Fatalf("ordinary second turn blocked: %v", err)
	}
	remote := writeTeamCommit(t, repo, "feature.txt", "remote")
	runGitWorkspaceTestOutput(t, repo, "update-ref", "refs/team/team/project/dev", remote)
	got, err := TeamWorktree(ctx, repo, dest, "team/project/dev", "")
	if err != nil || got != remote {
		t.Fatalf("disjoint dirty fast-forward blocked: %s %v", got, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dest, "local.txt"))
	if string(raw) != "uncommitted" {
		t.Fatal("local edit overwritten")
	}
	local := writeTeamCommit(t, dest, "local.txt", "local commit")
	remote = writeTeamCommit(t, repo, "feature.txt", "remote second")
	runGitWorkspaceTestOutput(t, repo, "update-ref", "refs/team/team/project/dev", remote)
	merged, err := TeamWorktree(ctx, repo, dest, "team/project/dev", "")
	if err != nil {
		t.Fatal(err)
	}
	if !teamAncestor(ctx, repo, local, merged) || !teamAncestor(ctx, repo, remote, merged) {
		t.Fatalf("nonconflicting divergent commits were not integrated: %s", merged)
	}
}

func TestTeamWorktreePreservesActualConflictAndExposesIncomingBranch(t *testing.T) {
	ctx := context.Background()
	repo := createGitWorkspaceTestRepo(t)
	base := writeTeamCommit(t, repo, "feature.txt", "base")
	runGitWorkspaceTestOutput(t, repo, "update-ref", "refs/team/base", base)
	dest := filepath.Join(t.TempDir(), "member")
	if _, err := TeamWorktree(ctx, repo, dest, "team/project/dev", ""); err != nil {
		t.Fatal(err)
	}
	local := writeTeamCommit(t, dest, "feature.txt", "local edit")
	remote := writeTeamCommit(t, repo, "feature.txt", "remote edit")
	runGitWorkspaceTestOutput(t, repo, "update-ref", "refs/team/team/project/dev", remote)
	for i := 0; i < 2; i++ {
		got, err := TeamWorktree(ctx, repo, dest, "team/project/dev", "")
		if err != nil || got != local {
			t.Fatalf("conflict blocked task or reset local commit: got=%s err=%v", got, err)
		}
		raw, _ := os.ReadFile(filepath.Join(dest, "feature.txt"))
		if string(raw) != "local edit" {
			t.Fatalf("local file overwritten: %q", raw)
		}
		if teamCommit(ctx, dest, "MERGE_HEAD") != "" {
			t.Fatal("automatic conflict left a half-finished merge")
		}
		if note := workspacestatus.Read(dest); !strings.Contains(note, "team-sync/incoming/"+remote) {
			t.Fatalf("incoming branch missing from briefing: %s", note)
		}
		if status := strings.TrimSpace(runGitWorkspaceTestOutput(t, dest, "status", "--porcelain")); status != "" {
			t.Fatalf("generated report or conflict dirtied ready tree: %s", status)
		}
		incoming := runGitWorkspaceTestOutput(t, dest, "show", "team-sync/incoming/"+remote+":feature.txt")
		if strings.TrimSpace(incoming) != "remote edit" {
			t.Fatalf("incoming source missing: %s", incoming)
		}
		if i == 0 {
			runGitWorkspaceTestOutput(t, repo, "worktree", "remove", dest)
		}
	}
}

func TestTeamWorktreeDoesNotOverwriteIgnoredArtifact(t *testing.T) {
	ctx := context.Background()
	repo := createGitWorkspaceTestRepo(t)
	writeTeamCommit(t, repo, ".gitignore", "output.txt\n")
	base := strings.TrimSpace(runGitWorkspaceTestOutput(t, repo, "rev-parse", "HEAD"))
	runGitWorkspaceTestOutput(t, repo, "update-ref", "refs/team/base", base)
	dest := filepath.Join(t.TempDir(), "member")
	if _, err := TeamWorktree(ctx, repo, dest, "team/project/dev", ""); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dest, "output.txt"), []byte("local artifact"), 0644)
	_ = os.WriteFile(filepath.Join(repo, "output.txt"), []byte("remote source"), 0644)
	runGitWorkspaceTestOutput(t, repo, "add", "-f", "output.txt")
	runGitWorkspaceTestOutput(t, repo, "-c", "user.name=Audit", "-c", "user.email=audit@example.com", "commit", "-m", "tracked output")
	head := strings.TrimSpace(runGitWorkspaceTestOutput(t, repo, "rev-parse", "HEAD"))
	runGitWorkspaceTestOutput(t, repo, "update-ref", "refs/team/team/project/dev", head)
	if _, err := TeamWorktree(ctx, repo, dest, "team/project/dev", ""); err != nil {
		t.Fatalf("recoverable ignored-file conflict blocked task: %v", err)
	}
	if note := workspacestatus.Read(dest); !strings.Contains(note, "Git同步待处理") {
		t.Fatalf("missing conflict briefing: %s", note)
	}
	raw, _ := os.ReadFile(filepath.Join(dest, "output.txt"))
	if string(raw) != "local artifact" {
		t.Fatalf("ignored artifact=%q", raw)
	}
}

func TestTeamWorktreeDirtyOverlappingSourceStillStarts(t *testing.T) {
	ctx := context.Background()
	repo := createGitWorkspaceTestRepo(t)
	base := writeTeamCommit(t, repo, "feature.txt", "base")
	runGitWorkspaceTestOutput(t, repo, "update-ref", "refs/team/base", base)
	dest := filepath.Join(t.TempDir(), "member")
	if _, err := TeamWorktree(ctx, repo, dest, "team/project/dev", ""); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dest, "feature.txt"), []byte("in-progress implementation"), 0644)
	remote := writeTeamCommit(t, repo, "feature.txt", "new source")
	runGitWorkspaceTestOutput(t, repo, "update-ref", "refs/team/team/project/dev", remote)
	for i := 0; i < 2; i++ {
		got, err := TeamWorktree(ctx, repo, dest, "team/project/dev", "")
		if err != nil || got != base {
			t.Fatalf("unfinished role turn could not continue: %s %v", got, err)
		}
		raw, _ := os.ReadFile(filepath.Join(dest, "feature.txt"))
		if string(raw) != "in-progress implementation" {
			t.Fatalf("unfinished role changes lost: %q", raw)
		}
		if note := workspacestatus.Read(dest); !strings.Contains(note, "team-sync/incoming/"+remote) {
			t.Fatalf("new source was hidden: %s", note)
		}
	}
	runGitWorkspaceTestOutput(t, dest, "add", "-A")
	staged := runGitWorkspaceTestOutput(t, dest, "diff", "--cached", "--name-only")
	if strings.Contains(staged, workspacestatus.Directory) {
		t.Fatalf("recovery report leaked into deliverable: %s", staged)
	}
}

func TestTeamWorktreeNormalStartupExcludesAttachmentsAndReportsButIncludesSource(t *testing.T) {
	ctx := context.Background()
	repo := createGitWorkspaceTestRepo(t)
	dest := filepath.Join(t.TempDir(), "member")
	if _, err := TeamWorktree(ctx, repo, dest, "team/project/dev", ""); err != nil {
		t.Fatal(err)
	}
	// No conflict/report path has run: ordinary allocation itself must establish
	// exclusions before any input attachment or source edit appears in the tree.
	attachments := filepath.Join(dest, ".team-attachments", "run")
	if err := os.MkdirAll(attachments, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(attachments, "private-input.png"), []byte("input"), 0644)
	if err := workspacestatus.Write(dest, "test", "generated metadata"); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dest, "actual-source.txt"), []byte("source implementation"), 0644)
	runGitWorkspaceTestOutput(t, dest, "add", "-A")
	staged := strings.TrimSpace(runGitWorkspaceTestOutput(t, dest, "diff", "--cached", "--name-only"))
	if staged != "actual-source.txt" {
		t.Fatalf("git add -A should contain only real source, got %s", staged)
	}
}
