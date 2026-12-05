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
	"testing"
)

type fakeWebPrefixPublisher struct {
	prefix string
}

func (f fakeWebPrefixPublisher) IssueScopePrefix(_ context.Context, req WebPreviewGrantRequest) (string, error) {
	return f.prefix + "/" + req.ScopePublicID, nil
}

func TestPublishPreparedPreviewZeroCopyExternalDownloadAndWebRender(t *testing.T) {
	cacheDir := t.TempDir()
	previewer := NewDriveMarkdownPreviewer(nil, MarkdownPreviewConfig{
		CacheDir:  cacheDir,
		StatePath: filepath.Join(t.TempDir(), "state.json"),
		GatewayID: "gw-1",
	})
	previewer.SetWebPreviewPublisher(fakeWebPrefixPublisher{prefix: "http://127.0.0.1:9512/preview/s"})

	blobs := map[string][]byte{
		"exchange:obj_py":  []byte("print('hello world')\n"),
		"exchange:obj_tgz": []byte{0x1f, 0x8b, 0x08, 0x00, 0x01, 0x02, 0x03, 0x04},
	}
	previewer.SetExternalBlobOpener(func(_ context.Context, ref string) (io.ReadCloser, error) {
		data, ok := blobs[ref]
		if !ok {
			return nil, os.ErrNotExist
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	})

	req := FinalBlockPreviewRequest{
		GatewayID:        "gw-1",
		SurfaceSessionID: "feishu:gw-1:chat:oc_1",
		ChatID:           "oc_1",
		PreviewGrantKey:  "msg-1",
	}

	// 1. Source/text preview loads via ExternalBlobOpener cleanly.
	pyPub, err := previewer.PublishPreparedPreview(context.Background(), req, PreparedPreviewArtifact{
		SourcePath:      "exchange://obj_py/report.py",
		DisplayName:     "report.py",
		ContentHash:     "sha_py_1",
		ArtifactKind:    "text",
		MIMEType:        "text/plain; charset=utf-8",
		RendererKind:    "text",
		Bytes:           blobs["exchange:obj_py"],
		SizeBytes:       int64(len(blobs["exchange:obj_py"])),
		ExternalBlobRef: "exchange:obj_py",
		MetaNotice:      "跨机交换产物（大小 21 B）。",
	})
	if err != nil {
		t.Fatalf("PublishPreparedPreview(py): %v", err)
	}
	pyParts := strings.Split(strings.TrimSpace(pyPub.URL), "/")
	if len(pyParts) < 2 {
		t.Fatalf("unexpected py URL: %q", pyPub.URL)
	}
	pyScope, pyID := pyParts[len(pyParts)-2], pyParts[len(pyParts)-1]
	pyRec := httptest.NewRecorder()
	if ok := previewer.ServeWebPreview(pyRec, httptest.NewRequest(http.MethodGet, "/preview", nil), pyScope, pyID, false); !ok {
		t.Fatal("expected py preview page to serve")
	}
	if pyRec.Code != http.StatusOK || !strings.Contains(pyRec.Body.String(), "hello world") || !strings.Contains(pyRec.Body.String(), "跨机交换产物") {
		t.Fatalf("unexpected py preview HTML (%d): %s", pyRec.Code, pyRec.Body.String())
	}

	// 2. Binary archive stays zero-copy (no local cache blob written) and streams download via opener.
	tgzPub, err := previewer.PublishPreparedPreview(context.Background(), req, PreparedPreviewArtifact{
		SourcePath:      "exchange://obj_tgz/交付包.tar.gz",
		DisplayName:     "交付包.tar.gz",
		ContentHash:     "sha_tgz_1",
		ArtifactKind:    "binary",
		MIMEType:        "application/gzip",
		RendererKind:    "download",
		SizeBytes:       int64(len(blobs["exchange:obj_tgz"])),
		ExternalBlobRef: "exchange:obj_tgz",
		MetaNotice:      "跨机交换产物（大小 8 B · application/gzip）。",
	})
	if err != nil {
		t.Fatalf("PublishPreparedPreview(tgz): %v", err)
	}
	if _, err := os.Stat(previewer.previewBlobPath("sha_tgz_1")); !os.IsNotExist(err) {
		t.Fatalf("expected zero-copy external binary NOT to duplicate blob into preview cache")
	}
	tgzParts := strings.Split(strings.TrimSpace(tgzPub.URL), "/")
	tgzScope, tgzID := tgzParts[len(tgzParts)-2], tgzParts[len(tgzParts)-1]

	pageRec := httptest.NewRecorder()
	if ok := previewer.ServeWebPreview(pageRec, httptest.NewRequest(http.MethodGet, "/preview", nil), tgzScope, tgzID, false); !ok {
		t.Fatal("expected tgz landing page to serve")
	}
	if pageRec.Code != http.StatusOK || !strings.Contains(pageRec.Body.String(), "交付包.tar.gz") || !strings.Contains(pageRec.Body.String(), "跨机交换产物") {
		t.Fatalf("unexpected download landing page (%d): %s", pageRec.Code, pageRec.Body.String())
	}

	dlRec := httptest.NewRecorder()
	if ok := previewer.ServeWebPreview(dlRec, httptest.NewRequest(http.MethodGet, "/preview/download", nil), tgzScope, tgzID, true); !ok {
		t.Fatal("expected tgz streaming download to serve")
	}
	if dlRec.Code != http.StatusOK || !bytes.Equal(dlRec.Body.Bytes(), blobs["exchange:obj_tgz"]) {
		t.Fatalf("unexpected downloaded bytes: code=%d body=%x", dlRec.Code, dlRec.Body.Bytes())
	}
	if got := dlRec.Header().Get("Content-Disposition"); !strings.Contains(got, "filename*=UTF-8''") {
		t.Fatalf("expected RFC 5987 Content-Disposition, got %q", got)
	}
	if got := dlRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
}
