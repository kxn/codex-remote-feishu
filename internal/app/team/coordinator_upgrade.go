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

func (c *Coordinator) deferLaunchForUpgrade(ctx context.Context, handle *activeRunHandle, pid int, reason string) {
	now := c.cfg.Now().UTC()
	c.tokens.RevokeByRun(handle.run.ID, reason)
	c.releaseRunToken(handle, handle.run.ProjectID, handle.run.RoleID)
	c.sendIntents.ClearTyping(ctx, handle.run.ID)
	_ = c.guards.FinishRun(handle.run.ID, RunFailed, now)
	if pid > 0 {
		_ = c.runtime.Stop(ctx, handle.run.CarrierInstanceID, pid, time.Second)
	}
	_ = c.store.FinishRun(ctx, handle.run.ID, RunFailed, "", reason)
	c.removeActiveRun(handle.run.ID)
	handle.closeDone()
	c.NotifyStatusCard(handle.run.ProjectID, true)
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
		if h == nil {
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
