package acp

import (
	"fmt"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (t *Translator) observePromptResponse(pending pendingRPC, payload map[string]any, result Result) Result {
	turn := pending.Turn
	if turn == nil {
		turn = t.activeTurns[xutil.FirstNonEmpty(pending.Command.Target.ThreadID, t.currentSessionID)]
	}
	if turn == nil {
		return result
	}
	if pending.RequestID != "" && turn.PendingPromptRequests != nil {
		delete(turn.PendingPromptRequests, pending.RequestID)
	}
	if usage, ok := promptUsage(payload["usage"]); ok {
		result.Events = append(result.Events, t.updatePromptTurnUsage(turn.ThreadID, usage))
	}
	if len(turn.PendingPromptRequests) > 0 {
		return result
	}
	result.Events = append(result.Events, t.completeOpenTextItems(turn)...)
	stopReason := xutil.LookupStringFromAny(payload["stopReason"])
	status := statusFromStopReason(stopReason)
	completed := agentproto.Event{
		Kind:                 agentproto.EventTurnCompleted,
		CommandID:            turn.CommandID,
		ThreadID:             turn.ThreadID,
		TurnID:               turn.TurnID,
		Status:               status,
		TurnCompletionOrigin: agentproto.TurnCompletionOriginRuntime,
		Initiator:            turn.Initiator,
	}
	if unknownStopReason(stopReason) && !turn.HasObservableOutput {
		errMessage := "OpenCode 返回了空响应，请检查模型端点和协议配置。"
		if t.isAntigravity() {
			errMessage = "Antigravity 返回了空响应，请检查登录态和模型配置。"
		} else if t.isDeepSeek() {
			errMessage = "DeepSeek Harness 返回了空响应，请检查账号凭据和模型配置。"
		}
		problem := agentproto.ErrorInfo{
			Severity:         agentproto.ErrorSeverityError,
			Code:             t.dialectErrorCode("empty_response"),
			Layer:            "wrapper",
			Stage:            "observe_server",
			Operation:        "session/prompt",
			Message:          errMessage,
			Details:          fmt.Sprintf("ACP session/prompt returned stopReason=%q without observable output.", strings.TrimSpace(stopReason)),
			SurfaceSessionID: pending.Command.Origin.Surface,
			CommandID:        turn.CommandID,
			ThreadID:         turn.ThreadID,
			TurnID:           turn.TurnID,
		}.Normalize()
		completed.Status = "failed"
		completed.Problem = &problem
	} else if t.isAntigravity() && status == "completed" && !turn.HasToolActivity && !turn.HasReasoningOutput {
		session := t.sessions[turn.ThreadID]
		agentText := t.collectTurnAgentText(turn)
		if problem, matched := detectAntigravityInlineFatalError(agentText, session, pending, turn); matched {
			completed.Status = "failed"
			completed.Problem = &problem
			if len(session.ModelOptions) == 0 && len(session.AvailableCombinedModels) == 0 {
				delete(t.openSessions, turn.ThreadID)
				if t.currentSessionID == turn.ThreadID {
					t.currentSessionID = ""
				}
			}
		}
	}
	if turn.Traffic != "" {
		completed.TrafficClass = turn.Traffic
	}
	result.Events = append(result.Events, completed)
	turn.Completed = true
	result.OutboundToChild = append(result.OutboundToChild, t.cancelPendingPermissionsForSession(turn.ThreadID)...)
	t.dropTurnItems(turn)
	delete(t.activeTurns, turn.ThreadID)
	return result
}

func (t *Translator) collectTurnAgentText(turn *turnState) string {
	if t == nil || turn == nil {
		return ""
	}
	type textItem struct {
		key  string
		item *itemState
	}
	var items []textItem
	for key, item := range t.messageItems {
		if item == nil || item.ThreadID != turn.ThreadID || item.TurnID != turn.TurnID || item.Kind != "agent_message" {
			continue
		}
		items = append(items, textItem{key: key, item: item})
	}
	if len(items) == 0 {
		return ""
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].item.Order != items[j].item.Order {
			return items[i].item.Order < items[j].item.Order
		}
		return items[i].key < items[j].key
	})
	var b strings.Builder
	for _, entry := range items {
		b.WriteString(entry.item.Text.String())
	}
	return b.String()
}

// Antigravity ACP emits executor startup errors (such as missing model catalog
// during offline session/resume) as a single "⚠ failed to construct executor: ..."
// message chunk followed by stopReason="end_turn" rather than a JSON-RPC error.
func detectAntigravityInlineFatalError(agentText string, session sessionState, pending pendingRPC, turn *turnState) (agentproto.ErrorInfo, bool) {
	trimmed := strings.TrimSpace(agentText)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return agentproto.ErrorInfo{}, false
	}
	if !strings.HasPrefix(trimmed, "⚠") {
		return agentproto.ErrorInfo{}, false
	}
	body := strings.TrimPrefix(trimmed, "⚠")
	body = strings.TrimPrefix(body, "\uFE0F")
	body = strings.TrimSpace(body)
	lower := strings.ToLower(body)
	const prefix = "failed to construct executor:"
	if !strings.HasPrefix(lower, prefix) {
		return agentproto.ErrorInfo{}, false
	}

	var code, msg string
	switch {
	case strings.Contains(lower, "invalid model") ||
		strings.Contains(lower, "unknown model") ||
		(strings.Contains(lower, "model") && strings.Contains(lower, "not found")):
		code = agentproto.ErrCodeAntigravityInvalidModel
		if len(session.ModelOptions) == 0 && len(session.AvailableCombinedModels) == 0 {
			msg = "Antigravity 未加载到可用模型目录（可能是断网或服务异常导致会话恢复降级），无法构建执行器：" + body
		} else {
			msg = "Antigravity 模型不可用，无法构建执行器：" + body
		}
	case strings.Contains(lower, "auth") ||
		strings.Contains(lower, "api key") ||
		strings.Contains(lower, "oauth") ||
		strings.Contains(lower, "login"):
		code = agentproto.ErrCodeAntigravityAuthRequired
		msg = "Antigravity 鉴权失败，无法构建执行器：" + body
	default:
		code = "antigravity_executor_failed"
		msg = "Antigravity 执行器初始化失败：" + body
	}

	return agentproto.ErrorInfo{
		Severity:         agentproto.ErrorSeverityError,
		Code:             code,
		Layer:            "wrapper",
		Stage:            "observe_server",
		Operation:        "session/prompt",
		Message:          msg,
		Details:          trimmed,
		SurfaceSessionID: pending.Command.Origin.Surface,
		CommandID:        turn.CommandID,
		ThreadID:         turn.ThreadID,
		TurnID:           turn.TurnID,
		Retryable:        false,
	}.Normalize(), true
}

func (t *Translator) dropTurnItems(turn *turnState) {
	if turn == nil {
		return
	}
	for key, item := range t.messageItems {
		if item == nil || item.ThreadID != turn.ThreadID || item.TurnID != turn.TurnID {
			continue
		}
		delete(t.messageItems, key)
	}
}

func (t *Translator) completeOpenTextItems(turn *turnState) []agentproto.Event {
	if turn == nil {
		return nil
	}
	type pendingItem struct {
		key  string
		item *itemState
	}
	var pending []pendingItem
	for key, item := range t.messageItems {
		if item == nil || item.ThreadID != turn.ThreadID || item.TurnID != turn.TurnID || !item.Started || item.Completed {
			continue
		}
		switch item.Kind {
		case "reasoning_summary", "agent_message":
			pending = append(pending, pendingItem{key: key, item: item})
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		left := textItemCompletionPriority(pending[i].item.Kind)
		right := textItemCompletionPriority(pending[j].item.Kind)
		if left != right {
			return left < right
		}
		if pending[i].item.Order != pending[j].item.Order {
			return pending[i].item.Order < pending[j].item.Order
		}
		return pending[i].key < pending[j].key
	})
	events := make([]agentproto.Event, 0, len(pending))
	for _, current := range pending {
		current.item.Completed = true
		events = append(events, t.annotateTurnEvent(turn, agentproto.Event{
			Kind:     agentproto.EventItemCompleted,
			ThreadID: turn.ThreadID,
			TurnID:   turn.TurnID,
			ItemID:   current.item.ItemID,
			ItemKind: current.item.Kind,
			Status:   "completed",
		}))
	}
	return events
}

func textItemCompletionPriority(kind string) int {
	switch kind {
	case "reasoning_summary":
		return 0
	case "agent_message":
		return 1
	default:
		return 2
	}
}
