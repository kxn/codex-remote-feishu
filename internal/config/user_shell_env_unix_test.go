//go:build !windows

package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func TestBuildShellLookupEnvStripsStalePATHOnlyForPATHLookups(t *testing.T) {
	staleEnv := []string{
		"HOME=/tmp/demo",
		"PATH=/mock/nvm/v18/bin:/usr/bin",
	}

	pathProbeEnv := buildShellLookupEnv(staleEnv, "PATH")
	gotPATH, ok := envutil.Lookup(pathProbeEnv, "PATH")
	if !ok || gotPATH != cleanUnixShellLookupBaselinePATH {
		t.Fatalf("PATH probe env PATH = %q (ok=%v), want %q", gotPATH, ok, cleanUnixShellLookupBaselinePATH)
	}

	otherProbeEnv := buildShellLookupEnv(staleEnv, "OPENAI_API_KEY")
	gotOtherPATH, ok := envutil.Lookup(otherProbeEnv, "PATH")
	if !ok || gotOtherPATH != "/mock/nvm/v18/bin:/usr/bin" {
		t.Fatalf("non-PATH probe env PATH = %q (ok=%v), want preserved stale PATH", gotOtherPATH, ok)
	}
}

func TestLookupUserShellEnvValueRealCachesPATHAndInvalidates(t *testing.T) {
	InvalidateUserShellEnvCache()
	t.Cleanup(InvalidateUserShellEnvCache)

	home := t.TempDir()
	marker1 := filepath.Join(home, "bin-one")
	marker2 := filepath.Join(home, "bin-two")
	if err := os.MkdirAll(marker1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(marker2, 0o755); err != nil {
		t.Fatal(err)
	}
	bashrc := filepath.Join(home, ".bashrc")
	if err := os.WriteFile(bashrc, []byte("export PATH=\""+marker1+":$PATH\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "SHELL=/bin/bash"}

	first, err := lookupUserShellEnvValueReal(env, "PATH")
	if err != nil {
		t.Fatalf("first lookupUserShellEnvValueReal: %v", err)
	}
	if got := envutil.LookupOrEmpty([]string{"PATH=" + first}, "PATH"); got == "" || got[:len(marker1)] != marker1 {
		t.Fatalf("expected fresh shell PATH to start with %q, got %q", marker1, got)
	}

	if err := os.WriteFile(bashrc, []byte("export PATH=\""+marker2+":$PATH\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cached, err := lookupUserShellEnvValueReal(env, "PATH")
	if err != nil {
		t.Fatalf("cached lookupUserShellEnvValueReal: %v", err)
	}
	if cached != first {
		t.Fatalf("expected cached PATH %q, got %q", first, cached)
	}

	InvalidateUserShellEnvCache()
	refreshed, err := lookupUserShellEnvValueReal(env, "PATH")
	if err != nil {
		t.Fatalf("refreshed lookupUserShellEnvValueReal: %v", err)
	}
	if got := envutil.LookupOrEmpty([]string{"PATH=" + refreshed}, "PATH"); got == "" || got[:len(marker2)] != marker2 {
		t.Fatalf("expected invalidated shell PATH to start with %q, got %q", marker2, got)
	}
}

func TestLookupUserShellEnvValueRealCachesErrorUntilInvalidated(t *testing.T) {
	InvalidateUserShellEnvCache()
	t.Cleanup(InvalidateUserShellEnvCache)

	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeBash := filepath.Join(binDir, "bash")
	if err := os.WriteFile(fakeBash, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "SHELL=" + fakeBash}

	if _, err := lookupUserShellEnvValueReal(env, "PATH"); err == nil {
		t.Fatal("expected initial lookup failure when shell exits non-zero")
	}
	// Replace fakeBash with valid sentinel emitter - cached error should persist until invalidated.
	wrapper := filepath.Join(home, "bin-wrap")
	if err := os.WriteFile(fakeBash, []byte("#!/bin/sh\nprintf '%s' '"+codexShellLookupValueStart+wrapper+codexShellLookupValueEnd+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := lookupUserShellEnvValueReal(env, "PATH"); err == nil {
		t.Fatal("expected cached lookup error before cache invalidation")
	}
	InvalidateUserShellEnvCache()
	got, err := lookupUserShellEnvValueReal(env, "PATH")
	if err != nil {
		t.Fatalf("expected lookup to succeed after invalidation: %v", err)
	}
	if got != wrapper {
		t.Fatalf("got = %q, want %q", got, wrapper)
	}
}
