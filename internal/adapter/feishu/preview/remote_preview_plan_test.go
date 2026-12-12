package preview

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/render"
)

type fakeRemoteSnapshotter struct {
	requests []RemotePreviewSnapshotRequest
	results  map[string]RemotePreviewSnapshotResult
}

func (f *fakeRemoteSnapshotter) SnapshotRemotePreview(_ context.Context, req RemotePreviewSnapshotRequest) (RemotePreviewSnapshotResult, error) {
	f.requests = append(f.requests, req)
	if res, ok := f.results[req.RawTarget]; ok {
		return res, nil
	}
	return RemotePreviewSnapshotResult{Found: false}, nil
}

type fakeWebScopePublisher struct {
	prefix string
}

func (f fakeWebScopePublisher) IssueScopePrefix(_ context.Context, req WebPreviewGrantRequest) (string, error) {
	return strings.TrimRight(f.prefix, "/") + "/" + req.ScopePublicID, nil
}

func TestRemotePreviewUnifiedRewriteZeroCopyAndCacheAdmin(t *testing.T) {
	hubLocalDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(hubLocalDir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hubLocalDir, "docs", "report.md"), []byte("LOCAL HUB TRAP"), 0o644); err != nil {
		t.Fatal(err)
	}

	cacheDir := t.TempDir()
	previewer := NewDriveMarkdownPreviewer(nil, MarkdownPreviewConfig{
		CacheDir:   cacheDir,
		ProcessCWD: hubLocalDir,
		GatewayID:  "gw-1",
	})
	previewer.SetWebPreviewPublisher(fakeWebScopePublisher{prefix: "https://preview.example.com/p"})

	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x01}
	mdBytes := []byte("# Remote Report\n")
	goBytes := []byte("package main\nfunc main() {}\n")

	snap := &fakeRemoteSnapshotter{
		results: map[string]RemotePreviewSnapshotResult{
			"web-pwa/artifacts/screenshots/desktop-live.png": {
				Found:           true,
				SourcePath:      "/remote/repo/web-pwa/artifacts/screenshots/desktop-live.png",
				DisplayName:     "desktop-live.png",
				ContentHash:     strings.Repeat("a", 64),
				MIMEType:        "image/png",
				SizeBytes:       int64(len(pngBytes)),
				ExternalBlobRef: "nodeblob:edge-01|" + strings.Repeat("a", 64),
			},
			"docs/report.md": {
				Found:           true,
				SourcePath:      "/remote/repo/docs/report.md",
				DisplayName:     "report.md",
				ContentHash:     strings.Repeat("b", 64),
				MIMEType:        "text/markdown",
				SizeBytes:       int64(len(mdBytes)),
				ExternalBlobRef: "nodeblob:edge-01|" + strings.Repeat("b", 64),
			},
			"pkg/server.go": {
				Found:           true,
				SourcePath:      "/remote/repo/pkg/server.go",
				DisplayName:     "server.go",
				ContentHash:     strings.Repeat("c", 64),
				MIMEType:        "text/plain; charset=utf-8",
				SizeBytes:       int64(len(goBytes)),
				ExternalBlobRef: "nodeblob:edge-01|" + strings.Repeat("c", 64),
			},
		},
	}
	previewer.SetRemotePreviewSnapshotter(snap)

	var openerCalls atomic.Int32
	blobMap := map[string][]byte{
		"nodeblob:edge-01|" + strings.Repeat("a", 64): pngBytes,
		"nodeblob:edge-01|" + strings.Repeat("b", 64): mdBytes,
		"nodeblob:edge-01|" + strings.Repeat("c", 64): goBytes,
	}
	previewer.SetExternalBlobOpener(func(_ context.Context, ref string) (io.ReadCloser, error) {
		openerCalls.Add(1)
		raw, ok := blobMap[ref]
		if !ok {
			return nil, os.ErrNotExist
		}
		return io.NopCloser(bytes.NewReader(raw)), nil
	})

	res, err := previewer.RewriteFinalBlock(context.Background(), FinalBlockPreviewRequest{
		GatewayID:        "gw-1",
		SurfaceSessionID: "feishu:gw-1:user:ou_1",
		ActorUserID:      "ou_1",
		NodeID:           "edge-01",
		WorkspaceRoot:    "node:edge-01|/remote/repo",
		ThreadCWD:        "node:edge-01|/remote/repo",
		Block: render.Block{
			Kind:  render.BlockAssistantMarkdown,
			Final: true,
			Text:  "查看 [新版界面截图](web-pwa/artifacts/screenshots/desktop-live.png)，报告 [report](docs/report.md) 以及 `pkg/server.go#L10-L20`。",
		},
	})
	if err != nil {
		t.Fatalf("RewriteFinalBlock: %v", err)
	}
	if len(snap.requests) != 3 {
		t.Fatalf("expected 3 remote snapshot requests, got %d", len(snap.requests))
	}
	for _, r := range snap.requests {
		if len(r.BaseDirs) != 1 || r.BaseDirs[0] != "/remote/repo" {
			t.Fatalf("expected unwrapped remote BaseDirs without Hub ProcessCWD, got %+v", r.BaseDirs)
		}
	}
	if !strings.Contains(res.Block.Text, "https://preview.example.com/p/") {
		t.Fatalf("expected preview URLs in rewritten markdown, got %q", res.Block.Text)
	}
	if openerCalls.Load() != 0 {
		t.Fatalf("expected 0 blob reads at publish time, got %d", openerCalls.Load())
	}

	// Zero blob bytes stored in Hub local blob dir for remote snapshots.
	status, err := previewer.WebPreviewCacheStatus()
	if err != nil {
		t.Fatalf("WebPreviewCacheStatus: %v", err)
	}
	if status.FileCount != 0 || status.TotalBytes != 0 || status.RecordCount != 3 {
		t.Fatalf("expected 0 Hub blob files and 3 manifest records, got %+v", status)
	}

	// Extract PNG preview ID from rewritten markdown.
	idx := strings.Index(res.Block.Text, "https://preview.example.com/p/")
	rest := res.Block.Text[idx+len("https://preview.example.com/p/"):]
	urlPath := rest[:strings.IndexByte(rest, ')')]
	parts := strings.Split(urlPath, "/")
	if len(parts) != 2 {
		t.Fatalf("unexpected PNG preview path: %q", urlPath)
	}
	scopeID, pngPreviewID := parts[0], parts[1]

	// Serving HTML page for remote image must NOT pre-read the image blob over WS.
	pageRec := httptest.NewRecorder()
	if ok := previewer.ServeWebPreview(pageRec, httptest.NewRequest(http.MethodGet, "/preview", nil), scopeID, pngPreviewID, false); !ok {
		t.Fatal("expected ServeWebPreview page to succeed")
	}
	if pageRec.Code != http.StatusOK || !strings.Contains(pageRec.Body.String(), "download?inline=1") {
		t.Fatalf("unexpected image HTML response (%d): %s", pageRec.Code, pageRec.Body.String())
	}
	if openerCalls.Load() != 0 {
		t.Fatalf("expected HTML page for image NOT to invoke ExternalBlobOpener, got %d calls", openerCalls.Load())
	}

	// Serving inline download streams the PNG bytes once via ExternalBlobOpener.
	dlRec := httptest.NewRecorder()
	if ok := previewer.ServeWebPreview(dlRec, httptest.NewRequest(http.MethodGet, "/preview/download?inline=1", nil), scopeID, pngPreviewID, true); !ok {
		t.Fatal("expected ServeWebPreview download to succeed")
	}
	if dlRec.Code != http.StatusOK || !bytes.Equal(dlRec.Body.Bytes(), pngBytes) {
		t.Fatalf("unexpected streamed PNG download: code=%d len=%d", dlRec.Code, len(dlRec.Body.Bytes()))
	}
	if openerCalls.Load() != 1 {
		t.Fatalf("expected 1 ExternalBlobOpener call on download, got %d", openerCalls.Load())
	}

	// Missing remote blob on download returns 410 Gone with remote snapshot copy.
	delete(blobMap, "nodeblob:edge-01|"+strings.Repeat("a", 64))
	goneRec := httptest.NewRecorder()
	previewer.ServeWebPreview(goneRec, httptest.NewRequest(http.MethodGet, "/preview/download", nil), scopeID, pngPreviewID, true)
	if goneRec.Code != http.StatusGone || !strings.Contains(goneRec.Body.String(), "远端节点上的预览快照") {
		t.Fatalf("expected 410 remote snapshot message, got (%d): %s", goneRec.Code, goneRec.Body.String())
	}

	// PurgeAll clears manifest records too.
	if _, err := previewer.CleanupWebPreviewCache(time.Now(), 0, true); err != nil {
		t.Fatalf("CleanupWebPreviewCache purgeAll: %v", err)
	}
	afterStatus, err := previewer.WebPreviewCacheStatus()
	if err != nil {
		t.Fatalf("WebPreviewCacheStatus after purge: %v", err)
	}
	if afterStatus.RecordCount != 0 || afterStatus.FileCount != 0 {
		t.Fatalf("expected 0 records and files after purgeAll, got %+v", afterStatus)
	}
}
