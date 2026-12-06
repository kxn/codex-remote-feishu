package feishu

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/markdown"
)

func TestFinalCardQuotedTablesKeepInlineCodeCells(t *testing.T) {
	tests := []struct{ name, source, want string }{
		{"body cell", "> | A | B |\n> | --- | --- |\n> | `x` | value |\n> | next | row |\n", "| A | B |\n| --- | --- |\n| `x` | value |\n| next | row |\n"},
		{"header cell", "> | `A` | B |\n> | --- | --- |\n> | x | value |\n", "| `A` | B |\n| --- | --- |\n| x | value |\n"},
		{"header and body cells", "> | `A > B` | C |\n> | --- | --- |\n> | `x` | `y` |\n> | next | row |\n", "| `A > B` | C |\n| --- | --- |\n| `x` | `y` |\n| next | row |\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderFinalCardMarkdown(tt.source); got != tt.want {
				t.Fatalf("table cells split across containers: got %q, want %q", got, tt.want)
			}
			if got := normalizeFinalCardSource(tt.source); got != tt.source {
				t.Fatalf("source changed: %q", got)
			}
		})
	}
}

func TestFinalCardQuotedTablesKeepMultilineCodeLiteral(t *testing.T) {
	tests := []string{
		"> `first\n> | A | B |\n> | --- | --- |\n> | value | row |\n> last`\n",
		"> `| A | B |\n> | --- | --- |\n> | value | row |`\n",
		"> ```text\n> | A | B |\n> | --- | --- |\n> | value | row |\n> ```\n",
	}
	for _, source := range tests {
		want := source
		if strings.HasPrefix(source, "> ```") {
			want = "```text\n| A | B |\n| --- | --- |\n| value | row |\n```\n"
		}
		if got := renderFinalCardMarkdown(source); got != want {
			t.Fatalf("literal table inside code changed: got %q, want %q", got, want)
		}
	}
}

func TestSplitFinalReplyQuotedTableKeepsInlineCodeCells(t *testing.T) {
	const rows = 1800
	source := "> | `A` | B |\n> | --- | --- |\n" + strings.Repeat("> | `CELL_CODE` | value |\n", rows) + "> | last | row |\n"
	chunks := splitFinalReplyBodies(source, "Final", "", nil)
	var original, rendered strings.Builder
	for _, chunk := range chunks {
		original.WriteString(chunk.sourceBody)
		rendered.WriteString(chunk.renderedBody)
		if strings.Contains(chunk.renderedBody, "> |") {
			t.Fatal("split table retained a quote prefix")
		}
	}
	if len(chunks) < 2 || original.String() != source || strings.Count(rendered.String(), "`CELL_CODE`") != rows {
		t.Fatal("table source or visible rows lost across cards")
	}
}

func TestFinalCardMarkdownKeepsImplicitContainerFenceEnd(t *testing.T) {
	tests := []struct{ name, source, want string }{
		{"quote ends", "> ```text\n> [inside](docs/inside.md)\n[outside](docs/outside.md)\n", "```text\n[inside](docs/inside.md)\n```\noutside (`docs/outside.md`)\n"},
		{"list inside quote ends", "> - ~~~text\n>   [inside](docs/inside.md)\n> after [outside](docs/outside.md)\n", "~~~text\n[inside](docs/inside.md)\n~~~\n> after outside (`docs/outside.md`)\n"},
		{"nested quote ends", "> > ```text\n> > [inside](docs/inside.md)\n> after [outside](docs/outside.md)\n", "```text\n[inside](docs/inside.md)\n```\n> after outside (`docs/outside.md`)\n"},
		{"following fence stays separate", "> ~~~text\n> [inside](docs/inside.md)\n[outside](docs/outside.md)\n\n```text\n[other](docs/other.md)\n```\n", "~~~text\n[inside](docs/inside.md)\n~~~\noutside (`docs/outside.md`)\n\n```text\n[other](docs/other.md)\n```\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderFinalCardMarkdown(tt.source); got != tt.want {
				t.Fatalf("implicit boundary lost: got %q, want %q", got, tt.want)
			}
			if got := normalizeFinalCardSource(tt.source); got != tt.source {
				t.Fatalf("source changed: %q", got)
			}
			chunks := splitFinalReplyBodies(tt.source, "Final", "", nil)
			if len(chunks) != 1 || chunks[0].sourceBody != tt.source || chunks[0].renderedBody != tt.want {
				t.Fatalf("projected output lost boundary or changed source: %#v", chunks)
			}
		})
	}
}

func TestSplitFinalReplyKeepsImplicitContainerFenceEnd(t *testing.T) {
	tests := []struct{ name, open, prefix, outside string }{
		{"quote ends", "> ```text\n", "> ", "[outside](docs/outside.md)\n"},
		{"list inside quote ends", "> - ~~~text\n", ">   ", "> after [outside](docs/outside.md)\n"},
		{"nested quote ends", "> > ```text\n", "> > ", "> after [outside](docs/outside.md)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const rows = 1
			source := strings.Repeat("padding before the code block\n", 1800) + tt.open + strings.Repeat(tt.prefix+"CODE [inside](docs/inside.md)\n", rows) + tt.outside
			chunks := splitFinalReplyBodies(source, "Final", "", nil)
			if len(chunks) < 2 {
				t.Fatal("fixture did not split")
			}
			var original, rendered strings.Builder
			codeRows := 0
			for _, chunk := range chunks {
				if !finalReplyChunkFits(chunk) {
					t.Fatal("chunk exceeds transport budget")
				}
				original.WriteString(chunk.sourceBody)
				rendered.WriteString(chunk.renderedBody)
				for _, segment := range markdown.SplitFenceSegments(chunk.renderedBody) {
					if strings.Contains(segment.Text, "outside") && segment.Fenced {
						t.Fatal("outside prose became code after splitting")
					}
					codeRows += strings.Count(segment.Text, "CODE [inside](docs/inside.md)")
				}
			}
			if original.String() != source {
				t.Fatal("display-only fence closure changed the split source")
			}
			if codeRows != rows || !strings.Contains(rendered.String(), "outside (`docs/outside.md`)") || strings.Contains(rendered.String(), "[outside](docs/outside.md)") {
				t.Fatal("split output lost literal code or outside link normalization")
			}
			if got := normalizeFinalCardSource(source); got != source {
				t.Fatal("source changed")
			}
		})
	}
}

func TestSplitFinalReplyQuotedMultilineCodeKeepsTableLiteral(t *testing.T) {
	const rows = 1800
	source := "> `first\n> | A | B |\n> | --- | --- |\n" + strings.Repeat("> | LITERAL_ROW | value |\n", rows) + "> last`\n"
	chunks := splitFinalReplyBodies(source, "Final", "", nil)
	var original, rendered strings.Builder
	for _, chunk := range chunks {
		original.WriteString(chunk.sourceBody)
		rendered.WriteString(chunk.renderedBody)
	}
	if len(chunks) < 2 || original.String() != source || strings.Count(rendered.String(), "> | LITERAL_ROW | value |") != rows {
		t.Fatal("multiline code span table syntax was lifted or lost across cards")
	}
}

func TestSplitFinalReplyKeepsImplicitFenceBoundaryAfterExplodingCode(t *testing.T) {
	for _, container := range []struct{ open, prefix, outside string }{
		{"> ~~~text\n", "> ", "[outside](docs/outside.md)\n"},
		{"> - ```text\n", ">   ", "> after [outside](docs/outside.md)\n"},
		{"> > ~~~text\n", "> > ", "> after [outside](docs/outside.md)\n"},
	} {
		const rows = 1700
		var input strings.Builder
		input.WriteString("Prefix prose.\n\n" + container.open)
		for n := 0; n < rows; n++ {
			fmt.Fprintf(&input, "%sROW_%04d [inside](docs/inside.md)\n", container.prefix, n)
		}
		input.WriteString(container.outside)
		source := input.String()
		chunks := splitFinalReplyBodies(source, "Final", "", nil)
		if len(chunks) < 2 {
			t.Fatal("fixture did not split")
		}
		var rendered, raw strings.Builder
		for _, chunk := range chunks {
			if !finalReplyChunkFits(chunk) {
				t.Fatal("oversized actual chunk")
			}
			rendered.WriteString(chunk.renderedBody)
			raw.WriteString(chunk.sourceBody)
			for _, segment := range markdown.SplitFenceSegments(chunk.renderedBody) {
				if strings.Contains(segment.Text, "ROW_") && !segment.Fenced {
					t.Fatal("split code row escaped fence")
				}
				if strings.Contains(segment.Text, "outside") && segment.Fenced {
					t.Fatal("outside prose swallowed after fence explosion")
				}
			}
		}
		for n := 0; n < rows; n++ {
			token := fmt.Sprintf("ROW_%04d [inside](docs/inside.md)", n)
			if strings.Count(rendered.String(), token) != 1 || strings.Count(raw.String(), token) != 1 {
				t.Fatalf("row lost/duplicated/rewritten: %s", token)
			}
		}
		if strings.Count(rendered.String(), "outside (`docs/outside.md`)") != 1 || strings.Count(raw.String(), container.outside) != 1 {
			t.Fatal("outside text lost/duplicated")
		}
	}
}
