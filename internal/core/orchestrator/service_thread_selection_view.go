package orchestrator

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func (s *Service) threadSelectionWorkspaceScope(surface *state.SurfaceConsoleRecord) string {
	if surface == nil || !s.surfaceIsHeadless(surface) {
		return ""
	}
	if strings.TrimSpace(surface.AttachedInstanceID) == "" {
		return ""
	}
	return s.surfaceCurrentWorkspaceKey(surface)
}

func (s *Service) threadViewSelectableInCurrentScope(surface *state.SurfaceConsoleRecord, view *mergedThreadView) bool {
	workspaceKey := s.threadSelectionWorkspaceScope(surface)
	if workspaceKey == "" {
		return true
	}
	return mergedThreadWorkspaceClaimKey(view) == workspaceKey
}

func (s *Service) scopedMergedThreadViews(surface *state.SurfaceConsoleRecord) []*mergedThreadView {
	views := s.mergedThreadViews(surface)
	workspaceKey := s.threadSelectionWorkspaceScope(surface)
	if workspaceKey == "" {
		return views
	}
	scoped := make([]*mergedThreadView, 0, len(views))
	for _, view := range views {
		if s.threadViewSelectableInCurrentScope(surface, view) {
			scoped = append(scoped, view)
		}
	}
	return scoped
}

func (s *Service) threadOutsideCurrentWorkspaceTarget(surface *state.SurfaceConsoleRecord) resolvedThreadTarget {
	workspaceKey := s.threadSelectionWorkspaceScope(surface)
	text := "当前已接管其他工作区；请先发送 /list 切换工作区，再选择这个会话。"
	if workspaceKey != "" {
		text = "当前已接管工作区 " + workspaceKey + "。请先发送 /list 切换工作区，再选择这个会话。"
	}
	return resolvedThreadTarget{
		Mode:       threadAttachUnavailable,
		NoticeCode: "thread_outside_workspace",
		NoticeText: text,
	}
}

func (s *Service) threadSelectionStatus(surface *state.SurfaceConsoleRecord, view *mergedThreadView, allowCrossWorkspace bool) (string, bool) {
	if view == nil {
		return "", true
	}
	if surface != nil && surface.SelectedThreadID == view.ThreadID && s.surfaceOwnsThread(surface, view.ThreadID) {
		return "已接管", false
	}
	if owner := s.workspaceBusyOwnerForView(surface, view); owner != nil {
		return "所在 workspace 已被其他飞书会话接管", true
	}
	if view.BusyOwner != nil {
		return "已被其他飞书会话接管", true
	}
	if !s.mergedThreadViewHasCompatibleVisibleInstance(surface, view) {
		if strings.TrimSpace(threadCWD(view)) == "" {
			return "当前仅可见，暂不可直接接管", true
		}
		return "当前仅可见；后续将按恢复路径处理", false
	}
	target := s.resolveThreadTargetWithScope(surface, view.ThreadID, allowCrossWorkspace)
	switch target.Mode {
	case threadAttachCurrentVisible:
		if badge := codexLiveThreadStatusBadge(view.Thread); surface != nil && s.isCodexLiveSurface(surface) && badge != "" {
			return badge, false
		}
		return "可接管", false
	case threadAttachFreeVisible:
		if badge := codexLiveThreadStatusBadge(view.Thread); surface != nil && s.isCodexLiveSurface(surface) && badge != "" {
			return badge, false
		}
		if surface != nil &&
			s.surfaceIsHeadless(surface) &&
			strings.TrimSpace(surface.AttachedInstanceID) != "" &&
			target.Instance != nil &&
			isVSCodeInstance(target.Instance) {
			return "可接管，但被 VS Code 占用中，不建议", false
		}
		return "可接管", false
	case threadAttachReuseHeadless:
		return "可接管，将复用后台恢复", false
	case threadAttachCreateHeadless:
		return "可接管，将启动后台恢复", false
	default:
		if target.NoticeText != "" {
			return target.NoticeText, true
		}
		return "当前不可接管", true
	}
}
