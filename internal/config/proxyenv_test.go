package config

import (
	"os"
	"strings"
	"testing"
)

func TestCaptureAndClearProxyEnv(t *testing.T) {
	t.Setenv("http_proxy", "http://127.0.0.1:9999")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9998")

	restored := CaptureAndClearProxyEnv()
	if len(restored) < 2 {
		t.Fatalf("unexpected restored size: %d", len(restored))
	}
	if _, ok := os.LookupEnv("http_proxy"); ok {
		t.Fatal("expected http_proxy to be cleared")
	}
	if _, ok := os.LookupEnv("HTTPS_PROXY"); ok {
		t.Fatal("expected HTTPS_PROXY to be cleared")
	}
}

func TestFilterEnvWithoutProxy(t *testing.T) {
	input := []string{
		"PATH=/usr/bin",
		"http_proxy=http://127.0.0.1:9999",
		"HTTPS_PROXY=http://127.0.0.1:9998",
		"HOME=/tmp",
	}
	filtered := FilterEnvWithoutProxy(input)
	if len(filtered) != 2 {
		t.Fatalf("unexpected filtered size: %d", len(filtered))
	}
	for _, entry := range filtered {
		if entry == "http_proxy=http://127.0.0.1:9999" || entry == "HTTPS_PROXY=http://127.0.0.1:9998" {
			t.Fatalf("proxy entry leaked: %s", entry)
		}
	}
}

func TestEnsureLoopbackNoProxyPreservesExistingEntries(t *testing.T) {
	input := []string{
		"HTTPS_PROXY=http://127.0.0.1:7890",
		"NO_PROXY=internal.corp,LOCALHOST",
	}
	got := EnsureLoopbackNoProxy(input)
	var upper, lower, proxy string
	for _, entry := range got {
		switch {
		case strings.HasPrefix(entry, "NO_PROXY="):
			upper = entry
		case strings.HasPrefix(entry, "no_proxy="):
			lower = entry
		case strings.HasPrefix(entry, "HTTPS_PROXY="):
			proxy = entry
		}
	}
	if proxy != "HTTPS_PROXY=http://127.0.0.1:7890" {
		t.Fatalf("proxy lost: %q", proxy)
	}
	if upper != "NO_PROXY=internal.corp,LOCALHOST,127.0.0.1" || lower != "no_proxy=internal.corp,LOCALHOST,127.0.0.1" {
		t.Fatalf("unexpected merged NO_PROXY: upper=%q lower=%q", upper, lower)
	}
}

func TestRestoreChildProxyEnv(t *testing.T) {
	base := []string{
		"KEEP=1",
		"http_proxy=http://stale:8080",
		"HTTPS_PROXY=https://stale:8443",
		"NO_PROXY=corp.local",
	}
	restored := RestoreChildProxyEnv(base, []string{"HTTPS_PROXY=http://restored:9443"})
	var hasStaleHTTP, hasRestoredHTTPS, hasUpperNoProxy, hasLowerNoProxy, hasKeep bool
	for _, entry := range restored {
		switch entry {
		case "KEEP=1":
			hasKeep = true
		case "http_proxy=http://stale:8080":
			hasStaleHTTP = true
		case "HTTPS_PROXY=http://restored:9443":
			hasRestoredHTTPS = true
		case "NO_PROXY=corp.local,127.0.0.1,localhost":
			hasUpperNoProxy = true
		case "no_proxy=corp.local,127.0.0.1,localhost":
			hasLowerNoProxy = true
		}
	}
	if !hasKeep || hasStaleHTTP || !hasRestoredHTTPS || !hasUpperNoProxy || !hasLowerNoProxy {
		t.Fatalf("unexpected restored proxy env: %v", restored)
	}
}
