package gitworkspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/app/workspacestatus"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

var repositoryLocks sync.Map

// LockRepository serializes mirror fetch/ref/worktree mutations within this process.
func LockRepository(repo string) func() {
	key, _ := filepath.Abs(repo)
	if real, err := filepath.EvalSymlinks(key); err == nil {
		key = real
	}
	entry, _ := repositoryLocks.LoadOrStore(key, &sync.Mutex{})
	mu := entry.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func teamGit(ctx context.Context, repo string, args ...string) (string, error) {
	cmd := execlaunch.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	PrepareCommand(cmd)
	raw, err := cmd.CombinedOutput()
	out := strings.TrimSpace(execlaunch.DecodeConsoleOutput(raw))
	if err != nil {
		return out, fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, out)
	}
	return out, nil
}

func teamCommit(ctx context.Context, repo, ref string) string {
	if ref == "" {
		return ""
	}
	out, err := teamGit(ctx, repo, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return out
}

func teamAncestor(ctx context.Context, repo, ancestor, descendant string) bool {
	_, err := teamGit(ctx, repo, "merge-base", "--is-ancestor", ancestor, descendant)
	return err == nil
}

// TeamWorktree restores the latest available branch on either Hub or Edge.
// Existing work and both sides of a divergence stay available. Recoverable sync
// problems become an agent-visible report rather than blocking task startup. Caller must check existing destinations belong
// to repo; the repository lock also protects new mirror worktree allocation.
func TeamWorktree(ctx context.Context, repo, dest, branch, explicitBase string) (string, error) {
	unlock := LockRepository(repo)
	defer unlock()
	return teamWorktree(ctx, repo, dest, branch, explicitBase)
}

func teamWorktree(ctx context.Context, repo, dest, branch, explicitBase string) (string, error) {
	if _, err := teamGit(ctx, repo, "check-ref-format", "--branch", branch); err != nil {
		return "", err
	}
	if err := ensureTeamWorkspaceExcludes(ctx, repo); err != nil {
		return "", err
	}
	if err := reconcileTeamSource(ctx, repo, ""); err != nil {
		return "", err
	}
	logicalBranch := TeamLogicalBranch(branch)
	branch = TeamPhysicalBranch(ctx, repo, logicalBranch)
	local := teamCommit(ctx, repo, "refs/heads/"+branch)
	relay := teamCommit(ctx, repo, "refs/team/"+logicalBranch)
	target := local
	divergent := false
	if local != "" && relay != "" && local != relay {
		switch {
		case teamAncestor(ctx, repo, local, relay):
			target = relay
		case teamAncestor(ctx, repo, relay, local): // Preserve unpushed local commits.
		default:
			divergent = true
		}
	} else if relay != "" {
		target = relay
	}
	if target == "" {
		if strings.TrimSpace(explicitBase) != "" {
			target = teamCommit(ctx, repo, strings.TrimSpace(explicitBase))
			if target == "" {
				return "", fmt.Errorf("base commit %s is unavailable", explicitBase)
			}
		} else {
			target = teamCommit(ctx, repo, "refs/team/base")
			if target == "" {
				target = teamCommit(ctx, repo, "HEAD")
			}
		}
	}
	if target == "" {
		return "", fmt.Errorf("repository %s has no base commit", repo)
	}
	_, statErr := os.Stat(filepath.Join(dest, ".git"))
	if statErr != nil {
		if !os.IsNotExist(statErr) {
			return "", statErr
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return "", err
		}
		if _, err := teamGit(ctx, repo, "worktree", "prune"); err != nil {
			return "", err
		}
		if err := detachTeamSiblings(ctx, repo, branch, dest); err != nil {
			return "", err
		}
		args := []string{"worktree", "add", dest, branch}
		if local == "" {
			args = []string{"worktree", "add", "-b", branch, dest, target}
		}
		if _, err := teamGit(ctx, repo, args...); err != nil {
			return "", err
		}
	}
	current := teamCommit(ctx, dest, "HEAD")
	currentBranch, _ := teamGit(ctx, dest, "symbolic-ref", "--short", "HEAD")
	recoverAtCurrent := func(incoming, reason string) (string, error) {
		ref, err := retainIncomingTeamBranch(ctx, repo, incoming)
		if err != nil {
			return "", err
		}
		notice := fmt.Sprintf("## Git同步待处理\n当前工作目录和已有修改已保留，可以继续任务。\n请求分支：`%s`；当前分支：`%s`；当前提交：`%s`。\n传入提交已保留在本地分支 `%s`。\n原因：%s\n请先检查 `git status` 和 `git diff %s`，处理当前修改后执行 `git merge %s`，解决真实冲突并验证后再发布成果。", branch, currentBranch, current, ref, reason, ref, ref)
		if err := RecordTeamSyncNotice(ctx, repo, dest, "git", notice); err != nil {
			return "", err
		}
		return current, nil
	}
	if current == "" {
		return "", fmt.Errorf("worktree %s has no runnable commit", dest)
	}
	if currentBranch != branch {
		status, err := teamGit(ctx, dest, "status", "--porcelain")
		if err != nil {
			return "", err
		}
		if status != "" {
			return recoverAtCurrent(target, "原工作树仍有未提交成果，本次没有切换分支或覆盖文件")
		}
		if currentBranch == "" && !teamAncestor(ctx, repo, current, target) {
			if _, err := retainIncomingTeamBranch(ctx, repo, current); err != nil {
				return "", err
			}
		}
		if err := detachTeamSiblings(ctx, repo, branch, dest); err != nil {
			return recoverAtCurrent(target, err.Error())
		}
		args := []string{"checkout", "--no-overwrite-ignore", branch}
		if local == "" {
			args = []string{"checkout", "--no-overwrite-ignore", "-b", branch, target}
		}
		if _, err := teamGit(ctx, dest, args...); err != nil {
			return recoverAtCurrent(target, err.Error())
		}
		current = teamCommit(ctx, dest, "HEAD")
		currentBranch = branch
	}
	if divergent {
		status, err := teamGit(ctx, dest, "status", "--porcelain")
		if err != nil {
			return "", err
		}
		if status != "" {
			return recoverAtCurrent(relay, "本地和中继均有新提交，且本地还有未提交成果；两边内容均已保留，交给本轮任务整合")
		}
		ref, err := retainIncomingTeamBranch(ctx, repo, relay)
		if err != nil {
			return "", err
		}
		// Attempt a real merge only from a clean tree. Failed merges are aborted, so
		// no new conflict markers or half-finished merges masquerade as a ready tree.
		if _, err := teamGit(ctx, dest, "-c", "user.name=Codex Remote", "-c", "user.email=team@localhost", "merge", "--no-edit", "--no-ff", "--no-overwrite-ignore", ref); err != nil {
			if teamCommit(ctx, dest, "MERGE_HEAD") != "" {
				if _, abortErr := teamGit(ctx, dest, "merge", "--abort"); abortErr != nil {
					return "", fmt.Errorf("merge failed (%v) and could not restore the worktree: %w", err, abortErr)
				}
			}
			return recoverAtCurrent(relay, err.Error())
		}
	} else if current != target {
		if _, err := teamGit(ctx, dest, "merge", "--ff-only", "--no-overwrite-ignore", target); err != nil {
			return recoverAtCurrent(target, err.Error())
		}
	}
	if err := RecordTeamSyncNotice(ctx, repo, dest, "git", ""); err != nil {
		return "", err
	}
	return teamCommit(ctx, dest, "HEAD"), nil
}

func retainIncomingTeamBranch(ctx context.Context, repo, commit string) (string, error) {
	ref := "team-sync/incoming/" + commit
	_, err := teamGit(ctx, repo, "update-ref", "refs/heads/"+ref, commit)
	return ref, err
}

// RecordTeamSyncNotice reports cached/conflicting source use without making its
// generated report appear as an uncommitted user change in any linked worktree.
func RecordTeamSyncNotice(ctx context.Context, repo, dest, kind, notice string) error {
	if strings.TrimSpace(notice) != "" {
		if err := ensureTeamWorkspaceExcludes(ctx, repo); err != nil {
			return err
		}
	}
	return workspacestatus.Write(dest, kind, notice)
}

func ensureTeamWorkspaceExcludes(ctx context.Context, repo string) error {
	exclude, err := teamGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return err
	}
	raw, readErr := os.ReadFile(exclude)
	if readErr != nil && !os.IsNotExist(readErr) {
		return readErr
	}
	var missing []string
	for _, rule := range []string{"/" + workspacestatus.Directory + "/", "/.team-attachments/"} {
		if !strings.Contains("\n"+string(raw)+"\n", "\n"+rule+"\n") {
			missing = append(missing, rule)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(exclude), 0755); err != nil {
		return err
	}
	file, err := os.OpenFile(exclude, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString("\n" + strings.Join(missing, "\n") + "\n")
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func detachTeamSiblings(ctx context.Context, repo, branch, keep string) error {
	raw, err := teamGit(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	var path, ref string
	flush := func() error {
		if path != "" && ref == "refs/heads/"+branch && filepath.Clean(path) != filepath.Clean(keep) {
			// Detaching retains all files and commits in the sibling for review/task
			// handoff without using worktree add -B to reset its branch underneath it.
			if _, err := teamGit(ctx, path, "checkout", "--detach"); err != nil {
				return err
			}
		}
		path = ""
		ref = ""
		return nil
	}
	for _, line := range strings.Split(raw, "\n") {
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
		} else if strings.HasPrefix(line, "worktree ") {
			path = strings.TrimPrefix(line, "worktree ")
		} else if strings.HasPrefix(line, "branch ") {
			ref = strings.TrimPrefix(line, "branch ")
		}
	}
	return flush()
}
