package exchange

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

const DriverLocal = "local"

type LocalCASStore struct {
	db     *team.Store
	root   string
	cfg    config.NodeHubExchangeSettings
	now    func() time.Time
	blobMu sync.Mutex
}

func NewLocalCASStore(db *team.Store, rootDir string, cfg config.NodeHubExchangeSettings) (*LocalCASStore, error) {
	if db == nil {
		return nil, fmt.Errorf("exchange store requires team db")
	}
	root := strings.TrimSpace(cfg.RootDir)
	if root == "" {
		root = strings.TrimSpace(rootDir)
	}
	if root == "" {
		return nil, fmt.Errorf("exchange rootDir is required")
	}
	if cfg.QuotaBytes <= 0 {
		cfg.QuotaBytes = int64(10) << 30
	}
	if cfg.WarnPercent <= 0 {
		cfg.WarnPercent = 80
	}
	if cfg.DefaultTTLHours <= 0 {
		cfg.DefaultTTLHours = 168
	}
	if cfg.UploadGraceSeconds <= 0 {
		cfg.UploadGraceSeconds = 300
	}
	for _, sub := range []string{"blobs", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			return nil, fmt.Errorf("init exchange dir %s: %w", sub, err)
		}
	}
	return &LocalCASStore{
		db:   db,
		root: root,
		cfg:  cfg,
		now:  func() time.Time { return time.Now().UTC() },
	}, nil
}

func (s *LocalCASStore) Driver() string { return DriverLocal }

func (s *LocalCASStore) defaultTTLForScope(scope string, override time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "debug_bundle":
		return 72 * time.Hour
	case "seed":
		return team.SeedRetirementGrace
	default:
		return time.Duration(s.cfg.DefaultTTLHours) * time.Hour
	}
}

func storageKeyFromSHA(sha string) string {
	return sha[:2] + "/" + sha[2:4] + "/" + sha
}

func (s *LocalCASStore) blobPath(storageKey string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(storageKey))
	if clean == "." || strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return "", fmt.Errorf("invalid storage key %q", storageKey)
	}
	return filepath.Join(s.root, "blobs", clean), nil
}

func (s *LocalCASStore) Put(ctx context.Context, meta PutMeta, r io.Reader) (*StoredObjectMeta, error) {
	if r == nil {
		return nil, fmt.Errorf("nil upload reader")
	}
	tmpDir := filepath.Join(s.root, "tmp")
	tmpFile, err := os.CreateTemp(tmpDir, "upload-*")
	if err != nil {
		return nil, fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		_ = tmpFile.Close()
		if cleanupTmp {
			_ = os.Remove(tmpName)
		}
	}()

	h := sha256.New()
	sniff := newSniffCaptureWriter(512)
	written, err := io.Copy(io.MultiWriter(tmpFile, h, sniff), r)
	if err != nil {
		return nil, fmt.Errorf("read upload stream: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return nil, err
	}
	filename, mimeType := team.DetectExchangeMeta(meta.Filename, meta.MimeType, sniff.Bytes())
	displayName := strings.TrimSpace(meta.DisplayName)
	sourcePath := team.SanitizeExchangeSourcePath(meta.SourcePath)

	sumHex := hex.EncodeToString(h.Sum(nil))
	if exp := strings.ToLower(strings.TrimSpace(meta.ExpectedSHA256)); exp != "" && exp != sumHex {
		return nil, fmt.Errorf("%w: expected %s, got %s", ErrInvalidSHA256, exp, sumHex)
	}

	storageKey := storageKeyFromSHA(sumHex)
	destPath, err := s.blobPath(storageKey)
	if err != nil {
		return nil, err
	}

	s.blobMu.Lock()
	defer s.blobMu.Unlock()

	_, statErr := os.Stat(destPath)
	blobExists := statErr == nil
	if !blobExists {
		_, _, physicalBytes, err := s.db.ExchangeUsageStats(ctx)
		if err != nil {
			return nil, err
		}
		if s.cfg.QuotaBytes > 0 && physicalBytes+written > s.cfg.QuotaBytes {
			_, _ = s.runGCLocked(ctx, s.now())
			_, _, physicalBytes, err = s.db.ExchangeUsageStats(ctx)
			if err != nil {
				return nil, err
			}
		}
		if s.cfg.QuotaBytes > 0 && physicalBytes+written > s.cfg.QuotaBytes {
			return nil, fmt.Errorf("%w: physical=%d + upload=%d exceeds quota=%d", ErrQuotaExceeded, physicalBytes, written, s.cfg.QuotaBytes)
		}
		if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
			return nil, err
		}
		if err := os.Rename(tmpName, destPath); err != nil {
			return nil, fmt.Errorf("commit CAS blob: %w", err)
		}
		cleanupTmp = false
	}

	now := s.now()
	scope := strings.TrimSpace(meta.Scope)
	if scope == "" {
		scope = "artifact"
	}
	pinned := meta.Pinned || scope == "pinned"
	var expiresAt time.Time
	if !pinned {
		expiresAt = now.Add(s.defaultTTLForScope(scope, meta.TTL))
	}

	obj, err := s.db.InsertExchangeObject(ctx, team.ExchangeObject{
		SHA256:         sumHex,
		Driver:         DriverLocal,
		StorageKey:     storageKey,
		ProjectID:      strings.TrimSpace(meta.ProjectID),
		TaskID:         strings.TrimSpace(meta.TaskID),
		UploaderNodeID: strings.TrimSpace(meta.UploaderNodeID),
		UploaderRoleID: strings.TrimSpace(meta.UploaderRoleID),
		Filename:       filename,
		DisplayName:    displayName,
		SourcePath:     sourcePath,
		MimeType:       mimeType,
		SizeBytes:      written,
		Scope:          scope,
		Pinned:         pinned,
		ExpiresAt:      expiresAt,
		CreatedAt:      now,
	})
	if err != nil {
		if !blobExists {
			if cnt, cErr := s.db.CountActiveRefsByStorageKey(context.Background(), storageKey); cErr == nil && cnt == 0 {
				_ = os.Remove(destPath)
			}
		}
		return nil, err
	}

	return &StoredObjectMeta{
		ExchangeObject: obj,
		URI:            FormatURI(obj.ID),
	}, nil
}

func (s *LocalCASStore) Head(ctx context.Context, objectID string) (*StoredObjectMeta, error) {
	id := ParseObjectID(objectID)
	obj, err := s.db.GetExchangeObject(ctx, id)
	if err != nil {
		if errors.Is(err, team.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if strings.TrimSpace(obj.MimeType) == "" || strings.EqualFold(strings.TrimSpace(obj.MimeType), "application/octet-stream") {
		var sample []byte
		if p, pErr := s.blobPath(obj.StorageKey); pErr == nil {
			if f, oErr := os.Open(p); oErr == nil {
				var buf [512]byte
				if n, _ := io.ReadFull(f, buf[:]); n > 0 {
					sample = buf[:n]
				}
				_ = f.Close()
			}
		}
		obj.MimeType = team.EffectiveExchangeMIME(obj.Filename, obj.MimeType, sample)
	}
	return &StoredObjectMeta{
		ExchangeObject: obj,
		URI:            FormatURI(obj.ID),
	}, nil
}

func (s *LocalCASStore) ExtendExpiryAtLeast(ctx context.Context, objectID string, minExpiresAt time.Time) error {
	id := ParseObjectID(objectID)
	if id == "" || minExpiresAt.IsZero() {
		return nil
	}
	return s.db.ExtendExchangeExpiry(ctx, id, minExpiresAt)
}

// ResolveLocalPath validates that the object exists and is unexpired and
// returns its local CAS blob path on the Hub filesystem for read-only/local-copy use.
func (s *LocalCASStore) ResolveLocalPath(ctx context.Context, objectID string) (string, *StoredObjectMeta, error) {
	meta, err := s.Head(ctx, objectID)
	if err != nil {
		return "", nil, err
	}
	path, err := s.blobPath(meta.StorageKey)
	if err != nil {
		return "", nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, ErrNotFound
		}
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, ErrNotFound
	}
	return path, meta, nil
}

func (s *LocalCASStore) Open(ctx context.Context, objectID string) (io.ReadCloser, *StoredObjectMeta, error) {
	meta, err := s.Head(ctx, objectID)
	if err != nil {
		return nil, nil, err
	}
	path, err := s.blobPath(meta.StorageKey)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	return f, meta, nil
}

type sniffCaptureWriter struct {
	buf []byte
	max int
}

func newSniffCaptureWriter(maxBytes int) *sniffCaptureWriter {
	return &sniffCaptureWriter{max: maxBytes}
}

func (w *sniffCaptureWriter) Write(p []byte) (int, error) {
	if rem := w.max - len(w.buf); rem > 0 {
		n := len(p)
		if n > rem {
			n = rem
		}
		w.buf = append(w.buf, p[:n]...)
	}
	return len(p), nil
}

func (w *sniffCaptureWriter) Bytes() []byte {
	return w.buf
}

func (s *LocalCASStore) Delete(ctx context.Context, objectID string) error {
	id := ParseObjectID(objectID)
	s.blobMu.Lock()
	defer s.blobMu.Unlock()

	key, remaining, err := s.db.SoftDeleteExchangeObject(ctx, id)
	if err != nil {
		if errors.Is(err, team.ErrNotFound) {
			return ErrNotFound
		}
		return err
	}
	if remaining == 0 && key != "" {
		if cnt, err := s.db.CountActiveRefsByStorageKey(ctx, key); err == nil && cnt == 0 {
			if p, pErr := s.blobPath(key); pErr == nil {
				_ = os.Remove(p)
			}
		}
	}
	return nil
}

func (s *LocalCASStore) Pin(ctx context.Context, objectID string, pinned bool) (*StoredObjectMeta, error) {
	id := ParseObjectID(objectID)
	var newExpiry time.Time
	if !pinned {
		newExpiry = s.now().Add(time.Duration(s.cfg.DefaultTTLHours) * time.Hour)
	}
	obj, err := s.db.SetExchangeObjectPinned(ctx, id, pinned, newExpiry)
	if err != nil {
		if errors.Is(err, team.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &StoredObjectMeta{
		ExchangeObject: obj,
		URI:            FormatURI(obj.ID),
	}, nil
}

func (s *LocalCASStore) List(ctx context.Context, projectID, scope string, limit int) ([]StoredObjectMeta, error) {
	rows, err := s.db.ListExchangeObjects(ctx, projectID, scope, limit)
	if err != nil {
		return nil, err
	}
	out := make([]StoredObjectMeta, 0, len(rows))
	for _, r := range rows {
		out = append(out, StoredObjectMeta{
			ExchangeObject: r,
			URI:            FormatURI(r.ID),
		})
	}
	return out, nil
}

func (s *LocalCASStore) UsageStats(ctx context.Context) (*StorageUsage, error) {
	usedBytes, count, physicalBytes, err := s.db.ExchangeUsageStats(ctx)
	if err != nil {
		return nil, err
	}
	pct := 0.0
	if s.cfg.QuotaBytes > 0 {
		pct = float64(physicalBytes) * 100 / float64(s.cfg.QuotaBytes)
	}
	return &StorageUsage{
		Driver:        DriverLocal,
		UsedBytes:     usedBytes,
		PhysicalBytes: physicalBytes,
		ObjectCount:   count,
		QuotaBytes:    s.cfg.QuotaBytes,
		WarnPercent:   s.cfg.WarnPercent,
		Warning:       s.cfg.QuotaBytes > 0 && pct >= float64(s.cfg.WarnPercent),
		PercentUsed:   pct,
	}, nil
}

func (s *LocalCASStore) RunGC(ctx context.Context, now time.Time) (*GCReport, error) {
	if now.IsZero() {
		now = s.now()
	}
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	return s.runGCLocked(ctx, now)
}

func (s *LocalCASStore) runGCLocked(ctx context.Context, now time.Time) (*GCReport, error) {
	if now.IsZero() {
		now = s.now()
	}
	grace := time.Duration(s.cfg.UploadGraceSeconds) * time.Second
	if grace < 0 {
		grace = 0
	}

	softDeleted, candidateKeys, err := s.db.CollectExpiredExchangeObjects(ctx, now, grace)
	if err != nil {
		return nil, err
	}
	rep := &GCReport{
		SoftDeleted: len(softDeleted),
	}
	for _, key := range candidateKeys {
		// Re-check zero active refs immediately prior to physical unlink.
		cnt, err := s.db.CountActiveRefsByStorageKey(ctx, key)
		if err != nil || cnt > 0 {
			continue
		}
		path, err := s.blobPath(key)
		if err != nil {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if err := os.Remove(path); err == nil {
			rep.RemovedBlobs++
			rep.FreedBytes += info.Size()
		}
	}
	return rep, nil
}

func (s *LocalCASStore) RunBackgroundGC(ctx context.Context, interval time.Duration) {
	if s == nil {
		return
	}
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := s.RunGC(ctx, s.now()); err != nil && ctx.Err() == nil {
				log.Printf("exchange background GC error: %v", err)
			}
		}
	}
}
