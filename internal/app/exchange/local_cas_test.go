package exchange

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

func openTestExchange(t *testing.T, quotaBytes int64) (*LocalCASStore, *team.Store) {
	t.Helper()
	dir := t.TempDir()
	db, err := team.OpenStore(filepath.Join(dir, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cfg := config.DefaultNodeHubSettings().Exchange
	if quotaBytes > 0 {
		cfg.QuotaBytes = quotaBytes
	}
	store, err := NewLocalCASStore(db, filepath.Join(dir, "exchange"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return store, db
}

func TestLocalCASPutOpenDedupeQuota507AndGraceGC(t *testing.T) {
	store, _ := openTestExchange(t, 100) // tiny 100-byte quota
	ctx := context.Background()

	curTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return curTime }

	payload := bytes.Repeat([]byte("A"), 60)
	h := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(h[:])

	// 1. Put 60B object -> 60% (< 80% warning)
	m1, err := store.Put(ctx, PutMeta{
		ProjectID:      "p1",
		Filename:       "report.txt",
		Scope:          "artifact",
		TTL:            time.Second,
		ExpectedSHA256: hexSum,
	}, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("Put 1: %v", err)
	}

	// 2. Dedup upload of identical payload succeeds without consuming extra physical quota.
	m2, err := store.Put(ctx, PutMeta{
		ProjectID: "p1",
		Filename:  "report-copy.txt",
		Scope:     "artifact",
		TTL:       2 * time.Hour,
	}, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("Put 2 (dedup): %v", err)
	}
	if m1.StorageKey != m2.StorageKey || m1.ID == m2.ID {
		t.Fatalf("expected shared StorageKey and distinct IDs: %+v vs %+v", m1, m2)
	}

	// 3. New 25B payload pushes physicalBytes to 85/100 (>= 80% warning).
	p25 := bytes.Repeat([]byte("B"), 25)
	if _, err := store.Put(ctx, PutMeta{ProjectID: "p1", Filename: "extra.bin"}, bytes.NewReader(p25)); err != nil {
		t.Fatalf("Put 3: %v", err)
	}
	stats, err := store.UsageStats(ctx)
	if err != nil || !stats.Warning || stats.PhysicalBytes != 85 {
		t.Fatalf("expected 85 bytes with Warning=true, got %+v err=%v", stats, err)
	}

	// 4. New 20B payload exceeds 100B quota -> ErrQuotaExceeded & HTTP 507.
	if _, err := store.Put(ctx, PutMeta{ProjectID: "p1", Filename: "too-big.bin"}, bytes.NewReader(bytes.Repeat([]byte("C"), 20))); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded, got %v", err)
	}
	mux := http.NewServeMux()
	MountNodeRoutes(mux, func(h http.HandlerFunc) http.HandlerFunc { return h }, store)
	req := httptest.NewRequest(http.MethodPut, "/api/node/v1/exchange/objects", bytes.NewReader(bytes.Repeat([]byte("C"), 20)))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("expected HTTP 507 Insufficient Storage, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 5. Grace period (300s) protects expired m1 when now == curTime + 2m.
	repEarly, err := store.RunGC(ctx, curTime.Add(2*time.Minute))
	if err != nil || repEarly.SoftDeleted != 0 || repEarly.RemovedBlobs != 0 {
		t.Fatalf("expected GC inside 5m grace to delete nothing, got %+v err=%v", repEarly, err)
	}

	// After grace period passes (6m), m1 is soft-deleted, but m2 still references shared blob so blob stays!
	repAfter, err := store.RunGC(ctx, curTime.Add(6*time.Minute))
	if err != nil || repAfter.SoftDeleted != 1 || repAfter.RemovedBlobs != 0 {
		t.Fatalf("expected m1 soft-deleted and shared blob kept (m2 ref), got %+v err=%v", repAfter, err)
	}
	rc, _, err := store.Open(ctx, m2.ID)
	if err != nil {
		t.Fatalf("expected m2 still readable: %v", err)
	}
	gotBytes, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("corrupted m2 content")
	}
}

func TestLocalCASConcurrentPutAndGCRaceSafety(t *testing.T) {
	store, _ := openTestExchange(t, 10<<20)
	store.cfg.UploadGraceSeconds = 0 // maximize race pressure in GC loop
	ctx := context.Background()

	sameContent := []byte("shared-concurrent-blob-content-12345")
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers*4)

	// Background GC hammering concurrently
	gcStop := make(chan struct{})
	var gcWG sync.WaitGroup
	gcWG.Add(1)
	go func() {
		defer gcWG.Done()
		for {
			select {
			case <-gcStop:
				return
			default:
				_, _ = store.RunGC(ctx, time.Now().UTC())
			}
		}
	}()

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				meta, err := store.Put(ctx, PutMeta{
					ProjectID: "p-race",
					Filename:  fmt.Sprintf("f-%d-%d.txt", idx, j),
					TTL:       time.Hour,
				}, bytes.NewReader(sameContent))
				if err != nil {
					errs <- err
					continue
				}
				rc, _, oErr := store.Open(ctx, meta.ID)
				if oErr != nil {
					errs <- fmt.Errorf("open just-uploaded %s failed: %w", meta.ID, oErr)
					continue
				}
				_ = rc.Close()
			}
		}(i)
	}

	wg.Wait()
	close(gcStop)
	gcWG.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestLocalCASAutoGCReclaimsExpiredQuotaOnPut(t *testing.T) {
	store, _ := openTestExchange(t, 100)
	ctx := context.Background()

	curTime := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return curTime }

	// Fill 80 bytes with a short-lived expired blob.
	expiredObj, err := store.Put(ctx, PutMeta{
		ProjectID: "p-gc",
		Filename:  "old.bin",
		TTL:       time.Second,
	}, bytes.NewReader(bytes.Repeat([]byte("X"), 80)))
	if err != nil {
		t.Fatalf("Put initial: %v", err)
	}

	// Still within TTL+grace: 30B upload must fail with ErrQuotaExceeded.
	if _, err := store.Put(ctx, PutMeta{
		ProjectID: "p-gc",
		Filename:  "too-soon.bin",
		TTL:       time.Hour,
	}, bytes.NewReader(bytes.Repeat([]byte("Y"), 30))); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded while active+grace, got %v", err)
	}

	// Advance clock past TTL (1s) + default grace (300s): Put should trigger auto-GC and succeed.
	curTime = curTime.Add(6 * time.Minute)
	freshObj, err := store.Put(ctx, PutMeta{
		ProjectID: "p-gc",
		Filename:  "fresh.bin",
		TTL:       time.Hour,
	}, bytes.NewReader(bytes.Repeat([]byte("Z"), 70)))
	if err != nil {
		t.Fatalf("expected Put to reclaim expired blob via auto-GC, got %v", err)
	}
	if _, _, err := store.Open(ctx, expiredObj.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected expired object reclaimed, got err=%v", err)
	}
	rc, _, err := store.Open(ctx, freshObj.ID)
	if err != nil {
		t.Fatalf("expected fresh object openable: %v", err)
	}
	_ = rc.Close()

	// Unexpired freshObj (70B) cannot be evicted for a 50B upload -> still returns ErrQuotaExceeded.
	if _, err := store.Put(ctx, PutMeta{
		ProjectID: "p-gc",
		Filename:  "over-active-quota.bin",
		TTL:       time.Hour,
	}, bytes.NewReader(bytes.Repeat([]byte("W"), 50))); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded against active blob, got %v", err)
	}
}
