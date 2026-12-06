package feishu

import (
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
)

func TestFinalCardMarkdownRendersIndentedFencesAtColumnZero(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "path within numbered list",
			text: "1. Select a file.\n2. Paste:\n   ```text\n   /workspace/config.yaml\n   ```\n3. Open it.",
			want: "1. Select a file.\n2. Paste:\n```text\n/workspace/config.yaml\n```\n3. Open it.",
		},
		{
			name: "python relative indentation",
			text: "   ```python\n   if ready:\n       run()\n   ```\n",
			want: "```python\nif ready:\n    run()\n```\n",
		},
		{
			name: "blank and underindented lines",
			text: "   ```text\n   first\n \n  short\n\n     \n      relative\n   last  \n   ```",
			want: "```text\nfirst\n\nshort\n\n  \n   relative\nlast  \n```",
		},
		{
			name: "tab based outer indentation",
			text: " \t```python\n \tif ready:\n \t\trun()\n \t```\n",
			want: "```python\nif ready:\n\trun()\n```\n",
		},
		{
			name: "partially consumed tab retains its remaining columns",
			text: "   ```text\n\tvalue\n \tother\n   ```\n",
			want: "```text\n value\n other\n```\n",
		},
		{
			name: "top level fence stays byte for byte unchanged",
			text: "before\n```python\n  if ready:\n\trun()\n \n```\nafter",
			want: "before\n```python\n  if ready:\n\trun()\n \n```\nafter",
		},
		{
			name: "long fence preserves shorter fence in code",
			text: "before\n   ````text\n   ```\n   literal\n     `````\nafter",
			want: "before\n````text\n```\nliteral\n`````\nafter",
		},
		{
			name: "tilde fence",
			text: "  ~~~python\n  if ready:\n      run()\n  ~~~\n",
			want: "~~~python\nif ready:\n    run()\n~~~\n",
		},
		{
			name: "unclosed fence stays unclosed",
			text: "before\n   ```python\n   if ready:\n       run()",
			want: "before\n```python\nif ready:\n    run()",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderFinalCardMarkdown(tt.text); got != tt.want {
				t.Fatalf("unexpected rendered fence:\n got: %q\nwant: %q", got, tt.want)
			}
		})
	}
}

func TestProjectFinalAssistantIndentedFencePreservesSource(t *testing.T) {
	const source = "1. Select a file.\n2. Paste:\n   ```text\n   /workspace/config.yaml\n   ```\n3. Open it."
	const rendered = "1. Select a file.\n2. Paste:\n```text\n/workspace/config.yaml\n```\n3. Open it."
	if got := normalizeFinalCardSource(source); got != source {
		t.Fatalf("source normalization changed the original fence: %q", got)
	}
	ops := NewProjector().ProjectEvent("chat-1", eventcontract.Event{
		Kind: eventcontract.KindBlockCommitted,
		Block: &render.Block{
			Kind:  render.BlockAssistantMarkdown,
			Text:  source,
			Final: true,
		},
	})
	if len(ops) != 1 || ops[0].Kind != OperationSendCard {
		t.Fatalf("unexpected final operations: %#v", ops)
	}
	if got := ops[0].FinalSourceBody(); got != source {
		t.Fatalf("final source lost the original fence indentation: %q", got)
	}
	contents := renderedMarkdownElementContents(t, ops[0])
	if len(contents) != 1 || contents[0] != rendered {
		t.Fatalf("card payload did not contain the compatible fence: %#v", contents)
	}
}

func TestFinalCardMarkdownTopLevelFenceNormalizesIndentedClosing(t *testing.T) {
	const text = "before\n```python\n  if ready:\n\trun()  \n \n   ```\nafter"
	const want = "before\n```python\n  if ready:\n\trun()  \n \n```\nafter"
	if got := renderFinalCardMarkdown(text); got != want {
		t.Fatalf("unexpected top level fence rendering:\n got: %q\nwant: %q", got, want)
	}
}
