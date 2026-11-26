package claude

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (t *Translator) observePromptSuggestionMessage(message map[string]any) Result {
	if t.activeTurn != nil || len(t.pendingTurns) != 0 {
		return Result{}
	}
	turnID := strings.TrimSpace(t.lastFinishedTurnID)
	expectedThreadID := strings.TrimSpace(t.lastFinishedThreadID)
	t.lastFinishedTurnID = ""
	t.lastFinishedThreadID = ""
	if turnID == "" || expectedThreadID == "" {
		return Result{}
	}
	threadID := strings.TrimSpace(xutil.FirstNonEmpty(
		xutil.LookupStringFromAny(message["session_id"]),
		expectedThreadID,
		t.sessionID,
	))
	if threadID == "" || threadID != expectedThreadID {
		return Result{}
	}
	text := agentproto.NormalizePromptSuggestionText(xutil.LookupStringFromAny(message["suggestion"]))
	if text == "" {
		return Result{}
	}
	return Result{Events: []agentproto.Event{{
		Kind:     agentproto.EventPromptSuggestion,
		ThreadID: threadID,
		TurnID:   turnID,
		PromptSuggestion: &agentproto.PromptSuggestionEvent{
			SourceTurnID: turnID,
			Text:         text,
		},
	}}}
}
