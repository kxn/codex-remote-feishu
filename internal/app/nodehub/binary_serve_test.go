package nodehub

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestBinaryDownloadAuthAnd3TierDistribution(t *testing.T) {
	srv, store := openTestNodeHub(t, nil)
	srv.MountDistributionRoutes()

	stateDir := t.TempDir()
	selfContent := []byte("self-executable-binary-bytes")
	selfSum := sha256.Sum256(selfContent)
	selfSHA := hex.EncodeToString(selfSum[:])
	selfExe := filepath.Join(t.TempDir(), "codex-remote-self")
	if err := os.WriteFile(selfExe, selfContent, 0o755); err != nil {
		t.Fatal(err)
	}

	// Prepare Tier 3 release fixture server for cross-OS (windows/amd64 or darwin/arm64).
	crossOS := "windows"
	crossArch := "amd64"
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		crossOS = "linux"
		crossArch = "arm64"
	}
	crossPayload := []byte("tier3-cross-os-binary")
	crossBinSum := sha256.Sum256(crossPayload)
	crossBinSHA := hex.EncodeToString(crossBinSum[:])

	var tarBuf bytes.Buffer
	var archiveBytes []byte
	var assetName string
	if crossOS == "linux" {
		gzw := gzip.NewWriter(&tarBuf)
		tw := tar.NewWriter(gzw)
		_ = tw.WriteHeader(&tar.Header{
			Name: "codex-remote-feishu_2.3.4_linux_arm64/codex-remote",
			Mode: 0o755,
			Size: int64(len(crossPayload)),
		})
		_, _ = tw.Write(crossPayload)
		_ = tw.Close()
		_ = gzw.Close()
		archiveBytes = tarBuf.Bytes()
		assetName = "codex-remote-feishu_2.3.4_linux_arm64.tar.gz"
	} else {
		// Create minimal zip for windows/amd64.
		archiveBytes, assetName = buildTestZipAsset(t, "codex-remote-feishu_2.3.4_windows_amd64/codex-remote.exe", crossPayload)
	}
	archiveSum := sha256.Sum256(archiveBytes)
	archiveSHA := hex.EncodeToString(archiveSum[:])

	releaseHits := 0
	releaseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", archiveSHA, assetName)
		case "/" + assetName:
			releaseHits++
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer releaseSrv.Close()

	srv.ConfigureBinaryDistributor(BinaryDistributorConfig{
		StateDir:         stateDir,
		HubVersion:       "v2.3.4",
		ReleaseBaseURL:   releaseSrv.URL,
		HTTPClient:       releaseSrv.Client(),
		SelfExecutableFn: func() (string, error) { return selfExe, nil },
	})

	// 1. Unauthorized fails 401.
	unauthResp, err := http.Get(srv.BaseURL() + BinaryDownloadPrefix + runtime.GOOS + "/" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", unauthResp.StatusCode)
	}

	// 2. Pairing token authorizes Tier 1 without consuming token.
	tok, err := srv.Pairing().Issue(5*time.Minute, "n1", "N1")
	if err != nil {
		t.Fatal(err)
	}
	t1Resp, err := http.Get(srv.BaseURL() + BinaryDownloadPrefix + runtime.GOOS + "/" + runtime.GOARCH + "?token=" + tok.Token)
	if err != nil {
		t.Fatal(err)
	}
	t1Body, _ := io.ReadAll(t1Resp.Body)
	_ = t1Resp.Body.Close()
	if t1Resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 Tier 1 download, got %d (%s)", t1Resp.StatusCode, t1Body)
	}
	if !bytes.Equal(t1Body, selfContent) {
		t.Fatalf("Tier 1 body mismatch: got %q", t1Body)
	}
	if got := t1Resp.Header.Get(HeaderBinarySHA256); got != selfSHA {
		t.Fatalf("Tier 1 X-Binary-SHA256 = %q, want %q", got, selfSHA)
	}
	// Verify pairing token was NOT consumed.
	if _, ok := srv.Onboarding().ValidateToken(tok.Token); !ok {
		t.Fatal("pairing token was consumed by binary download")
	}

	// 3. Invalid platform fails 400.
	badPlatReq, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+BinaryDownloadPrefix+"plan9/mips?token="+tok.Token, nil)
	badPlatResp, err := http.DefaultClient.Do(badPlatReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badPlatResp.Body.Close()
	if badPlatResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 unsupported platform, got %d", badPlatResp.StatusCode)
	}

	// 4. Node credentials authorize Tier 3 fetch -> writes Tier 2 cache -> subsequent hit avoids upstream.
	nodeSecret := "super-secret-node-token"
	if _, err := store.UpsertNode(context.Background(), team.NodeRecord{
		ID:         "node-ota-1",
		OS:         crossOS,
		Arch:       crossArch,
		SecretHash: HashNodeSecret(nodeSecret),
		Status:     team.NodeOnline,
	}); err != nil {
		t.Fatal(err)
	}
	t3Req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+BinaryDownloadPrefix+crossOS+"/"+crossArch, nil)
	t3Req.Header.Set(HeaderNodeID, "node-ota-1")
	t3Req.Header.Set(HeaderNodeSecret, nodeSecret)
	t3Resp, err := http.DefaultClient.Do(t3Req)
	if err != nil {
		t.Fatal(err)
	}
	t3Body, _ := io.ReadAll(t3Resp.Body)
	_ = t3Resp.Body.Close()
	if t3Resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 Tier 3 download, got %d (%s)", t3Resp.StatusCode, t3Body)
	}
	if !bytes.Equal(t3Body, crossPayload) || t3Resp.Header.Get(HeaderBinarySHA256) != crossBinSHA {
		t.Fatalf("Tier 3 payload/sha mismatch: sha=%q want=%q", t3Resp.Header.Get(HeaderBinarySHA256), crossBinSHA)
	}
	if releaseHits != 1 {
		t.Fatalf("expected 1 upstream release download, got %d", releaseHits)
	}

	// Verify Tier 2 cache file and .sha256 sidecar exist, and second request uses Tier 2 cache.
	binPath, shaPath, err := srv.BinaryDistributor().CachePath(crossOS, crossArch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("expected cached binary at %s: %v", binPath, err)
	}
	if _, err := os.Stat(shaPath); err != nil {
		t.Fatalf("expected checksum sidecar at %s: %v", shaPath, err)
	}

	t2Req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+BinaryDownloadPrefix+crossOS+"/"+crossArch, nil)
	t2Req.Header.Set(HeaderNodeID, "node-ota-1")
	t2Req.Header.Set(HeaderAuthorization, "Bearer "+nodeSecret)
	t2Resp, err := http.DefaultClient.Do(t2Req)
	if err != nil {
		t.Fatal(err)
	}
	_ = t2Resp.Body.Close()
	if t2Resp.StatusCode != http.StatusOK || releaseHits != 1 {
		t.Fatalf("expected Tier 2 cache hit (status=%d releaseHits=%d)", t2Resp.StatusCode, releaseHits)
	}

	// 5. Dev/unreleased build missing cross-OS cache returns 404 with clear message.
	srv.ConfigureBinaryDistributor(BinaryDistributorConfig{
		StateDir:         stateDir,
		HubVersion:       "dev",
		SelfExecutableFn: func() (string, error) { return selfExe, nil },
	})
	devReq, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+BinaryDownloadPrefix+crossOS+"/"+crossArch+"?token="+tok.Token, nil)
	devResp, err := http.DefaultClient.Do(devReq)
	if err != nil {
		t.Fatal(err)
	}
	devBody, _ := io.ReadAll(devResp.Body)
	_ = devResp.Body.Close()
	if devResp.StatusCode != http.StatusNotFound || !strings.Contains(string(devBody), "cross_os_binary_unavailable") {
		t.Fatalf("expected 404 cross_os_binary_unavailable for dev build, got %d (%s)", devResp.StatusCode, devBody)
	}
}

func buildTestZipAsset(t *testing.T, entryPath string, content []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create(entryPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), "codex-remote-feishu_2.3.4_windows_amd64.zip"
}
