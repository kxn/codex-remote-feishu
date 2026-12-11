package debuglog

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRawLoggerRedactsBearerTokensAndNodeSecret(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "raw.jsonl")
	logger, err := OpenRaw(path, "test", "inst-1", 1234)
	if err != nil || logger == nil {
		t.Fatalf("expected non-nil RawLogger, err=%v", err)
	}
	defer func() { _ = logger.Close() }()

	logger.Log(RawEntry{
		Channel:   "http",
		Direction: "out",
		Frame:     []byte(`{"header":"Authorization: Bearer topsecret_token_value_12345","node":"X-Node-Secret: supersecret999","token":"abc"}`),
	})
	logger.Log(RawEntry{
		Channel:   "git",
		Direction: "out",
		Frame:     []byte("fatal: Authentication failed with Authorization: Bearer plain_bearer_secret_98765 and X-Node-Secret: ns_value_123"),
	})

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var lines []RawRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var rec RawRecord
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("unmarshal record: %v", err)
		}
		lines = append(lines, rec)
	}
	if len(lines) != 2 {
		t.Fatalf("expected 2 records, got %d", len(lines))
	}
	frameStr := string(lines[0].Frame)
	for _, secret := range []string{"topsecret_token_value_12345", "supersecret999"} {
		if strings.Contains(frameStr, secret) {
			t.Fatalf("JSON frame leaked secret %q: %s", secret, frameStr)
		}
	}
	if !strings.Contains(frameStr, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in JSON frame: %s", frameStr)
	}
	for _, secret := range []string{"plain_bearer_secret_98765", "ns_value_123"} {
		if strings.Contains(lines[1].Text, secret) {
			t.Fatalf("plain Text leaked secret %q: %s", secret, lines[1].Text)
		}
	}
	if !strings.Contains(lines[1].Text, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in plain Text: %s", lines[1].Text)
	}
}

func TestRawLoggerPreservesTokenUsageMetricsAndRotates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "raw-rotate.jsonl")
	logger, err := OpenRawWithMaxBytes(path, "test", "inst-2", 5678, 320)
	if err != nil || logger == nil {
		t.Fatalf("OpenRawWithMaxBytes: err=%v", err)
	}
	defer func() { _ = logger.Close() }()

	logger.Log(RawEntry{
		Channel:   "codex.stdout",
		Direction: "in",
		Frame: []byte(`{
			"usage":{"inputTokens":1234,"cachedReadTokens":900,"cachedWriteTokens":10,"outputTokens":56,"thoughtTokens":12,"totalTokens":1290},
			"tokenUsage":{"total":{"totalTokens":1290}},
			"apiKey":"secret-api-key",
			"userToken":"secret-user-token"
		}`),
	})
	logger.Log(RawEntry{
		Channel:   "codex.stdout",
		Direction: "in",
		Frame:     []byte(`{"usage":{"inputTokens":2000,"outputTokens":80,"totalTokens":2080}}`),
	})

	rotatedRaw, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("expected rotated backup %s.1: %v", path, err)
	}
	rotatedStr := string(rotatedRaw)
	for _, want := range []string{`"inputTokens":1234`, `"cachedReadTokens":900`, `"outputTokens":56`, `"thoughtTokens":12`, `"totalTokens":1290`} {
		if !strings.Contains(rotatedStr, want) {
			t.Fatalf("expected preserved token telemetry %s in %s", want, rotatedStr)
		}
	}
	for _, secret := range []string{"secret-api-key", "secret-user-token"} {
		if strings.Contains(rotatedStr, secret) {
			t.Fatalf("expected auth secret %q redacted, got %s", secret, rotatedStr)
		}
	}

	curRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected current file %s: %v", path, err)
	}
	if !strings.Contains(string(curRaw), `"totalTokens":2080`) {
		t.Fatalf("expected second record in fresh rotated file, got %s", string(curRaw))
	}
}
