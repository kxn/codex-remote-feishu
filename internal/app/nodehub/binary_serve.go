package nodehub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/app/install"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const HeaderBinarySHA256 = "X-Binary-SHA256"

var (
	ErrCrossOSBinaryUnavailable = errors.New("cross-os binary unavailable")
	ErrUnsupportedPlatform      = errors.New("unsupported platform")
)

type BinaryDistributorConfig struct {
	StateDir         string
	HubVersion       string
	Repository       string
	ReleaseBaseURL   string
	HTTPClient       *http.Client
	SelfExecutableFn func() (string, error)
	RuntimeGOOS      string
	RuntimeGOARCH    string
}

type BinaryDistributor struct {
	mu          sync.RWMutex
	cfg         BinaryDistributorConfig
	targetLocks sync.Map // map[string]*sync.Mutex
}

func NewBinaryDistributor(cfg BinaryDistributorConfig) *BinaryDistributor {
	d := &BinaryDistributor{}
	d.Configure(cfg)
	return d
}

func (d *BinaryDistributor) Configure(cfg BinaryDistributorConfig) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cfg = cfg
}

// ConfigureDefaults fills unset BinaryDistributorConfig fields without overwriting explicit overrides.
func (d *BinaryDistributor) ConfigureDefaults(cfg BinaryDistributorConfig) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if strings.TrimSpace(d.cfg.StateDir) == "" {
		d.cfg.StateDir = cfg.StateDir
	}
	if strings.TrimSpace(d.cfg.HubVersion) == "" {
		d.cfg.HubVersion = cfg.HubVersion
	}
	if strings.TrimSpace(d.cfg.Repository) == "" {
		d.cfg.Repository = cfg.Repository
	}
	if strings.TrimSpace(d.cfg.ReleaseBaseURL) == "" {
		d.cfg.ReleaseBaseURL = cfg.ReleaseBaseURL
	}
	if d.cfg.HTTPClient == nil {
		d.cfg.HTTPClient = cfg.HTTPClient
	}
	if d.cfg.SelfExecutableFn == nil {
		d.cfg.SelfExecutableFn = cfg.SelfExecutableFn
	}
	if strings.TrimSpace(d.cfg.RuntimeGOOS) == "" {
		d.cfg.RuntimeGOOS = cfg.RuntimeGOOS
	}
	if strings.TrimSpace(d.cfg.RuntimeGOARCH) == "" {
		d.cfg.RuntimeGOARCH = cfg.RuntimeGOARCH
	}
}

func (d *BinaryDistributor) snapshotConfig() BinaryDistributorConfig {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.cfg
}

func (d *BinaryDistributor) lockTarget(key string) func() {
	v, _ := d.targetLocks.LoadOrStore(key, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// CachePath returns the Tier 2 local cache paths (<stateDir>/node-binaries/<hubVersion>/<os>-<arch>/codex-remote[.exe] and .sha256).
func (d *BinaryDistributor) CachePath(targetOS, targetArch string) (string, string, error) {
	normOS, normArch, err := NormalizeBinaryPlatform(targetOS, targetArch)
	if err != nil {
		return "", "", err
	}
	cfg := d.snapshotConfig()
	stateDir := strings.TrimSpace(cfg.StateDir)
	if stateDir == "" {
		return "", "", fmt.Errorf("state directory is not configured for node binary cache")
	}
	versionSeg := sanitizeVersionSegment(cfg.HubVersion)
	binPath := filepath.Join(stateDir, "node-binaries", versionSeg, normOS+"-"+normArch, xutil.ExecutableName(normOS))
	return binPath, binPath + ".sha256", nil
}

// ResolveBinary implements 3-tier same-version binary distribution:
// Tier 1: Hub's own executable when targetOS/targetArch matches host.
// Tier 2: Local cache at <stateDir>/node-binaries/<hubVersion>/<os>-<arch>/codex-remote[.exe].
// Tier 3: Exact-tag GitHub Release lookup + checksums.txt verification + atomic write to Tier 2 cache.
func (d *BinaryDistributor) ResolveBinary(ctx context.Context, targetOS, targetArch string) (string, string, error) {
	if d == nil {
		return "", "", fmt.Errorf("binary distributor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	normOS, normArch, err := NormalizeBinaryPlatform(targetOS, targetArch)
	if err != nil {
		return "", "", err
	}
	cfg := d.snapshotConfig()
	hostOS := strings.ToLower(strings.TrimSpace(cfg.RuntimeGOOS))
	if hostOS == "" {
		hostOS = runtime.GOOS
	}
	hostArch := strings.ToLower(strings.TrimSpace(cfg.RuntimeGOARCH))
	if hostArch == "" {
		hostArch = runtime.GOARCH
	}

	// Tier 1: same OS/arch -> stream Hub's own executable directly.
	if normOS == hostOS && normArch == hostArch {
		selfFn := cfg.SelfExecutableFn
		if selfFn == nil {
			selfFn = defaultSelfExecutable
		}
		exePath, exeErr := selfFn()
		if exeErr != nil {
			return "", "", fmt.Errorf("resolve hub executable: %w", exeErr)
		}
		sha, sumErr := hashRegularFile(exePath)
		if sumErr != nil {
			return "", "", fmt.Errorf("hash hub executable: %w", sumErr)
		}
		return exePath, sha, nil
	}

	// Tier 2 & 3 require a cache directory.
	versionSeg := sanitizeVersionSegment(cfg.HubVersion)
	unlock := d.lockTarget(versionSeg + "/" + normOS + "-" + normArch)
	defer unlock()

	binPath, shaPath, cacheErr := d.CachePath(normOS, normArch)
	if cacheErr != nil {
		return "", "", fmt.Errorf("%w: %v", ErrCrossOSBinaryUnavailable, cacheErr)
	}

	// Tier 2: check local cache (+ optional .sha256 sidecar).
	if info, statErr := os.Stat(binPath); statErr == nil && info.Mode().IsRegular() {
		actualSHA, sumErr := hashRegularFile(binPath)
		if sumErr == nil {
			sidecarBytes, readErr := os.ReadFile(shaPath)
			if readErr == nil {
				sidecarSHA := strings.ToLower(strings.TrimSpace(string(sidecarBytes)))
				if isValidSHA256Hex(sidecarSHA) && sidecarSHA == actualSHA {
					return binPath, actualSHA, nil
				}
				// Corrupt cache entry; remove and attempt Tier 3 refresh.
				_ = os.Remove(binPath)
				_ = os.Remove(shaPath)
			} else if os.IsNotExist(readErr) {
				// Support manually placed cross-OS binaries without a sidecar.
				_ = atomicfile.Write(shaPath, []byte(actualSHA+"\n"), 0o644)
				return binPath, actualSHA, nil
			}
		}
	}

	// Tier 3: fetch exact hubVersion Release asset + verify checksums.txt.
	releaseTag, isRelease := normalizeHubReleaseTag(cfg.HubVersion)
	if !isRelease && strings.TrimSpace(cfg.ReleaseBaseURL) == "" {
		return "", "", fmt.Errorf(
			"%w: hub build %q is unreleased and has no remote Release asset for %s/%s; upload/cache the binary at %s or build on the target host",
			ErrCrossOSBinaryUnavailable, xutil.FirstNonEmpty(strings.TrimSpace(cfg.HubVersion), "dev"), normOS, normArch, binPath,
		)
	}
	if releaseTag == "" {
		releaseTag = strings.TrimSpace(cfg.HubVersion)
	}

	fetchedPath, binSHA, fetchErr := install.FetchReleaseBinaryForPlatform(ctx, install.PlatformReleaseBinaryOptions{
		Repository:     cfg.Repository,
		BaseURL:        cfg.ReleaseBaseURL,
		Version:        releaseTag,
		TargetOS:       normOS,
		TargetArch:     normArch,
		DestBinaryPath: binPath,
		Client:         cfg.HTTPClient,
	})
	if fetchErr != nil {
		if errors.Is(fetchErr, install.ErrReleaseAssetNotFound) {
			return "", "", fmt.Errorf(
				"%w: release %s has no asset for %s/%s (%v); upload/cache the binary at %s or build on the target host",
				ErrCrossOSBinaryUnavailable, releaseTag, normOS, normArch, fetchErr, binPath,
			)
		}
		return "", "", fmt.Errorf("fetch release binary %s for %s/%s: %w", releaseTag, normOS, normArch, fetchErr)
	}
	if writeErr := atomicfile.Write(shaPath, []byte(binSHA+"\n"), 0o644); writeErr != nil {
		return "", "", fmt.Errorf("write binary checksum sidecar: %w", writeErr)
	}
	return fetchedPath, binSHA, nil
}

func (s *Server) HandleBinaryDownload(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		writeNodeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "node_hub_unavailable"})
		return
	}
	if status, code, msg := s.authorizeBinaryRequest(r); status != 0 {
		writeNodeJSON(w, status, map[string]any{"error": code, "message": msg})
		return
	}

	targetOS, targetArch, ok := parseBinaryDownloadTarget(r)
	if !ok {
		writeNodeJSON(w, http.StatusBadRequest, map[string]any{
			"error":   "unsupported_platform",
			"message": "expected /api/node/v1/binary/{os}/{arch} with os in {linux,darwin,windows} and arch in {amd64,arm64}",
		})
		return
	}

	binPath, sha, err := s.BinaryDistributor().ResolveBinary(r.Context(), targetOS, targetArch)
	if err != nil {
		switch {
		case errors.Is(err, ErrUnsupportedPlatform):
			writeNodeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_platform", "message": err.Error()})
		case errors.Is(err, ErrCrossOSBinaryUnavailable):
			writeNodeJSON(w, http.StatusNotFound, map[string]any{"error": "cross_os_binary_unavailable", "message": err.Error()})
		default:
			writeNodeJSON(w, http.StatusBadGateway, map[string]any{"error": "binary_fetch_failed", "message": err.Error()})
		}
		return
	}

	f, err := os.Open(binPath)
	if err != nil {
		writeNodeJSON(w, http.StatusInternalServerError, map[string]any{"error": "binary_open_failed", "message": err.Error()})
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		writeNodeJSON(w, http.StatusInternalServerError, map[string]any{"error": "binary_stat_failed", "message": err.Error()})
		return
	}

	w.Header().Set(HeaderBinarySHA256, sha)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, xutil.ExecutableName(targetOS)))
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func (s *Server) authorizeBinaryRequest(r *http.Request) (int, string, string) {
	if tok := extractRequestPairingToken(r); tok != "" {
		if _, ok := s.Onboarding().ValidateToken(tok); ok {
			return 0, "", ""
		}
	}

	nodeID := strings.TrimSpace(r.Header.Get(HeaderNodeID))
	if nodeID == "" {
		nodeID = strings.TrimSpace(r.URL.Query().Get("node_id"))
	}
	secret := strings.TrimSpace(r.Header.Get(HeaderNodeSecret))
	if secret == "" {
		secret = parseBearerToken(r.Header.Get(HeaderAuthorization))
	}
	if nodeID != "" && secret != "" && s.store != nil {
		_, ok, err := s.store.VerifyNodeSecret(r.Context(), nodeID, HashNodeSecret(secret))
		if err != nil {
			return http.StatusInternalServerError, "store_error", err.Error()
		}
		if ok {
			return 0, "", ""
		}
	}
	return http.StatusUnauthorized, "unauthorized", "valid pairing token or node credentials required"
}

func parseBinaryDownloadTarget(r *http.Request) (string, string, bool) {
	if r == nil {
		return "", "", false
	}
	reqOS := strings.TrimSpace(r.PathValue("os"))
	reqArch := strings.TrimSpace(r.PathValue("arch"))
	if reqOS == "" || reqArch == "" {
		trimmed := strings.Trim(strings.TrimPrefix(r.URL.Path, BinaryDownloadPrefix), "/")
		parts := strings.Split(trimmed, "/")
		if len(parts) != 2 {
			return "", "", false
		}
		reqOS = parts[0]
		reqArch = parts[1]
	}
	normOS, normArch, err := NormalizeBinaryPlatform(reqOS, reqArch)
	if err != nil {
		return "", "", false
	}
	return normOS, normArch, true
}

func NormalizeBinaryPlatform(targetOS, targetArch string) (string, string, error) {
	normOS := strings.ToLower(strings.TrimSpace(targetOS))
	normArch := strings.ToLower(strings.TrimSpace(targetArch))
	switch normOS {
	case "linux", "darwin", "windows":
	default:
		return "", "", fmt.Errorf("%w: unsupported os %q", ErrUnsupportedPlatform, targetOS)
	}
	switch normArch {
	case "amd64", "arm64":
	default:
		return "", "", fmt.Errorf("%w: unsupported arch %q", ErrUnsupportedPlatform, targetArch)
	}
	return normOS, normArch, nil
}

func defaultSelfExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && strings.TrimSpace(resolved) != "" {
		return resolved, nil
	}
	return exe, nil
}

func hashRegularFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, ch := range s {
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

func sanitizeVersionSegment(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "dev"
	}
	var b strings.Builder
	for _, r := range trimmed {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_', r == '+':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "dev"
	}
	return out
}

func normalizeHubReleaseTag(hubVersion string) (string, bool) {
	trimmed := strings.TrimSpace(hubVersion)
	if trimmed == "" || strings.EqualFold(trimmed, "dev") || strings.HasPrefix(strings.ToLower(trimmed), "local-") {
		return "", false
	}
	if _, ok := xutil.ParseSemver(trimmed); !ok {
		return "", false
	}
	return "v" + strings.TrimPrefix(strings.TrimPrefix(trimmed, "v"), "V"), true
}
