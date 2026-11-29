package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolveCodexBinaryDetailedPrecedenceAndSymbolicFollowShell(t *testing.T) {
	origLookup := lookupUserShellEnvValue
	defer func() { lookupUserShellEnvValue = origLookup }()

	root := t.TempDir()
	shellDir := filepath.Join(root, "shell-bin")
	procDir := filepath.Join(root, "proc-bin")
	cfgPath := filepath.Join(root, "cfg", executableNameForTest("codex"))
	envPath := filepath.Join(root, "env", executableNameForTest("codex"))
	shellCodex := filepath.Join(shellDir, executableNameForTest("codex"))
	procCodex := filepath.Join(procDir, executableNameForTest("codex"))

	writeExecutableFileForTest(t, shellCodex)
	writeExecutableFileForTest(t, procCodex)
	writeExecutableFileForTest(t, cfgPath)
	writeExecutableFileForTest(t, envPath)

	lookupUserShellEnvValue = func(env []string, key string) (string, error) {
		return shellDir, nil
	}

	// Default symbolic "codex" follows fresh user shell PATH even when process PATH has older codex.
	got, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root, "PATH=" + procDir}, "codex", nil)
	if err != nil {
		t.Fatalf("ResolveCodexBinaryDetailed symbolic: %v", err)
	}
	assertResolvedExecutablePath(t, got.Path, shellCodex)
	if got.Source != BinarySourceUserShellPATH {
		t.Fatalf("source = %q, want %q", got.Source, BinarySourceUserShellPATH)
	}

	// Empty configured string also follows shell PATH.
	gotEmpty, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root, "PATH=" + procDir}, "", nil)
	if err != nil {
		t.Fatalf("ResolveCodexBinaryDetailed empty: %v", err)
	}
	assertResolvedExecutablePath(t, gotEmpty.Path, shellCodex)

	// Explicit config path overrides shell PATH.
	gotCfg, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root, "PATH=" + procDir}, cfgPath, nil)
	if err != nil {
		t.Fatalf("ResolveCodexBinaryDetailed cfg: %v", err)
	}
	assertResolvedExecutablePath(t, gotCfg.Path, cfgPath)
	if gotCfg.Source != BinarySourceConfigOverride {
		t.Fatalf("source = %q, want %q", gotCfg.Source, BinarySourceConfigOverride)
	}

	// Explicit CODEX_REAL_BINARY overrides config path.
	gotEnv, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root, "PATH=" + procDir, CodexRealBinaryEnv + "=" + envPath}, cfgPath, nil)
	if err != nil {
		t.Fatalf("ResolveCodexBinaryDetailed env: %v", err)
	}
	assertResolvedExecutablePath(t, gotEnv.Path, envPath)
	if gotEnv.Source != BinarySourceEnvOverride || gotEnv.EnvKey != CodexRealBinaryEnv {
		t.Fatalf("got = %#v, want env override", gotEnv)
	}

	// Missing explicit configured path errors instead of silently falling back to PATH.
	if _, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root, "PATH=" + procDir}, filepath.Join(root, "missing-codex"), nil); err == nil {
		t.Fatal("expected error for missing explicit codex path")
	}

	// Falls back to process PATH and then fallback resolver when shell lookup unavailable.
	lookupUserShellEnvValue = func(env []string, key string) (string, error) {
		return "", fmt.Errorf("shell unavailable")
	}
	gotProc, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root, "PATH=" + procDir}, "codex", nil)
	if err != nil {
		t.Fatalf("ResolveCodexBinaryDetailed process PATH: %v", err)
	}
	if gotProc.Source != BinarySourceProcessPATH {
		t.Fatalf("source = %q, want %q", gotProc.Source, BinarySourceProcessPATH)
	}

	bundleCodex := filepath.Join(root, "vscode", executableNameForTest("codex"))
	writeExecutableFileForTest(t, bundleCodex)
	gotBundle, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root, "PATH=" + filepath.Join(root, "empty")}, "codex", func(env []string, configured string) (ResolvedBackendBinary, bool) {
		return ResolvedBackendBinary{Path: bundleCodex, Source: BinarySourceVSCodeBundle}, true
	})
	if err != nil {
		t.Fatalf("ResolveCodexBinaryDetailed bundle fallback: %v", err)
	}
	assertResolvedExecutablePath(t, gotBundle.Path, bundleCodex)
	if gotBundle.Source != BinarySourceVSCodeBundle {
		t.Fatalf("source = %q, want %q", gotBundle.Source, BinarySourceVSCodeBundle)
	}

	// Symlink populates RealPath separately while keeping Path intact.
	if runtime.GOOS != "windows" {
		target := filepath.Join(root, "target-bin", "codex-actual")
		link := filepath.Join(root, "link-bin", "codex")
		writeExecutableFileForTest(t, target)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		lookupUserShellEnvValue = func(env []string, key string) (string, error) {
			return filepath.Dir(link), nil
		}
		gotSym, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root}, "codex", nil)
		if err != nil {
			t.Fatalf("ResolveCodexBinaryDetailed symlink: %v", err)
		}
		assertResolvedExecutablePath(t, gotSym.Path, link)
		assertResolvedExecutablePath(t, gotSym.RealPath, target)
	}
}
