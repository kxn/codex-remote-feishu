package execlaunch

import (
	"fmt"
	"strings"
)

const maxWindowsCmdExeLineLen = 8191

// validateWindowsBatchFallbackArgs validates constraints that cannot be safely
// represented through cmd.exe /d /s /c when a .cmd/.bat file cannot be unwrapped.
func validateWindowsBatchFallbackArgs(workDir string, args []string) error {
	if trimmedDir := strings.TrimSpace(workDir); strings.HasPrefix(trimmedDir, `\\`) {
		return fmt.Errorf("cannot execute un-unwrapped batch shim %q-style UNC working directory via cmd.exe (would fall back to Windows directory)", trimmedDir)
	}
	for i, arg := range args {
		if strings.ContainsAny(arg, "\r\n\x00") {
			return fmt.Errorf("cannot pass newline or NUL byte in argument %d through Windows .cmd/.bat wrapper", i)
		}
	}
	return nil
}

// buildWindowsCmdExeCommandLine constructs an explicit command line for
// `%SystemRoot%\System32\cmd.exe /d /s /c "..."` honoring MSVCRT escaping while
// escaping cmd.exe metacharacters whenever MSVCRT backslash-quotes toggle cmd.exe quote parity.
func buildWindowsCmdExeCommandLine(comSpec string, argv []string) (string, error) {
	if len(argv) == 0 {
		return "", fmt.Errorf("missing command for cmd.exe invocation")
	}
	parts := make([]string, 0, len(argv))
	for _, arg := range argv {
		parts = append(parts, quoteWindowsCmdExeArg(arg))
	}
	inner := strings.Join(parts, " ")
	line := escapeMSVCRTArg(comSpec) + ` /d /s /c "` + inner + `"`
	if len(line) > maxWindowsCmdExeLineLen {
		return "", fmt.Errorf("Windows .cmd command line exceeds %d-character cmd.exe limit (%d chars)", maxWindowsCmdExeLineLen, len(line))
	}
	return line, nil
}

func quoteWindowsCmdExeArg(arg string) string {
	// Start from standard MSVCRT quoting, then escape cmd.exe metacharacters whenever
	// cmd.exe's quote parity is unquoted (due to embedded \" toggling cmd quote state).
	quoted := escapeMSVCRTArg(arg)
	var b strings.Builder
	b.Grow(len(quoted) + 8)
	inCmdQuote := false
	for i := 0; i < len(quoted); i++ {
		ch := quoted[i]
		if ch == '"' {
			inCmdQuote = !inCmdQuote
			b.WriteByte(ch)
			continue
		}
		if !inCmdQuote && isCmdMetaChar(ch) {
			b.WriteByte('^')
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func isCmdMetaChar(ch byte) bool {
	switch ch {
	case '&', '|', '<', '>', '^', '(', ')', '!':
		return true
	default:
		return false
	}
}

// escapeMSVCRTArg matches Windows CommandLineToArgvW / MSVCRT argv quoting rules.
func escapeMSVCRTArg(s string) string {
	if len(s) == 0 {
		return `""`
	}
	needsQuote := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '"', '&', '|', '<', '>', '^', '(', ')', '%', '!', ',', ';', '=':
			needsQuote = true
		}
	}
	if !needsQuote {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			slashes++
		case '"':
			for j := 0; j < slashes*2+1; j++ {
				b.WriteByte('\\')
			}
			slashes = 0
			b.WriteByte('"')
		default:
			for j := 0; j < slashes; j++ {
				b.WriteByte('\\')
			}
			slashes = 0
			b.WriteByte(s[i])
		}
	}
	for j := 0; j < slashes*2; j++ {
		b.WriteByte('\\')
	}
	b.WriteByte('"')
	return b.String()
}
