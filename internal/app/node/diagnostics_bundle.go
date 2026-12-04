package node

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

// DiagnosticBundleSnapshot separates the common bundle format from the host's
// process registry and log layout. Callers collect evidence on the owning host.
type DiagnosticBundleSnapshot struct {
	Doctor *team.NodeDoctorReport
	Procs  []team.ManagedProcInfo
	Config map[string]any
	Logs   []string
}

// TailDiagnosticFile shares redaction and bounded-tail rules across host layouts.
func TailDiagnosticFile(path string, req team.LogTailRequest) ([]string, error) {
	maxLines, maxBytes := req.MaxLines, req.MaxBytes
	if maxLines <= 0 {
		maxLines = 200
	}
	if maxLines > 1000 {
		maxLines = 1000
	}
	if maxBytes <= 0 {
		maxBytes = 256 * 1024
	}
	if maxBytes > 512*1024 {
		maxBytes = 512 * 1024
	}
	data, err := readTailBytes(path, maxBytes)
	if os.IsNotExist(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	text := strings.TrimRight(RedactSecrets(string(data)), "\r\n")
	if text == "" {
		return []string{}, nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines, nil
}

func WriteDiagnosticBundleZip(path string, snapshot DiagnosticBundleSnapshot) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	addJSON := func(name string, value any) error {
		data, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return err
		}
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(RedactSecrets(string(data)) + "\n"))
		return err
	}
	if snapshot.Procs == nil {
		snapshot.Procs = []team.ManagedProcInfo{}
	}
	for _, entry := range []struct {
		name  string
		value any
	}{
		{"doctor.json", snapshot.Doctor},
		{"procs.json", snapshot.Procs},
		{"config-safe.json", snapshot.Config},
	} {
		if err := addJSON(entry.name, entry.value); err != nil {
			_ = zw.Close()
			return err
		}
	}
	w, err := zw.Create("logs.txt")
	if err == nil {
		_, err = w.Write([]byte(RedactSecrets(strings.Join(snapshot.Logs, "\n")) + "\n"))
	}
	if err != nil {
		_ = zw.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return f.Close()
}

func ExportDiagnosticBundleWithLocalExchange(ctx context.Context, cfg NodeConfig, snapshot DiagnosticBundleSnapshot, store *exchange.LocalCASStore) (*team.ExchangeUploadRef, error) {
	if store == nil {
		return nil, fmt.Errorf("exchange store unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tmp, err := os.CreateTemp("", "codex-local-debug-bundle-*.zip")
	if err != nil {
		return nil, err
	}
	path := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(path)
	if err := WriteDiagnosticBundleZip(path, snapshot); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	filename := "debug-bundle-" + sanitizeNodeToken(cfg.NodeID, "node") + ".zip"
	stored, err := store.Put(ctx, exchange.PutMeta{
		UploaderNodeID: cfg.NodeID,
		Filename:       filename,
		MimeType:       "application/zip",
		Scope:          "debug_bundle",
		TTL:            72 * time.Hour,
	}, f)
	if err != nil {
		return nil, err
	}
	return &team.ExchangeUploadRef{ObjectID: stored.ID, URI: stored.URI, SHA256: stored.SHA256, SizeBytes: stored.SizeBytes, Filename: filename}, nil
}
