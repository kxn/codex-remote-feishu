package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestShellLookupImmuneToBashDebugTrapAndOSC133(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell lookup test")
	}
	bashPath := "/bin/bash"
	if _, err := os.Stat(bashPath); err != nil {
		t.Skip("/bin/bash not available")
	}

	InvalidateUserShellEnvCache()
	t.Cleanup(InvalidateUserShellEnvCache)

	home := t.TempDir()
	rc := strings.Join([]string{
		`trap 'printf "\033]133;C\007__CODEX_REMOTE_ENV_VALUE_START__hijacked__CODEX_REMOTE_ENV_VALUE_END__"' DEBUG`,
		`export PATH="/expected/trap/safe/dir:/usr/bin"`,
		`printf "\033]133;A\007"`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte(rc), 0o644); err != nil {
		t.Fatalf("write .bashrc: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("[ -f ~/.bashrc ] && . ~/.bashrc\n"), 0o644); err != nil {
		t.Fatalf("write .bash_profile: %v", err)
	}

	env := []string{
		"HOME=" + home,
		"SHELL=" + bashPath,
		"PATH=/usr/bin",
	}
	got, err := lookupUserShellEnvValueReal(env, "PATH")
	if err != nil {
		t.Fatalf("lookupUserShellEnvValueReal: %v", err)
	}
	if strings.Contains(got, "hijacked") || strings.Contains(got, "\x1b]133") {
		t.Fatalf("shell lookup leaked trap/OSC133 output: %q", got)
	}
	if !strings.Contains(got, "/expected/trap/safe/dir") {
		t.Fatalf("expected exported PATH entry in %q", got)
	}
}

func TestShellLookupDoesNotHangWithDetachedBackgroundStdoutChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell lookup test")
	}
	bashPath := "/bin/bash"
	if _, err := os.Stat(bashPath); err != nil {
		t.Skip("/bin/bash not available")
	}

	InvalidateUserShellEnvCache()
	t.Cleanup(InvalidateUserShellEnvCache)

	home := t.TempDir()
	rc := strings.Join([]string{
		`(sleep 30) &`,
		`export PATH="/expected/bg/child/dir:/usr/bin"`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte(rc), 0o644); err != nil {
		t.Fatalf("write .bashrc: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("[ -f ~/.bashrc ] && . ~/.bashrc\n"), 0o644); err != nil {
		t.Fatalf("write .bash_profile: %v", err)
	}

	env := []string{
		"HOME=" + home,
		"SHELL=" + bashPath,
		"PATH=/usr/bin",
	}
	start := time.Now()
	got, err := lookupUserShellEnvValueReal(env, "PATH")
	elapsed := time.Since(start)
	if elapsed > 6*time.Second {
		t.Fatalf("lookupUserShellEnvValueReal took too long (%v) with background child", elapsed)
	}
	if err != nil {
		t.Fatalf("lookupUserShellEnvValueReal returned err=%v after %v (should succeed or waitDelay-bound cleanly)", err, elapsed)
	}
	if !strings.Contains(got, "/expected/bg/child/dir") {
		t.Fatalf("expected exported PATH entry in %q", got)
	}
}

func TestDetectUserShellDoesNotFallbackUnsupportedLoginShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell test")
	}
	binDir := t.TempDir()
	nuPath := filepath.Join(binDir, "nu")
	if err := os.WriteFile(nuPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake nu: %v", err)
	}

	env := []string{
		"HOME=" + t.TempDir(),
		"SHELL=" + nuPath,
		"PATH=/custom/nu/bin:" + binDir,
	}
	shellType, shellPath := detectUserShell(env)
	if shellType != "" || shellPath != "" {
		t.Fatalf("expected unsupported login shell %q not to fall back to %q (%q)", nuPath, shellType, shellPath)
	}
	if detected := DetectUserLoginShell(env); detected != nuPath {
		t.Fatalf("DetectUserLoginShell = %q, want %q", detected, nuPath)
	}
}

func TestWindowsBinaryResolutionFiltersPATHEXTAndELFMappings(t *testing.T) {
	exts := windowsExecutableExtensions(`.COM;.EXE;.BAT;.CMD;.VBS;.JS;.PS1;.MSC;.exe`)
	got := strings.Join(exts, ",")
	if got != ".com,.exe,.bat,.cmd" {
		t.Fatalf("windowsExecutableExtensions = %q, want .com,.exe,.bat,.cmd", got)
	}

	dir := t.TempDir()
	elfPath := filepath.Join(dir, "codex.exe")
	if err := os.WriteFile(elfPath, []byte("\x7fELF\x02\x01\x01\x00"), 0o755); err != nil {
		t.Fatalf("write elf: %v", err)
	}
	if !isELFBinaryFile(elfPath) {
		t.Fatalf("expected isELFBinaryFile(%q) = true", elfPath)
	}
	pePath := filepath.Join(dir, "real.exe")
	if err := os.WriteFile(pePath, []byte("MZ\x90\x00"), 0o755); err != nil {
		t.Fatalf("write pe: %v", err)
	}
	if isELFBinaryFile(pePath) {
		t.Fatalf("expected isELFBinaryFile(%q) = false", pePath)
	}
}
