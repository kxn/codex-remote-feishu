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
