package execlaunch

import (
	"strings"
	"testing"
)

func TestBuildWindowsCmdExeCommandLine(t *testing.T) {
	t.Parallel()

	if err := validateWindowsBatchFallbackArgs(`\\wsl.localhost\Ubuntu\home\user`, []string{"ok"}); err == nil {
		t.Fatal("expected UNC working directory error for un-unwrapped batch fallback")
	}
	if err := validateWindowsBatchFallbackArgs(`C:\ws`, []string{"line1\nline2"}); err == nil {
		t.Fatal("expected newline argument rejection for .cmd fallback")
	}

	line, err := buildWindowsCmdExeCommandLine(`C:\Windows\System32\cmd.exe`, []string{
		`C:\Program Files (x86)\tool\shim.cmd`,
		`{"key":"a & b"}`,
		`C:\R & D\file`,
	})
	if err != nil {
		t.Fatalf("buildWindowsCmdExeCommandLine: %v", err)
	}
	if !strings.HasPrefix(line, `C:\Windows\System32\cmd.exe /d /s /c "`) || !strings.HasSuffix(line, `"`) {
		t.Fatalf("unexpected cmdline wrapper: %q", line)
	}
	// Inside {"key":"a & b"}, \" toggles cmd.exe unquoted before &, so & gets ^-escaped.
	if !strings.Contains(line, `^&`) {
		t.Fatalf("expected cmd metacharacter escape after quote toggle, got %q", line)
	}

	oversized := strings.Repeat("a", maxWindowsCmdExeLineLen)
	if _, err := buildWindowsCmdExeCommandLine(`cmd.exe`, []string{`C:\shim.cmd`, oversized}); err == nil {
		t.Fatal("expected 8191-char limit error")
	}
}
