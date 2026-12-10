package acp

import (
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func antigravityDegradedResumePayload(sessionID string) map[string]any {
	return map[string]any{
		"sessionId": sessionID,
		"modes": map[string]any{
			"currentModeId": "default",
			"availableModes": []any{
				map[string]any{"id": "default", "name": "Default"},
				map[string]any{"id": "accept-edits", "name": "Accept edits"},
				map[string]any{"id": "plan", "name": "Plan"},
			},
		},
		"configOptions": []any{
			map[string]any{
				"id":           "mode",
				"name":         "Mode",
				"category":     "mode",
				"type":         "select",
				"currentValue": "default",
				"options": []any{
					map[string]any{"value": "default", "name": "Default"},
					map[string]any{"value": "accept-edits", "name": "Accept edits"},
					map[string]any{"value": "plan", "name": "Plan"},
				},
			},
		},
	}
}

func startResumedAntigravityPrompt(t *testing.T, tr *Translator, sessionID string, resumePayload map[string]any) any {
	t.Helper()
	startRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-resume",
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{Surface: "team:proj_test"},
		Target:    agentproto.Target{ThreadID: sessionID},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "continue"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(resume prompt): %v", err)
	}
	resumeReq := decodeJSONFrame(t, startRes.OutboundToChild[0])
	if resumeReq["method"] != "session/resume" {
		t.Fatalf("expected session/resume, got %#v", resumeReq)
	}
	readyRes, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      resumeReq["id"],
		"result":  resumePayload,
	}))
	if err != nil {
		t.Fatalf("ObserveServer(session/resume): %v", err)
	}
	if len(readyRes.OutboundToChild) == 0 {
		t.Fatalf("expected outbound session/prompt, got events=%#v", readyRes.Events)
	}
	promptReq := decodeJSONFrame(t, readyRes.OutboundToChild[0])
	if promptReq["method"] != "session/prompt" {
		t.Fatalf("expected session/prompt, got %#v", promptReq)
	}
	return promptReq["id"]
}

func findTurnCompletedEvent(events []agentproto.Event) (agentproto.Event, bool) {
	for _, ev := range events {
		if ev.Kind == agentproto.EventTurnCompleted {
			return ev, true
		}
	}
	return agentproto.Event{}, false
}

func TestAntigravityDegradedResumeInlineExecutorErrorFailsTurn(t *testing.T) {
	const sessionID = "44c98d12-617d-4548-8abf-8fa0360f3be1"
	tr := initAntigravityTranslator(t, TranslatorOptions{})
	promptID := startResumedAntigravityPrompt(t, tr, sessionID, antigravityDegradedResumePayload(sessionID))

	if _, err := tr.ObserveServer(mustLine(t, sessionUpdate(sessionID, map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content": map[string]any{
			"type": "text",
			"text": "\n⚠ failed to construct executor: unknown model key MODEL_PLACEHOLDER_M532: model not found\n",
		},
	}))); err != nil {
		t.Fatalf("ObserveServer(agent_message_chunk): %v", err)
	}

	res, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      promptID,
		"result":  map[string]any{"stopReason": "end_turn"},
	}))
	if err != nil {
		t.Fatalf("ObserveServer(prompt response): %v", err)
	}

	completed, ok := findTurnCompletedEvent(res.Events)
	if !ok {
		t.Fatalf("expected EventTurnCompleted, got %#v", res.Events)
	}
	if completed.Status != "failed" {
		t.Fatalf("completed.Status = %q, want failed", completed.Status)
	}
	if completed.Problem == nil {
		t.Fatalf("expected non-nil Problem on failed turn")
	}
	if completed.Problem.Code != agentproto.ErrCodeAntigravityInvalidModel {
		t.Fatalf("Problem.Code = %q, want %q", completed.Problem.Code, agentproto.ErrCodeAntigravityInvalidModel)
	}
	if completed.Problem.Retryable {
		t.Fatalf("expected non-retryable Problem, got %#v", completed.Problem)
	}
	if !strings.Contains(completed.Problem.Message, "模型目录") {
		t.Fatalf("expected message to mention missing model catalog, got %q", completed.Problem.Message)
	}
	if !agentproto.IsFatalBootErrorText(completed.Problem.Code + ": " + completed.Problem.Message) {
		t.Fatalf("expected fatal boot error classification for %#v", completed.Problem)
	}
	if tr.openSessions[sessionID] {
		t.Fatalf("expected openSessions[%q] to be cleared on degraded model catalog failure", sessionID)
	}

	// Subsequent prompt on the same persistent translator must re-run session/resume.
	nextRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-retry",
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{Surface: "team:proj_test"},
		Target:    agentproto.Target{ThreadID: sessionID},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "retry"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(next): %v", err)
	}
	nextReq := decodeJSONFrame(t, nextRes.OutboundToChild[0])
	if nextReq["method"] != "session/resume" {
		t.Fatalf("expected follow-up prompt to re-issue session/resume, got %#v", nextReq)
	}
}

func TestAntigravityInlineExecutorErrorVariantsWithCatalog(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		wantCode string
		wantMsg  string
	}{
		{
			name:     "unknown model with catalog",
			text:     "⚠ failed to construct executor: unknown model key MODEL_PLACEHOLDER_M532: model not found",
			wantCode: agentproto.ErrCodeAntigravityInvalidModel,
			wantMsg:  "模型不可用",
		},
		{
			name:     "auth required",
			text:     "⚠\uFE0F failed to construct executor: authentication required, please login",
			wantCode: agentproto.ErrCodeAntigravityAuthRequired,
			wantMsg:  "鉴权失败",
		},
		{
			name:     "generic executor failure",
			text:     "⚠ failed to construct executor: backend panic",
			wantCode: "antigravity_executor_failed",
			wantMsg:  "初始化失败",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const sessionID = "agy-ses-1"
			tr := initAntigravityTranslator(t, TranslatorOptions{})
			payload := antigravityRealSessionNewPayload()
			payload["sessionId"] = sessionID
			promptID := startResumedAntigravityPrompt(t, tr, sessionID, payload)

			if _, err := tr.ObserveServer(mustLine(t, sessionUpdate(sessionID, map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": tc.text},
			}))); err != nil {
				t.Fatalf("ObserveServer(chunk): %v", err)
			}
			res, err := tr.ObserveServer(mustLine(t, map[string]any{
				"jsonrpc": "2.0",
				"id":      promptID,
				"result":  map[string]any{"stopReason": "end_turn"},
			}))
			if err != nil {
				t.Fatalf("ObserveServer(prompt): %v", err)
			}
			completed, ok := findTurnCompletedEvent(res.Events)
			if !ok {
				t.Fatalf("expected EventTurnCompleted, got %#v", res.Events)
			}
			if completed.Status != "failed" || completed.Problem == nil {
				t.Fatalf("expected failed completion with problem, got %#v", completed)
			}
			if completed.Problem.Code != tc.wantCode || !strings.Contains(completed.Problem.Message, tc.wantMsg) {
				t.Fatalf("got problem=%#v, want code=%q msg containing %q", completed.Problem, tc.wantCode, tc.wantMsg)
			}
			if !tr.openSessions[sessionID] {
				t.Fatalf("expected openSessions[%q] to remain intact when model catalog was present", sessionID)
			}
		})
	}
}

func TestAntigravityInlineExecutorErrorFalsePositiveGuards(t *testing.T) {
	const quotedErr = "⚠ failed to construct executor: unknown model key MODEL_PLACEHOLDER_M532: model not found"

	t.Run("multiline reply quoting error completes", func(t *testing.T) {
		tr := initAntigravityTranslator(t, TranslatorOptions{})
		promptID := startResumedAntigravityPrompt(t, tr, "agy-ses-1", antigravityRealSessionNewPayload())
		_, _ = tr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": quotedErr + "\n已定位原因。"},
		})))
		res, err := tr.ObserveServer(mustLine(t, map[string]any{
			"jsonrpc": "2.0", "id": promptID, "result": map[string]any{"stopReason": "end_turn"},
		}))
		if err != nil {
			t.Fatal(err)
		}
		completed, _ := findTurnCompletedEvent(res.Events)
		if completed.Status != "completed" || completed.Problem != nil {
			t.Fatalf("expected multiline reply to complete normally, got %#v", completed)
		}
	})

	t.Run("reply after reasoning completes", func(t *testing.T) {
		tr := initAntigravityTranslator(t, TranslatorOptions{})
		promptID := startResumedAntigravityPrompt(t, tr, "agy-ses-1", antigravityRealSessionNewPayload())
		_, _ = tr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
			"sessionUpdate": "agent_thought_chunk",
			"content":       map[string]any{"type": "text", "text": "checking logs"},
		})))
		_, _ = tr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": quotedErr},
		})))
		res, err := tr.ObserveServer(mustLine(t, map[string]any{
			"jsonrpc": "2.0", "id": promptID, "result": map[string]any{"stopReason": "end_turn"},
		}))
		if err != nil {
			t.Fatal(err)
		}
		completed, _ := findTurnCompletedEvent(res.Events)
		if completed.Status != "completed" || completed.Problem != nil {
			t.Fatalf("expected reply with reasoning to complete normally, got %#v", completed)
		}
	})

	t.Run("reply after tool call completes", func(t *testing.T) {
		tr := initAntigravityTranslator(t, TranslatorOptions{})
		promptID := startResumedAntigravityPrompt(t, tr, "agy-ses-1", antigravityRealSessionNewPayload())
		_, _ = tr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "read-1",
			"kind":          "read",
			"status":        "completed",
			"rawInput":      map[string]any{"path": "README.md"},
		})))
		_, _ = tr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": quotedErr},
		})))
		res, err := tr.ObserveServer(mustLine(t, map[string]any{
			"jsonrpc": "2.0", "id": promptID, "result": map[string]any{"stopReason": "end_turn"},
		}))
		if err != nil {
			t.Fatal(err)
		}
		completed, _ := findTurnCompletedEvent(res.Events)
		if completed.Status != "completed" || completed.Problem != nil {
			t.Fatalf("expected reply with tool call to complete normally, got %#v", completed)
		}
	})

	t.Run("non-antigravity dialect completes", func(t *testing.T) {
		tr, promptID := startPromptedSession(t)
		_, _ = tr.ObserveServer(mustLine(t, sessionUpdate("ses_1", map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": quotedErr},
		})))
		res, err := tr.ObserveServer(mustLine(t, map[string]any{
			"jsonrpc": "2.0", "id": promptID, "result": map[string]any{"stopReason": "end_turn"},
		}))
		if err != nil {
			t.Fatal(err)
		}
		completed, _ := findTurnCompletedEvent(res.Events)
		if completed.Status != "completed" || completed.Problem != nil {
			t.Fatalf("expected opencode dialect to complete normally, got %#v", completed)
		}
	})

	t.Run("normal single-line warning completes", func(t *testing.T) {
		tr := initAntigravityTranslator(t, TranslatorOptions{})
		promptID := startResumedAntigravityPrompt(t, tr, "agy-ses-1", antigravityRealSessionNewPayload())
		_, _ = tr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "⚠ 注意：当前分支有未提交改动。"},
		})))
		res, err := tr.ObserveServer(mustLine(t, map[string]any{
			"jsonrpc": "2.0", "id": promptID, "result": map[string]any{"stopReason": "end_turn"},
		}))
		if err != nil {
			t.Fatal(err)
		}
		completed, _ := findTurnCompletedEvent(res.Events)
		if completed.Status != "completed" || completed.Problem != nil {
			t.Fatalf("expected normal warning reply to complete normally, got %#v", completed)
		}
	})
}
