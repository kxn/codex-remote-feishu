package feishu

import (
	"strings"
	"testing"
)

func TestFinalCardMarkdownKeepsQuoteParagraphBreaks(t *testing.T) {
	tests := []struct{ name, source, want string }{
		{
			name:   "ordinary quote paragraphs",
			source: "> First\n>\n> Second\n",
			want:   "> First\n\n> Second\n",
		},
		{
			name:   "nested quote paragraphs inside a list",
			source: "3. **Heading**\n\n   > C1\n   >\n   > > C2\n   > >\n   > > C3\n   >\n   > C4\n\n",
			want:   "3. **Heading**\n\n> C1\n\n> C2\n\n> C3\n\n> C4\n\n",
		},
		{
			name:   "multiple empty quote lines and whitespace",
			source: "> First\n> \t \n>\n> Second\n>",
			want:   "> First\n\n\n> Second\n",
		},
		{
			name:   "compact nested markers",
			source: ">> First\n>>\n>> Second\n",
			want:   "> First\n\n> Second\n",
		},
		{
			name:   "windows newlines",
			source: "> First\r\n>\t \r\n> Second\r\n",
			want:   "> First\r\n\r\n> Second\r\n",
		},
		{
			name:   "inline literal and escaped marker",
			source: "> `>` and \\>\n>\n> Second\n",
			want:   "> `>` and \\>\n\n> Second\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderFinalCardMarkdown(tt.source); got != tt.want {
				t.Fatalf("quote paragraphs lost their display separation: got %q, want %q", got, tt.want)
			}
			if got := normalizeFinalCardSource(tt.source); got != tt.source {
				t.Fatalf("display conversion changed original source: %q", got)
			}
		})
	}
}

func TestFinalCardMarkdownKeepsLiteralCodeQuoteLines(t *testing.T) {
	tests := []struct{ name, source, want string }{
		{
			name:   "standalone fenced code",
			source: "```text\n>\n  \nkeep  \n```\n",
			want:   "```text\n>\n  \nkeep  \n```\n",
		},
		{
			name:   "quoted fenced code",
			source: "> ```text\n> >\n>   \n> keep  \n> ```\n",
			want:   "```text\n>\n  \nkeep  \n```\n",
		},
		{
			name:   "standalone indented code",
			source: "    >\n      \n    keep  \n",
			want:   "    >\n      \n    keep  \n",
		},
		{
			name:   "quoted indented code",
			source: ">     >\n>       \n>     keep  \n",
			want:   ">     >\n>       \n>     keep  \n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderFinalCardMarkdown(tt.source); got != tt.want {
				t.Fatalf("literal code whitespace or marker changed: got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSplitFinalReplyKeepsQuoteParagraphBreaks(t *testing.T) {
	const pairs = 1800
	source := strings.Repeat("> First paragraph\n>\n> Second paragraph\n>\n", pairs)
	chunks := splitFinalReplyBodies(source, "Final", "", nil)
	if len(chunks) < 2 {
		t.Fatal("fixture did not cross a card boundary")
	}
	var original, rendered strings.Builder
	for _, chunk := range chunks {
		original.WriteString(chunk.sourceBody)
		rendered.WriteString(chunk.renderedBody)
		for _, line := range strings.Split(chunk.renderedBody, "\n") {
			if strings.TrimSpace(line) == ">" {
				t.Fatal("a continuation retained an empty quote marker that merges paragraphs")
			}
		}
	}
	if original.String() != source || strings.Count(rendered.String(), "> First paragraph") != pairs || strings.Count(rendered.String(), "> Second paragraph") != pairs {
		t.Fatal("split quote paragraphs lost source or visible text")
	}
}
