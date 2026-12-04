package daemon

import (
	"strings"
	"sync"
)

type projectWorkspaceSourceKey struct {
	app       *App
	projectID string
}

var projectWorkspaceSourceLocks sync.Map

// Source binding and opportunistic base refresh are one per-project writer lane.
// Callers acquire before reading the project, so a queued old launch rereads the
// current binding rather than publishing an earlier source after a newer bind.
func (a *App) lockProjectWorkspaceSource(projectID string) func() {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return func() {}
	}
	key := projectWorkspaceSourceKey{app: a, projectID: projectID}
	entry, _ := projectWorkspaceSourceLocks.LoadOrStore(key, &sync.Mutex{})
	mu := entry.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}
