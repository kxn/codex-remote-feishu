package feishu

import (
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

type finalCardSourcePrefix struct {
	Remove  int
	Padding int
}

// Track actual container prefixes with CommonMark so display conversion can
// flatten unsupported containers while preserving literal code and source.
type finalCardBlockquoteParser struct {
	parser.BlockParser
	source   string
	prefixes map[int]finalCardSourcePrefix
}

func (p *finalCardBlockquoteParser) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	_, segment := reader.PeekLine()
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node != nil {
		p.recordIndent(segment.Start)
	}
	return node, state
}

func (p *finalCardBlockquoteParser) Continue(node ast.Node, reader text.Reader, pc parser.Context) parser.State {
	_, segment := reader.PeekLine()
	state := p.BlockParser.Continue(node, reader, pc)
	if state&parser.Continue != 0 {
		p.recordIndent(segment.Start)
	}
	return state
}

func (p *finalCardBlockquoteParser) recordIndent(offset int) {
	start := strings.LastIndexByte(p.source[:offset], '\n') + 1
	line := p.source[offset:]
	trimmed := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(trimmed, ">") {
		// Keep the innermost actual quote marker. Outer quote/list prefixes
		// are unsupported by Feishu's renderer and can hide the whole block.
		remove := offset - start + len(line) - len(trimmed)
		if remove >= p.prefixes[start].Remove {
			p.prefixes[start] = finalCardSourcePrefix{Remove: remove}
		}
	}
}

func finalCardSourcePrefixes(source string) map[int]finalCardSourcePrefix {
	quotes := &finalCardBlockquoteParser{
		BlockParser: parser.NewBlockquoteParser(),
		source:      source,
		prefixes:    make(map[int]finalCardSourcePrefix),
	}
	fences := &finalCardQuotedFenceParser{BlockParser: parser.NewFencedCodeBlockParser(), quotes: quotes, active: make(map[ast.Node]bool)}
	md := goldmark.New(goldmark.WithParserOptions(parser.WithBlockParsers(util.Prioritized(fences, 699), util.Prioritized(quotes, 799))))
	root := md.Parser().Parse(text.NewReader([]byte(source)))
	codeLines := make(map[int]bool)
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if node.Kind() == ast.KindCodeBlock || node.Kind() == ast.KindFencedCodeBlock {
			for i := 0; i < node.Lines().Len(); i++ {
				codeLines[finalCardSourceLineStart(source, node.Lines().At(i).Start)] = true
			}
		}
		if node.Kind() == ast.KindCodeSpan {
			spanLines := make(map[int]bool)
			for child := node.FirstChild(); child != nil; child = child.NextSibling() {
				if value, ok := child.(*ast.Text); ok {
					for offset := value.Segment.Start; offset < value.Segment.Stop; {
						spanLines[finalCardSourceLineStart(source, offset)] = true
						end := strings.IndexByte(source[offset:value.Segment.Stop], '\n')
						if end < 0 {
							break
						}
						offset += end + 1
					}
				}
			}
			// Only multiline spans can contain literal line-prefix/table syntax.
			// A normal single-line code cell must not protect the whole table row.
			if len(spanLines) > 1 {
				for start := range spanLines {
					codeLines[start] = true
				}
			}
		}
		parent := node.Parent()
		if node.Kind() == ast.KindParagraph && parent != nil && parent.Kind() == ast.KindListItem && parent.FirstChild() != node && !finalCardHasQuoteAncestor(parent) {
			for i := 0; i < node.Lines().Len(); i++ {
				offset := node.Lines().At(i).Start
				start := finalCardSourceLineStart(source, offset)
				if strings.Trim(source[start:offset], " \t") == "" {
					quotes.prefixes[start] = finalCardSourcePrefix{Remove: offset - start}
				}
			}
		}
		return ast.WalkContinue, nil
	})
	liftFinalCardQuotedTables(source, quotes.prefixes, codeLines)
	separateFinalCardQuoteParagraphs(source, quotes.prefixes, codeLines)
	return quotes.prefixes
}

func separateFinalCardQuoteParagraphs(source string, prefixes map[int]finalCardSourcePrefix, codeLines map[int]bool) {
	offset := 0
	for _, line := range strings.SplitAfter(source, "\n") {
		prefix, tracked := prefixes[offset]
		if tracked && !codeLines[offset] && strings.Trim(line[prefix.Remove:], " \t\r\n") == ">" {
			// Feishu joins paragraphs separated by empty quote markers.
			// Preserve the line ending but lift this separator out of the quote.
			prefixes[offset] = finalCardSourcePrefix{Remove: len(strings.TrimRight(line, "\r\n"))}
		}
		offset += len(line)
	}
}

func finalCardSourceLineStart(source string, offset int) int {
	return strings.LastIndexByte(source[:offset], '\n') + 1
}

func finalCardHasQuoteAncestor(node ast.Node) bool {
	for parent := node; parent != nil; parent = parent.Parent() {
		if parent.Kind() == ast.KindBlockquote {
			return true
		}
	}
	return false
}

type finalCardQuotedFenceParser struct {
	parser.BlockParser
	quotes *finalCardBlockquoteParser
	active map[ast.Node]bool
}

func (p *finalCardQuotedFenceParser) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	_, segment := reader.PeekLine()
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node != nil && finalCardHasQuoteAncestor(parent) {
		p.active[node] = true
		p.recordPrefix(segment)
	}
	return node, state
}

func (p *finalCardQuotedFenceParser) Continue(node ast.Node, reader text.Reader, pc parser.Context) parser.State {
	_, segment := reader.PeekLine()
	state := p.BlockParser.Continue(node, reader, pc)
	if p.active[node] {
		p.recordPrefix(segment)
	}
	return state
}

func (p *finalCardQuotedFenceParser) recordPrefix(segment text.Segment) {
	start := finalCardSourceLineStart(p.quotes.source, segment.Start)
	remove := segment.Start - start
	if remove >= p.quotes.prefixes[start].Remove {
		p.quotes.prefixes[start] = finalCardSourcePrefix{Remove: remove, Padding: segment.Padding}
	}
}

func liftFinalCardQuotedTables(source string, prefixes map[int]finalCardSourcePrefix, codeLines map[int]bool) {
	lines := strings.SplitAfter(source, "\n")
	plain := make([]string, len(lines))
	starts := make([]int, len(lines))
	eligible := make([]bool, len(lines))
	offset := 0
	for i, line := range lines {
		starts[i] = offset
		prefix, tracked := prefixes[offset]
		rest := line[prefix.Remove:]
		if tracked && !codeLines[offset] && strings.HasPrefix(rest, ">") {
			plain[i] = strings.TrimLeft(rest[1:], " \t")
			eligible[i] = true
		}
		offset += len(line)
	}
	for i := 0; i+1 < len(lines); i++ {
		if !eligible[i] || !eligible[i+1] || !startsFinalCardMarkdownTable(plain, i) {
			continue
		}
		end := endFinalCardMarkdownTable(plain, i)
		for row := i; row < end && eligible[row]; row++ {
			prefixes[starts[row]] = finalCardSourcePrefix{Remove: len(lines[row]) - len(plain[row])}
		}
		i = end - 1
	}
}

func renderFinalCardSourcePrefixes(source string, prefixes map[int]finalCardSourcePrefix) string {
	if len(prefixes) == 0 {
		return source
	}
	var out strings.Builder
	offset := 0
	for _, line := range strings.SplitAfter(source, "\n") {
		prefix := prefixes[offset]
		out.WriteString(strings.Repeat(" ", prefix.Padding))
		out.WriteString(line[prefix.Remove:])
		offset += len(line)
	}
	return out.String()
}
