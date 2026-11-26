package projector

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/cardkit"
	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/texttags"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func ProjectNoticeContent(notice control.Notice) (string, []map[string]any) {
	return ProjectNoticeContentWithLifecycle(notice, "")
}

func ProjectNoticeContentWithLifecycle(notice control.Notice, daemonLifecycleID string) (string, []map[string]any) {
	elements := projectNoticeElements(notice)
	if len(notice.ActionButtons) == 0 {
		if len(elements) != 0 {
			return "", elements
		}
		return projectNoticeBody(notice), nil
	}
	if len(elements) == 0 {
		if body := projectNoticeBody(notice); body != "" {
			elements = []map[string]any{{
				"tag":     "markdown",
				"content": body,
			}}
		}
	}
	if buttons := pageButtons(notice.ActionButtons, notice.ActionBackend, daemonLifecycleID); len(buttons) != 0 {
		elements = appendCardFooterButtonGroup(elements, buttons)
	}
	if len(elements) != 0 {
		return "", elements
	}
	return projectNoticeBody(notice), nil
}

func projectNoticeElements(notice control.Notice) []map[string]any {
	if len(notice.Sections) == 0 {
		return nil
	}
	sections := make([]control.FeishuCardTextSection, 0, len(notice.Sections))
	for _, section := range notice.Sections {
		normalized := section.Normalized()
		if normalized.Label == "" && len(normalized.Lines) == 0 {
			continue
		}
		sections = append(sections, normalized)
	}
	if len(sections) == 0 {
		return nil
	}
	elements := make([]map[string]any, 0, len(sections)*2)
	return cardkit.AppendTextSections(elements, sections)
}

func projectNoticeBody(notice control.Notice) string {
	if len(notice.Sections) != 0 {
		return ""
	}
	if strings.HasPrefix(strings.TrimSpace(notice.Title), "链路错误") {
		return texttags.RenderSystemInlineTags(notice.Text)
	}
	switch notice.Code {
	case "debug_error", "surface_override_usage", "surface_access_usage", "message_recall_too_late":
		return texttags.RenderSystemInlineTags(notice.Text)
	default:
		return notice.Text
	}
}
