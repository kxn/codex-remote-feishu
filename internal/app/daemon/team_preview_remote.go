package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/markdown"
)

const remotePreviewMaxFileBytes int64 = 10 << 20

var (
	reMarkdownImage     = regexp.MustCompile(`!\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	reTrailingLineRange = regexp.MustCompile(`:\d+(?::\d+)?$`)
)

// ExtractPreviewCandidateRefs scans Markdown/text and optional turnDiff for local file references
// that may exist only on the Edge Node.
func ExtractPreviewCandidateRefs(text string, turnDiff *control.TurnDiffSnapshot) []team.PreviewFetchRef {
	refs, _ := extractPreviewCandidateRefsWithAliases(text, turnDiff)
	return refs
}

func extractPreviewCandidateRefsWithAliases(text string, turnDiff *control.TurnDiffSnapshot) ([]team.PreviewFetchRef, map[string][]string) {
	var refs []team.PreviewFetchRef
	seen := map[string]bool{}
	aliases := map[string][]string{}
	aliasSeen := map[string]map[string]bool{}
	addAlias := func(normPath, rawAlias string) {
		rawAlias = strings.TrimSpace(rawAlias)
		if rawAlias == "" || rawAlias == normPath {
			return
		}
		if aliasSeen[normPath] == nil {
			aliasSeen[normPath] = map[string]bool{}
		}
		if !aliasSeen[normPath][rawAlias] {
			aliasSeen[normPath][rawAlias] = true
			aliases[normPath] = append(aliases[normPath], rawAlias)
		}
	}
	add := func(raw, kind string, delimited bool) {
		trimmed := strings.TrimSpace(strings.Trim(raw, "<>\"'"))
		if trimmed == "" {
			return
		}
		normPath := ""
		var candidateAliases []string
		if filePath, frag, isFileURI := markdown.ParseLocalFileURI(trimmed); isFileURI {
			uriNoFrag := trimmed
			if frag != "" {
				if idx := strings.IndexByte(uriNoFrag, '#'); idx >= 0 {
					uriNoFrag = uriNoFrag[:idx]
				}
			}
			var lineSuffix string
			normPath, lineSuffix = splitPreviewLineSuffix(filePath)
			candidateAliases = append(candidateAliases, uriNoFrag)
			if lineSuffix != "" && strings.HasSuffix(uriNoFrag, lineSuffix) {
				candidateAliases = append(candidateAliases, strings.TrimSuffix(uriNoFrag, lineSuffix))
			}
		} else {
			normPath, _ = splitPreviewRefSuffix(trimmed)
		}
		if !isCandidateLocalPreviewRef(normPath, delimited) {
			return
		}
		for _, alias := range candidateAliases {
			addAlias(normPath, alias)
		}
		if seen[normPath] {
			return
		}
		seen[normPath] = true
		refs = append(refs, team.PreviewFetchRef{Path: normPath, Kind: kind})
	}

	for _, segment := range markdown.SplitFenceSegments(text) {
		if segment.Fenced {
			continue
		}
		seg := segment.Text
		scanPlainGap := func(gap string) {
			scanPlainPreviewGap(gap, add)
		}
		last := 0
		for i := 0; i < len(seg); {
			if seg[i] == '`' {
				run := markdown.ConsecutiveByteRun(seg, i, '`')
				if close := markdown.ClosingBacktickRun(seg, i+run, run); close >= 0 {
					scanPlainGap(seg[last:i])
					inner := strings.TrimSpace(seg[i+run : close])
					if end, _, target, ok := markdown.ParseMarkdownLinkAt(inner, 0); ok && end == len(inner) {
						add(target, "file", true)
					} else if inner != "" {
						add(inner, "file", true)
					}
					i = close + run
					last = i
					continue
				}
			}
			isImg := seg[i] == '!' && i+1 < len(seg) && seg[i+1] == '['
			if isImg || seg[i] == '[' {
				linkStart := i
				if isImg {
					linkStart = i + 1
				}
				if end, _, target, ok := markdown.ParseMarkdownLinkAt(seg, linkStart); ok {
					scanPlainGap(seg[last:i])
					kind := "file"
					if isImg {
						kind = "inline_image"
					}
					add(target, kind, true)
					i = end
					last = i
					continue
				}
			}
			i++
		}
		scanPlainGap(seg[last:])
	}
	if turnDiff != nil && strings.TrimSpace(turnDiff.Diff) != "" {
		for _, line := range strings.Split(turnDiff.Diff, "\n") {
			if strings.HasPrefix(line, "+++ b/") {
				add(strings.TrimPrefix(line, "+++ b/"), "diff_anchor", true)
			} else if strings.HasPrefix(line, "--- a/") {
				add(strings.TrimPrefix(line, "--- a/"), "diff_anchor", true)
			}
		}
	}
	return refs, aliases
}

func scanPlainPreviewGap(gap string, add func(raw, kind string, delimited bool)) {
	for i := 0; i < len(gap); {
		r, size := utf8.DecodeRuneInString(gap[i:])
		if unicode.IsSpace(r) || strings.ContainsRune("(<\"',;!?，。；！？、)>\"'》）】”’", r) {
			i += size
			continue
		}
		j := i
		for j < len(gap) {
			rj, sizej := utf8.DecodeRuneInString(gap[j:])
			if unicode.IsSpace(rj) || strings.ContainsRune(",;!?，。；！？、]}'\"》）】>”’<", rj) {
				break
			}
			j += sizej
		}
		cleaned := trimBareCandidateField(gap[i:j])
		if cleaned != "" {
			add(cleaned, "file", false)
		}
		i = j
	}
}

func trimBareCandidateField(field string) string {
	cleaned := strings.TrimLeft(field, "(<\"'")
	for cleaned != "" {
		trimmed := strings.TrimRight(cleaned, ".,;!?，。；！？、)>\"'")
		if trimmed != cleaned {
			// Preserve a trailing ')' when balanced with an earlier '(' inside the path.
			if strings.HasSuffix(cleaned, ")") && strings.Count(trimmed, "(") > strings.Count(trimmed, ")") {
				break
			}
			cleaned = trimmed
			continue
		}
		break
	}
	return cleaned
}

// ExtractMarkdownRelativeImageRefs extracts relative image targets (`![alt](./img.png)`) inside a Markdown file.
func ExtractMarkdownRelativeImageRefs(mdText string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range reMarkdownImage.FindAllStringSubmatch(mdText, -1) {
		if len(m) < 2 {
			continue
		}
		target := strings.TrimSpace(strings.Trim(m[1], "<>\"'"))
		if target == "" || strings.HasPrefix(target, "#") || hasRemoteScheme(target) {
			continue
		}
		if filepath.IsAbs(target) || (len(target) >= 2 && target[1] == ':') || strings.HasPrefix(target, "/") {
			continue
		}
		if !seen[target] {
			seen[target] = true
			out = append(out, target)
		}
	}
	return out
}

func (a *App) makeExchangeMediaResolver() team.ExchangeMediaResolver {
	return func(ctx context.Context, exchangeURI string) (string, func(), error) {
		cleanup := func() {}
		tr := a.activeTeamRuntime()
		if tr == nil || tr.Exchange == nil {
			return "", cleanup, fmt.Errorf("exchange store unavailable")
		}
		objID := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(exchangeURI), "exchange://"))
		rc, meta, err := tr.Exchange.Open(ctx, objID)
		if err != nil {
			return "", cleanup, err
		}
		defer rc.Close()

		tmpDir, err := os.MkdirTemp("", "codex-exch-media-*")
		if err != nil {
			return "", cleanup, err
		}
		cleanup = func() { _ = os.RemoveAll(tmpDir) }
		name := "attachment.bin"
		if meta != nil && strings.TrimSpace(meta.Filename) != "" {
			name = filepath.Base(strings.TrimSpace(meta.Filename))
		}
		dst := filepath.Join(tmpDir, name)
		out, err := os.Create(dst)
		if err != nil {
			cleanup()
			return "", func() {}, err
		}
		if _, err := io.Copy(out, rc); err != nil {
			_ = out.Close()
			cleanup()
			return "", func() {}, err
		}
		if err := out.Close(); err != nil {
			cleanup()
			return "", func() {}, err
		}
		return dst, cleanup, nil
	}
}

func (a *App) makeRemotePreviewStager() team.RemotePreviewStager {
	return func(ctx context.Context, nodeID, remoteBaseDir, body string) (string, string, func(), error) {
		cleanup := func() {}
		if a == nil {
			return "", body, cleanup, nil
		}
		nh := a.activeNodeHub()
		normNode := team.NormalizeNodeID(nodeID)
		if nh == nil || normNode == team.LocalNodeID || !nh.Registry().IsOnline(normNode) {
			return "", body, cleanup, nil
		}
		provider := nodehub.NewRemoteNodeProvider(normNode, nh.Registry(), nh.BaseURL())
		return StageRemotePreview(ctx, normNode, remoteBaseDir, body, nil, provider)
	}
}

// StageRemotePreview fetches referenced preview files <= 10MB (plus relative inline images in Markdown)
// from an Edge Node into an isolated Hub temporary staging directory, while rewriting `too_large` (>10MB)
// artifacts to `exchange://...` summaries so Hub Drive/WebPreview stays unchanged and secrets never leave Hub.
func StageRemotePreview(
	ctx context.Context,
	_ string,
	remoteBaseDir string,
	body string,
	turnDiff *control.TurnDiffSnapshot,
	provider team.NodeProvider,
) (stagedDir string, stagedBody string, cleanup func(), err error) {
	cleanup = func() {}
	if provider == nil || strings.TrimSpace(body) == "" {
		return "", body, cleanup, nil
	}
	refs, aliases := extractPreviewCandidateRefsWithAliases(body, turnDiff)
	if len(refs) == 0 {
		return "", body, cleanup, nil
	}
	fetchRes, err := provider.FetchPreviewRefs(ctx, &team.PreviewFetchRequest{
		BaseDir:  strings.TrimSpace(remoteBaseDir),
		Refs:     refs,
		MaxBytes: remotePreviewMaxFileBytes,
	})
	if err != nil {
		return "", body, cleanup, err
	}
	if fetchRes == nil || len(fetchRes.Items) == 0 {
		return "", body, cleanup, nil
	}

	tmpDir, err := os.MkdirTemp("", "codex-remote-preview-*")
	if err != nil {
		return "", body, cleanup, err
	}
	cleanup = func() { _ = os.RemoveAll(tmpDir) }

	stagedBody = body
	type stagedMD struct {
		stagedPath    string
		remoteDirPath string
		content       string
	}
	var stagedMarkdowns []stagedMD

	for idx, item := range fetchRes.Items {
		itemAliases := append([]string(nil), aliases[item.Path]...)
		sort.Slice(itemAliases, func(i, j int) bool {
			return len(itemAliases[i]) > len(itemAliases[j])
		})
		switch item.Status {
		case "too_large":
			if item.ExchangeID != "" {
				notice := formatExchangeOverflowNotice(item.Path, item.SizeBytes, item.ExchangeID)
				for _, alias := range itemAliases {
					stagedBody = replaceTooLargeTargetOccurrences(stagedBody, alias, notice)
				}
				stagedBody = replaceTooLargeTargetOccurrences(stagedBody, item.Path, notice)
			}
		case "ok":
			rawBytes, decErr := base64.StdEncoding.DecodeString(item.ContentBase64)
			if decErr != nil {
				continue
			}
			relDst, rewrittenTarget := computeStagedRelPath(remoteBaseDir, item.Path, idx)
			fullDst := filepath.Join(tmpDir, filepath.FromSlash(relDst))
			if wErr := os.MkdirAll(filepath.Dir(fullDst), 0o755); wErr != nil {
				continue
			}
			if wErr := atomicfile.Write(fullDst, rawBytes, 0o644); wErr != nil {
				continue
			}
			if rewrittenTarget != "" {
				for _, alias := range itemAliases {
					if rewrittenTarget != alias {
						stagedBody = replaceRawTargetOccurrences(stagedBody, alias, rewrittenTarget)
					}
				}
				if rewrittenTarget != item.Path {
					stagedBody = replaceRawTargetOccurrences(stagedBody, item.Path, rewrittenTarget)
				}
			}
			lowerExt := strings.ToLower(filepath.Ext(fullDst))
			if lowerExt == ".md" || lowerExt == ".markdown" {
				stagedMarkdowns = append(stagedMarkdowns, stagedMD{
					stagedPath:    fullDst,
					remoteDirPath: remoteParentDir(remoteBaseDir, item.Path),
					content:       string(rawBytes),
				})
			}
		}
	}

	// Pass 2: fetch relative inline images referenced inside staged Markdown documents.
	for _, mdDoc := range stagedMarkdowns {
		relImgs := ExtractMarkdownRelativeImageRefs(mdDoc.content)
		if len(relImgs) == 0 {
			continue
		}
		var pass2Refs []team.PreviewFetchRef
		imgTargetByReqPath := map[string]string{}
		for _, imgTarget := range relImgs {
			remoteImgPath := joinRemoteDir(mdDoc.remoteDirPath, imgTarget)
			pass2Refs = append(pass2Refs, team.PreviewFetchRef{
				Path: remoteImgPath,
				Kind: "inline_image",
			})
			imgTargetByReqPath[remoteImgPath] = imgTarget
		}
		pass2Res, p2Err := provider.FetchPreviewRefs(ctx, &team.PreviewFetchRequest{
			BaseDir:  strings.TrimSpace(remoteBaseDir),
			Refs:     pass2Refs,
			MaxBytes: remotePreviewMaxFileBytes,
		})
		if p2Err != nil || pass2Res == nil {
			continue
		}
		updatedMD := mdDoc.content
		mdModified := false
		for _, imgItem := range pass2Res.Items {
			origImgRef := imgTargetByReqPath[imgItem.Path]
			if origImgRef == "" {
				origImgRef = imgItem.Path
			}
			switch imgItem.Status {
			case "too_large":
				if imgItem.ExchangeID != "" {
					updatedMD = strings.ReplaceAll(updatedMD, origImgRef, "exchange://"+imgItem.ExchangeID)
					mdModified = true
				}
			case "ok":
				imgBytes, decErr := base64.StdEncoding.DecodeString(imgItem.ContentBase64)
				if decErr != nil {
					continue
				}
				cleanRel := filepath.Clean(filepath.FromSlash(strings.ReplaceAll(origImgRef, "\\", "/")))
				if strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
					continue
				}
				dstImg := filepath.Join(filepath.Dir(mdDoc.stagedPath), cleanRel)
				if !strings.HasPrefix(dstImg, tmpDir+string(filepath.Separator)) {
					continue
				}
				_ = os.MkdirAll(filepath.Dir(dstImg), 0o755)
				_ = atomicfile.Write(dstImg, imgBytes, 0o644)
			}
		}
		if mdModified {
			_ = atomicfile.Write(mdDoc.stagedPath, []byte(updatedMD), 0o644)
		}
	}

	return tmpDir, stagedBody, cleanup, nil
}

// StageInboundAttachmentsToExchange uploads Hub-local inbound Feishu files into Exchange CAS
// so remote Edge Nodes can download them inside PrepareRunContext.
func StageInboundAttachmentsToExchange(
	ctx context.Context,
	exch *exchange.LocalCASStore,
	projectID, taskID, roleID, attachmentsJSON string,
) ([]team.InboundAttachmentRef, error) {
	rawJSON := strings.TrimSpace(attachmentsJSON)
	if exch == nil || rawJSON == "" || rawJSON == "[]" || rawJSON == "null" {
		return nil, nil
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &items); err != nil || len(items) == 0 {
		return nil, nil
	}
	var refs []team.InboundAttachmentRef
	for _, it := range items {
		origPath, _ := it["path"].(string)
		if origPath == "" {
			origPath, _ = it["localPath"].(string)
		}
		origPath = strings.TrimSpace(origPath)
		if origPath == "" {
			continue
		}
		filename, _ := it["fileName"].(string)
		if filename == "" {
			filename, _ = it["name"].(string)
		}
		if strings.HasPrefix(origPath, "exchange://") {
			exchID := strings.TrimPrefix(origPath, "exchange://")
			if filename == "" {
				filename = exchID
			}
			refs = append(refs, team.InboundAttachmentRef{
				ExchangeID:   exchID,
				Filename:     filename,
				OriginalPath: origPath,
			})
			continue
		}
		info, err := os.Stat(origPath)
		if err != nil || info.IsDir() {
			continue
		}
		f, err := os.Open(origPath)
		if err != nil {
			continue
		}
		if filename == "" {
			filename = filepath.Base(origPath)
		}
		mimeType, _ := it["mimeType"].(string)
		if mimeType == "" {
			mimeType = mime.TypeByExtension(filepath.Ext(filename))
		}
		stored, upErr := exch.Put(ctx, exchange.PutMeta{
			ProjectID:      projectID,
			TaskID:         taskID,
			UploaderNodeID: team.LocalNodeID,
			UploaderRoleID: roleID,
			Filename:       filename,
			MimeType:       mimeType,
			Scope:          "handoff",
		}, f)
		_ = f.Close()
		if upErr != nil {
			return nil, fmt.Errorf("upload inbound attachment %s to exchange: %w", filename, upErr)
		}
		refs = append(refs, team.InboundAttachmentRef{
			ExchangeID:   stored.ID,
			Filename:     filename,
			OriginalPath: origPath,
		})
	}
	return refs, nil
}

// RewritePromptAttachmentPaths replaces Hub-local attachment paths with Edge-Node local paths.
func RewritePromptAttachmentPaths(prompt string, pathMap map[string]string) string {
	if prompt == "" || len(pathMap) == 0 {
		return prompt
	}
	out := prompt
	for orig, remoteLocal := range pathMap {
		if orig != "" && remoteLocal != "" {
			out = strings.ReplaceAll(out, orig, remoteLocal)
		}
	}
	return out
}

func computeStagedRelPath(remoteBaseDir, rawTarget string, idx int) (relDst, rewrittenTarget string) {
	normBase := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(remoteBaseDir), "\\", "/"), "/")
	normTarget := strings.ReplaceAll(strings.TrimSpace(rawTarget), "\\", "/")
	if normBase != "" && strings.HasPrefix(normTarget, normBase+"/") {
		rel := strings.TrimPrefix(normTarget, normBase+"/")
		cleanRel := path.Clean(rel)
		if cleanRel != "." && !strings.HasPrefix(cleanRel, "..") {
			return cleanRel, "./" + cleanRel
		}
	}
	if !strings.HasPrefix(normTarget, "/") && !(len(normTarget) >= 2 && normTarget[1] == ':') {
		cleanRel := path.Clean(normTarget)
		if cleanRel != "." && !strings.HasPrefix(cleanRel, "..") {
			return cleanRel, rawTarget
		}
	}
	base := path.Base(normTarget)
	if base == "" || base == "." || base == "/" {
		base = fmt.Sprintf("artifact-%d", idx)
	}
	rel := fmt.Sprintf("_remote/f%d-%s", idx, base)
	return rel, "./" + rel
}

func remoteParentDir(remoteBaseDir, itemPath string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(itemPath), "\\", "/")
	if !strings.HasPrefix(norm, "/") && !(len(norm) >= 2 && norm[1] == ':') {
		joined := path.Join(strings.ReplaceAll(strings.TrimSpace(remoteBaseDir), "\\", "/"), norm)
		return path.Dir(joined)
	}
	return path.Dir(norm)
}

func joinRemoteDir(dirPath, rel string) string {
	cleanDir := strings.ReplaceAll(strings.TrimSpace(dirPath), "\\", "/")
	cleanRel := strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	if cleanDir == "" || cleanDir == "." {
		return cleanRel
	}
	return path.Clean(cleanDir + "/" + cleanRel)
}

func replaceTooLargeTargetOccurrences(text, rawTarget, notice string) string {
	if strings.TrimSpace(rawTarget) == "" {
		return text
	}
	q := regexp.QuoteMeta(rawTarget)
	re := regexp.MustCompile("!?\\[([^\\]]*)\\]\\(" + q + "(?:(?:#[^)\\s]+)|(?::\\d+(?::\\d+)?))?\\)|`" + q + "(?:(?:#[^`\\s]+)|(?::\\d+(?::\\d+)?))?`|" + q + "(?:(?:#[^\\s`<>()]+)|(?::\\d+(?::\\d+)?))?")
	return re.ReplaceAllStringFunc(text, func(m string) string {
		if strings.HasPrefix(m, "![") || strings.HasPrefix(m, "[") {
			openIdx := strings.IndexByte(m, '[')
			closeIdx := strings.LastIndex(m, "](")
			if openIdx >= 0 && closeIdx > openIdx {
				label := strings.TrimSpace(m[openIdx+1 : closeIdx])
				if label != "" {
					return label + " (`" + notice + "`)"
				}
			}
		}
		return "`" + notice + "`"
	})
}

func replaceRawTargetOccurrences(text, rawTarget, replacement string) string {
	out := strings.ReplaceAll(text, "("+rawTarget+")", "("+replacement+")")
	out = strings.ReplaceAll(out, "`"+rawTarget+"`", "`"+replacement+"`")
	out = strings.ReplaceAll(out, rawTarget, replacement)
	return out
}

func formatExchangeOverflowNotice(rawPath string, sizeBytes int64, exchangeID string) string {
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", "/"))
	if name == "" || name == "." {
		name = "artifact"
	}
	mb := float64(sizeBytes) / (1024 * 1024)
	return fmt.Sprintf("exchange://%s (%s, %.1f MB)", strings.TrimPrefix(exchangeID, "exchange://"), name, mb)
}

func splitPreviewRefSuffix(target string) (string, string) {
	suffix := ""
	if idx := strings.LastIndexByte(target, '#'); idx > 0 {
		suffix = target[idx:]
		target = target[:idx]
	}
	base, lineSuffix := splitPreviewLineSuffix(target)
	return base, lineSuffix + suffix
}

func splitPreviewLineSuffix(target string) (string, string) {
	if loc := reTrailingLineRange.FindStringIndex(target); loc != nil && loc[0] > 0 {
		return target[:loc[0]], target[loc[0]:]
	}
	return target, ""
}

func hasRemoteScheme(s string) bool {
	lower := strings.ToLower(s)
	return strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "mailto:") ||
		strings.HasPrefix(lower, "exchange://") ||
		strings.HasPrefix(lower, "data:")
}

func isCandidateLocalPreviewRef(s string, delimited bool) bool {
	if s == "" || strings.HasPrefix(s, "#") || hasRemoteScheme(s) || strings.Contains(s, "://") || strings.ContainsAny(s, "[]`") {
		return false
	}
	if strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.HasPrefix(s, "/") {
		return strings.Contains(path.Base(s), ".")
	}
	if len(s) >= 3 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return strings.Contains(s, ".")
	}
	if strings.Contains(s, "/") && strings.Contains(path.Base(s), ".") {
		return true
	}
	if delimited && !strings.ContainsAny(s, " \t\r\n") && strings.Contains(path.Base(s), ".") {
		return true
	}
	return false
}
