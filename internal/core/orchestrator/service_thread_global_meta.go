package orchestrator

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (s *Service) threadSelectionMetaText(surface *state.SurfaceConsoleRecord, view *mergedThreadView, status string) string {
	if view == nil {
		return ""
	}
	status = strings.TrimSpace(status)
	if surface != nil && surface.SelectedThreadID == view.ThreadID && s.surfaceOwnsThread(surface, view.ThreadID) {
		if status != "" {
			return status
		}
		return "已接管"
	}
	age := humanizeRelativeTime(s.now(), threadLastUsedAt(view))
	if strings.Contains(status, "VS Code 占用中") {
		if age != "" {
			return age + " · VS Code 占用中"
		}
		return "VS Code 占用中"
	}
	if status != "" && (strings.Contains(status, "其他飞书会话接管") || strings.Contains(status, "不可接管") || strings.Contains(status, "不存在") || strings.Contains(status, "切换工作区")) {
		return status
	}
	if surface != nil && s.isCodexLiveSurface(surface) {
		if badge := codexLiveThreadStatusBadge(view.Thread); badge != "" {
			if age != "" {
				return badge + " · " + age
			}
			return badge
		}
	}
	if age != "" {
		return age
	}
	return xutil.FirstNonEmpty(status, "时间未知")
}
