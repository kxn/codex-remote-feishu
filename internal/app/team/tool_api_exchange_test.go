package team

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memExchangeBackend struct {
	mu    sync.Mutex
	quota int64
	used  int64
	seq   int
	items map[string]struct {
		view ExchangeObjectView
		data []byte
	}
}

func newMemExchangeBackend(quota int64) *memExchangeBackend {
	return &memExchangeBackend{
		quota: quota,
		items: map[string]struct {
			view ExchangeObjectView
			data []byte
		}{},
	}
}

func (m *memExchangeBackend) PutStream(_ context.Context, in ExchangePutInput, r io.Reader) (*ExchangeObjectView, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.quota > 0 && m.used+int64(len(raw)) > m.quota {
		return nil, ErrExchangeQuota
	}
	m.seq++
	id := NewID("obj")
	sum := sha256.Sum256(raw)
	view := ExchangeObjectView{
		ID:        id,
		URI:       "exchange://" + id,
		SHA256:    hex.EncodeToString(sum[:]),
		ProjectID: in.ProjectID,
		TaskID:    in.TaskID,
		Filename:  in.Filename,
		MimeType:  in.MimeType,
		SizeBytes: int64(len(raw)),
		Scope:     in.Scope,
		Pinned:    in.Pinned,
		CreatedAt: time.Now().UTC(),
	}
	m.used += int64(len(raw))
	m.items[id] = struct {
		view ExchangeObjectView
		data []byte
	}{view: view, data: raw}
	return &view, nil
}

func (m *memExchangeBackend) OpenStream(_ context.Context, objectID string) (io.ReadCloser, *ExchangeObjectView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[parseExchangeIDArg(objectID)]
	if !ok {
		return nil, nil, ErrExchangeNotFound
	}
	v := it.view
	return io.NopCloser(bytes.NewReader(it.data)), &v, nil
}

func (m *memExchangeBackend) DeleteObject(_ context.Context, objectID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := parseExchangeIDArg(objectID)
	it, ok := m.items[id]
	if !ok {
		return ErrExchangeNotFound
	}
	m.used -= it.view.SizeBytes
	delete(m.items, id)
	return nil
}

func (m *memExchangeBackend) PinObject(_ context.Context, objectID string, pinned bool) (*ExchangeObjectView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := parseExchangeIDArg(objectID)
	it, ok := m.items[id]
	if !ok {
		return nil, ErrExchangeNotFound
	}
	it.view.Pinned = pinned
	m.items[id] = it
	v := it.view
	return &v, nil
}

func (m *memExchangeBackend) ListObjects(_ context.Context, projectID, _ string, _ int) ([]ExchangeObjectView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ExchangeObjectView
	for _, it := range m.items {
		if projectID == "" || it.view.ProjectID == projectID {
			out = append(out, it.view)
		}
	}
	return out, nil
}

func (m *memExchangeBackend) Stats(_ context.Context) (*ExchangeStatsView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return &ExchangeStatsView{
		Driver:        "local",
		UsedBytes:     m.used,
		PhysicalBytes: m.used,
		ObjectCount:   len(m.items),
		QuotaBytes:    m.quota,
		WarnPercent:   80,
		Warning:       m.quota > 0 && float64(m.used)*100/float64(m.quota) >= 80,
	}, nil
}

func TestTeamctlExchangeCLIRoundTripAndQuota507(t *testing.T) {
	_, coord, srv, token, _, _, _ := setupToolAPITest(t)
	coord.SetExchangeBackend(newMemExchangeBackend(20))

	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "artifact.txt")
	if err := os.WriteFile(srcFile, []byte("hello-exchange"), 0o644); err != nil {
		t.Fatal(err)
	}

	putOut := runCLIOK(t, srv.URL, token, "exchange", "put", srcFile, "--scope", "artifact")
	var putResp struct {
		OK     bool               `json:"ok"`
		Object ExchangeObjectView `json:"object"`
	}
	if err := json.Unmarshal([]byte(putOut), &putResp); err != nil || !putResp.OK || !strings.HasPrefix(putResp.Object.URI, "exchange://") {
		t.Fatalf("unexpected exchange put output %q: err=%v", putOut, err)
	}

	outFile := filepath.Join(t.TempDir(), "downloaded.txt")
	_ = runCLIOK(t, srv.URL, token, "exchange", "get", putResp.Object.URI, "--out", outFile)
	got, err := os.ReadFile(outFile)
	if err != nil || string(got) != "hello-exchange" {
		t.Fatalf("downloaded content mismatch: %q err=%v", string(got), err)
	}

	lsOut := runCLIOK(t, srv.URL, token, "exchange", "ls")
	if !strings.Contains(lsOut, putResp.Object.ID) {
		t.Fatalf("expected ls to list %s, got %s", putResp.Object.ID, lsOut)
	}

	_ = runCLIOK(t, srv.URL, token, "exchange", "pin", putResp.Object.URI)
	statsOut := runCLIOK(t, srv.URL, token, "exchange", "stats")
	if !strings.Contains(statsOut, `"objectCount":1`) {
		t.Fatalf("unexpected stats output: %s", statsOut)
	}

	// Uploading another 15 bytes exceeds 20-byte quota -> HTTP 507 error.
	bigFile := filepath.Join(srcDir, "too-big.txt")
	_ = os.WriteFile(bigFile, []byte("exceed-the-20-bytes-cap"), 0o644)
	var stdout, stderr bytes.Buffer
	err = RunCLI(context.Background(), []string{"exchange", "put", bigFile}, []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + token}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "HTTP 507") {
		t.Fatalf("expected HTTP 507 quota error, got err=%v", err)
	}

	// Clean up with exchange rm
	_ = runCLIOK(t, srv.URL, token, "exchange", "rm", putResp.Object.URI)
	lsAfter := runCLIOK(t, srv.URL, token, "exchange", "ls")
	if strings.Contains(lsAfter, putResp.Object.ID) {
		t.Fatalf("expected deleted object absent from ls, got %s", lsAfter)
	}
}

func TestRemoteTeamctlMsgSendFileAndImageViaExchange(t *testing.T) {
	store, coord, srv, token, proj, _, _ := setupToolAPITest(t)
	exch := newMemExchangeBackend(1024 * 1024)
	coord.SetExchangeBackend(exch)

	localDir := t.TempDir()
	imgFile := filepath.Join(localDir, "screen.png")
	docFile := filepath.Join(localDir, "report.pdf")
	_ = os.WriteFile(imgFile, []byte("PNGDATA"), 0o644)
	_ = os.WriteFile(docFile, []byte("PDFDATA"), 0o644)

	var stdout, stderr bytes.Buffer
	env := []string{
		"TEAMCTL_URL=" + srv.URL,
		"TEAMCTL_TOKEN=" + token,
		"TEAMCTL_NODE_ID=win-dev-01",
		"TEAMCTL_NODE_SECRET=node-secret-xyz",
	}
	if err := RunCLI(context.Background(), []string{
		"msg", "send", "--to", "#group", "--text", "attached via exchange",
		"--file", docFile, "--image", imgFile,
	}, env, &stdout, &stderr); err != nil {
		t.Fatalf("remote teamctl msg send --file --image failed: %v\nstderr=%s", err, stderr.String())
	}

	items, err := store.ClaimDueOutbox(context.Background(), time.Now().Add(time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	var imgPath, filePath string
	for _, it := range items {
		if it.ChatID != proj.ChatID {
			continue
		}
		if it.MsgKind == OutboxKindImage {
			imgPath, _ = extractOutboxMediaPath(it)
		}
		if it.MsgKind == OutboxKindFile {
			filePath, _ = extractOutboxMediaPath(it)
		}
	}
	if !strings.HasPrefix(imgPath, "exchange://") || !strings.HasPrefix(filePath, "exchange://") {
		t.Fatalf("expected outbox media items to use exchange:// URIs, got image=%q file=%q", imgPath, filePath)
	}
}
