package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
)

func TestPreviewStoreSnapshotReadAndBounds(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()
	outsideDir := t.TempDir()

	store := NewPreviewStore(stateDir)
	pngBytes := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{'a'}, 1024)...)
	relPath := filepath.Join("web-pwa", "artifacts", "screenshots", "desktop-live.png")
	absPNG := filepath.Join(workDir, relPath)
	if err := os.MkdirAll(filepath.Dir(absPNG), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absPNG, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	outsideFile := filepath.Join(outsideDir, "secret.png")
	if err := os.WriteFile(outsideFile, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkEscape := filepath.Join(workDir, "escape.png")
	_ = os.Symlink(outsideFile, symlinkEscape)

	// 1. Relative target snapshots cleanly and deduplicates on repeated writes.
	snap1, err := store.Snapshot(context.Background(), nodehub.PreviewSnapshotRequest{
		BaseDirs:  []string{workDir},
		RawTarget: "web-pwa/artifacts/screenshots/desktop-live.png",
	})
	if err != nil {
		t.Fatalf("Snapshot relative: %v", err)
	}
	if !snap1.Found || snap1.BlobHash == "" || snap1.MIMEType != "image/png" || snap1.SizeBytes != int64(len(pngBytes)) {
		t.Fatalf("unexpected snapshot result: %+v", snap1)
	}

	// 2. file:// URI pointing to the same file yields identical hash.
	snap2, err := store.Snapshot(context.Background(), nodehub.PreviewSnapshotRequest{
		BaseDirs:  []string{workDir},
		RawTarget: "file://" + absPNG,
	})
	if err != nil {
		t.Fatalf("Snapshot file://: %v", err)
	}
	if !snap2.Found || snap2.BlobHash != snap1.BlobHash {
		t.Fatalf("expected matching snapshot hash for file:// URI, got %+v vs %+v", snap2, snap1)
	}

	// 3. Outside-root traversal and symlink escape are rejected.
	for _, bad := range []string{"../secret.png", outsideFile, symlinkEscape} {
		denied, dErr := store.Snapshot(context.Background(), nodehub.PreviewSnapshotRequest{
			BaseDirs:  []string{workDir},
			RawTarget: bad,
		})
		if dErr != nil {
			t.Fatalf("Snapshot bad path %q err=%v", bad, dErr)
		}
		if denied.Found {
			t.Fatalf("expected outside path %q to be denied, got %+v", bad, denied)
		}
	}

	// 4. Too-large file skips cleanly without storing a blob.
	tooLarge, err := store.Snapshot(context.Background(), nodehub.PreviewSnapshotRequest{
		BaseDirs:     []string{workDir},
		RawTarget:    absPNG,
		MaxFileBytes: 128,
	})
	if err != nil || tooLarge.Found || tooLarge.SkipReason != "too_large" {
		t.Fatalf("expected too_large skip, got res=%+v err=%v", tooLarge, err)
	}

	// 5. Mutating original source file does not affect immutable cached blob; chunked Read returns original bytes.
	if err := os.WriteFile(absPNG, []byte("mutated-later"), 0o644); err != nil {
		t.Fatal(err)
	}
	var assembled []byte
	offset := int64(0)
	for {
		chunk, rErr := store.Read(context.Background(), nodehub.PreviewReadRequest{
			BlobHash: snap1.BlobHash,
			Offset:   offset,
			MaxBytes: 300,
		})
		if rErr != nil {
			t.Fatalf("Read chunk at %d: %v", offset, rErr)
		}
		decoded, decErr := base64.StdEncoding.DecodeString(chunk.DataBase64)
		if decErr != nil {
			t.Fatalf("decode base64: %v", decErr)
		}
		assembled = append(assembled, decoded...)
		offset = chunk.NextOffset
		if chunk.EOF {
			break
		}
	}
	if !bytes.Equal(assembled, pngBytes) {
		t.Fatalf("chunked read mismatch: got %d bytes, want %d", len(assembled), len(pngBytes))
	}

	// 6. Missing blob translates cleanly to ErrPreviewBlobNotFound -> RPC code NOT_FOUND.
	_, rpcErr := store.HandlePreviewReadRPC(context.Background(), mustMarshalJSON(t, nodehub.PreviewReadRequest{
		BlobHash: strings.Repeat("0", 64),
	}))
	if rpcErr == nil || rpcErr.Code != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND RPC error, got %+v", rpcErr)
	}
}

func TestPreviewStoreTTLLRUEvictionAndPurgeAll(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()
	store := NewPreviewStore(stateDir)
	store.maxBytes = 2500
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	store.nowFn = func() time.Time { return now }

	writeSample := func(name string, fill byte, n int) nodehub.PreviewSnapshotResponse {
		p := filepath.Join(workDir, name)
		if err := os.WriteFile(p, bytes.Repeat([]byte{fill}, n), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := store.Snapshot(context.Background(), nodehub.PreviewSnapshotRequest{
			BaseDirs:  []string{workDir},
			RawTarget: name,
		})
		if err != nil || !res.Found {
			t.Fatalf("Snapshot(%s) failed: res=%+v err=%v", name, res, err)
		}
		return res
	}

	oldBlob := writeSample("old.png", 'a', 1000)
	// Advance 20s (< 1m auto-cleanup throttle) for two more snapshots, then set old.png mtime 8d into the past.
	now = now.Add(20 * time.Second)
	midBlob := writeSample("mid.png", 'b', 1000)
	now = now.Add(20 * time.Second)
	newBlob := writeSample("new.png", 'c', 1800)
	expiredAt := now.Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(store.blobPath(oldBlob.BlobHash), expiredAt, expiredAt); err != nil {
		t.Fatal(err)
	}

	// Cleanup with default TTL (7d) deletes oldBlob by TTL, then deletes midBlob by LRU to satisfy <= 2500 bytes.
	cleanRes, err := store.Cleanup(nodehub.PreviewCacheCleanupRequest{})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if cleanRes.DeletedFiles != 2 || cleanRes.RemainingFileCount != 1 || cleanRes.RemainingBytes != 1800 {
		t.Fatalf("unexpected cleanup result: %+v", cleanRes)
	}
	if _, err := store.Read(context.Background(), nodehub.PreviewReadRequest{BlobHash: oldBlob.BlobHash}); err == nil {
		t.Fatalf("expected oldBlob evicted by TTL")
	}
	if _, err := store.Read(context.Background(), nodehub.PreviewReadRequest{BlobHash: midBlob.BlobHash}); err == nil {
		t.Fatalf("expected midBlob evicted by LRU budget")
	}
	if _, err := store.Read(context.Background(), nodehub.PreviewReadRequest{BlobHash: newBlob.BlobHash}); err != nil {
		t.Fatalf("expected newBlob retained, err=%v", err)
	}

	// Advancing > 7 days and writing a fresh file triggers automatic eviction during Snapshot without explicit Cleanup.
	now = now.Add(8 * 24 * time.Hour)
	latestBlob := writeSample("latest.png", 'd', 500)
	if _, err := store.Read(context.Background(), nodehub.PreviewReadRequest{BlobHash: newBlob.BlobHash}); err == nil {
		t.Fatalf("expected auto-cleanup during Snapshot to evict expired newBlob")
	}
	if _, err := store.Read(context.Background(), nodehub.PreviewReadRequest{BlobHash: latestBlob.BlobHash}); err != nil {
		t.Fatalf("expected latestBlob retained, err=%v", err)
	}

	status, err := store.Status()
	if err != nil || status.FileCount != 1 || status.TotalBytes != 500 {
		t.Fatalf("unexpected Status: %+v err=%v", status, err)
	}

	purgeRes, err := store.Cleanup(nodehub.PreviewCacheCleanupRequest{All: true})
	if err != nil {
		t.Fatalf("Cleanup All: %v", err)
	}
	if purgeRes.DeletedFiles != 1 || purgeRes.RemainingFileCount != 0 || purgeRes.RemainingBytes != 0 {
		t.Fatalf("expected full purge, got %+v", purgeRes)
	}
}
