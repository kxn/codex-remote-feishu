package node

import (
	"context"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

// Publishing a branch is idempotent. Retry delivery in the existing overall
// deadline instead of re-running the model or repeating its filesystem changes.
func pushCompletedRunBranch(ctx context.Context, cfg NodeConfig, req team.RunDispatchRequest) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(time.Duration(attempt) * 100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		lastErr = PushWorktreeBranchToRelay(ctx, cfg, req.ProjectID, req.WorkDir, req.WorktreeBranch)
		if lastErr == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return lastErr
}
