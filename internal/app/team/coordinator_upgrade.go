package team

import (
	"context"
	"errors"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

// ErrBackendUpgradeInProgress indicates a backend CLI upgrade is actively
// running so team launches for that backend must be deferred/requeued without
// tripping the wake crash-loop breaker.
var ErrBackendUpgradeInProgress = errors.New("backend upgrade is in progress")

// ErrWorkspaceChanged retries preparation from current project facts before a model starts.
var ErrWorkspaceChanged = errors.New("workspace changed during preparation")

type backendUpgradeChecker interface {
	IsBackendUpgradeActive(agentproto.Backend) bool
}

func (c *Coordinator) isBackendUpgradeActive(backend agentproto.Backend) bool {
	if c == nil || c.runtime == nil {
		return false
	}
	if chk, ok := c.runtime.(backendUpgradeChecker); ok {
		return chk.IsBackendUpgradeActive(backend)
	}
	return false
}

func (c *Coordinator) deferPreparedLaunch(ctx context.Context, handle *activeRunHandle, pid int, reason string) {
	if handle == nil {
		return
	}
	run := c.snapshotHandleRun(handle)
	c.stopPreparedCarrier(ctx, run, pid, time.Second)
	c.finalizeActiveRun(ctx, run, handle, runFinalizeOptions{
		Status:           RunCanceled,
		Reason:           reason,
		RequeueInbox:     true,
		ReleaseWarm:      true,
		SkipCrashBreaker: true,
		SkipGuards:       true,
	})
}

func (c *Coordinator) HasActiveRunsForBackend(backend agentproto.Backend) bool {
	if c == nil {
		return false
	}
	target, ok := agentproto.ParseBackend(backend)
	if !ok {
		target = agentproto.BackendCodex
	}
	c.mu.Lock()
	for _, h := range c.activeRuns {
		if h == nil || NormalizeNodeID(h.run.NodeID) != LocalNodeID {
			continue
		}
		hb, ok := agentproto.ParseBackend(h.backend)
		if !ok {
			hb = agentproto.BackendCodex
		}
		if hb == target {
			c.mu.Unlock()
			return true
		}
	}
	c.mu.Unlock()
	if c.store == nil {
		return false
	}
	runs, err := c.store.ListActiveRuns(context.Background(), "")
	if err != nil {
		return false
	}
	for _, run := range runs {
		if NormalizeNodeID(run.NodeID) != LocalNodeID {
			continue
		}
		role, rErr := c.store.GetRole(context.Background(), run.RoleID)
		if rErr != nil {
			continue
		}
		rb, ok := agentproto.ParseBackend(agentproto.Backend(role.Backend))
		if !ok {
			rb = agentproto.BackendCodex
		}
		if rb == target {
			return true
		}
	}
	return false
}
