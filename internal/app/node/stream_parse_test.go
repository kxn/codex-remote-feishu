package node

import (
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestCLIStreamAccumulatorCodexJSON(t *testing.T) {
	acc := newCLIStreamAccumulator("codex")
	var events []team.RunStreamEvent
	emit := func(ev team.RunStreamEvent) { events = append(events, ev) }

	lines := []string{
		"WARNING: proceeding, even though we could not create PATH aliases",
		"Reading additional input from stdin...",
		`{"type":"thread.started","thread_id":"01a23ecc-884f-7102-bc0c-f092f10af59b"}`,
		`{"type":"item.completed","item":{"id":"item_0","type":"error","message":"Model metadata for foo not found. Defaulting to fallback metadata"}}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"reasoning","text":"thinking"}}`,
		`{"type":"item.completed","item":{"id":"item_2","type":"command_execution","command":"hostname"}}`,
		`{"type":"item.completed","item":{"id":"item_3","type":"agent_message","text":"PONG"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":2}}`,
	}
	for _, line := range lines {
		acc.ConsumeLine(line, "run-1", emit)
	}

	if got := acc.SessionID(""); got != "01a23ecc-884f-7102-bc0c-f092f10af59b" {
		t.Fatalf("SessionID = %q, want thread_id", got)
	}
	if got := acc.FinalText(); got != "PONG" {
		t.Fatalf("FinalText = %q, want PONG", got)
	}
	if got := acc.ErrorSummary(); got != "" {
		t.Fatalf("unexpected ErrorSummary for benign metadata warning: %q", got)
	}
	if len(events) != 2 || events[0].Kind != "phase" || events[1].Kind != "phase" {
		t.Fatalf("expected 2 phase events, got %+v", events)
	}
}

func TestCLIStreamAccumulatorClaudeStreamJSON(t *testing.T) {
	acc := newCLIStreamAccumulator("claude")
	var events []team.RunStreamEvent
	emit := func(ev team.RunStreamEvent) { events = append(events, ev) }

	lines := []string{
		`{"type":"system","subtype":"init","session_id":"d7ef13c8-9b4b-459a-82a6-22ef3c894c85"}`,
		`{"type":"system","subtype":"thinking_tokens","session_id":"d7ef13c8-9b4b-459a-82a6-22ef3c894c85"}`,
		`{"type":"system","subtype":"thinking_tokens","session_id":"d7ef13c8-9b4b-459a-82a6-22ef3c894c85"}`,
		`{"type":"system","subtype":"thinking_tokens","session_id":"d7ef13c8-9b4b-459a-82a6-22ef3c894c85"}`,
		`[claude-code:unrecognized_model] {"model":"foo"}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash"}]},"session_id":"d7ef13c8-9b4b-459a-82a6-22ef3c894c85"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Intermediate"}]},"session_id":"d7ef13c8-9b4b-459a-82a6-22ef3c894c85"}`,
		`{"type":"result","is_error":false,"result":"Final answer","session_id":"d7ef13c8-9b4b-459a-82a6-22ef3c894c85"}`,
	}
	for _, line := range lines {
		acc.ConsumeLine(line, "run-2", emit)
	}

	if got := acc.SessionID(""); got != "d7ef13c8-9b4b-459a-82a6-22ef3c894c85" {
		t.Fatalf("SessionID = %q", got)
	}
	if got := acc.FinalText(); got != "Final answer" {
		t.Fatalf("FinalText = %q, want 'Final answer' (no duplication)", got)
	}
	if len(events) != 2 || events[0].Text != "思考中…" || !strings.Contains(events[1].Text, "Bash") {
		t.Fatalf("expected deduplicated thinking phase + Bash phase event, got %+v", events)
	}
}

func TestCLIStreamAccumulatorPlainTextDedup(t *testing.T) {
	acc := newCLIStreamAccumulator("opencode")
	var events []team.RunStreamEvent
	acc.ConsumeLine("hello", "run-3", func(ev team.RunStreamEvent) { events = append(events, ev) })
	acc.ConsumeLine("world", "run-3", func(ev team.RunStreamEvent) { events = append(events, ev) })

	if got := acc.FinalText(); got != "hello\nworld" {
		t.Fatalf("FinalText = %q", got)
	}
	for _, ev := range events {
		if ev.Kind != "delta" || ev.ItemID != "final" {
			t.Fatalf("expected ItemID='final' for dedup with StartRun final event, got %+v", ev)
		}
	}
}
