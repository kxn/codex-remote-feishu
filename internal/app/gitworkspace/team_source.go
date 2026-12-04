package gitworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// TeamBaseCommit returns the active authoritative source snapshot, if any.
func TeamBaseCommit(ctx context.Context, repo string) string {
	return teamCommit(ctx, repo, "refs/team/base")
}

func teamRelated(ctx context.Context, repo, a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	_, err := teamGit(ctx, repo, "merge-base", a, b)
	return err == nil
}

func teamHistoryKey(ctx context.Context, repo, base string) string {
	roots, err := teamGit(ctx, repo, "rev-list", "--max-parents=0", base)
	if err != nil {
		roots = base
	}
	sum := sha256.Sum256([]byte(roots))
	return hex.EncodeToString(sum[:6])
}

// TeamSourceDestination leaves prior-source worktrees (including running turns)
// untouched when one project is rebound to a repository with unrelated history.
func TeamSourceDestination(ctx context.Context, repo, dest string) string {
	base := TeamBaseCommit(ctx, repo)
	if base == "" {
		return dest
	}
	old := teamCommit(ctx, dest, "HEAD")
	if old != "" && !teamRelated(ctx, repo, old, base) {
		return dest + "-source-" + teamHistoryKey(ctx, repo, base)
	}
	return dest
}

// TeamSourceWorktree selects source identity and materializes under one lock.
func TeamSourceWorktree(ctx context.Context, repo, dest, branch, base string) (string, string, error) {
	unlock := LockRepository(repo)
	defer unlock()
	active := TeamSourceDestination(ctx, repo, dest)
	head, err := teamWorktree(ctx, repo, active, branch, base)
	if err != nil {
		return "", "", err
	}
	if err := RecordTeamSourceSwitch(ctx, repo, dest, active); err != nil {
		return "", "", err
	}
	return active, head, nil
}

// UpdateTeamSource serializes authoritative pushes with source-aware worktree
// allocation, and archives incompatible role refs before publishing success.
func UpdateTeamSource(ctx context.Context, repo string, update func() error) error {
	unlock := LockRepository(repo)
	defer unlock()
	previous := TeamBaseCommit(ctx, repo)
	if err := update(); err != nil {
		return err
	}
	return reconcileTeamSource(ctx, repo, previous)
}

// TeamPhysicalBranch chooses a source-qualified local branch when the original
// logical name still belongs to a prior-source worktree.
func TeamPhysicalBranch(ctx context.Context, repo, logical string) string {
	base := TeamBaseCommit(ctx, repo)
	local := teamCommit(ctx, repo, "refs/heads/"+logical)
	if base != "" && local != "" && !teamRelated(ctx, repo, local, base) {
		return "team-source/" + teamHistoryKey(ctx, repo, base) + "/" + logical
	}
	return logical
}

// TeamLogicalBranch maps only system-generated source branches back to their
// stable public relay name. Existing consumers continue using origin/<logical>.
func TeamLogicalBranch(branch string) string {
	branch = strings.TrimPrefix(branch, "refs/heads/")
	parts := strings.SplitN(branch, "/", 3)
	if len(parts) == 3 && parts[0] == "team-source" && len(parts[1]) == 12 {
		if _, err := hex.DecodeString(parts[1]); err == nil {
			return parts[2]
		}
	}
	return branch
}

// ReconcileTeamSource archives refs from unrelated sources instead of merging
// projects or leaving old role refs ahead of the new authoritative base.
// Archive refs remain in refs/team/archive for existing teamctl git sync clients.
func ReconcileTeamSource(ctx context.Context, repo, previousBase string) error {
	unlock := LockRepository(repo)
	defer unlock()
	return reconcileTeamSource(ctx, repo, previousBase)
}

func reconcileTeamSource(ctx context.Context, repo, previousBase string) error {
	base := TeamBaseCommit(ctx, repo)
	if base == "" {
		return nil
	}
	if previousBase != "" && previousBase != base && !teamRelated(ctx, repo, previousBase, base) {
		if _, err := teamGit(ctx, repo, "update-ref", "refs/team/archive/"+previousBase+"/base", previousBase); err != nil {
			return err
		}
	}
	raw, err := teamGit(ctx, repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/team/")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		ref, commit := fields[0], fields[1]
		if ref == "refs/team/base" || strings.HasPrefix(ref, "refs/team/archive/") {
			continue
		}
		if teamRelated(ctx, repo, commit, base) {
			continue
		}
		archive := "refs/team/archive/" + commit + "/" + strings.TrimPrefix(ref, "refs/team/")
		if _, err := teamGit(ctx, repo, "update-ref", archive, commit); err != nil {
			return err
		}
		// Compare-and-delete never removes a newer push racing this observation.
		if _, err := teamGit(ctx, repo, "update-ref", "-d", ref, commit); err != nil {
			return fmt.Errorf("archive prior-source ref %s: %w", ref, err)
		}
	}
	return nil
}

// Cached source metadata is local housekeeping, never a mutation of an existing
// worktree's branch or files. It gives callers an actionable source-switch notice.
func RecordTeamSourceSwitch(ctx context.Context, repo, previous, active string) error {
	if filepath.Clean(previous) == filepath.Clean(active) {
		return nil
	}
	if _, err := os.Stat(previous); os.IsNotExist(err) {
		return nil
	}
	return RecordTeamSyncNotice(ctx, repo, active, "source", fmt.Sprintf("项目已切换到无共同历史的新源。当前使用 `%s`；旧工作区 `%s`、原分支和未提交成果保持原样。历史已发布成果可执行 `teamctl git sync` 后查阅 `origin/archive/...`；请勿自动合并无关项目。系统物理分支可带team-source前缀，`teamctl git push`仍发布到原逻辑分支。", active, previous))
}
