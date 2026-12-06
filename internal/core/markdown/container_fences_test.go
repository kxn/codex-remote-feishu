package markdown

import (
	"reflect"
	"strings"
	"testing"
)

func TestSplitFenceSegmentsQuotedContainers(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []FenceSegment
	}{
		{
			name: "backticks preserve quoted source lines",
			text: "before\n> ```go\n> [code](https://example.com)\n> ```\nafter",
			want: []FenceSegment{{Text: "before\n"}, {Fenced: true, Text: "> ```go\n> [code](https://example.com)\n> ```\n"}, {Text: "after"}},
		},
		{
			name: "tilde closing fence at EOF",
			text: "> ~~~text\n> https://example.com\n> ~~~",
			want: []FenceSegment{{Fenced: true, Text: "> ~~~text\n> https://example.com\n> ~~~"}},
		},
		{
			name: "CRLF and longer closing fence",
			text: "before\r\n  > ~~~go\r\n  > code\r\n  > ~~~~ \t\r\nafter",
			want: []FenceSegment{{Text: "before\r\n"}, {Fenced: true, Text: "  > ~~~go\r\n  > code\r\n  > ~~~~ \t\r\n"}, {Text: "after"}},
		},
		{
			name: "quote list fence",
			text: "> - ~~~go\n>   [code](https://example.com)\n>   ~~~\n> after\noutside",
			want: []FenceSegment{{Fenced: true, Text: "> - ~~~go\n>   [code](https://example.com)\n>   ~~~\n"}, {Text: "> after\noutside"}},
		},
		{
			name: "list quote fence",
			text: "- > ```\n  > code\n  > ```\nafter",
			want: []FenceSegment{{Fenced: true, Text: "- > ```\n  > code\n  > ```\n"}, {Text: "after"}},
		},
		{
			name: "nested quote",
			text: "> > ~~~\n> > code\n> > ~~~\n> after",
			want: []FenceSegment{{Fenced: true, Text: "> > ~~~\n> > code\n> > ~~~\n"}, {Text: "> after"}},
		},
		{
			name: "unclosed quote stops before outside paragraph",
			text: "> ```\n> code\noutside\n[link](https://example.com)",
			want: []FenceSegment{{Fenced: true, Text: "> ```\n> code\n"}, {Text: "outside\n[link](https://example.com)"}},
		},
		{
			name: "unclosed quote stops before blank separator",
			text: "> ~~~\n> code\n\noutside",
			want: []FenceSegment{{Fenced: true, Text: "> ~~~\n> code\n"}, {Text: "\noutside"}},
		},
		{
			name: "unclosed fence stops when nested list ends",
			text: "> - ~~~\n>   code\n> after",
			want: []FenceSegment{{Fenced: true, Text: "> - ~~~\n>   code\n"}, {Text: "> after"}},
		},
		{
			name: "unclosed fence stops when inner quote ends",
			text: "> > ~~~\n> > code\n> outer\noutside",
			want: []FenceSegment{{Fenced: true, Text: "> > ~~~\n> > code\n"}, {Text: "> outer\noutside"}},
		},
		{
			name: "outside fence remains independent after quote ends",
			text: "> ~~~\n> code\n~~~\noutside code\n~~~\nafter",
			want: []FenceSegment{
				{Fenced: true, Text: "> ~~~\n> code\n"},
				{Fenced: true, Text: "~~~\noutside code\n~~~\n"},
				{Text: "after"},
			},
		},
		{
			name: "unclosed quote at EOF",
			text: "> ```\n> code",
			want: []FenceSegment{{Fenced: true, Text: "> ```\n> code"}},
		},
		{
			name: "opener only at EOF",
			text: "> ~~~",
			want: []FenceSegment{{Fenced: true, Text: "> ~~~"}},
		},
		{
			name: "content after marker does not close quoted fence",
			text: "> ```\n> ```not-a-close\n> [code](https://example.com)\n> ```\nafter",
			want: []FenceSegment{{Fenced: true, Text: "> ```\n> ```not-a-close\n> [code](https://example.com)\n> ```\n"}, {Text: "after"}},
		},
		{
			name: "two quoted fences separated by quoted prose",
			text: "> ~~~\n> first\n> ~~~\n> prose\n> ```\n> second\n> ```\nafter",
			want: []FenceSegment{
				{Fenced: true, Text: "> ~~~\n> first\n> ~~~\n"},
				{Text: "> prose\n"},
				{Fenced: true, Text: "> ```\n> second\n> ```\n"},
				{Text: "after"},
			},
		},
		{
			name: "ordinary fences remain protected around quoted fence",
			text: "~~~\n> ```\n> literal quote\n> ```\n~~~\nbetween\n> ~~~\n> quoted code\n> ~~~\n```\nplain code\n```\nafter",
			want: []FenceSegment{
				{Fenced: true, Text: "~~~\n> ```\n> literal quote\n> ```\n~~~\n"},
				{Text: "between\n"},
				{Fenced: true, Text: "> ~~~\n> quoted code\n> ~~~\n"},
				{Fenced: true, Text: "```\nplain code\n```\n"},
				{Text: "after"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SplitFenceSegments(tt.text)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("segments = %#v, want %#v", got, tt.want)
			}
			var restored strings.Builder
			for _, segment := range got {
				restored.WriteString(segment.Text)
			}
			if restored.String() != tt.text {
				t.Fatalf("split changed source: got %q, want %q", restored.String(), tt.text)
			}
		})
	}
}

func TestSplitQuotedFenceSegmentsIgnoresLiteralQuoteMarkers(t *testing.T) {
	tests := []struct {
		name string
		text string
	}{
		{name: "empty", text: ""},
		{name: "plain fence", text: "~~~\ncode\n~~~"},
		{name: "ordinary fence contains quoted fence text", text: "```text\n> ~~~\n> [code](https://example.com)\n> ~~~\n```"},
		{name: "unclosed ordinary fence", text: "~~~\n> ```\n> code\n> ```"},
		{name: "escaped quote marker", text: "\\> ~~~\n\\> code\n\\> ~~~"},
		{name: "indented code", text: "    > ~~~\n    > code\n    > ~~~"},
		{name: "indented code inside quote", text: ">     ~~~\n>     code\n>     ~~~"},
		{name: "raw HTML block", text: "<script>\n> ~~~\n> code\n> ~~~\n</script>"},
		{name: "backtick in info string", text: "> ```bad`info\n> code"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := splitQuotedFenceSegments(tt.text); got != nil {
				t.Fatalf("literal quote markers produced fence segments: %#v", got)
			}
		})
	}
}
