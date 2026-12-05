package daemon

import (
	"strings"
	"sync"
)

// Source binding and opportunistic base refresh are one per-project writer lane.
// Callers acquire before reading the project, so a queued old launch rereads the
// current binding rather than publishing an earlier source after a newer bind.
func (a *App) lockProjectWorkspaceSource(projectID string) func() {
	projectID = strings.TrimSpace(projectID)
	if a == nil || projectID == "" {
		return func() {}
	}
	a.workspaceSourceMu.Lock()
	if a.workspaceSourceLocks == nil {
		a.workspaceSourceLocks = map[string]*sync.Mutex{}
	}
	mu := a.workspaceSourceLocks[projectID]
	if mu == nil {
		mu = &sync.Mutex{}
		a.workspaceSourceLocks[projectID] = mu
	}
	a.workspaceSourceMu.Unlock()
	mu.Lock()
	return mu.Unlock
}
