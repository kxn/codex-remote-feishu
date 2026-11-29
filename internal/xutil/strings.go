package xutil

import (
	"bytes"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"
)

// BoolString renders value as "true" or "false", consolidating the copies
// previously living in install/service.go and config/envfile.go.
func BoolString(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

// CleanPath trims and cleans path with filepath.Clean, returning "" for empty
// or whitespace-only input. It consolidates the cleanNonEmpty copies in
// vscodeshim and shim.
func CleanPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

// MetadataString returns the trimmed string value for key in metadata, or ""
// when the key is absent or holds a non-string value. It consolidates the
// metadataString copies in adapter/acp, orchestrator and execprogress.
func MetadataString(metadata map[string]any, key string) string {
	if len(metadata) == 0 {
		return ""
	}
	value, _ := metadata[key].(string)
	return strings.TrimSpace(value)
}

// ExecutableName returns the product binary name for the given GOOS value
// ("codex-remote.exe" on windows, "codex-remote" otherwise). It consolidates
// the executableName copies previously living in install/entry.go and
// installshim/shim.go.
func ExecutableName(goos string) string {
	if goos == "windows" {
		return "codex-remote.exe"
	}
	return "codex-remote"
}

// EnsureWindowsExecutable returns name with a .exe suffix on windows, or name
// unchanged otherwise. When name already ends in .exe it is returned as-is.
// It consolidates the executableName copies previously living in
// externalaccess/cloudflaredembed and externalaccess/service.go, using the
// suffix-guarded variant.
func EnsureWindowsExecutable(name string) string {
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		return name + ".exe"
	}
	return name
}

// TruncateOptions controls TruncateRunes behavior. Zero value matches the
// "plain rune cut + ..." shape used by most callers.
type TruncateOptions struct {
	// CollapseSpaces normalizes whitespace first: TrimSpace then fold any
	// runs of spaces into a single space (strings.Fields + Join).
	CollapseSpaces bool
	// Ellipsis is appended when truncation happens. Defaults to "...".
	Ellipsis string
	// ReserveEllipsis cuts at limit-len(ellipsis) runes so the total result
	// stays within limit. When false the result may exceed limit by the
	// ellipsis length.
	ReserveEllipsis bool
	// MinLimit clamps a positive limit below it up to MinLimit. Ignored when
	// <= 0. Used by callers that must keep at least a few runes.
	MinLimit int
	// NonPositiveLimitEmpty returns "" instead of the original text when
	// limit <= 0.
	NonPositiveLimitEmpty bool
	// TrimResult trims the truncated result (after appending the ellipsis).
	TrimResult bool
}

// TruncateRunes truncates text to at most limit runes, appending an ellipsis
// when truncation happened. It consolidates the rune-cut variants previously
// copy-pasted across feishu projector, orchestrator and threadtitle.
func TruncateRunes(text string, limit int, opts TruncateOptions) string {
	if opts.Ellipsis == "" {
		opts.Ellipsis = "..."
	}
	if opts.CollapseSpaces {
		text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	}
	if text == "" {
		return ""
	}
	if opts.MinLimit > 0 && limit < opts.MinLimit {
		limit = opts.MinLimit
	}
	if limit <= 0 {
		if opts.NonPositiveLimitEmpty {
			return ""
		}
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	cut := limit
	if opts.ReserveEllipsis {
		cut = limit - len([]rune(opts.Ellipsis))
		if cut < 0 {
			cut = 0
		}
	}
	result := string(runes[:cut])
	if opts.TrimResult {
		result = strings.TrimSpace(result)
	}
	return result + opts.Ellipsis
}

// TruncateUTF8Bytes truncates s to at most maxBytes without splitting a multi-byte UTF-8 rune.
func TruncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// TailUTF8Bytes returns the trailing suffix of s within maxBytes without
// leaving orphan UTF-8 continuation bytes at the start of the returned slice.
func TailUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// LimitedUTF8Buffer collects up to maxBytes of prefix output without splitting multi-byte UTF-8 runes.
type LimitedUTF8Buffer struct {
	buf bytes.Buffer
	max int
}

// NewLimitedUTF8Buffer constructs a LimitedUTF8Buffer capped at maxBytes.
func NewLimitedUTF8Buffer(maxBytes int) *LimitedUTF8Buffer {
	return &LimitedUTF8Buffer{max: maxBytes}
}

func (w *LimitedUTF8Buffer) Write(p []byte) (int, error) {
	if w == nil || w.max <= 0 {
		return len(p), nil
	}
	capLimit := w.max + utf8.UTFMax
	remaining := capLimit - w.buf.Len()
	if remaining > 0 {
		chunk := p
		if len(chunk) > remaining {
			chunk = chunk[:remaining]
		}
		_, _ = w.buf.Write(chunk)
	}
	return len(p), nil
}

func (w *LimitedUTF8Buffer) String() string {
	if w == nil {
		return ""
	}
	return TruncateUTF8Bytes(w.buf.String(), w.max)
}
