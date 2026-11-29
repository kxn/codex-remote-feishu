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
