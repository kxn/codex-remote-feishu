package feishu

import (
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/markdown"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
)

func TestFinalCardMarkdownRendersIndentedQuotesAtColumnZero(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "quote following a numbered list paragraph",
			text: "1. **操作说明。**\n\n   原文写的是：  \n   > 保存设置后，用户可选择继续。\n\n2. 下一项。",
			want: "1. **操作说明。**\n\n原文写的是：  \n> 保存设置后，用户可选择继续。\n\n2. 下一项。",
		},
		{
			name: "multiline quote with a blank quoted line",
			text: "- 说明\n\n  > 第一行  \n  > 第二行\n  >\n  > 第二段\n\n  后续正文。\n",
			want: "- 说明\n\n> 第一行  \n> 第二行\n\n> 第二段\n\n后续正文。\n",
		},
		{
			name: "nested quote in a nested list with tab indentation",
			text: "- 第一层\n  - 第二层\n\n\t> 外层\n\t> > 内层\n",
			want: "- 第一层\n  - 第二层\n\n> 外层\n> 内层\n",
		},
		{
			name: "top level quotes and ordinary comparisons stay unchanged",
			text: "> 顶格引用\n\n正文 a > b，`x > y`。\n  a > b\n  \\> 字面标记\n",
			want: "> 顶格引用\n\n正文 a > b，`x > y`。\n  a > b\n  \\> 字面标记\n",
		},
		{
			name: "fenced quote syntax stays literal",
			text: "```markdown\n   > 字面引用\n```\n~~~text\n\t> 字面大于号\n~~~\n",
			want: "```markdown\n   > 字面引用\n```\n~~~text\n\t> 字面大于号\n~~~\n",
		},
		{
			name: "multiline code span stays literal",
			text: "文字 ``第一行\n    > 字面内容\n最后一行``\n\n   > 实际引用\n",
			want: "文字 ``第一行\n    > 字面内容\n最后一行``\n\n> 实际引用\n",
		},
		{
			name: "indented code outside lists stays literal",
			text: "示例：\n\n    > output.txt\n\t> another.txt\n",
			want: "示例：\n\n    > output.txt\n\t> another.txt\n",
		},
		{
			name: "quoted fence retains its body and normalizes every quote prefix",
			text: "1. 示例\n\n   > ```text\n   > literal > value\n   >   relative indentation\n   > ```\n",
			want: "1. 示例\n\n```text\nliteral > value\n  relative indentation\n```\n",
		},
		{
			name: "quoted tilde fence preserves literal links",
			text: "   > ~~~text\n   > [keep](docs/keep.md)\n   > ~~~\n",
			want: "~~~text\n[keep](docs/keep.md)\n~~~\n",
		},
		{
			name: "tilde fence in a quoted list preserves literal links",
			text: "1. Parent\n\n   > - Child\n   >   ~~~text\n   >   [keep](docs/keep.md)\n   >   ~~~\n",
			want: "1. Parent\n\n> - Child\n~~~text\n[keep](docs/keep.md)\n~~~\n",
		},
		{
			name: "fence-like code line does not end a fence",
			text: "```text\n```not-a-close\n[keep](docs/keep.md)\n```\n[outside](docs/outside.md)",
			want: "```text\n```not-a-close\n[keep](docs/keep.md)\n```\noutside (`docs/outside.md`)",
		},
		{
			name: "longer backtick run does not close a code span",
			text: "`start`` [keep](docs/keep.md) end` [outside](docs/outside.md)",
			want: "`start`` [keep](docs/keep.md) end` outside (`docs/outside.md`)",
		},
		{
			name: "quoted heading and table retain their complete content",
			text: "1. Parent\n\n   > ## Heading\n   > | Column A | Column B |\n   > | --- | --- |\n   > | Value A | Value B |\n",
			want: "1. Parent\n\n> ## Heading\n| Column A | Column B |\n| --- | --- |\n| Value A | Value B |\n",
		},
		{
			name: "links in quotes still use the final card link renderer",
			text: "   > 见 [文件](docs/file.md)，保留 `a > b`。\n",
			want: "> 见 文件 (`docs/file.md`)，保留 `a > b`。\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderFinalCardMarkdown(tt.text); got != tt.want {
				t.Fatalf("unexpected rendered quote:\n got: %q\nwant: %q", got, tt.want)
			}
		})
	}
}

func TestSplitFinalReplyPreservesCodeFencesWithTrailingNewline(t *testing.T) {
	for _, fence := range []string{"```", "~~~"} {
		for _, prefix := range []string{"", "   > "} {
			t.Run(fence+prefix, func(t *testing.T) {
				const count = 1400
				code := prefix + fence + "text\n" + strings.Repeat(prefix+"CODE_LINE [keep](docs/keep.md)\n", count) + prefix + fence + "\n"
				source := "1. Before\n\n" + code + "\nAfter\n"
				chunks := splitFinalReplyBodies(source, "Final", "", nil)
				if len(chunks) < 2 {
					t.Fatal("fixture did not cross the card transport limit")
				}
				visible := 0
				for i, chunk := range chunks {
					if !finalReplyChunkFits(chunk) {
						t.Fatalf("chunk %d exceeds the card transport limit", i)
					}
					for _, segment := range markdown.SplitFenceSegments(chunk.renderedBody) {
						if strings.Contains(segment.Text, "CODE_LINE") && !segment.Fenced {
							t.Fatalf("chunk %d lost its code wrapper", i)
						}
						visible += strings.Count(segment.Text, "CODE_LINE [keep](docs/keep.md)")
					}
				}
				if visible != count {
					t.Fatalf("code lines lost, duplicated, or rewritten: got %d, want %d", visible, count)
				}
			})
		}
	}
}

func TestSplitFinalReplyPreservesDeepQuotesAcrossCardBoundaries(t *testing.T) {
	source := "1. Parent\n    - Child\n" + strings.Repeat("      padding padding padding\n", 1600) + "      > QUOTE_AFTER_SPLIT\n"
	chunks := splitFinalReplyBodies(source, "Final", "", nil)
	if len(chunks) < 2 {
		t.Fatal("fixture did not cross the card transport limit")
	}
	var combinedSource, combinedRendered strings.Builder
	for i, chunk := range chunks {
		if !finalReplyChunkFits(chunk) {
			t.Fatalf("chunk %d exceeds the card transport limit", i)
		}
		combinedSource.WriteString(chunk.sourceBody)
		combinedRendered.WriteString(chunk.renderedBody)
	}
	if combinedSource.String() != source {
		t.Fatal("splitting changed the original source")
	}
	if !strings.Contains(combinedRendered.String(), "\n> QUOTE_AFTER_SPLIT\n") {
		t.Fatal("quote lost its compatible rendering after the list context crossed a card boundary")
	}
}

func TestExplodeFinalReplyLongLineMakesProgress(t *testing.T) {
	line := strings.Repeat("long-line ", 4000) + "\n"
	parts := explodeFinalReplyUnit(line)
	if len(parts) < 2 || strings.Join(parts, "") != line {
		t.Fatal("long line was not split without changing its source")
	}
	for _, part := range parts {
		if len(part) >= len(line) {
			t.Fatal("splitting a long line returned the same oversized unit and would loop forever")
		}
	}
}

func TestExplodeFinalReplyFenceMakesProgressWithOversizedOpening(t *testing.T) {
	unit := finalReplyUnit{source: "```" + strings.Repeat("x", 30000) + "\na\n```\n"}
	for _, part := range explodeFencedFinalReplyUnit(unit) {
		if len(part.source) >= len(unit.source) {
			t.Fatal("synthetic fence delimiters prevented splitting from making progress")
		}
	}
}

func TestSplitFinalReplyPreservesUnclosedCodeFence(t *testing.T) {
	source := "> ~~~text\n" + strings.Repeat("> CODE_LINE [keep](docs/keep.md)\n", 1400)
	chunks := splitFinalReplyBodies(source, "Final", "", nil)
	if len(chunks) < 2 {
		t.Fatal("fixture did not cross the card transport limit")
	}
	count := 0
	for _, chunk := range chunks {
		for _, segment := range markdown.SplitFenceSegments(chunk.renderedBody) {
			if strings.Contains(segment.Text, "CODE_LINE") && !segment.Fenced {
				t.Fatal("an unclosed code fence lost its wrapper during splitting")
			}
			count += strings.Count(segment.Text, "CODE_LINE [keep](docs/keep.md)")
		}
	}
	if count != 1400 {
		t.Fatalf("code lines lost, duplicated, or rewritten: %d", count)
	}
}

func TestExplodeFinalReplyDoesNotDuplicateQuoteLikeCodeLine(t *testing.T) {
	for _, prefix := range []string{"", "> "} {
		t.Run(prefix, func(t *testing.T) {
			literal := prefix + "> ~~~\n"
			source := prefix + "~~~text\n" + strings.Repeat(prefix+"DATA\n", 12000) + literal
			parts := explodeFencedFinalReplyUnit(finalReplyUnit{source: source})
			if len(parts) != 2 {
				t.Fatal("fixture did not split its code fence")
			}
			count := 0
			for _, part := range parts {
				count += strings.Count(part.source, "\n"+literal)
			}
			if count != 1 {
				t.Fatalf("literal code line was mistaken for a closing fence: %d copies", count)
			}
		})
	}
}

func TestSplitFinalReplyPreservesSingleLongQuotedCodeLine(t *testing.T) {
	source := "   > ~~~text\n   > " + strings.Repeat("x", 60000) + "\n   > ~~~\n"
	chunks := splitFinalReplyBodies(source, "Final", "", nil)
	if len(chunks) < 2 {
		t.Fatal("fixture did not cross the card transport limit")
	}
	count := 0
	for _, chunk := range chunks {
		for _, segment := range markdown.SplitFenceSegments(chunk.renderedBody) {
			if strings.Contains(segment.Text, "xxxx") && !segment.Fenced {
				t.Fatal("continuation of a quoted code line escaped its quote/fence container")
			}
			count += strings.Count(segment.Text, "x")
		}
	}
	// The language marker contains one x per repeated opening fence.
	if count != 60000+len(chunks) {
		t.Fatalf("code characters were lost or duplicated: %d", count)
	}
}

func TestProjectFinalAssistantIndentedQuotesPreservesSource(t *testing.T) {
	const source = "1. **第一项。**\n   > 第一段引用。\n\n" +
		"2. **第二项。**\n   > 第二段引用。\n\n" +
		"3. **第三项。**\n   > 第三段引用。\n\n" +
		"4. **第四项。**\n   > 第四段引用。\n\n" +
		"5. **第五项。**\n   > 第五段引用。"
	const rendered = "1. **第一项。**\n> 第一段引用。\n\n" +
		"2. **第二项。**\n> 第二段引用。\n\n" +
		"3. **第三项。**\n> 第三段引用。\n\n" +
		"4. **第四项。**\n> 第四段引用。\n\n" +
		"5. **第五项。**\n> 第五段引用。"
	if got := normalizeFinalCardSource(source); got != source {
		t.Fatalf("source normalization changed quote indentation: %q", got)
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
		t.Fatalf("final source lost original quotes: %q", got)
	}
	contents := renderedMarkdownElementContents(t, ops[0])
	if len(contents) != 1 || contents[0] != rendered {
		t.Fatalf("card payload did not contain all five compatible quotes: %#v", contents)
	}
}
