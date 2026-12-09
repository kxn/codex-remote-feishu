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

// SplitFinalCardMarkdown formats and splits raw final markdown into CardKit v2
// rendered body chunks respecting the 5-table limit, fenced code block
// boundaries, and the 30 KB interactive card transport budget.
func SplitFinalCardMarkdown(rawBody, title, themeKey string) []string {
	if strings.TrimSpace(rawBody) == "" {
		return nil
	}
	if strings.TrimSpace(themeKey) == "" {
		themeKey = cardThemeFinal
	}
	budgetTitle := strings.TrimSpace(title)
	if budgetTitle != "" {
		budgetTitle += "（99/99）"
	}
	chunks := splitFinalReplyBodiesWithOptions(rawBody, budgetTitle, budgetTitle, "", themeKey, nil)
	out := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		out = append(out, chunk.renderedBody)
	}
	return out
}

func splitFinalReplyBodies(rawBody, primaryTitle, primarySubtitle string, primaryElements []map[string]any) []finalReplyChunk {
	return splitFinalReplyBodiesWithOptions(rawBody, primaryTitle, "✅ 最后答复（续）", primarySubtitle, cardThemeFinal, primaryElements)
}

func splitFinalReplyBodiesWithOptions(rawBody, primaryTitle, continuationTitle, primarySubtitle, themeKey string, primaryElements []map[string]any) []finalReplyChunk {
	rawBody = normalizeFinalCardSource(rawBody)
	primary := newFinalReplyChunk(primaryTitle, primarySubtitle, rawBody, primaryElements)
	if finalReplyChunkFitsWithTheme(primary, themeKey) {
		return []finalReplyChunk{primary}
	}
	remaining := []string{rawBody}
	chunks := make([]finalReplyChunk, 0, 4)
	first := true
	for len(remaining) > 0 {
		title := primaryTitle
		subtitle := primarySubtitle
		elements := primaryElements
		if !first {
			title = continuationTitle
			subtitle = ""
			elements = nil
		}
		sourceBody, rest := consumeFinalReplyChunk(remaining, title, subtitle, themeKey, elements)
		if sourceBody == "" {
			break
		}
		chunks = append(chunks, newFinalReplyChunk(title, subtitle, sourceBody, elements))
		remaining = rest
		first = false
	}
	if len(chunks) == 0 {
		return []finalReplyChunk{primary}
	}
	return chunks
}

func newFinalReplyChunk(title, subtitle, rawBody string, elements []map[string]any) finalReplyChunk {
	return finalReplyChunk{
		title:        strings.TrimSpace(title),
		subtitle:     strings.TrimSpace(subtitle),
		sourceBody:   rawBody,
		renderedBody: renderFinalCardMarkdown(rawBody),
		elements:     elements,
	}
}

func consumeFinalReplyChunk(units []string, title, subtitle, themeKey string, elements []map[string]any) (string, []string) {
	queue := append([]string(nil), units...)
	for len(queue) > 0 {
		chunk, rest, ok := packFinalReplyUnits(queue, title, subtitle, themeKey, elements)
		if ok {
			return chunk, rest
		}
		exploded := explodeFinalReplyUnit(queue[0])
		if !explodedUnitsShrink(exploded, len(queue[0])) {
			prefix, suffix := splitFinalReplyUnitRunes(queue[0])
			if prefix == "" {
				return "", nil
			}
			queue = append([]string{prefix, suffix}, queue[1:]...)
			continue
		}
		queue = append(exploded, queue[1:]...)
	}
	return "", nil
}

func explodedUnitsShrink(parts []string, originalLen int) bool {
	if len(parts) <= 1 {
		return false
	}
	for _, part := range parts {
		if len(part) >= originalLen {
			return false
		}
	}
	return true
}

func packFinalReplyUnits(units []string, title, subtitle, themeKey string, elements []map[string]any) (string, []string, bool) {
	if len(units) == 0 {
		return "", nil, true
	}
	joinPrefix := func(count int) string {
		var b strings.Builder
		for _, u := range units[:count] {
			b.WriteString(u)
		}
		return b.String()
	}
	fitsCount := func(count int) (string, bool) {
		candidate := joinPrefix(count)
		return candidate, finalReplyChunkFitsWithTheme(newFinalReplyChunk(title, subtitle, candidate, elements), themeKey)
	}
	if whole, ok := fitsCount(len(units)); ok {
		return whole, nil, true
	}
	lo, hi := 1, len(units)-1
	bestCount := 0
	bestBody := ""
	for lo <= hi {
		mid := lo + (hi-lo)/2
		if candidate, ok := fitsCount(mid); ok {
			bestCount = mid
			bestBody = candidate
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if bestCount == 0 {
		return "", nil, false
	}
	return bestBody, append([]string(nil), units[bestCount:]...), true
}

func finalReplyChunkFitsWithTheme(chunk finalReplyChunk, themeKey string) bool {
	if strings.TrimSpace(themeKey) == "" {
		themeKey = cardThemeFinal
	}
	op := Operation{
		Kind:            OperationSendCard,
		CardTitle:       chunk.title,
		CardSubtitle:    chunk.subtitle,
		CardSubtitleTag: cardTextTagLarkMarkdown,
		CardBody:        chunk.renderedBody,
		CardThemeKey:    themeKey,
		CardElements:    chunk.elements,
		CardUpdateMulti: true,
		cardEnvelope:    cardEnvelopeV2,
		card:            finalReplyCardDocument(chunk.title, chunk.subtitle, chunk.renderedBody, themeKey, chunk.elements),
	}
	payload := renderOperationCard(op, op.effectiveCardEnvelope())
	return feishuInteractiveMessageTransportFits(payload)
}

func explodeFinalReplyUnit(unit string) []string {
	if unit == "" {
		return []string{unit}
	}
	if parts := explodeFencedFinalReplyUnit(unit); len(parts) > 1 {
		return parts
	}
	if segments := markdown.SplitFenceSegments(unit); len(segments) > 1 {
		parts := make([]string, 0, len(segments))
		for _, seg := range segments {
			if seg.Text != "" {
				parts = append(parts, seg.Text)
			}
		}
		if len(parts) > 1 {
			return parts
		}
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

func explodeFencedFinalReplyUnit(unit string) []string {
	segments := markdown.SplitFenceSegments(unit)
	if len(segments) != 1 || !segments[0].Fenced || segments[0].Text != unit {
		return nil
	}
	lines := strings.SplitAfter(unit, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) < 3 {
		return nil
	}
	open := lines[0]
	closeLine := lines[len(lines)-1]
	openChar, openCount, openOK := markdown.FenceMarker(open)
	if !openOK || !markdown.IsClosingFence(closeLine, openChar, openCount) {
		return nil
	}
	inner := lines[1 : len(lines)-1]
	var first, second string
	if len(inner) >= 2 {
		mid := len(inner) / 2
		first = open + strings.Join(inner[:mid], "") + closeLine
		second = open + strings.Join(inner[mid:], "") + closeLine
	} else {
		prefix, suffix := splitFinalReplyUnitRunes(inner[0])
		if prefix == "" || suffix == "" {
			return nil
		}
		first = open + prefix
		if !strings.HasSuffix(first, "\n") {
			first += "\n"
		}
		first += closeLine
		second = open + suffix
		if !strings.HasSuffix(second, "\n") {
			second += "\n"
		}
		second += closeLine
	}
	if len(first) >= len(unit) || len(second) >= len(unit) {
		return nil
	}
	return []string{first, second}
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
	if len(parts) > 0 && parts[len(parts)-1] == "" {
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
