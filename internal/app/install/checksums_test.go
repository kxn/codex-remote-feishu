package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func fileSHA256Hex(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestEnsureReleaseBinaryVerifiesChecksumsAndRevalidatesCachedSlot(t *testing.T) {
	version := "v2.3.4"
	goos := runtime.GOOS
	goarch := runtime.GOARCH
	assetName := releaseAssetName(version, goos, goarch)
	packageDir := packageDirForVersionLabel("2.3.4", goos, goarch)
	archivePath := filepath.Join(t.TempDir(), assetName)
	writePlatformReleaseArchive(t, archivePath, packageDir, xutil.ExecutableName(goos), "verified-release-binary", goos)
	expectedSum := fileSHA256Hex(t, archivePath)

	checksumsBody := fmt.Sprintf("%s  %s\n", expectedSum, assetName)
	archiveHits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case assetName:
			archiveHits++
			http.ServeFile(w, r, archivePath)
		case "checksums.txt":
			_, _ = w.Write([]byte(checksumsBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	versionsRoot := filepath.Join(t.TempDir(), "releases")
	binPath, err := EnsureReleaseBinary(context.Background(), ReleaseBinaryOptions{
		BaseURL:      server.URL,
		Version:      version,
		VersionsRoot: versionsRoot,
	})
	if err != nil {
		t.Fatalf("EnsureReleaseBinary valid checksum: %v", err)
	}
	if archiveHits != 1 {
		t.Fatalf("archiveHits = %d, want 1", archiveHits)
	}
	markerPath := filepath.Join(versionsRoot, version, archiveChecksumMarkerFile)
	markerRaw, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("ReadFile(.archive.sha256): %v", err)
	}
	if strings.TrimSpace(string(markerRaw)) != expectedSum {
		t.Fatalf("marker = %q, want %q", strings.TrimSpace(string(markerRaw)), expectedSum)
	}

	// Second call with matching marker reuses cached binary without re-downloading.
	if _, err := EnsureReleaseBinary(context.Background(), ReleaseBinaryOptions{
		BaseURL:      server.URL,
		Version:      version,
		VersionsRoot: versionsRoot,
	}); err != nil {
		t.Fatalf("EnsureReleaseBinary cached hit: %v", err)
	}
	if archiveHits != 1 {
		t.Fatalf("expected cache hit without re-download, archiveHits = %d", archiveHits)
	}

	// Tampered marker triggers re-download + verification.
	if err := os.WriteFile(markerPath, []byte(strings.Repeat("0", 64)+"\n"), 0o644); err != nil {
		t.Fatalf("WriteFile tampered marker: %v", err)
	}
	if _, err := EnsureReleaseBinary(context.Background(), ReleaseBinaryOptions{
		BaseURL:      server.URL,
		Version:      version,
		VersionsRoot: versionsRoot,
	}); err != nil {
		t.Fatalf("EnsureReleaseBinary cache invalidation: %v", err)
	}
	if archiveHits != 2 {
		t.Fatalf("expected re-download after marker mismatch, archiveHits = %d", archiveHits)
	}
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("Stat(%s): %v", binPath, err)
	}
}

func TestEnsureReleaseBinaryFailsClosedOnChecksumMismatchOrMissingEntry(t *testing.T) {
	version := "v2.3.5"
	goos := runtime.GOOS
	goarch := runtime.GOARCH
	assetName := releaseAssetName(version, goos, goarch)
	packageDir := packageDirForVersionLabel("2.3.5", goos, goarch)
	archivePath := filepath.Join(t.TempDir(), assetName)
	writePlatformReleaseArchive(t, archivePath, packageDir, xutil.ExecutableName(goos), "release-binary", goos)

	checksumsBody := strings.Repeat("a", 64) + "  " + assetName + "\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case assetName:
			http.ServeFile(w, r, archivePath)
		case "checksums.txt":
			_, _ = w.Write([]byte(checksumsBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	versionsRoot := filepath.Join(t.TempDir(), "releases")
	_, err := EnsureReleaseBinary(context.Background(), ReleaseBinaryOptions{
		BaseURL:      server.URL,
		Version:      version,
		VersionsRoot: versionsRoot,
	})
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}

	checksumsBody = strings.Repeat("b", 64) + "  other-asset.tar.gz\n"
	_, err = EnsureReleaseBinary(context.Background(), ReleaseBinaryOptions{
		BaseURL:      server.URL,
		Version:      version,
		VersionsRoot: versionsRoot,
	})
	if err == nil || !strings.Contains(err.Error(), "missing entry") {
		t.Fatalf("expected missing entry error, got %v", err)
	}
}

func TestResolveReleaseAssetChecksumRequiresChecksumsOnOfficialReleaseURL(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	// Custom BaseURL allows 404 for legacy test/mirror compatibility.
	sum, err := resolveReleaseAssetChecksum(context.Background(), server.Client(), "", server.URL, "v1.0.0", "asset.tar.gz")
	if err != nil || sum != "" {
		t.Fatalf("custom BaseURL 404 = (%q, %v), want (\"\", nil)", sum, err)
	}

	// Default empty BaseURL (official GitHub URL) fails closed on 404.
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Body:       http.NoBody,
				Request:    req,
			}, nil
		}),
	}
	_, err = resolveReleaseAssetChecksum(context.Background(), client, "owner/repo", "", "v1.0.0", "asset.tar.gz")
	if err == nil || !strings.Contains(err.Error(), "checksums.txt not found") {
		t.Fatalf("expected official URL 404 to fail closed, got %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}
