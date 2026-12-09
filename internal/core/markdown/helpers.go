// Package markdown provides shared markdown fence and link parsing helpers
// used by the feishu card renderer and the feishu preview rewriter.
package markdown

import (
	"net/url"
	"strings"
)

// FenceSegment represents a contiguous run of text that is either inside a
// markdown fenced code block or outside of one.
type FenceSegment struct {
	Fenced bool
	Text   string
}

// SplitFenceSegments splits text into alternating fenced / non-fenced segments
// by scanning for markdown code fence markers (``` or ~~~).
func SplitFenceSegments(text string) []FenceSegment {
	if text == "" {
		return nil
	}
	lines := strings.SplitAfter(text, "\n")
	if len(lines) == 0 {
		return []FenceSegment{{Text: text}}
	}
	segments := make([]FenceSegment, 0, len(lines))
	var current strings.Builder
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	flush := func(fenced bool) {
		if current.Len() == 0 {
			return
		}
		segments = append(segments, FenceSegment{
			Fenced: fenced,
			Text:   current.String(),
		})
		current.Reset()
	}
	for _, line := range lines {
		char, count, ok := FenceMarker(line)
		switch {
		case !inFence && ok:
			flush(false)
			current.WriteString(line)
			inFence = true
			fenceChar = char
			fenceLen = count
		case inFence:
			current.WriteString(line)
			if IsClosingFence(line, fenceChar, fenceLen) {
				flush(true)
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
		default:
			current.WriteString(line)
		}
	}
	flush(inFence)
	return segments
}

// FenceMarker checks whether line is a markdown code fence opener. Returns the
// fence character (backtick or tilde), the run length, and true if it is a
// valid fence marker (>= 3 characters).
func FenceMarker(line string) (byte, int, bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	switch trimmed[0] {
	case '`', '~':
		char := trimmed[0]
		count := 1
		for count < len(trimmed) && trimmed[count] == char {
			count++
		}
		if count >= 3 {
			return char, count, true
		}
	}
	return 0, 0, false
}

// IsClosingFence reports whether line closes a fence with the given character
// and minimum length. A closing fence may only be followed by whitespace.
func IsClosingFence(line string, fenceChar byte, fenceLen int) bool {
	char, count, ok := FenceMarker(line)
	if !ok || char != fenceChar || count < fenceLen {
		return false
	}
	trimmed := strings.TrimLeft(line, " \t")
	return strings.Trim(trimmed[count:], " \t\r\n") == ""
}

// ConsecutiveByteRun counts how many consecutive bytes starting at position
// start in text equal to target.
func ConsecutiveByteRun(text string, start int, target byte) int {
	count := 0
	for start+count < len(text) && text[start+count] == target {
		count++
	}
	return count
}

// ClosingBacktickRun finds the position of a closing backtick run of exactly
// run length, starting from position start. Returns -1 if not found.
func ClosingBacktickRun(text string, start, run int) int {
	for i := start; i < len(text); i++ {
		if text[i] != '`' {
			continue
		}
		actual := ConsecutiveByteRun(text, i, '`')
		if actual == run {
			return i
		}
		i += actual - 1
	}
	return -1
}

// ParseMarkdownLinkAt parses a markdown inline link starting at position start
// (which must be '['). Returns the end position (exclusive), the link label,
// the raw target, and true on success. Handles nested brackets, inline code
// spans, and backslash escapes inside the label, as well as nested parentheses
// and backslash escapes inside the target.
func ParseMarkdownLinkAt(text string, start int) (end int, label, target string, ok bool) {
	if start < 0 || start >= len(text) || text[start] != '[' {
		return 0, "", "", false
	}
	labelEnd := -1
	bracketDepth := 0
	for i := start + 1; i < len(text); {
		switch text[i] {
		case '\\':
			if i+1 < len(text) {
				i += 2
			} else {
				i++
			}
		case '`':
			run := ConsecutiveByteRun(text, i, '`')
			if close := ClosingBacktickRun(text, i+run, run); close >= 0 {
				i = close + run
			} else {
				i += run
			}
		case '[':
			bracketDepth++
			i++
		case ']':
			if bracketDepth == 0 {
				labelEnd = i
			} else {
				bracketDepth--
				i++
			}
		default:
			i++
		}
		if labelEnd >= 0 {
			break
		}
	}
	if labelEnd < 0 {
		return 0, "", "", false
	}
	if labelEnd+1 >= len(text) || text[labelEnd+1] != '(' {
		return 0, "", "", false
	}
	targetStart := labelEnd + 2
	depth := 0
	for i := targetStart; i < len(text); i++ {
		switch text[i] {
		case '\\':
			if i+1 < len(text) {
				i++
			}
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return i + 1, text[start+1 : labelEnd], text[targetStart:i], true
			}
			depth--
		}
	}
	return 0, "", "", false
}

// ParseLocalFileURI parses a local file:// URI into its decoded filesystem path
// and optional #fragment. Supports Unix paths, localhost, UNC hosts, and
// Windows drive paths (file:///C:/...).
func ParseLocalFileURI(raw string) (path string, fragment string, ok bool) {
	raw = strings.TrimSpace(raw)
	if len(raw) < len("file://") || !strings.EqualFold(raw[:len("file://")], "file://") {
		return "", "", false
	}
	if strings.ContainsAny(raw, "\t\r\n") {
		return "", "", false
	}
	parsed, err := url.Parse(raw)
	if err == nil {
		if !strings.EqualFold(parsed.Scheme, "file") {
			return "", "", false
		}
		frag := ""
		if parsed.Fragment != "" {
			frag = "#" + parsed.Fragment
		}
		host := strings.TrimSpace(parsed.Host)
		if host != "" && !strings.EqualFold(host, "localhost") {
			if parsed.Path == "" {
				return "", "", false
			}
			return "//" + host + parsed.Path, frag, true
		}
		filePath := stripLeadingSlashBeforeDriveLetter(parsed.Path)
		if filePath == "" {
			return "", "", false
		}
		return filePath, frag, true
	}

	// Fallback when url.Parse fails (e.g. unescaped '%' in a raw local filename).
	rest := raw[len("file://"):]
	if len(rest) >= len("localhost/") && strings.EqualFold(rest[:len("localhost/")], "localhost/") {
		rest = rest[len("localhost"):]
	}
	if !strings.HasPrefix(rest, "/") {
		return "", "", false
	}
	frag := ""
	if idx := strings.IndexByte(rest, '#'); idx >= 0 {
		if idx+1 < len(rest) {
			frag = "#" + rest[idx+1:]
		}
		rest = rest[:idx]
	}
	filePath := stripLeadingSlashBeforeDriveLetter(rest)
	if filePath == "" {
		return "", "", false
	}
	return filePath, frag, true
}

func stripLeadingSlashBeforeDriveLetter(p string) string {
	if len(p) >= 3 && p[0] == '/' && (('a' <= p[1] && p[1] <= 'z') || ('A' <= p[1] && p[1] <= 'Z')) && p[2] == ':' {
		if len(p) == 3 || p[3] == '/' {
			return p[1:]
		}
	}
	return p
}

// UnwrapSingleCodeSpan unwraps a single outer markdown inline code span (e.g.
// "`foo`" or "“foo“"), returning its inner text and true when valid and non-blank.
func UnwrapSingleCodeSpan(text string) (inner string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || trimmed[0] != '`' {
		return "", false
	}
	run := ConsecutiveByteRun(trimmed, 0, '`')
	close := ClosingBacktickRun(trimmed, run, run)
	if close < 0 || close+run != len(trimmed) || close <= run {
		return "", false
	}
	inner = trimmed[run:close]
	if len(inner) >= 2 && inner[0] == ' ' && inner[len(inner)-1] == ' ' && strings.Trim(inner, " ") != "" {
		inner = inner[1 : len(inner)-1]
	}
	if strings.TrimSpace(inner) == "" {
		return "", false
	}
	return inner, true
}
