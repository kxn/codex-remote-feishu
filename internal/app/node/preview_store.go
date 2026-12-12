package node

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/core/markdown"
)

const (
	DefaultPreviewCacheTTL          = 7 * 24 * time.Hour
	DefaultPreviewCacheMaxBytes     = int64(512 << 20) // 512 MiB
	DefaultPreviewStoreMaxFileBytes = int64(20 << 20)  // 20 MiB
	DefaultPreviewReadChunkBytes    = int64(512 << 10) // 512 KiB
	MaxPreviewReadChunkBytes        = int64(2 << 20)   // 2 MiB
	previewStoreAutoCleanupInterval = 1 * time.Hour
	previewStoreWriteCleanupMinGap  = 1 * time.Minute
)

var ErrPreviewBlobNotFound = errors.New("preview blob not found")

type previewBlobMeta struct {
	Hash    string
	Path    string
	Size    int64
	ModTime time.Time
}

// PreviewStore manages content-addressed preview file snapshots on an Edge Node
// with automatic TTL and LRU disk-budget eviction.
type PreviewStore struct {
	blobDir     string
	maxBytes    int64
	ttl         time.Duration
	nowFn       func() time.Time
	mu          sync.Mutex
	lastCleanAt time.Time
}

// NewPreviewStore constructs a PreviewStore backed by <stateDir>/preview-blobs.
func NewPreviewStore(stateDir string) *PreviewStore {
	root := strings.TrimSpace(stateDir)
	if root == "" {
		root = "."
	}
	return &PreviewStore{
		blobDir:  filepath.Join(root, "preview-blobs"),
		maxBytes: DefaultPreviewCacheMaxBytes,
		ttl:      DefaultPreviewCacheTTL,
		nowFn:    time.Now,
	}
}

func (s *PreviewStore) RootDir() string {
	if s == nil {
		return ""
	}
	return s.blobDir
}

// Snapshot validates req.RawTarget strictly within req.BaseDirs, copies the file
// into the node-local SHA-256 blob cache without returning file bytes to Hub,
// and triggers lightweight automatic eviction when needed.
func (s *PreviewStore) Snapshot(_ context.Context, req nodehub.PreviewSnapshotRequest) (nodehub.PreviewSnapshotResponse, error) {
	if s == nil || strings.TrimSpace(s.blobDir) == "" {
		return nodehub.PreviewSnapshotResponse{}, fmt.Errorf("preview store unavailable")
	}
	rawTarget := strings.TrimSpace(req.RawTarget)
	if rawTarget == "" {
		return nodehub.PreviewSnapshotResponse{Found: false, SkipReason: "empty_target"}, nil
	}
	if filePath, _, isURI := markdown.ParseLocalFileURI(rawTarget); isURI {
		rawTarget = filePath
	}

	canonicalRoots := canonicalizePreviewBaseDirs(req.BaseDirs)
	if len(canonicalRoots) == 0 {
		return nodehub.PreviewSnapshotResponse{Found: false, SkipReason: "no_base_dir"}, nil
	}

	resolved, skipReason, err := resolveSnapshotPath(rawTarget, canonicalRoots)
	if err != nil {
		return nodehub.PreviewSnapshotResponse{}, err
	}
	if skipReason != "" || resolved == "" {
		return nodehub.PreviewSnapshotResponse{Found: false, SkipReason: skipReason}, nil
	}

	info, err := os.Stat(resolved)
	if err != nil {
		if os.IsNotExist(err) {
			return nodehub.PreviewSnapshotResponse{Found: false, SkipReason: "not_found"}, nil
		}
		return nodehub.PreviewSnapshotResponse{}, err
	}
	if info.IsDir() {
		return nodehub.PreviewSnapshotResponse{Found: false, SkipReason: "is_dir"}, nil
	}
	size := info.Size()
	if size <= 0 {
		return nodehub.PreviewSnapshotResponse{Found: false, SkipReason: "empty"}, nil
	}
	maxFileBytes := req.MaxFileBytes
	if maxFileBytes <= 0 {
		maxFileBytes = DefaultPreviewStoreMaxFileBytes
	}
	if size > maxFileBytes {
		return nodehub.PreviewSnapshotResponse{
			Found:       false,
			SourcePath:  resolved,
			DisplayName: filepath.Base(resolved),
			SizeBytes:   size,
			SkipReason:  "too_large",
		}, nil
	}

	blobHash, writtenSize, mimeType, err := s.ingestFileAsBlob(resolved)
	if err != nil {
		return nodehub.PreviewSnapshotResponse{}, err
	}
	s.maybeAutoCleanup()

	return nodehub.PreviewSnapshotResponse{
		Found:       true,
		BlobHash:    blobHash,
		SourcePath:  resolved,
		DisplayName: filepath.Base(resolved),
		MIMEType:    mimeType,
		SizeBytes:   writtenSize,
	}, nil
}

// Read streams up to req.MaxBytes from an immutable cached blob starting at req.Offset.
func (s *PreviewStore) Read(_ context.Context, req nodehub.PreviewReadRequest) (nodehub.PreviewReadResponse, error) {
	if s == nil || strings.TrimSpace(s.blobDir) == "" {
		return nodehub.PreviewReadResponse{}, fmt.Errorf("preview store unavailable")
	}
	hash := strings.ToLower(strings.TrimSpace(req.BlobHash))
	if !isValidPreviewBlobHash(hash) {
		return nodehub.PreviewReadResponse{}, fmt.Errorf("invalid preview blob hash")
	}
	if req.Offset < 0 {
		return nodehub.PreviewReadResponse{}, fmt.Errorf("invalid read offset %d", req.Offset)
	}
	blobPath := s.blobPath(hash)
	f, err := os.Open(blobPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nodehub.PreviewReadResponse{}, ErrPreviewBlobNotFound
		}
		return nodehub.PreviewReadResponse{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nodehub.PreviewReadResponse{}, err
	}
	total := info.Size()
	if req.Offset >= total {
		return nodehub.PreviewReadResponse{
			TotalBytes: total,
			NextOffset: total,
			EOF:        true,
		}, nil
	}

	chunkSize := req.MaxBytes
	if chunkSize <= 0 {
		chunkSize = DefaultPreviewReadChunkBytes
	}
	if chunkSize > MaxPreviewReadChunkBytes {
		chunkSize = MaxPreviewReadChunkBytes
	}
	remaining := total - req.Offset
	if chunkSize > remaining {
		chunkSize = remaining
	}

	buf := make([]byte, chunkSize)
	n, readErr := f.ReadAt(buf, req.Offset)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nodehub.PreviewReadResponse{}, readErr
	}
	buf = buf[:n]
	nextOffset := req.Offset + int64(n)
	now := s.nowFn().UTC()
	_ = os.Chtimes(blobPath, now, now)

	return nodehub.PreviewReadResponse{
		DataBase64: base64.StdEncoding.EncodeToString(buf),
		TotalBytes: total,
		NextOffset: nextOffset,
		EOF:        nextOffset >= total,
	}, nil
}

// Status reports current blob count and disk usage on this Edge Node.
func (s *PreviewStore) Status() (nodehub.PreviewCacheStatusResponse, error) {
	if s == nil {
		return nodehub.PreviewCacheStatusResponse{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	metas, err := s.listBlobsLocked()
	if err != nil {
		return nodehub.PreviewCacheStatusResponse{}, err
	}
	var totalBytes int64
	for _, m := range metas {
		totalBytes += m.Size
	}
	return nodehub.PreviewCacheStatusResponse{
		RootDir:    s.blobDir,
		FileCount:  len(metas),
		TotalBytes: totalBytes,
		MaxBytes:   s.maxBytes,
		TTLHours:   int(s.ttl / time.Hour),
	}, nil
}

// Cleanup evicts expired blobs (older than req.OlderThanHours or DefaultPreviewCacheTTL)
// and enforces the LRU disk budget, or removes every blob when req.All is true.
func (s *PreviewStore) Cleanup(req nodehub.PreviewCacheCleanupRequest) (nodehub.PreviewCacheCleanupResponse, error) {
	if s == nil {
		return nodehub.PreviewCacheCleanupResponse{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.nowFn().UTC()
	s.lastCleanAt = now

	metas, err := s.listBlobsLocked()
	if err != nil {
		return nodehub.PreviewCacheCleanupResponse{}, err
	}
	var (
		deletedFiles int
		deletedBytes int64
		kept         []previewBlobMeta
		totalBytes   int64
	)

	if req.All {
		for _, m := range metas {
			if err := os.Remove(m.Path); err != nil && !os.IsNotExist(err) {
				return nodehub.PreviewCacheCleanupResponse{}, err
			}
			deletedFiles++
			deletedBytes += m.Size
		}
		return nodehub.PreviewCacheCleanupResponse{
			RootDir:            s.blobDir,
			DeletedFiles:       deletedFiles,
			DeletedBytes:       deletedBytes,
			RemainingFileCount: 0,
			RemainingBytes:     0,
		}, nil
	}

	ttl := s.ttl
	if req.OlderThanHours > 0 {
		ttl = time.Duration(req.OlderThanHours) * time.Hour
	}
	cutoff := now.Add(-ttl)

	for _, m := range metas {
		if !m.ModTime.IsZero() && m.ModTime.Before(cutoff) {
			if err := os.Remove(m.Path); err != nil && !os.IsNotExist(err) {
				return nodehub.PreviewCacheCleanupResponse{}, err
			}
			deletedFiles++
			deletedBytes += m.Size
			continue
		}
		kept = append(kept, m)
		totalBytes += m.Size
	}

	if s.maxBytes > 0 && totalBytes > s.maxBytes {
		sort.Slice(kept, func(i, j int) bool {
			if kept[i].ModTime.Equal(kept[j].ModTime) {
				return kept[i].Hash < kept[j].Hash
			}
			return kept[i].ModTime.Before(kept[j].ModTime)
		})
		idx := 0
		for idx < len(kept) && totalBytes > s.maxBytes {
			m := kept[idx]
			if err := os.Remove(m.Path); err != nil && !os.IsNotExist(err) {
				return nodehub.PreviewCacheCleanupResponse{}, err
			}
			deletedFiles++
			deletedBytes += m.Size
			totalBytes -= m.Size
			idx++
		}
		kept = kept[idx:]
	}

	return nodehub.PreviewCacheCleanupResponse{
		RootDir:            s.blobDir,
		DeletedFiles:       deletedFiles,
		DeletedBytes:       deletedBytes,
		RemainingFileCount: len(kept),
		RemainingBytes:     totalBytes,
	}, nil
}

func (s *PreviewStore) maybeAutoCleanup() {
	s.mu.Lock()
	shouldCheck := s.lastCleanAt.IsZero() || s.nowFn().UTC().Sub(s.lastCleanAt) >= previewStoreWriteCleanupMinGap
	s.mu.Unlock()
	if !shouldCheck {
		return
	}
	_, _ = s.Cleanup(nodehub.PreviewCacheCleanupRequest{})
}

func (s *PreviewStore) ingestFileAsBlob(resolvedPath string) (blobHash string, sizeBytes int64, mimeType string, err error) {
	if err := os.MkdirAll(s.blobDir, 0o755); err != nil {
		return "", 0, "", err
	}
	src, err := os.Open(resolvedPath)
	if err != nil {
		return "", 0, "", err
	}
	defer src.Close()

	tmp, err := os.CreateTemp(s.blobDir, "tmp-blob-*")
	if err != nil {
		return "", 0, "", err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	header := make([]byte, 0, 512)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			if len(header) < 512 {
				take := 512 - len(header)
				if n < take {
					take = n
				}
				header = append(header, buf[:take]...)
			}
			sizeBytes += int64(n)
			if _, hErr := hasher.Write(buf[:n]); hErr != nil {
				_ = tmp.Close()
				return "", 0, "", hErr
			}
			if _, wErr := tmp.Write(buf[:n]); wErr != nil {
				_ = tmp.Close()
				return "", 0, "", wErr
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			_ = tmp.Close()
			return "", 0, "", readErr
		}
	}
	if err := tmp.Close(); err != nil {
		return "", 0, "", err
	}

	blobHash = hex.EncodeToString(hasher.Sum(nil))
	mimeType = detectPreviewBlobMIME(resolvedPath, header)
	finalPath := s.blobPath(blobHash)
	now := s.nowFn().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, statErr := os.Stat(finalPath); statErr == nil {
		_ = os.Chtimes(finalPath, now, now)
		return blobHash, sizeBytes, mimeType, nil
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", 0, "", err
	}
	cleanupTmp = false
	_ = os.Chtimes(finalPath, now, now)
	return blobHash, sizeBytes, mimeType, nil
}

func (s *PreviewStore) listBlobsLocked() ([]previewBlobMeta, error) {
	entries, err := os.ReadDir(s.blobDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]previewBlobMeta, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".blob") {
			continue
		}
		hash := strings.TrimSuffix(name, ".blob")
		if !isValidPreviewBlobHash(hash) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		out = append(out, previewBlobMeta{
			Hash:    hash,
			Path:    filepath.Join(s.blobDir, name),
			Size:    info.Size(),
			ModTime: info.ModTime().UTC(),
		})
	}
	return out, nil
}

func (s *PreviewStore) blobPath(hash string) string {
	return filepath.Join(s.blobDir, hash+".blob")
}

// HandlePreviewSnapshotRPC decodes and executes MethodPreviewSnapshot.
func (s *PreviewStore) HandlePreviewSnapshotRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.PreviewSnapshotRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	res, err := s.Snapshot(ctx, req)
	if err != nil {
		return nil, &nodehub.RPCError{Code: "PREVIEW_SNAPSHOT_FAILED", Message: err.Error()}
	}
	return res, nil
}

// HandlePreviewReadRPC decodes and executes MethodPreviewRead.
func (s *PreviewStore) HandlePreviewReadRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.PreviewReadRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	res, err := s.Read(ctx, req)
	if err != nil {
		code := "PREVIEW_READ_FAILED"
		if errors.Is(err, ErrPreviewBlobNotFound) {
			code = "NOT_FOUND"
		}
		return nil, &nodehub.RPCError{Code: code, Message: err.Error()}
	}
	return res, nil
}

// HandlePreviewCacheStatusRPC executes MethodPreviewCacheStatus.
func (s *PreviewStore) HandlePreviewCacheStatusRPC(_ context.Context) (any, *nodehub.RPCError) {
	res, err := s.Status()
	if err != nil {
		return nil, &nodehub.RPCError{Code: "PREVIEW_CACHE_STATUS_FAILED", Message: err.Error()}
	}
	return res, nil
}

// HandlePreviewCacheCleanupRPC decodes and executes MethodPreviewCacheCleanup.
func (s *PreviewStore) HandlePreviewCacheCleanupRPC(_ context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.PreviewCacheCleanupRequest
	if len(strings.TrimSpace(string(payload))) > 0 {
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		}
	}
	res, err := s.Cleanup(req)
	if err != nil {
		return nil, &nodehub.RPCError{Code: "PREVIEW_CACHE_CLEANUP_FAILED", Message: err.Error()}
	}
	return res, nil
}

func canonicalizePreviewBaseDirs(rawDirs []string) []string {
	out := make([]string, 0, len(rawDirs))
	seen := map[string]bool{}
	for _, raw := range rawDirs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		abs, err := filepath.Abs(filepath.FromSlash(trimmed))
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		if realPath, err := filepath.EvalSymlinks(abs); err == nil {
			abs = filepath.Clean(realPath)
		}
		if !seen[abs] {
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}

func resolveSnapshotPath(rawTarget string, canonicalRoots []string) (resolved string, skipReason string, err error) {
	normalized := strings.TrimSpace(rawTarget)
	nativeTarget := filepath.FromSlash(normalized)
	isAbs := filepath.IsAbs(nativeTarget) || (len(normalized) >= 2 && isASCIILetter(normalized[0]) && normalized[1] == ':')

	var candidates []string
	if isAbs {
		candidates = []string{filepath.Clean(nativeTarget)}
	} else {
		for _, root := range canonicalRoots {
			candidates = append(candidates, filepath.Clean(filepath.Join(root, nativeTarget)))
		}
	}

	sawOutsideRoot := false
	for _, cand := range candidates {
		realCand, evalErr := filepath.EvalSymlinks(cand)
		if evalErr != nil {
			if os.IsNotExist(evalErr) {
				continue
			}
			return "", "", evalErr
		}
		realCand = filepath.Clean(realCand)
		within := false
		for _, root := range canonicalRoots {
			if pathWithinRoot(realCand, root) {
				within = true
				break
			}
		}
		if !within {
			sawOutsideRoot = true
			continue
		}
		return realCand, "", nil
	}
	if sawOutsideRoot {
		return "", "outside_root", nil
	}
	return "", "not_found", nil
}

func isValidPreviewBlobHash(hash string) bool {
	if len(hash) != 64 {
		return false
	}
	for i := 0; i < len(hash); i++ {
		c := hash[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func detectPreviewBlobMIME(resolvedPath string, sample []byte) string {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(resolvedPath))) {
	case ".md":
		return "text/markdown"
	case ".html", ".htm":
		return "text/html"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	case ".pdf":
		return "application/pdf"
	case ".json":
		return "application/json"
	case ".yaml", ".yml", ".go", ".ts", ".tsx", ".jsx", ".js", ".py", ".sh", ".sql", ".ini", ".toml", ".log", ".txt", ".diff", ".patch", ".csv", ".xml":
		return "text/plain; charset=utf-8"
	default:
		if len(sample) > 0 {
			if len(sample) > 512 {
				sample = sample[:512]
			}
			return http.DetectContentType(sample)
		}
		return detectFileMIME(resolvedPath, sample)
	}
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
