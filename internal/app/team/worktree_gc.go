package team

import (
	"context"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultWorktreeGCAge      = 24 * time.Hour
	defaultWorktreeGCInterval = 15 * time.Minute
)

func (c *Coordinator) effectiveWorktreeGCAge() time.Duration {
	if c != nil && c.cfg.WorktreeGCAge > 0 {
		return c.cfg.WorktreeGCAge
	}
	return defaultWorktreeGCAge
}

func (c *Coordinator) effectiveWorktreeGCInterval() time.Duration {
	if c != nil && c.cfg.WorktreeGCInterval > 0 {
		return c.cfg.WorktreeGCInterval
	}
	return defaultWorktreeGCInterval
}

// checkCompletedWorktreeGC reclaims isolated task worktrees for terminal
// done/canceled tasks after WorktreeGCAge while preserving GitBranch metadata
// and never touching active runs, failed/reopenable tasks, or persistent role worktrees.
func (c *Coordinator) checkCompletedWorktreeGC(ctx context.Context, now time.Time) {
	if c == nil || c.store == nil || c.workspaces == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	interval := c.effectiveWorktreeGCInterval()
	c.mu.Lock()
	if !c.lastWorktreeGC.IsZero() && now.Sub(c.lastWorktreeGC) < interval {
		c.mu.Unlock()
		return
	}
	c.lastWorktreeGC = now
	activeTaskIDs := map[string]bool{}
	activePaths := map[string]bool{}
	for _, h := range c.activeRuns {
		if h == nil || h.finalized {
			continue
		}
		if tid := strings.TrimSpace(h.run.TaskID); tid != "" {
			activeTaskIDs[tid] = true
		}
		if wp := strings.TrimSpace(h.run.WorktreePath); wp != "" {
			activePaths[filepath.Clean(wp)] = true
		}
	}
	c.mu.Unlock()

	if runs, err := c.store.ListActiveRuns(ctx, ""); err == nil {
		for _, r := range runs {
			if tid := strings.TrimSpace(r.TaskID); tid != "" {
				activeTaskIDs[tid] = true
			}
			if wp := strings.TrimSpace(r.WorktreePath); wp != "" {
				activePaths[filepath.Clean(wp)] = true
			}
		}
	}

	projects, err := c.store.ListProjects(ctx)
	if err != nil {
		return
	}
	gcAge := c.effectiveWorktreeGCAge()
	for _, proj := range projects {
		members, mErr := c.store.ListProjectMembers(ctx, proj.ID)
		if mErr == nil {
			for _, m := range members {
				if wp := strings.TrimSpace(m.WorktreePath); wp != "" {
					activePaths[filepath.Clean(wp)] = true
				}
			}
		}
		tasks, tErr := c.store.ListTasks(ctx, proj.ID)
		if tErr != nil {
			continue
		}
		for _, task := range tasks {
			if task.Status != TaskDone && task.Status != TaskCanceled {
				continue
			}
			wp := strings.TrimSpace(task.WorktreePath)
			if wp == "" || task.UpdatedAt.IsZero() {
				continue
			}
			if now.UTC().Sub(task.UpdatedAt.UTC()) < gcAge {
				continue
			}
			cleanWP := filepath.Clean(wp)
			if activeTaskIDs[task.ID] || activePaths[cleanWP] {
				continue
			}
			if root := strings.TrimSpace(proj.WorkspaceRoot); root != "" && cleanWP == filepath.Clean(root) {
				continue
			}
			if err := c.workspaces.RemoveMemberWorktree(ctx, proj, cleanWP); err != nil {
				continue
			}
			_ = c.store.ClearTaskWorktreePath(ctx, task.ID)
		}
	}
}
