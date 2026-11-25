package daemon

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/surfaceresume"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
)

func surfaceResumeEntryAllowsBackgroundRecovery(entry surfaceresume.Entry) bool {
	return !surfaceResumeEntryIsFeishuGroup(entry)
}

func surfaceAllowsDaemonLifecycleNotice(surface *state.SurfaceConsoleRecord) bool {
	return !surfaceIsFeishuGroup(strings.TrimSpace(surfaceIDFromSurface(surface)))
}

func surfaceResumeEntryIsFeishuGroup(entry surfaceresume.Entry) bool {
	return surfaceIsFeishuGroup(strings.TrimSpace(entry.SurfaceSessionID))
}

func surfaceIDFromSurface(surface *state.SurfaceConsoleRecord) string {
	if surface == nil {
		return ""
	}
	return surface.SurfaceSessionID
}

func surfaceIsFeishuGroup(surfaceID string) bool {
	ref, ok := feishuidentity.ParseSurfaceRef(surfaceID)
	return ok && ref.IsChat()
}
