package node

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

type cliStreamAccumulator struct {
	backend        string
	sessionID      string
	lastPhase      string
	assistantParts []string
	resultText     string
	errMessages    []string
	plainLines     []string
	turnFinished   bool
}

func newCLIStreamAccumulator(backend string) *cliStreamAccumulator {
	return &cliStreamAccumulator{backend: strings.ToLower(strings.TrimSpace(backend))}
}

func (a *cliStreamAccumulator) isStructured() bool {
	return a.backend == "codex" || a.backend == "claude"
}

func (a *cliStreamAccumulator) ConsumeLine(line, runID string, emit func(team.RunStreamEvent)) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return
	}
	if !a.isStructured() || !strings.HasPrefix(trimmed, "{") {
		if a.isStructured() && isBenignCLINoiseLine(trimmed) {
			return
		}
		a.plainLines = append(a.plainLines, line)
		if !a.isStructured() && emit != nil {
			emit(team.RunStreamEvent{
				RunID:  runID,
				Kind:   "delta",
				ItemID: "final",
				Text:   line + "\n",
			})
		}
		return
	}

	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		a.plainLines = append(a.plainLines, line)
		return
	}

	switch a.backend {
	case "codex":
		a.consumeCodexEvent(obj, runID, emit)
	case "claude":
		a.consumeClaudeEvent(obj, runID, emit)
	}
}

func (a *cliStreamAccumulator) consumeCodexEvent(obj map[string]any, runID string, emit func(team.RunStreamEvent)) {
	evType, _ := obj["type"].(string)
	switch evType {
	case "thread.started":
		if tid, _ := obj["thread_id"].(string); strings.TrimSpace(tid) != "" {
			a.sessionID = strings.TrimSpace(tid)
		}
	case "item.started":
		item, _ := obj["item"].(map[string]any)
		if item == nil {
			return
		}
		switch item["type"] {
		case "reasoning":
			a.emitPhase(emit, runID, "思考中…")
		case "command_execution", "mcp_tool_call", "file_change":
			a.emitPhase(emit, runID, "执行工具中…")
		}
	case "item.completed":
		item, _ := obj["item"].(map[string]any)
		if item == nil {
			return
		}
		itemType, _ := item["type"].(string)
		switch itemType {
		case "agent_message":
			if txt, _ := item["text"].(string); strings.TrimSpace(txt) != "" {
				a.assistantParts = append(a.assistantParts, strings.TrimSpace(txt))
			}
		case "reasoning":
			a.emitPhase(emit, runID, "思考中…")
		case "command_execution", "mcp_tool_call", "file_change":
			a.emitPhase(emit, runID, "执行工具中…")
		case "error":
			if msg, _ := item["message"].(string); strings.TrimSpace(msg) != "" && !strings.Contains(msg, "Model metadata for") {
				a.errMessages = append(a.errMessages, strings.TrimSpace(msg))
			}
		}
	case "turn.completed":
		a.turnFinished = true
	case "turn.failed", "error":
		if evType == "turn.failed" {
			a.turnFinished = true
		}
		if errObj, _ := obj["error"].(map[string]any); errObj != nil {
			if msg, _ := errObj["message"].(string); strings.TrimSpace(msg) != "" {
				a.errMessages = append(a.errMessages, strings.TrimSpace(msg))
			}
		} else if msg, _ := obj["message"].(string); strings.TrimSpace(msg) != "" {
			a.errMessages = append(a.errMessages, strings.TrimSpace(msg))
		}
		if evType == "turn.failed" && len(a.errMessages) == 0 {
			a.errMessages = append(a.errMessages, "turn failed")
		}
	}
}

func (a *cliStreamAccumulator) consumeClaudeEvent(obj map[string]any, runID string, emit func(team.RunStreamEvent)) {
	if sid, _ := obj["session_id"].(string); strings.TrimSpace(sid) != "" {
		a.sessionID = strings.TrimSpace(sid)
	}
	evType, _ := obj["type"].(string)
	switch evType {
	case "system":
		if sub, _ := obj["subtype"].(string); sub == "thinking_tokens" {
			a.emitPhase(emit, runID, "思考中…")
		}
	case "assistant":
		msg, _ := obj["message"].(map[string]any)
		if msg == nil {
			return
		}
		content, _ := msg["content"].([]any)
		for _, rawBlock := range content {
			block, _ := rawBlock.(map[string]any)
			if block == nil {
				continue
			}
			bType, _ := block["type"].(string)
			switch bType {
			case "text":
				if txt, _ := block["text"].(string); strings.TrimSpace(txt) != "" {
					a.assistantParts = append(a.assistantParts, strings.TrimSpace(txt))
				}
			case "tool_use":
				name, _ := block["name"].(string)
				if strings.TrimSpace(name) != "" {
					a.emitPhase(emit, runID, "执行工具: "+strings.TrimSpace(name))
				} else {
					a.emitPhase(emit, runID, "执行工具中…")
				}
			}
		}
	case "result":
		a.turnFinished = true
		isErr, _ := obj["is_error"].(bool)
		resText, _ := obj["result"].(string)
		resText = strings.TrimSpace(resText)
		if isErr {
			if resText != "" {
				a.errMessages = append(a.errMessages, resText)
			} else {
				a.errMessages = append(a.errMessages, "claude turn failed")
			}
		} else if resText != "" {
			a.resultText = resText
		}
	}
}

func (a *cliStreamAccumulator) TurnFinished() bool {
	return a.turnFinished
}

func (a *cliStreamAccumulator) FinalText() string {
	if strings.TrimSpace(a.resultText) != "" {
		return strings.TrimSpace(a.resultText)
	}
	if len(a.assistantParts) > 0 {
		return strings.Join(a.assistantParts, "\n\n")
	}
	return strings.TrimSpace(strings.Join(a.plainLines, "\n"))
}

func (a *cliStreamAccumulator) SessionID(fallback string) string {
	if strings.TrimSpace(a.sessionID) != "" {
		return strings.TrimSpace(a.sessionID)
	}
	return strings.TrimSpace(fallback)
}

func (a *cliStreamAccumulator) ErrorSummary() string {
	return strings.Join(a.errMessages, "; ")
}

func (a *cliStreamAccumulator) emitPhase(emit func(team.RunStreamEvent), runID, text string) {
	trimmed := strings.TrimSpace(text)
	if emit == nil || trimmed == "" || a.lastPhase == trimmed {
		return
	}
	a.lastPhase = trimmed
	emit(team.RunStreamEvent{
		RunID: runID,
		Kind:  "phase",
		Text:  trimmed,
	})
}

func isBenignCLINoiseLine(line string) bool {
	return strings.HasPrefix(line, "Reading additional input from stdin") ||
		strings.HasPrefix(line, "WARNING:") ||
		strings.HasPrefix(line, "[claude-code:")
}

type cappedBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newCappedBuffer(maxBytes int) *cappedBuffer {
	return &cappedBuffer{max: maxBytes}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 || len(b.buf) < b.max {
		remain := b.max - len(b.buf)
		if b.max <= 0 || len(p) <= remain {
			b.buf = append(b.buf, p...)
		} else if remain > 0 {
			b.buf = append(b.buf, p[:remain]...)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]byte, len(b.buf))
	copy(out, b.buf)
	return out
}
