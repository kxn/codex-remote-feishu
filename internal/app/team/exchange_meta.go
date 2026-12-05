package team

import (
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

var exchangeExtensionMIME = map[string]string{
	".md":       "text/markdown; charset=utf-8",
	".markdown": "text/markdown; charset=utf-8",
	".txt":      "text/plain; charset=utf-8",
	".log":      "text/plain; charset=utf-8",
	".csv":      "text/csv; charset=utf-8",
	".tsv":      "text/tab-separated-values; charset=utf-8",
	".json":     "application/json; charset=utf-8",
	".jsonl":    "application/x-ndjson; charset=utf-8",
	".ndjson":   "application/x-ndjson; charset=utf-8",
	".yaml":     "application/yaml; charset=utf-8",
	".yml":      "application/yaml; charset=utf-8",
	".toml":     "text/plain; charset=utf-8",
	".ini":      "text/plain; charset=utf-8",
	".conf":     "text/plain; charset=utf-8",
	".cfg":      "text/plain; charset=utf-8",
	".env":      "text/plain; charset=utf-8",
	".xml":      "application/xml; charset=utf-8",
	".html":     "text/html; charset=utf-8",
	".htm":      "text/html; charset=utf-8",
	".css":      "text/css; charset=utf-8",
	".svg":      "image/svg+xml",
	".png":      "image/png",
	".jpg":      "image/jpeg",
	".jpeg":     "image/jpeg",
	".gif":      "image/gif",
	".webp":     "image/webp",
	".pdf":      "application/pdf",
	".py":       "text/plain; charset=utf-8",
	".go":       "text/plain; charset=utf-8",
	".js":       "text/plain; charset=utf-8",
	".mjs":      "text/plain; charset=utf-8",
	".cjs":      "text/plain; charset=utf-8",
	".ts":       "text/plain; charset=utf-8",
	".tsx":      "text/plain; charset=utf-8",
	".jsx":      "text/plain; charset=utf-8",
	".java":     "text/plain; charset=utf-8",
	".kt":       "text/plain; charset=utf-8",
	".rs":       "text/plain; charset=utf-8",
	".c":        "text/plain; charset=utf-8",
	".h":        "text/plain; charset=utf-8",
	".cpp":      "text/plain; charset=utf-8",
	".hpp":      "text/plain; charset=utf-8",
	".sh":       "text/plain; charset=utf-8",
	".bash":     "text/plain; charset=utf-8",
	".ps1":      "text/plain; charset=utf-8",
	".sql":      "text/plain; charset=utf-8",
	".diff":     "text/plain; charset=utf-8",
	".patch":    "text/plain; charset=utf-8",
	".gz":       "application/gzip",
	".tgz":      "application/gzip",
	".tar":      "application/x-tar",
	".zip":      "application/zip",
	".7z":       "application/x-7z-compressed",
	".apk":      "application/vnd.android.package-archive",
	".exe":      "application/vnd.microsoft.portable-executable",
	".msi":      "application/x-msdownload",
	".bin":      "application/octet-stream",
}

// SanitizeExchangeFilename strips directory components and traversal segments.
func SanitizeExchangeFilename(raw string) string {
	normalized := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	base := path.Base(normalized)
	if base == "" || base == "." || base == "/" || base == ".." {
		return ""
	}
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, base)
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		return ""
	}
	return base
}

// SanitizeExchangeSourcePath normalizes a workspace-relative path for metadata storage.
func SanitizeExchangeSourcePath(raw string) string {
	trimmed := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	if trimmed == "" {
		return ""
	}
	// Strip Windows drive letters like C:/foo
	if len(trimmed) >= 2 && trimmed[1] == ':' && ((trimmed[0] >= 'a' && trimmed[0] <= 'z') || (trimmed[0] >= 'A' && trimmed[0] <= 'Z')) {
		trimmed = trimmed[2:]
	}
	cleaned := path.Clean(trimmed)
	cleaned = strings.TrimLeft(cleaned, "/")
	for strings.HasPrefix(cleaned, "../") {
		cleaned = strings.TrimPrefix(cleaned, "../")
	}
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return ""
	}
	return cleaned
}

// DetectExchangeMeta normalizes filename and infers authoritative MIME metadata.
func DetectExchangeMeta(rawFilename, declaredMIME string, sniff []byte) (filename, mimeType string) {
	filename = SanitizeExchangeFilename(rawFilename)
	mimeType = inferExchangeMIME(filename, declaredMIME, sniff)
	if filename == "" {
		filename = defaultFilenameForMIME(mimeType)
	}
	return filename, mimeType
}

// EffectiveExchangeMIME upgrades legacy empty or generic octet-stream MIME types
// using filename extension and optional content sniffing.
func EffectiveExchangeMIME(filename, storedMIME string, sniff []byte) string {
	return inferExchangeMIME(SanitizeExchangeFilename(filename), storedMIME, sniff)
}

func inferExchangeMIME(filename, declaredMIME string, sniff []byte) string {
	cleanedDeclared := normalizeDeclaredMIME(declaredMIME)
	if cleanedDeclared != "" && !isGenericBinaryMIME(cleanedDeclared) {
		return ensureUTF8CharsetForTextMIME(cleanedDeclared)
	}
	if filename != "" {
		lower := strings.ToLower(filename)
		if strings.HasSuffix(lower, ".tar.gz") {
			return "application/gzip"
		}
		ext := strings.ToLower(filepath.Ext(lower))
		if m, ok := exchangeExtensionMIME[ext]; ok {
			return m
		}
		if ext != "" {
			if m := strings.TrimSpace(mime.TypeByExtension(ext)); m != "" && !isGenericBinaryMIME(m) {
				return ensureUTF8CharsetForTextMIME(m)
			}
		}
	}
	if len(sniff) > 0 {
		detected := normalizeDeclaredMIME(http.DetectContentType(sniff))
		if isLikelyUTF8TextSample(sniff) && (detected == "" || strings.HasPrefix(detected, "text/plain") || isGenericBinaryMIME(detected)) {
			return "text/plain; charset=utf-8"
		}
		if detected != "" && !isGenericBinaryMIME(detected) {
			return ensureUTF8CharsetForTextMIME(detected)
		}
	}
	if cleanedDeclared != "" {
		return cleanedDeclared
	}
	return "application/octet-stream"
}

func normalizeDeclaredMIME(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	mediaType, params, err := mime.ParseMediaType(trimmed)
	if err != nil {
		if idx := strings.IndexByte(trimmed, ';'); idx >= 0 {
			return strings.ToLower(strings.TrimSpace(trimmed[:idx]))
		}
		return strings.ToLower(trimmed)
	}
	if len(params) == 0 {
		return strings.ToLower(strings.TrimSpace(mediaType))
	}
	return mime.FormatMediaType(strings.ToLower(strings.TrimSpace(mediaType)), params)
}

func baseMIMEMediaType(raw string) string {
	norm := normalizeDeclaredMIME(raw)
	if idx := strings.IndexByte(norm, ';'); idx >= 0 {
		return strings.TrimSpace(norm[:idx])
	}
	return norm
}

func isGenericBinaryMIME(raw string) bool {
	base := baseMIMEMediaType(raw)
	return base == "" || base == "application/octet-stream"
}

func ensureUTF8CharsetForTextMIME(raw string) string {
	if strings.Contains(strings.ToLower(raw), "charset=") {
		return raw
	}
	base := baseMIMEMediaType(raw)
	if strings.HasPrefix(base, "text/") || base == "application/json" || base == "application/yaml" || base == "application/xml" {
		return base + "; charset=utf-8"
	}
	return raw
}

func defaultFilenameForMIME(mimeType string) string {
	switch baseMIMEMediaType(mimeType) {
	case "text/markdown":
		return "artifact.md"
	case "text/plain":
		return "artifact.txt"
	case "text/csv":
		return "artifact.csv"
	case "application/json":
		return "artifact.json"
	case "application/pdf":
		return "artifact.pdf"
	case "image/png":
		return "artifact.png"
	case "image/jpeg":
		return "artifact.jpg"
	case "application/gzip":
		return "artifact.tar.gz"
	case "application/zip":
		return "artifact.zip"
	default:
		return "artifact.bin"
	}
}

func isLikelyUTF8TextSample(sample []byte) bool {
	if len(sample) == 0 {
		return false
	}
	// If truncated inside a multi-byte UTF-8 sequence at sample tail, trim up to 3 trailing bytes.
	trimmed := sample
	for trim := 0; trim < 3 && len(trimmed) > 0 && !utf8.Valid(trimmed); trim++ {
		trimmed = trimmed[:len(trimmed)-1]
	}
	if !utf8.Valid(trimmed) {
		return false
	}
	for _, r := range string(trimmed) {
		if r == 0 {
			return false
		}
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
		if r == unicode.ReplacementChar {
			return false
		}
	}
	return true
}

// ContentDispositionHeader formats an RFC 5987 header safe for non-ASCII filenames.
func ContentDispositionHeader(disposition, filename string) string {
	disp := strings.ToLower(strings.TrimSpace(disposition))
	if disp != "inline" {
		disp = "attachment"
	}
	name := SanitizeExchangeFilename(filename)
	if name == "" {
		name = "artifact.bin"
	}
	asciiFallback := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	asciiFallback = strings.TrimSpace(asciiFallback)
	if asciiFallback == "" {
		asciiFallback = "artifact.bin"
	}
	escaped := url.PathEscape(name)
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, disp, asciiFallback, escaped)
}

// HumanReadableBytes renders byte size concisely for Feishu card links.
func HumanReadableBytes(sizeBytes int64) string {
	if sizeBytes < 0 {
		sizeBytes = 0
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case sizeBytes >= gb:
		return fmt.Sprintf("%.1f GB", float64(sizeBytes)/float64(gb))
	case sizeBytes >= mb:
		return fmt.Sprintf("%.1f MB", float64(sizeBytes)/float64(mb))
	case sizeBytes >= kb:
		return fmt.Sprintf("%.1f KB", float64(sizeBytes)/float64(kb))
	default:
		return fmt.Sprintf("%d B", sizeBytes)
	}
}
