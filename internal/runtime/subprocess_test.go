package relayruntime

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func TestNormalizeDetachedCommandPathStripsWindowsExtendedPrefix(t *testing.T) {
	tests := map[string]string{
		`\\?\C:\repo\bin\codex-remote.exe`: `C:\repo\bin\codex-remote.exe`,
		`//?/C:/repo/bin/codex-remote.exe`: `C:\repo\bin\codex-remote.exe`,
		`\\?\UNC\server\share\run.log`:     `\\server\share\run.log`,
	}
	for input, want := range tests {
		if got := normalizeDetachedCommandPath(input); got != want {
			t.Fatalf("normalizeDetachedCommandPath(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestStartDetachedCommandStripsHeadlessProcessTreeEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh")
	}

	outPath := filepath.Join(t.TempDir(), "env.txt")
	t.Setenv(execlaunch.HeadlessProcTreeEnvKey, "99999-1-1")

	pid, err := StartDetachedCommand(DetachedCommandOptions{
		BinaryPath: "/bin/sh",
		Args:       []string{"-c", "env > " + outPath},
		Env: []string{
			execlaunch.HeadlessProcTreeEnvKey + "=11111-2-3",
			"DETACHED_KEEP=ok",
		},
	})
	if err != nil {
		t.Fatalf("StartDetachedCommand: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("pid = %d, want > 0", pid)
	}

	deadline := time.Now().Add(3 * time.Second)
	var content string
	for time.Now().Before(deadline) {
		raw, readErr := os.ReadFile(outPath)
		if readErr == nil && strings.Contains(string(raw), "DETACHED_KEEP=ok") {
			content = string(raw)
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(content, "DETACHED_KEEP=ok") {
		t.Fatalf("detached command env output = %q, want DETACHED_KEEP=ok", content)
	}
	if strings.Contains(content, execlaunch.HeadlessProcTreeEnvKey) {
		t.Fatalf("detached command env leaked %s: %q", execlaunch.HeadlessProcTreeEnvKey, content)
	}
}
