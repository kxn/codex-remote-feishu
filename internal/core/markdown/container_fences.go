package markdown

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

type quotedFenceRange struct {
	start int
	end   int
}

// quotedFenceParser delegates all fence syntax and container handling to
// Goldmark, while retaining the original complete lines of quoted fences.
type quotedFenceParser struct {
	parser.BlockParser
	ranges []quotedFenceRange
	active map[ast.Node]int
}

func (p *quotedFenceParser) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	_, line := reader.PeekLine()
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node == nil {
		return node, state
	}
	for ancestor := parent; ancestor != nil; ancestor = ancestor.Parent() {
		if ancestor.Kind() == ast.KindBlockquote {
			// The reader has consumed quote/list prefixes, so its current start
			// is inside the source line rather than at the original line head.
			start := bytes.LastIndexByte(reader.Source()[:line.Start], '\n') + 1
			p.active[node] = len(p.ranges)
			p.ranges = append(p.ranges, quotedFenceRange{start: start, end: line.Stop})
			break
		}
	}
	return node, state
}

func (p *quotedFenceParser) Continue(node ast.Node, reader text.Reader, pc parser.Context) parser.State {
	_, line := reader.PeekLine()
	state := p.BlockParser.Continue(node, reader, pc)
	if index, ok := p.active[node]; ok {
		// Continue consumes either a code line or a closing fence. If an
		// enclosing quote ends first, Goldmark calls Close without Continue;
		// the outside line must therefore remain outside this range.
		p.ranges[index].end = line.Stop
	}
	return state
}

// splitQuotedFenceSegments returns nil if no actual quoted fence exists. For
// documents with quoted fences, ordinary regions retain the plain fence rules.
func splitQuotedFenceSegments(source string) []FenceSegment {
	if !strings.Contains(source, ">") {
		return nil
	}
	fences := &quotedFenceParser{
		BlockParser: parser.NewFencedCodeBlockParser(),
		active:      make(map[ast.Node]int),
	}
	blockParsers := parser.DefaultBlockParsers()
	for i := range blockParsers {
		if blockParsers[i].Value == fences.BlockParser {
			blockParsers[i].Value = fences
			break
		}
	}
	parser.NewParser(parser.WithBlockParsers(blockParsers...)).Parse(text.NewReader([]byte(source)))
	if len(fences.ranges) == 0 {
		return nil
	}
	segments := make([]FenceSegment, 0, len(fences.ranges)*2+1)
	end := 0
	for _, fence := range fences.ranges {
		segments = append(segments, splitPlainFenceSegments(source[end:fence.start])...)
		segments = append(segments, FenceSegment{Fenced: true, Text: source[fence.start:fence.end]})
		end = fence.end
	}
	return append(segments, splitPlainFenceSegments(source[end:])...)
}
