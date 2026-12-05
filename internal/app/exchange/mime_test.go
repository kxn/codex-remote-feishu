package exchange

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

func openTestExchangeStore(t *testing.T, clock *time.Time) (*team.Store, *LocalCASStore) {
	t.Helper()
	store, err := team.OpenStore(t.TempDir() + "/team.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cas, err := NewLocalCASStore(store, t.TempDir()+"/exchange", config.DefaultNodeHubSettings().Exchange)
	if err != nil {
		t.Fatal(err)
	}
	if clock != nil {
		cas.now = func() time.Time { return clock.UTC() }
	}
	return store, cas
}

func TestExchangeMetaDetectionLegacyUpgradeAndHeaders(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	store, cas := openTestExchangeStore(t, &now)
	ctx := context.Background()

	// 1. Client hardcodes application/octet-stream, server detects Markdown + normalizes filename.
	mdObj, err := cas.Put(ctx, PutMeta{
		ProjectID:   "proj-1",
		Filename:    "../../docs/总结报告.md",
		DisplayName: "项目总结.md",
		SourcePath:  "./docs/总结报告.md",
		MimeType:    "application/octet-stream",
		Scope:       "artifact",
	}, bytes.NewBufferString("# 总结\n\n一切正常\n"))
	if err != nil {
		t.Fatal(err)
	}
	if mdObj.Filename != "总结报告.md" || mdObj.DisplayName != "项目总结.md" || mdObj.SourcePath != "docs/总结报告.md" {
		t.Fatalf("unexpected normalized names: %+v", mdObj)
	}
	if !strings.HasPrefix(mdObj.MimeType, "text/markdown") {
		t.Fatalf("expected text/markdown MIME, got %q", mdObj.MimeType)
	}

	// 2. Empty filename + UTF-8 text sniff -> artifact.txt + text/plain; charset=utf-8.
	txtObj, err := cas.Put(ctx, PutMeta{
		ProjectID: "proj-1",
		Scope:     "artifact",
	}, bytes.NewBufferString("plain utf8 text log line\n"))
	if err != nil {
		t.Fatal(err)
	}
	if txtObj.Filename != "artifact.txt" || !strings.HasPrefix(txtObj.MimeType, "text/plain") {
		t.Fatalf("unexpected sniff fallback: %+v", txtObj)
	}

	// 3. Legacy object stored with application/octet-stream gets lazily inferred on Head/Open.
	legacy, err := store.InsertExchangeObject(ctx, team.ExchangeObject{
		SHA256:     mdObj.SHA256,
		StorageKey: mdObj.StorageKey,
		ProjectID:  "proj-1",
		Filename:   "report.py",
		MimeType:   "application/octet-stream",
		SizeBytes:  16,
		Scope:      "artifact",
		ExpiresAt:  now.Add(2 * time.Hour),
		CreatedAt:  now,
	})
	if err != nil {
		t.Fatal(err)
	}
	headMeta, err := cas.Head(ctx, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(headMeta.MimeType, "text/plain") {
		t.Fatalf("expected lazy MIME inference for legacy report.py, got %q", headMeta.MimeType)
	}

	// 4. ExtendExpiryAtLeast extends non-pinned short TTL without touching pinned objects.
	wantExpiry := now.Add(24 * time.Hour)
	if err := cas.ExtendExpiryAtLeast(ctx, legacy.ID, wantExpiry); err != nil {
		t.Fatal(err)
	}
	afterExtend, err := cas.Head(ctx, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterExtend.ExpiresAt.Before(wantExpiry) {
		t.Fatalf("expected extended expiry >= %v, got %v", wantExpiry, afterExtend.ExpiresAt)
	}

	// 5. HTTP download sets RFC 5987 Content-Disposition and X-Content-Type-Options: nosniff.
	mux := http.NewServeMux()
	MountNodeRoutes(mux, func(h http.HandlerFunc) http.HandlerFunc { return h }, cas)
	req := httptest.NewRequest(http.MethodGet, "/api/node/v1/exchange/objects/"+mdObj.ID, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "filename*=UTF-8''") {
		t.Fatalf("expected RFC 5987 filename*=UTF-8'' header, got %q", got)
	}
	raw, _ := io.ReadAll(rec.Body)
	if string(raw) != "# 总结\n\n一切正常\n" {
		t.Fatalf("unexpected downloaded body: %q", string(raw))
	}
}
