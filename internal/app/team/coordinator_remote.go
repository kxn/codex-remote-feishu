package team

import (
	"context"
	"errors"
	"strings"
)

var (
	ErrNodeOffline            = errors.New("team: target execution node is offline")
	ErrOAuthDispatchForbidden = errors.New("ERR_OAUTH_DISPATCH_FORBIDDEN")
)

func (c *Coordinator) SetNodeOnlineChecker(fn func(nodeID string) bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.nodeOnlineFn = fn
	c.mu.Unlock()
}

func (c *Coordinator) SetRemoteProviderLookup(fn func(nodeID string) NodeProvider) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.remoteProviderFn = fn
	c.mu.Unlock()
}

func (c *Coordinator) isNodeOnline(nodeID string) bool {
	targetID := NormalizeNodeID(nodeID)
	if targetID == LocalNodeID {
		return true
	}
	if c == nil {
		return false
	}
	c.mu.Lock()
	fn := c.nodeOnlineFn
	c.mu.Unlock()
	if fn != nil {
		return fn(targetID)
	}
	if c.store != nil {
		if n, err := c.store.GetNode(context.Background(), targetID); err == nil {
			return n.Status == NodeOnline
		}
	}
	return false
}

func (c *Coordinator) RemoteNodeProvider(nodeID string) NodeProvider {
	targetID := NormalizeNodeID(nodeID)
	if targetID == LocalNodeID || c == nil {
		return nil
	}
	c.mu.Lock()
	fn := c.remoteProviderFn
	c.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(targetID)
}

func (c *Coordinator) deferTaskForOfflineNode(ctx context.Context, msg InboxMessage, nodeID string) {
	if c == nil || c.store == nil {
		return
	}
	if strings.TrimSpace(msg.TaskID) != "" {
		_ = c.store.UpdateTaskWaitingNode(ctx, msg.TaskID, nodeID, "node_offline:"+NormalizeNodeID(nodeID))
	}
	c.NotifyStatusCard(msg.ProjectID, true)
}

func (c *Coordinator) deferLaunchForOfflineNode(ctx context.Context, handle *activeRunHandle, pid int, nodeID string) {
	if handle == nil {
		return
	}
	if pid > 0 && c.runtime != nil {
		_ = c.runtime.Stop(ctx, handle.run.CarrierInstanceID, pid, 0)
	}
	if strings.TrimSpace(handle.run.TaskID) != "" && c.store != nil {
		_ = c.store.UpdateTaskWaitingNode(ctx, handle.run.TaskID, nodeID, "node_offline:"+NormalizeNodeID(nodeID))
	}
	c.finalizeActiveRun(ctx, handle.run, handle, runFinalizeOptions{
		Status:           RunCanceled,
		Reason:           "waiting_node:" + NormalizeNodeID(nodeID),
		RequeueInbox:     true,
		ReleaseWarm:      false,
		SkipGuards:       true,
		SkipCrashBreaker: true,
	})
}

// WakeWaitingNode transitions any TaskWaitingNode tasks assigned to nodeID back to pending
// and nudges the coordinator dispatcher immediately upon node reconnect.
func (c *Coordinator) WakeWaitingNode(ctx context.Context, nodeID string) int {
	if c == nil || c.store == nil {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	moved, err := c.store.RequeueWaitingNodeTasks(ctx, nodeID)
	if err != nil {
		return 0
	}
	c.Wake()
	return moved
}
