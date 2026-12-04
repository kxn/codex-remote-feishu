package nodehub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/kxn/codex-remote-feishu/internal/app/gitworkspace"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

var ErrSourceReconciliationPending = errors.New("Git source was published; source-reference reconciliation is pending")

// NewSourceStagingRepo gives legacy nodes a private project ID for bootstrap.
// Late/canceled RPCs can only mutate this disposable repository, never the
// project's active base. Cleanup waits on its own receive lane asynchronously.
func (g *GitRelay) NewSourceStagingRepo(ctx context.Context) (string, string, func(), error) {
	id := "source-staging-" + uuid.NewString()
	dir, err := g.EnsureBareRepo(ctx, id)
	if err != nil {
		return "", "", func() {}, err
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			go func() {
				key := strings.TrimSuffix(filepath.Base(dir), ".git")
				rw := g.projectLock(key)
				rw.Lock()
				defer rw.Unlock()
				if err := os.RemoveAll(dir); err != nil {
					log.Printf("git source staging cleanup failed: %v", err)
					return
				}
				// No caller recreates a staging ID, and missing repositories are
				// rejected before HTTP lane lookup. Retire its lock allocation too.
				g.mu.Lock()
				if g.locks[key] == rw {
					delete(g.locks, key)
				}
				g.mu.Unlock()
			}()
		})
	}
	return id, dir, cleanup, nil
}

func (g *GitRelay) sourceGit(ctx context.Context, repo string, args ...string) (string, error) {
	allArgs := append([]string{"-C", repo}, args...)
	cmd := execlaunch.CommandContext(ctx, "git", allArgs...)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(execlaunch.DecodeConsoleOutput(out))
	if err != nil {
		return "", fmt.Errorf("git source operation failed: %w (%s)", err, text)
	}
	return text, nil
}

// PublishRepoRefToRelay captures an immutable source commit and publishes it in
// the active receive/source lane. The binding commit runs before reconciliation,
// so a failed persistence operation can restore the old base without touching
// existing role refs or worktrees.
func (g *GitRelay) PublishRepoRefToRelay(ctx context.Context, sourceRepo, sourceRef, bareDir string, commit func(string) error) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sha, err := g.sourceGit(ctx, sourceRepo, "rev-parse", "--verify", sourceRef+"^{commit}")
	if err != nil {
		return "", err
	}
	rw := g.projectLock(strings.TrimSuffix(filepath.Base(bareDir), ".git"))
	rw.Lock()
	defer rw.Unlock()
	published := false
	err = gitworkspace.UpdateTeamSource(ctx, bareDir, func() error {
		previous, err := g.sourceGit(ctx, bareDir, "for-each-ref", "--format=%(objectname)", "refs/team/base")
		if err != nil {
			return err
		}
		_, err = g.sourceGit(ctx, sourceRepo, "push", "--force", bareDir, sha+":refs/team/base")
		if err == nil && commit != nil {
			err = commit(sha)
		}
		if err == nil {
			published = true
			return nil
		}
		// A canceled local Git process may already have updated its ref. Repair
		// with a fresh bounded context, even if the publication deadline expired.
		repairCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if restoreErr := g.restorePublishedBase(repairCtx, bareDir, previous, sha); restoreErr != nil {
			return fmt.Errorf("source publication failed: %v; restoring the previous base also failed: %w", err, restoreErr)
		}
		return err
	})
	if err != nil {
		if published {
			return sha, fmt.Errorf("%w: %v", ErrSourceReconciliationPending, err)
		}
		return "", err
	}
	return sha, nil
}

func (g *GitRelay) restorePublishedBase(ctx context.Context, bareDir, previous, attempted string) error {
	actual, err := g.sourceGit(ctx, bareDir, "for-each-ref", "--format=%(objectname)", "refs/team/base")
	if err != nil {
		return err
	}
	if actual == previous {
		return nil
	}
	if actual != attempted {
		return fmt.Errorf("active base changed unexpectedly to %q; preserving it for recovery", actual)
	}
	args := []string{"update-ref", "refs/team/base", previous, attempted}
	if previous == "" {
		args = []string{"update-ref", "-d", "refs/team/base", attempted}
	}
	_, err = g.sourceGit(ctx, bareDir, args...)
	return err
}
