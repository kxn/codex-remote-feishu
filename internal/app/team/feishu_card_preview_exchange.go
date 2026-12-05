package team

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/core/markdown"
)

var (
	reCardExchangeMDLink = regexp.MustCompile(`(!?)\[([^\]]*)\]\((exchange://([A-Za-z0-9_-]+))(?:\s+"[^"]*")?\)`)
	reCardExchangeToken  = regexp.MustCompile("(?i)`?(exchange://([A-Za-z0-9_-]+))`?")
)

// ExchangePreviewResolveRequest describes a single `exchange://` reference found
// inside an outbound Feishu card that should be resolved into a clickable Drive or Web link.
type ExchangePreviewResolveRequest struct {
	ProjectID   string
	ExchangeURI string
	PreviewReq  previewpkg.FinalBlockPreviewRequest
}

// ExchangePreviewResolveResult describes the resolved target URL and human-readable metadata
// for an `exchange://` object referenced in an outbound Feishu card.
type ExchangePreviewResolveResult struct {
	URL         string
	Filename    string
	DisplayName string
	SizeBytes   int64
	MimeType    string
	Kind        string // "drive" | "web" | "download"
	Missing     bool
	Expired     bool
	Forbidden   bool
}

// ExchangePreviewResolver publishes or resolves an `exchange://` URI for card link rewriting.
type ExchangePreviewResolver func(ctx context.Context, req ExchangePreviewResolveRequest) (ExchangePreviewResolveResult, error)

type exchangeResolvedEntry struct {
	res ExchangePreviewResolveResult
	err error
}

func rewriteExchangeLinksInCard(
	ctx context.Context,
	rawBody string,
	projectID string,
	previewReq previewpkg.FinalBlockPreviewRequest,
	resolver ExchangePreviewResolver,
) (string, bool, error) {
	if resolver == nil || strings.TrimSpace(rawBody) == "" || !strings.Contains(strings.ToLower(rawBody), "exchange://") {
		return rawBody, false, nil
	}
	segments := markdown.SplitFenceSegments(rawBody)
	if len(segments) == 0 {
		return rawBody, false, nil
	}

	cache := map[string]exchangeResolvedEntry{}
	resolveOnce := func(objectID string) (ExchangePreviewResolveResult, error) {
		key := strings.TrimSpace(objectID)
		if entry, ok := cache[key]; ok {
			return entry.res, entry.err
		}
		res, err := resolver(ctx, ExchangePreviewResolveRequest{
			ProjectID:   strings.TrimSpace(projectID),
			ExchangeURI: "exchange://" + key,
			PreviewReq:  previewReq,
		})
		cache[key] = exchangeResolvedEntry{res: res, err: err}
		return res, err
	}

	var (
		out     strings.Builder
		changed bool
		errs    []string
	)
	for _, seg := range segments {
		if seg.Fenced {
			out.WriteString(seg.Text)
			continue
		}
		rewritten, segChanged, segErrs := rewriteExchangeLinksInInlineSegment(seg.Text, resolveOnce)
		out.WriteString(rewritten)
		if segChanged {
			changed = true
		}
		errs = append(errs, segErrs...)
	}
	var retErr error
	if len(errs) > 0 {
		retErr = fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return out.String(), changed, retErr
}

func rewriteExchangeLinksInInlineSegment(
	text string,
	resolve func(objectID string) (ExchangePreviewResolveResult, error),
) (string, bool, []string) {
	if !strings.Contains(strings.ToLower(text), "exchange://") {
		return text, false, nil
	}

	var errs []string
	changed := false

	// Pass 1: rewrite markdown links `[label](exchange://obj_xxx)` (never images or links outside code spans).
	// Protect inline code spans first so `[foo](exchange://...)` inside backticks is left untouched.
	parts := splitInlineCodeSpans(text)
	var pass1 strings.Builder
	for _, part := range parts {
		if part.isCode {
			pass1.WriteString(part.text)
			continue
		}
		pass1.WriteString(replaceExchangeMDLinksInPlain(part.text, resolve, &changed, &errs))
	}

	// Pass 2: rewrite standalone backtick spans (`exchange://obj_xxx`) and bare `exchange://obj_xxx` tokens.
	parts2 := splitInlineCodeSpans(pass1.String())
	var pass2 strings.Builder
	for _, part := range parts2 {
		if part.isCode {
			rawCode := strings.TrimSpace(part.text)
			if objID, ok := matchStandaloneBacktickExchange(rawCode); ok {
				res, err := resolve(objID)
				if err != nil {
					errs = append(errs, err.Error())
					pass2.WriteString(part.text)
					continue
				}
				if replacement, handled := formatExchangeTokenReplacement(res, pass2.String(), &pass2); handled {
					changed = true
					pass2.WriteString(replacement)
					continue
				}
			}
			pass2.WriteString(part.text)
			continue
		}
		plainChanged, plainErrs := appendPlainWithBareExchangeTokens(&pass2, part.text, resolve)
		if plainChanged {
			changed = true
		}
		errs = append(errs, plainErrs...)
	}

	return pass2.String(), changed, errs
}

type inlineSegmentPart struct {
	text   string
	isCode bool
}

func splitInlineCodeSpans(text string) []inlineSegmentPart {
	if text == "" || !strings.Contains(text, "`") {
		return []inlineSegmentPart{{text: text}}
	}
	var out []inlineSegmentPart
	pos := 0
	for pos < len(text) {
		idx := strings.IndexByte(text[pos:], '`')
		if idx < 0 {
			out = append(out, inlineSegmentPart{text: text[pos:]})
			break
		}
		start := pos + idx
		tickEnd := start
		for tickEnd < len(text) && text[tickEnd] == '`' {
			tickEnd++
		}
		delim := text[start:tickEnd]
		closeIdx := -1
		searchFrom := tickEnd
		for searchFrom < len(text) {
			cand := strings.Index(text[searchFrom:], delim)
			if cand < 0 {
				break
			}
			absCand := searchFrom + cand
			afterCand := absCand + len(delim)
			if afterCand < len(text) && text[afterCand] == '`' {
				searchFrom = afterCand
				for searchFrom < len(text) && text[searchFrom] == '`' {
					searchFrom++
				}
				continue
			}
			closeIdx = afterCand
			break
		}
		if closeIdx < 0 {
			out = append(out, inlineSegmentPart{text: text[pos:]})
			break
		}
		if start > pos {
			out = append(out, inlineSegmentPart{text: text[pos:start]})
		}
		out = append(out, inlineSegmentPart{text: text[start:closeIdx], isCode: true})
		pos = closeIdx
	}
	return out
}

func replaceExchangeMDLinksInPlain(
	plain string,
	resolve func(objectID string) (ExchangePreviewResolveResult, error),
	changed *bool,
	errs *[]string,
) string {
	matches := reCardExchangeMDLink.FindAllStringSubmatchIndex(plain, -1)
	if len(matches) == 0 {
		return plain
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		b.WriteString(plain[last:m[0]])
		bang := plain[m[2]:m[3]]
		label := plain[m[4]:m[5]]
		rawURI := plain[m[6]:m[7]]
		objID := plain[m[8]:m[9]]
		if bang == "!" {
			b.WriteString(plain[m[0]:m[1]])
			last = m[1]
			continue
		}
		res, err := resolve(objID)
		if err != nil {
			*errs = append(*errs, err.Error())
			b.WriteString(plain[m[0]:m[1]])
			last = m[1]
			continue
		}
		if res.Forbidden {
			b.WriteString(plain[m[0]:m[1]])
			last = m[1]
			continue
		}
		if res.Missing || res.Expired {
			name := firstNonEmptyTrimmed(usefulExchangeLinkLabel(label, rawURI, objID), formatExchangeObjectBaseName(res))
			if name != "" {
				b.WriteString(fmt.Sprintf("`%s（已过期）`", name))
				*changed = true
			} else {
				b.WriteString(plain[m[0]:m[1]])
			}
			last = m[1]
			continue
		}
		if strings.TrimSpace(res.URL) == "" {
			b.WriteString(plain[m[0]:m[1]])
			last = m[1]
			continue
		}
		finalLabel := usefulExchangeLinkLabel(label, rawURI, objID)
		if finalLabel == "" {
			finalLabel = formatExchangeDisplayLabel(res)
		} else if res.Kind == "download" && res.SizeBytes > 0 && !strings.Contains(finalLabel, "(") && !strings.Contains(finalLabel, "（") {
			if strings.EqualFold(strings.TrimSpace(finalLabel), strings.TrimSpace(formatExchangeObjectBaseName(res))) {
				finalLabel = formatExchangeDisplayLabel(res)
			}
		}
		if finalLabel == "" {
			finalLabel = rawURI
		}
		b.WriteString(fmt.Sprintf("[%s](%s)", escapeMarkdownLinkLabel(finalLabel), res.URL))
		*changed = true
		last = m[1]
	}
	b.WriteString(plain[last:])
	return b.String()
}

func matchStandaloneBacktickExchange(codeSpan string) (string, bool) {
	if !strings.HasPrefix(codeSpan, "`") || !strings.HasSuffix(codeSpan, "`") {
		return "", false
	}
	inner := strings.TrimSpace(strings.Trim(codeSpan, "`"))
	if strings.ContainsAny(inner, " \t\r\n") {
		return "", false
	}
	if !strings.HasPrefix(strings.ToLower(inner), "exchange://") {
		return "", false
	}
	id := strings.TrimSpace(inner[len("exchange://"):])
	if id == "" || !isExchangeIDBody(id) {
		return "", false
	}
	return id, true
}

func isExchangeIDBody(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func appendPlainWithBareExchangeTokens(
	out *strings.Builder,
	plain string,
	resolve func(objectID string) (ExchangePreviewResolveResult, error),
) (bool, []string) {
	matches := reCardExchangeToken.FindAllStringSubmatchIndex(plain, -1)
	if len(matches) == 0 {
		out.WriteString(plain)
		return false, nil
	}
	var (
		last    int
		changed bool
		errs    []string
	)
	for _, m := range matches {
		chunk := plain[last:m[0]]
		out.WriteString(chunk)
		accumulated := out.String()
		if isInsideMarkdownParenTarget(accumulated) || isPrecededByURLWordChar(accumulated) {
			out.WriteString(plain[m[0]:m[1]])
			last = m[1]
			continue
		}
		objID := plain[m[4]:m[5]]
		res, err := resolve(objID)
		if err != nil {
			errs = append(errs, err.Error())
			out.WriteString(plain[m[0]:m[1]])
			last = m[1]
			continue
		}
		if replacement, handled := formatExchangeTokenReplacement(res, accumulated, out); handled {
			out.WriteString(replacement)
			changed = true
		} else {
			out.WriteString(plain[m[0]:m[1]])
		}
		last = m[1]
	}
	out.WriteString(plain[last:])
	return changed, errs
}

func isInsideMarkdownParenTarget(prefix string) bool {
	return strings.HasSuffix(prefix, "](")
}

func isPrecededByURLWordChar(prefix string) bool {
	if prefix == "" {
		return false
	}
	last := rune(prefix[len(prefix)-1])
	return unicode.IsLetter(last) || unicode.IsDigit(last) || last == '_' || last == '/' || last == '='
}

func formatExchangeTokenReplacement(res ExchangePreviewResolveResult, accumulated string, writer *strings.Builder) (string, bool) {
	if replacement, handled := formatExchangeTokenReplacementDirect(res); handled {
		if trimmedSuffix, ok := trimDuplicateFilenamePrefix(accumulated, accumulated, res); ok {
			// Rewrite writer without the duplicated trailing `<filename>：` prefix.
			keep := accumulated[:len(accumulated)-len(trimmedSuffix)]
			writer.Reset()
			writer.WriteString(keep)
		}
		return replacement, true
	}
	return "", false
}

func formatExchangeTokenReplacementDirect(res ExchangePreviewResolveResult) (string, bool) {
	if res.Forbidden {
		return "", false
	}
	if res.Missing || res.Expired {
		name := formatExchangeObjectBaseName(res)
		if name == "" {
			return "", false
		}
		return fmt.Sprintf("`%s（已过期）`", name), true
	}
	if strings.TrimSpace(res.URL) == "" {
		return "", false
	}
	label := formatExchangeDisplayLabel(res)
	if label == "" {
		label = "查看文件"
	}
	return fmt.Sprintf("[%s](%s)", escapeMarkdownLinkLabel(label), res.URL), true
}

func trimDuplicateFilenamePrefix(chunk, fullBefore string, res ExchangePreviewResolveResult) (string, bool) {
	names := []string{strings.TrimSpace(res.DisplayName), strings.TrimSpace(res.Filename)}
	lineStart := strings.LastIndexByte(chunk, '\n')
	lineTail := chunk
	if lineStart >= 0 {
		lineTail = chunk[lineStart+1:]
	}
	trimmedSpaces := strings.TrimRight(lineTail, " \t")
	spacesLen := len(lineTail) - len(trimmedSpaces)

	var sepLen int
	switch {
	case strings.HasSuffix(trimmedSpaces, "："):
		sepLen = len("：")
	case strings.HasSuffix(trimmedSpaces, ":"):
		sepLen = len(":")
	default:
		return "", false
	}
	beforeSep := strings.TrimRight(trimmedSpaces[:len(trimmedSpaces)-sepLen], " \t")
	extraSpaceBeforeSep := len(trimmedSpaces) - sepLen - len(beforeSep)

	for _, name := range names {
		if name == "" {
			continue
		}
		candidates := []string{
			fmt.Sprintf("`%s`", name),
			fmt.Sprintf("**%s**", name),
			name,
		}
		for _, cand := range candidates {
			if len(beforeSep) < len(cand) {
				continue
			}
			tail := beforeSep[len(beforeSep)-len(cand):]
			if !strings.EqualFold(tail, cand) {
				continue
			}
			beforeCand := beforeSep[:len(beforeSep)-len(cand)]
			if beforeCand != "" {
				lastChar := beforeCand[len(beforeCand)-1]
				if (lastChar >= 'a' && lastChar <= 'z') || (lastChar >= 'A' && lastChar <= 'Z') || (lastChar >= '0' && lastChar <= '9') || lastChar == '_' || lastChar == '/' || lastChar == '.' {
					continue
				}
			}
			dropLen := len(cand) + extraSpaceBeforeSep + sepLen + spacesLen
			if dropLen <= len(chunk) && strings.HasSuffix(fullBefore, lineTail[len(lineTail)-dropLen:]) {
				return lineTail[len(lineTail)-dropLen:], true
			}
		}
	}
	return "", false
}

func usefulExchangeLinkLabel(label, rawURI, objID string) string {
	trimmed := strings.TrimSpace(label)
	if trimmed == "" || strings.EqualFold(trimmed, strings.TrimSpace(rawURI)) || strings.EqualFold(trimmed, strings.TrimSpace(objID)) {
		return ""
	}
	return trimmed
}

func formatExchangeObjectBaseName(res ExchangePreviewResolveResult) string {
	return firstNonEmptyTrimmed(res.DisplayName, res.Filename)
}

func formatExchangeDisplayLabel(res ExchangePreviewResolveResult) string {
	name := formatExchangeObjectBaseName(res)
	if name == "" {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(res.Kind), "download") && res.SizeBytes > 0 {
		return fmt.Sprintf("%s (%s)", name, HumanReadableBytes(res.SizeBytes))
	}
	return name
}

func escapeMarkdownLinkLabel(label string) string {
	return strings.NewReplacer("[", "\\[", "]", "\\]").Replace(strings.TrimSpace(label))
}
