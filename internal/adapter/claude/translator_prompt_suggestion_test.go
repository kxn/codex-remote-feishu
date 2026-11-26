package claude

import (
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestClaudeObservePromptSuggestionLifecycle(t *testing.T) {
	t.Run("emits suggestion after completed turn", func(t *testing.T) {
		tr := NewTranslator("inst-1")
		threadID, turnID := startClaudeTurn(t, tr, "default")

		observeClaude(t, tr, map[string]any{
			"type":       "result",
			"subtype":    "success",
			"session_id": threadID,
			"result":     "Done refactoring the parser.",
		})

		res := observeClaude(t, tr, map[string]any{
			"type":       "prompt_suggestion",
			"session_id": threadID,
			"suggestion": "Run the parser unit tests",
		})
		if len(res.Events) != 1 {
			t.Fatalf("expected 1 prompt suggestion event, got %#v", res.Events)
		}
		ev := res.Events[0]
		if ev.Kind != agentproto.EventPromptSuggestion {
			t.Fatalf("event kind = %q, want %q", ev.Kind, agentproto.EventPromptSuggestion)
		}
		if ev.ThreadID != threadID || ev.TurnID != turnID {
			t.Fatalf("event thread/turn = %s/%s, want %s/%s", ev.ThreadID, ev.TurnID, threadID, turnID)
		}
		if ev.PromptSuggestion == nil || ev.PromptSuggestion.SourceTurnID != turnID || ev.PromptSuggestion.Text != "Run the parser unit tests" {
			t.Fatalf("unexpected PromptSuggestion payload: %#v", ev.PromptSuggestion)
		}

		dup := observeClaude(t, tr, map[string]any{
			"type":       "prompt_suggestion",
			"session_id": threadID,
			"suggestion": "Duplicate after consume",
		})
		if len(dup.Events) != 0 {
			t.Fatalf("expected second suggestion for same turn to be ignored, got %#v", dup.Events)
		}
	})

	t.Run("ignored when turn failed or interrupted", func(t *testing.T) {
		tr := NewTranslator("inst-1")
		threadID, _ := startClaudeTurn(t, tr, "default")

		observeClaude(t, tr, map[string]any{
			"type":       "result",
			"subtype":    "error_during_execution",
			"session_id": threadID,
			"is_error":   true,
			"result":     "Execution failed",
		})

		res := observeClaude(t, tr, map[string]any{
			"type":       "prompt_suggestion",
			"session_id": threadID,
			"suggestion": "Retry the failed step",
		})
		if len(res.Events) != 0 {
			t.Fatalf("expected failed turn suggestion to be ignored, got %#v", res.Events)
		}

		tr2 := NewTranslator("inst-2")
		threadID2, turnID2 := startClaudeTurn(t, tr2, "default")
		if _, err := tr2.TranslateCommand(agentproto.Command{
			CommandID: "cmd-int",
			Kind:      agentproto.CommandTurnInterrupt,
			Target:    agentproto.Target{ThreadID: threadID2, TurnID: turnID2},
		}); err != nil {
			t.Fatalf("TranslateCommand interrupt: %v", err)
		}
		observeClaude(t, tr2, map[string]any{
			"type":       "result",
			"subtype":    "success",
			"session_id": threadID2,
			"result":     "Stopped",
		})
		res2 := observeClaude(t, tr2, map[string]any{
			"type":       "prompt_suggestion",
			"session_id": threadID2,
			"suggestion": "Continue",
		})
		if len(res2.Events) != 0 {
			t.Fatalf("expected interrupted turn suggestion to be ignored, got %#v", res2.Events)
		}
	})

	t.Run("ignored when new turn started session mismatched or invalid text", func(t *testing.T) {
		tr := NewTranslator("inst-1")
		threadID, _ := startClaudeTurn(t, tr, "default")
		observeClaude(t, tr, map[string]any{
			"type":       "result",
			"subtype":    "success",
			"session_id": threadID,
			"result":     "Done",
		})
		if _, err := tr.TranslateCommand(agentproto.Command{
			CommandID: "cmd-2",
			Kind:      agentproto.CommandPromptSend,
			Target:    agentproto.Target{ThreadID: threadID},
			Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "next"}}},
		}); err != nil {
			t.Fatalf("TranslateCommand second prompt: %v", err)
		}
		if res := observeClaude(t, tr, map[string]any{
			"type":       "prompt_suggestion",
			"session_id": threadID,
			"suggestion": "Late suggestion",
		}); len(res.Events) != 0 {
			t.Fatalf("expected late suggestion after new turn to be ignored, got %#v", res.Events)
		}

		trMismatch := NewTranslator("inst-3")
		threadID3, _ := startClaudeTurn(t, trMismatch, "default")
		observeClaude(t, trMismatch, map[string]any{
			"type":       "result",
			"subtype":    "success",
			"session_id": threadID3,
			"result":     "Done",
		})
		if res := observeClaude(t, trMismatch, map[string]any{
			"type":       "prompt_suggestion",
			"session_id": "other-session",
			"suggestion": "Wrong session",
		}); len(res.Events) != 0 {
			t.Fatalf("expected mismatched session suggestion to be ignored, got %#v", res.Events)
		}

		trBlank := NewTranslator("inst-4")
		threadID4, _ := startClaudeTurn(t, trBlank, "default")
		observeClaude(t, trBlank, map[string]any{
			"type":       "result",
			"subtype":    "success",
			"session_id": threadID4,
			"result":     "Done",
		})
		for _, bad := range []string{"", "   ", "NONE", "none"} {
			if res := observeClaude(t, trBlank, map[string]any{
				"type":       "prompt_suggestion",
				"session_id": threadID4,
				"suggestion": bad,
			}); len(res.Events) != 0 {
				t.Fatalf("expected invalid suggestion %q to be ignored, got %#v", bad, res.Events)
			}
		}
	})
}
