package node

import "context"

type nodeProcessObserverKey struct{}

// Process ownership stays in RunManager while both execution transports report
// their actual child PID through this private context hook.
func observeNodeProcess(ctx context.Context, pid int) {
	if observer, ok := ctx.Value(nodeProcessObserverKey{}).(func(int)); ok {
		observer(pid)
	}
}
