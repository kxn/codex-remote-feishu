package feishu

import (
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/markdown"
)

func TestSplitFinalReplyBodiesOversizedSingleLineWithTrailingNewlineTerminates(t *testing.T) {
	line := strings.Repeat("a", 40000) + "\n"
	chunks := splitFinalReplyBodies(line, "✅ 最后答复", "", nil)
	if len(chunks) < 2 {
		t.Fatalf("expected oversized single line to split into multiple chunks, got %d", len(chunks))
	}
	var rebuilt strings.Builder
	for i, chunk := range chunks {
		if !finalReplyChunkFitsWithTheme(chunk, cardThemeFinal) {
			t.Fatalf("chunk %d exceeds Feishu interactive card transport limit", i)
		}
		rebuilt.WriteString(chunk.sourceBody)
	}
	if rebuilt.String() != line {
		t.Fatalf("rebuilt source len=%d, want len=%d", rebuilt.Len(), len(line))
	}
}

func TestSplitFinalReplyBodiesOversizedSingleLineFenceKeepsBalancedClosingLines(t *testing.T) {
	payload := strings.Repeat("x", 40000)
	raw := "```text\n" + payload + "\n```\n"
	chunks := splitFinalReplyBodies(raw, "✅ 最后答复", "", nil)
	if len(chunks) < 2 {
		t.Fatalf("expected oversized fenced single line to split into multiple chunks, got %d", len(chunks))
	}
	var collected strings.Builder
	for i, chunk := range chunks {
		if !finalReplyChunkFitsWithTheme(chunk, cardThemeFinal) {
			t.Fatalf("chunk %d exceeds Feishu interactive card transport limit", i)
		}
		segments := markdown.SplitFenceSegments(chunk.renderedBody)
		if len(segments) != 1 || !segments[0].Fenced {
			t.Fatalf("chunk %d is not a single balanced fenced block: %#v", i, segments)
		}
		lines := strings.SplitAfter(chunk.renderedBody, "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		if len(lines) < 3 || !markdown.IsClosingFence(lines[len(lines)-1], '`', 3) {
			t.Fatalf("chunk %d closing fence is not on its own line: %q", i, chunk.renderedBody[max(0, len(chunk.renderedBody)-40):])
		}
		for _, inner := range lines[1 : len(lines)-1] {
			collected.WriteString(strings.TrimSuffix(inner, "\n"))
		}
	}
	if collected.String() != payload {
		t.Fatalf("collected payload len=%d, want %d", collected.Len(), len(payload))
	}
}

func TestFormatFinalCardMarkdownStrictClosingFenceProtectsInnerLinks(t *testing.T) {
	raw := "````markdown\n```go\n[inner](file:///tmp/inside.go)\n```\n````\n[outer](file:///tmp/outside.go)\n"
	formatted := FormatFinalCardMarkdown(raw)
	if !strings.Contains(formatted, "[inner](file:///tmp/inside.go)") {
		t.Fatalf("link inside fenced block with inner ```go must remain untouched, got:\n%s", formatted)
	}
	if strings.Contains(formatted, "[outer](file:///tmp/outside.go)") || !strings.Contains(formatted, "outer (`/tmp/outside.go`)") {
		t.Fatalf("outer link after nested fences should be neutralized, got:\n%s", formatted)
	}
}
