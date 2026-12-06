package feishu

import (
	"strings"
	"testing"
)

func TestFinalCardMarkdownFlattensUnsupportedContainers(t *testing.T) {
	tests := []struct{ name, source, want string }{
		{
			name:   "nested quotes retain both text lines",
			source: "> Outer\n> > Inner\n",
			want:   "> Outer\n> Inner\n",
		},
		{
			name:   "quoted code becomes standalone code with literal contents",
			source: "1. Code\n\n   > ~~~text\n   > [literal](docs/file.md)\n   >   a > b  \n   > ~~~\n",
			want:   "1. Code\n\n~~~text\n[literal](docs/file.md)\n  a > b  \n~~~\n",
		},
		{
			name:   "quoted table becomes standalone table",
			source: "> | A | B |\n> | --- | --- |\n> | Value | a > b |\n",
			want:   "| A | B |\n| --- | --- |\n| Value | a > b |\n",
		},
		{
			name:   "list continuation paragraph is separated from its heading",
			source: "6. **Heading**\n\n   Paragraph with `x > y`.\n",
			want:   "6. **Heading**\n\nParagraph with `x > y`.\n",
		},
		{
			name:   "plain list paragraph without quote characters",
			source: "1. **Heading**\n\n   Plain paragraph.\n",
			want:   "1. **Heading**\n\nPlain paragraph.\n",
		},
		{
			name:   "quoted code retains literal greater-than markers",
			source: "   > ```text\n   > > literal\n   >   relative\n   > ```\n",
			want:   "```text\n> literal\n  relative\n```\n",
		},
		{
			name:   "table-looking text inside a quoted multiline code span stays literal",
			source: "> `first\n> | A | B |\n> | --- | --- |\n> last`\n",
			want:   "> `first\n> | A | B |\n> | --- | --- |\n> last`\n",
		},
		{
			name:   "partial tab in a parent container retains remaining code columns",
			source: "> > - item\n> >   ```text\n> > \tvalue\n> >   ```\n",
			want:   "> - item\n```text\n  value\n```\n",
		},
		{
			name:   "deep list inside quote keeps code indentation",
			source: "> - First\n>   - Second\n>     ~~~python\n>     if ready:\n>         run()\n>     ~~~\n",
			want:   "> - First\n>   - Second\n~~~python\nif ready:\n    run()\n~~~\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderFinalCardMarkdown(tt.source); got != tt.want {
				t.Fatalf("incompatible display: got %q, want %q", got, tt.want)
			}
			if got := normalizeFinalCardSource(tt.source); got != tt.source {
				t.Fatalf("display conversion changed original source: %q", got)
			}
		})
	}
}

func TestFinalCardMarkdownBudgetsLiftedQuoteTables(t *testing.T) {
	table := "| A | B |\n| --- | --- |\n| Value | Data |\n\n"
	source := strings.Repeat(table, finalCardMarkdownTableLimit) + "> | A | B |\n> | --- | --- |\n> | Last | Data |\n"
	rendered := renderFinalCardMarkdown(source)
	if !strings.Contains(rendered, "```text\n| A | B |\n| --- | --- |\n| Last | Data |") {
		t.Fatal("lifted table was not included in the display table budget")
	}
}

func TestSplitFinalReplyKeepsDeepQuotedCodeClassification(t *testing.T) {
	const rows = 1400
	source := "> - First\n>   - Second\n>     ~~~text\n" + strings.Repeat(">     DEEP_CODE [keep](docs/file.md)\n", rows) + ">     ~~~\n"
	chunks := splitFinalReplyBodies(source, "Final", "", nil)
	if len(chunks) < 2 {
		t.Fatal("fixture did not cross a card boundary")
	}
	count := 0
	for _, chunk := range chunks {
		count += strings.Count(chunk.renderedBody, "DEEP_CODE [keep](docs/file.md)")
	}
	if count != rows {
		t.Fatalf("deep quoted code lost protection after splitting: got %d, want %d", count, rows)
	}
}

func TestSplitFinalReplyKeepsLiftedTableRows(t *testing.T) {
	const rows = 1800
	source := "> | A | B |\n> | --- | --- |\n" + strings.Repeat("> | TABLE_ROW | Value |\n", rows)
	chunks := splitFinalReplyBodies(source, "Final", "", nil)
	var original strings.Builder
	count := 0
	for _, chunk := range chunks {
		if strings.Contains(chunk.renderedBody, "> |") {
			t.Fatal("a continuation put table rows back inside a quote")
		}
		original.WriteString(chunk.sourceBody)
		count += strings.Count(chunk.renderedBody, "TABLE_ROW")
	}
	if len(chunks) < 2 || original.String() != source || count != rows {
		t.Fatal("split table did not preserve its original source and displayed rows")
	}
}
