package feishu

import (
	"strings"
	"unicode/utf8"

	"github.com/kxn/codex-remote-feishu/internal/core/markdown"
)

type finalReplyChunk struct {
	title        string
	subtitle     string
	sourceBody   string
	renderedBody string
	elements     []map[string]any
}

func splitFinalReplyUnit(unit finalReplyUnit, parts []string) []finalReplyUnit {
	units := make([]finalReplyUnit, 0, len(parts))
	offset := 0
	for _, part := range parts {
		// Generic splits are contiguous source slices. Synthetic fence
		// delimiters are constructed separately with their source metadata.
		units = append(units, unit.slice(offset, offset+len(part)))
		offset += len(part)
	}
	return units
}

func splitFinalReplyBodies(rawBody, primaryTitle, primarySubtitle string, primaryElements []map[string]any) []finalReplyChunk {
	rawBody = normalizeFinalCardSource(rawBody)
	unit := parseFinalReplyUnit(rawBody)
	primary := newFinalReplyChunkFromUnit(primaryTitle, primarySubtitle, unit, primaryElements)
	if finalReplyChunkFits(primary) {
		return []finalReplyChunk{primary}
	}
	remaining := unit.segments()
	chunks := make([]finalReplyChunk, 0, 4)
	first := true
	for len(remaining) > 0 {
		title := primaryTitle
		subtitle := primarySubtitle
		elements := primaryElements
		if !first {
			title = "✅ 最后答复（续）"
			subtitle = ""
			elements = nil
		}
		sourceBody, rest := consumeFinalReplyChunk(remaining, title, subtitle, elements)
		if sourceBody.source == "" {
			break
		}
		chunks = append(chunks, newFinalReplyChunkFromUnit(title, subtitle, sourceBody, elements))
		remaining = rest
		first = false
	}
	if len(chunks) == 0 {
		return []finalReplyChunk{primary}
	}
	return chunks
}

func newFinalReplyChunk(title, subtitle, rawBody string, elements []map[string]any) finalReplyChunk {
	unit := parseFinalReplyUnit(rawBody)
	return newFinalReplyChunkFromUnit(title, subtitle, unit, elements)
}

func newFinalReplyChunkFromUnit(title, subtitle string, unit finalReplyUnit, elements []map[string]any) finalReplyChunk {
	return finalReplyChunk{
		title:        strings.TrimSpace(title),
		subtitle:     strings.TrimSpace(subtitle),
		sourceBody:   unit.source,
		renderedBody: renderFinalCardMarkdownUnit(unit),
		elements:     elements,
	}
}

func consumeFinalReplyChunk(units []finalReplyUnit, title, subtitle string, elements []map[string]any) (finalReplyUnit, []finalReplyUnit) {
	queue := append([]finalReplyUnit(nil), units...)
	for len(queue) > 0 {
		chunk, rest, ok := packFinalReplyUnits(queue, title, subtitle, elements)
		if ok {
			return chunk, rest
		}
		if fenced := explodeFencedFinalReplyUnit(queue[0]); len(fenced) > 1 {
			queue = append(fenced, queue[1:]...)
			continue
		}
		exploded := explodeFinalReplyUnit(queue[0].source)
		if len(exploded) == 1 && exploded[0] == queue[0].source {
			prefix, suffix := splitFinalReplyUnitRunes(queue[0].source)
			if prefix == "" {
				return finalReplyUnit{}, nil
			}
			queue = append(splitFinalReplyUnit(queue[0], []string{prefix, suffix}), queue[1:]...)
			continue
		}
		queue = append(splitFinalReplyUnit(queue[0], exploded), queue[1:]...)
	}
	return finalReplyUnit{}, nil
}

func packFinalReplyUnits(units []finalReplyUnit, title, subtitle string, elements []map[string]any) (finalReplyUnit, []finalReplyUnit, bool) {
	var body finalReplyUnit
	for i, unit := range units {
		candidate := body.append(unit)
		if finalReplyChunkFits(newFinalReplyChunkFromUnit(title, subtitle, candidate, elements)) {
			body = candidate
			continue
		}
		if body.source == "" {
			return finalReplyUnit{}, nil, false
		}
		return body, append([]finalReplyUnit(nil), units[i:]...), true
	}
	return body, nil, true
}

func finalReplyChunkFits(chunk finalReplyChunk) bool {
	op := Operation{
		Kind:            OperationSendCard,
		CardTitle:       chunk.title,
		CardSubtitle:    chunk.subtitle,
		CardSubtitleTag: cardTextTagLarkMarkdown,
		CardBody:        chunk.renderedBody,
		CardThemeKey:    cardThemeFinal,
		CardElements:    chunk.elements,
		CardUpdateMulti: true,
		cardEnvelope:    cardEnvelopeV2,
		card:            finalReplyCardDocument(chunk.title, chunk.subtitle, chunk.renderedBody, cardThemeFinal, chunk.elements),
	}
	payload := renderOperationCard(op, op.effectiveCardEnvelope())
	return feishuInteractiveMessageTransportFits(payload)
}

func explodeFinalReplyUnit(unit string) []string {
	if unit == "" {
		return []string{unit}
	}
	segments := markdown.SplitFenceSegments(unit)
	if len(segments) > 1 {
		parts := make([]string, 0, len(segments))
		for _, segment := range segments {
			parts = append(parts, segment.Text)
		}
		return parts
	}
	if parts := splitPreservingDoubleNewlines(unit); len(parts) > 1 {
		return parts
	}
	if parts := splitPreservingLines(unit); len(parts) > 1 {
		return parts
	}
	prefix, suffix := splitFinalReplyUnitRunes(unit)
	if prefix == "" || suffix == "" {
		return []string{unit}
	}
	return []string{prefix, suffix}
}

func explodeFencedFinalReplyUnit(unit finalReplyUnit) []finalReplyUnit {
	if !unit.fenced {
		segments := markdown.SplitFenceSegments(unit.source)
		if len(segments) != 1 || !segments[0].Fenced || segments[0].Text != unit.source {
			return nil
		}
	}
	lines := strings.SplitAfter(unit.source, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) < 2 {
		return nil
	}
	open := lines[0]
	closeLine := lines[len(lines)-1]
	markerStart := strings.IndexAny(open, "`~")
	if markerStart < 0 {
		return nil
	}
	openChar, openCount, openOK := markdown.FenceMarker(open[markerStart:])
	if !openOK {
		return nil
	}
	// Repeated container prefixes must not recreate a list-item marker.
	containerPrefix := strings.Map(func(char rune) rune {
		if char == '>' || char == '\t' {
			return char
		}
		return ' '
	}, open[:markerStart])
	continuation := finalReplyUnit{source: containerPrefix}
	if prefix := unit.prefixes[0]; prefix.Remove > 0 || prefix.Padding > 0 {
		continuation.prefixes = map[int]finalCardSourcePrefix{0: prefix}
	}
	closeStart := len(unit.source)
	opening := unit.slice(0, len(open))
	closing := continuation.append(finalReplyUnit{source: strings.Repeat(string(openChar), openCount) + "\n"})
	inner := lines[1:]
	closingCandidate := closeLine
	for depth := 0; depth < strings.Count(containerPrefix, ">"); depth++ {
		closingCandidate = strings.TrimLeft(closingCandidate, " \t")
		if !strings.HasPrefix(closingCandidate, ">") {
			closingCandidate = ""
			break
		}
		closingCandidate = closingCandidate[1:]
	}
	if markdown.IsClosingFence(closingCandidate, openChar, openCount) {
		closeStart -= len(closeLine)
		closing = unit.slice(closeStart, len(unit.source))
		inner = lines[1 : len(lines)-1]
	}
	if len(inner) == 0 {
		return nil
	}
	var split int
	var secondPrefix finalReplyUnit
	if len(inner) >= 2 {
		split = len(open) + len(strings.Join(inner[:len(inner)/2], ""))
	} else {
		prefix, suffix := splitFinalReplyUnitRunes(inner[0])
		if prefix == "" || suffix == "" {
			return nil
		}
		split = len(open) + len(prefix)
		secondPrefix = continuation
	}
	first := opening.append(unit.slice(len(open), split))
	if !strings.HasSuffix(first.source, "\n") {
		first = first.append(finalReplyUnit{source: "\n"})
	}
	second := opening.append(secondPrefix).append(unit.slice(split, closeStart))
	if !strings.HasSuffix(second.source, "\n") {
		second = second.append(finalReplyUnit{source: "\n"})
	}
	parts := []finalReplyUnit{
		first.append(closing),
		second.append(closing),
	}
	for i, part := range parts {
		if len(part.source) >= len(unit.source) {
			return nil
		}
		parts[i].fenced = true
		parts[i].fences = []finalReplyFenceRange{{start: 0, end: len(part.source)}}
	}
	return parts
}

func splitPreservingDoubleNewlines(text string) []string {
	if !strings.Contains(text, "\n\n") {
		return nil
	}
	parts := make([]string, 0, 8)
	start := 0
	for start < len(text) {
		idx := strings.Index(text[start:], "\n\n")
		if idx < 0 {
			parts = append(parts, text[start:])
			break
		}
		end := start + idx + 2
		parts = append(parts, text[start:end])
		start = end
	}
	if len(parts) <= 1 {
		return nil
	}
	return parts
}

func splitPreservingLines(text string) []string {
	if !strings.Contains(text, "\n") {
		return nil
	}
	parts := strings.SplitAfter(text, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) <= 1 {
		return nil
	}
	return parts
}

func splitFinalReplyUnitRunes(text string) (string, string) {
	if utf8.RuneCountInString(text) < 2 {
		return "", ""
	}
	target := utf8.RuneCountInString(text) / 2
	if target <= 0 {
		return "", ""
	}
	index := 0
	count := 0
	for index < len(text) && count < target {
		_, size := utf8.DecodeRuneInString(text[index:])
		index += size
		count++
	}
	if index <= 0 || index >= len(text) {
		return "", ""
	}
	return text[:index], text[index:]
}
