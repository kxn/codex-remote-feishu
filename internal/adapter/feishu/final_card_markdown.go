package feishu

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kxn/codex-remote-feishu/internal/core/markdown"
)

const finalCardMarkdownTableLimit = 5

func finalReplyCardDocument(title, subtitle, body, themeKey string, extraElements []map[string]any) *cardDocument {
	components := make([]cardComponent, 0, len(extraElements)+1)
	if strings.TrimSpace(body) != "" {
		components = append(components, cardMarkdownComponent{Content: body})
	}
	for _, element := range extraElements {
		components = append(components, newRawCardComponent(element))
	}
	return newCardDocumentWithHeader(title, cardTextTagPlainText, subtitle, cardTextTagLarkMarkdown, themeKey, components...)
}

// FormatFinalCardMarkdown applies Feishu CardKit v2 markdown safety guards
// (overflowing >5 tables to fenced text blocks and neutralizing unresolved
// local markdown link targets) to a card markdown body.
func FormatFinalCardMarkdown(text string) string {
	return renderFinalCardMarkdown(normalizeFinalCardSource(text))
}

func renderFinalCardMarkdown(text string) string {
	segments := markdown.SplitFenceSegments(text)
	if len(segments) == 0 {
		return ""
	}
	var out strings.Builder
	for _, segment := range segments {
		if segment.Fenced {
			out.WriteString(segment.Text)
			continue
		}
		out.WriteString(renderFinalCardMarkdownInline(segment.Text))
	}
	return out.String()
}

func normalizeFinalCardSource(text string) string {
	segments := markdown.SplitFenceSegments(text)
	if len(segments) == 0 {
		return ""
	}
	var out strings.Builder
	tableCount := 0
	for _, segment := range segments {
		if segment.Fenced {
			out.WriteString(segment.Text)
			continue
		}
		out.WriteString(normalizeFinalCardMarkdownTables(segment.Text, &tableCount))
	}
	return out.String()
}

func normalizeFinalCardMarkdownTables(text string, tableCount *int) string {
	if text == "" {
		return ""
	}
	lines := strings.SplitAfter(text, "\n")
	if len(lines) == 0 {
		return text
	}
	var out strings.Builder
	for i := 0; i < len(lines); {
		if !startsFinalCardMarkdownTable(lines, i) {
			out.WriteString(lines[i])
			i++
			continue
		}
		end := endFinalCardMarkdownTable(lines, i)
		block := strings.Join(lines[i:end], "")
		*tableCount = *tableCount + 1
		if *tableCount <= finalCardMarkdownTableLimit {
			out.WriteString(block)
		} else {
			out.WriteString(renderOverflowFinalCardTable(block))
		}
		i = end
	}
	return out.String()
}

func startsFinalCardMarkdownTable(lines []string, index int) bool {
	if index < 0 || index+1 >= len(lines) {
		return false
	}
	return isFinalCardMarkdownTableHeaderLine(lines[index]) && isFinalCardMarkdownTableSeparatorLine(lines[index+1])
}

func endFinalCardMarkdownTable(lines []string, start int) int {
	end := start + 2
	for end < len(lines) && isFinalCardMarkdownTableRowLine(lines[end]) {
		end++
	}
	return end
}

func isFinalCardMarkdownTableHeaderLine(line string) bool {
	line = strings.TrimSpace(strings.TrimRight(line, "\n"))
	if line == "" || strings.Contains(line, "```") || strings.Contains(line, "~~~") {
		return false
	}
	return strings.Count(line, "|") >= 1
}

func isFinalCardMarkdownTableSeparatorLine(line string) bool {
	line = strings.TrimSpace(strings.TrimRight(line, "\n"))
	if line == "" || !strings.Contains(line, "|") || !strings.Contains(line, "-") {
		return false
	}
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	parts := strings.Split(line, "|")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return false
		}
		part = strings.Trim(part, ":")
		if len(part) < 3 {
			return false
		}
		for _, ch := range part {
			if ch != '-' {
				return false
			}
		}
	}
	return true
}

func isFinalCardMarkdownTableRowLine(line string) bool {
	line = strings.TrimSpace(strings.TrimRight(line, "\n"))
	return line != "" && strings.Contains(line, "|")
}

func renderOverflowFinalCardTable(block string) string {
	hasTrailingNewline := strings.HasSuffix(block, "\n")
	block = strings.TrimRight(block, "\n")
	if block == "" {
		return ""
	}
	rendered := markdownFencedCodeBlock("text", block)
	if hasTrailingNewline {
		return rendered + "\n"
	}
	return rendered
}

func renderFinalCardMarkdownInline(text string) string {
	if text == "" {
		return ""
	}
	var out strings.Builder
	for i := 0; i < len(text); {
		if text[i] == '`' {
			run := markdown.ConsecutiveByteRun(text, i, '`')
			close := markdown.ClosingBacktickRun(text, i+run, run)
			if close < 0 {
				out.WriteString(text[i:])
				break
			}
			out.WriteString(text[i : close+run])
			i = close + run
			continue
		}
		if text[i] == '!' && i+1 < len(text) && text[i+1] == '[' {
			end, label, target, ok := markdown.ParseMarkdownLinkAt(text, i+1)
			if ok {
				switch {
				case isFeishuCardImageKey(target):
					out.WriteString(text[i:end])
				case shouldNeutralizeFinalMarkdownTarget(target):
					out.WriteString(renderNeutralizedLocalMarkdownLink(label, target))
				default:
					display := strings.TrimSpace(formatFinalCardLinkLabel(label))
					if display == "" {
						display = strings.TrimSpace(target)
					}
					out.WriteByte('[')
					out.WriteString(display)
					out.WriteString("](")
					out.WriteString(strings.TrimSpace(target))
					out.WriteByte(')')
				}
				i = end
				continue
			}
		}
		if text[i] == '[' {
			end, label, target, ok := markdown.ParseMarkdownLinkAt(text, i)
			if ok && shouldNeutralizeFinalMarkdownTarget(target) {
				out.WriteString(renderNeutralizedLocalMarkdownLink(label, target))
				i = end
				continue
			}
			if ok {
				display := formatFinalCardLinkLabel(label)
				if display != label {
					out.WriteByte('[')
					out.WriteString(display)
					out.WriteString("](")
					out.WriteString(target)
					out.WriteByte(')')
				} else {
					out.WriteString(text[i:end])
				}
				i = end
				continue
			}
		}
		if end, rendered, ok := renderBareFileURIAt(text, i); ok {
			out.WriteString(rendered)
			i = end
			continue
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String()
}

func formatFinalCardLinkLabel(label string) string {
	if inner, ok := markdown.UnwrapSingleCodeSpan(label); ok && !strings.ContainsAny(inner, "[]\r\n") {
		return inner
	}
	return label
}

func renderBareFileURIAt(text string, start int) (int, string, bool) {
	if start < 0 || len(text)-start < len("file://") || !strings.EqualFold(text[start:start+len("file://")], "file://") {
		return 0, "", false
	}
	if start > 0 {
		prev, _ := utf8.DecodeLastRuneInString(text[:start])
		if !unicode.IsSpace(prev) && !strings.ContainsRune("([{\"'<,.;:!?，。；：！？、（【《“‘", prev) {
			return 0, "", false
		}
	}
	scanEnd := start
	for scanEnd < len(text) {
		r, size := utf8.DecodeRuneInString(text[scanEnd:])
		if unicode.IsSpace(r) || strings.ContainsRune("`<>[]{}'\"”’》】）,;!?，。；！？、", r) {
			break
		}
		scanEnd += size
	}
	candidateEnd := trimBareFileURITrailingPunctuation(text[start:scanEnd])
	if candidateEnd <= len("file://") {
		return 0, "", false
	}
	filePath, frag, ok := markdown.ParseLocalFileURI(text[start : start+candidateEnd])
	if !ok {
		return 0, "", false
	}
	return start + candidateEnd, markdownCodeSpan(filePath + frag), true
}

func trimBareFileURITrailingPunctuation(raw string) int {
	end := len(raw)
	for end > 0 {
		r, size := utf8.DecodeLastRuneInString(raw[:end])
		switch r {
		case '.', ',', ';', ':', '!', '?', '，', '。', '；', '：', '！', '？', '"', '\'', '”', '’':
			end -= size
		case ')':
			prefix := raw[:end-size]
			if strings.Count(prefix, "(") > strings.Count(prefix, ")") {
				return end
			}
			end -= size
		default:
			return end
		}
	}
	return end
}

func isFeishuCardImageKey(target string) bool {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" || !strings.HasPrefix(trimmed, "img_") {
		return false
	}
	return !strings.ContainsAny(trimmed, " \t\r\n/\\:")
}

func shouldNeutralizeFinalMarkdownTarget(target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	if strings.HasPrefix(target, "<") && strings.HasSuffix(target, ">") {
		target = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(target, "<"), ">"))
	}
	if target == "" || strings.HasPrefix(target, "#") {
		return false
	}
	lower := strings.ToLower(target)
	if strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "mailto:") ||
		strings.HasPrefix(lower, "feishu://") ||
		strings.HasPrefix(lower, "lark://") {
		return false
	}
	return true
}

func renderNeutralizedLocalMarkdownLink(label, target string) string {
	label = strings.TrimSpace(label)
	target = strings.TrimSpace(target)
	if strings.HasPrefix(target, "<") && strings.HasSuffix(target, ">") {
		target = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(target, "<"), ">"))
	}
	if filePath, frag, ok := markdown.ParseLocalFileURI(target); ok {
		target = filePath + frag
	}
	if inner, ok := markdown.UnwrapSingleCodeSpan(label); ok && inner == target {
		return label
	}
	targetLiteral := markdownCodeSpan(target)
	switch {
	case label == "":
		return targetLiteral
	case label == target:
		return label
	default:
		return label + " (" + targetLiteral + ")"
	}
}

func markdownCodeSpan(text string) string {
	run := maxBacktickRun(text) + 1
	fence := strings.Repeat("`", run)
	return fence + text + fence
}

func maxBacktickRun(text string) int {
	maxRun := 0
	current := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '`' {
			current++
			if current > maxRun {
				maxRun = current
			}
			continue
		}
		current = 0
	}
	return maxRun
}
