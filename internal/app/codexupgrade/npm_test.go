package codexupgrade

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLookupLatestVersionReadsLatestDistTag(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"dist-tags":{"latest":"0.124.0","alpha":"0.124.0-alpha.3"}}`))
	}))
	defer server.Close()

	got, err := LookupLatestVersion(context.Background(), LatestVersionOptions{
		RegistryURL: server.URL,
	})
	if err != nil {
		t.Fatalf("LookupLatestVersion: %v", err)
	}
	if got != "0.124.0" {
		t.Fatalf("latest = %q", got)
	}
}

func TestInstallGlobalRunsExpectedNPMCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses unix shell scripts")
	}

	root := t.TempDir()
	logPath := filepath.Join(root, "npm.log")
	scriptPath := filepath.Join(root, "npm")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"" + logPath + "\"\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile npm: %v", err)
	}

	if err := InstallGlobal(context.Background(), "0.124.0", InstallOptions{NPMCommand: scriptPath}); err != nil {
		t.Fatalf("InstallGlobal: %v", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("ReadFile log: %v", err)
	}
	got := strings.TrimSpace(string(raw))
	if got != "install -g @openai/codex@0.124.0" {
		t.Fatalf("command = %q", got)
	}
}

func TestLookupLatestVersionUsesNPMRCAndNoProxy(t *testing.T) {
	var gotAccept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAccept = r.Header.Get("Accept")
		_, _ = w.Write([]byte(`{"dist-tags":{"latest":"0.170.0"}}`))
	}))
	defer server.Close()

	home := t.TempDir()
	npmrc := filepath.Join(home, ".npmrc")
	if err := os.WriteFile(npmrc, []byte("@openai:registry="+server.URL+"\nregistry=http://127.0.0.1:9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Invalid HTTP_PROXY must be bypassed when NO_PROXY matches 127.0.0.1.
	env := []string{
		"HOME=" + home,
		"HTTP_PROXY=http://127.0.0.1:1",
		"HTTPS_PROXY=http://127.0.0.1:1",
		"NO_PROXY=127.0.0.1,localhost",
	}
	ver, err := LookupLatestVersion(context.Background(), LatestVersionOptions{
		PackageName: "@openai/codex",
		Env:         env,
	})
	if err != nil {
		t.Fatalf("LookupLatestVersion via .npmrc + NO_PROXY: %v", err)
	}
	if ver != "0.170.0" {
		t.Fatalf("ver = %q, want 0.170.0", ver)
	}
	if !strings.Contains(gotAccept, "application/vnd.npm.install-v1+json") {
		t.Fatalf("expected install-v1 Accept header, got %q", gotAccept)
	}

	// npm_config_registry overrides .npmrc.
	if resolved := resolveNPMRegistryURL("", "@openai/codex", append(env, "npm_config_registry=https://override.example")); resolved != "https://override.example" {
		t.Fatalf("resolved registry = %q", resolved)
	}
}
