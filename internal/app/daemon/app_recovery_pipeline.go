package daemon

import (
	"context"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
)

type surfaceRecoveryPipelineOptions struct {
	RunHeadlessRecovery              bool
	HandleEvents                     bool
	SyncAllSurfaceResumeState        bool
	SyncInstanceSurfaceResumeState   string
	SyncClaudeWorkspaceProfileState  bool
	SyncWorkspaceSurfaceContextFiles bool
}

func (a *App) runSurfaceRecoveryPipelineLocked(ctx context.Context, now time.Time, opts surfaceRecoveryPipelineOptions) []eventcontract.Event {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	events := []eventcontract.Event{}
	if opts.RunHeadlessRecovery {
		events = append(events, a.maybeRecoverHeadlessSurfacesLocked(now)...)
	}
	if opts.HandleEvents {
		a.handleUIEventsLocked(ctx, events)
		events = nil
	}
	if opts.SyncAllSurfaceResumeState {
		a.syncSurfaceResumeStateLocked(nil)
	}
	if opts.SyncInstanceSurfaceResumeState != "" {
		a.syncSurfaceResumeStateForInstanceLocked(opts.SyncInstanceSurfaceResumeState, nil)
	}
	if opts.SyncClaudeWorkspaceProfileState {
		a.syncClaudeWorkspaceProfileStateLocked()
	}
	if opts.SyncWorkspaceSurfaceContextFiles {
		a.syncWorkspaceSurfaceContextFilesLocked()
	}
	return events
}
