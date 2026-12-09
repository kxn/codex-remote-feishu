package nodehub

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBootstrapEndpointsRequireValidTokenAndRenderScripts(t *testing.T) {
	srv, _ := openTestNodeHub(t, nil)
	srv.MountDistributionRoutes()

	// Missing token -> 401.
	for _, p := range []string{BootstrapShellPath, BootstrapPS1Path} {
		resp, err := http.Get(srv.BaseURL() + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 without token on %s, got %d", p, resp.StatusCode)
		}
	}

	sess, err := srv.Onboarding().CreateSession(CreateOnboardingSessionOptions{
		TargetOS:    "linux",
		HintNodeID:  "node-linux-1",
		DisplayName: "Linux Box",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Shell script checks.
	shResp, err := http.Get(srv.BaseURL() + BootstrapShellPath + "?token=" + sess.Token)
	if err != nil {
		t.Fatal(err)
	}
	shBytes, _ := io.ReadAll(shResp.Body)
	_ = shResp.Body.Close()
	if shResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 bootstrap.sh, got %d", shResp.StatusCode)
	}
	shScript := string(shBytes)
	for _, want := range []string{
		"#!/bin/sh",
		"uname -s",
		"uname -m",
		"/api/node/v1/binary/",
		"x-binary-sha256",
		"node pair",
		"node install",
		"command -v codex-remote",
		"node-linux-1",
		sess.Token,
	} {
		if !strings.Contains(shScript, want) {
			t.Fatalf("bootstrap.sh missing %q", want)
		}
	}

	// Validate POSIX sh syntax if /bin/sh exists.
	if _, lookErr := exec.LookPath("sh"); lookErr == nil {
		shPath := filepath.Join(t.TempDir(), "bootstrap.sh")
		if err := os.WriteFile(shPath, shBytes, 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("sh", "-n", shPath).CombinedOutput(); err != nil {
			t.Fatalf("sh -n bootstrap.sh failed: %v\n%s", err, out)
		}
	}

	// PowerShell script checks.
	psResp, err := http.Get(srv.BaseURL() + BootstrapPS1Path + "?token=" + sess.Token)
	if err != nil {
		t.Fatal(err)
	}
	psBytes, _ := io.ReadAll(psResp.Body)
	_ = psResp.Body.Close()
	if psResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 bootstrap.ps1, got %d", psResp.StatusCode)
	}
	psScript := string(psBytes)
	for _, want := range []string{
		"/api/node/v1/binary/windows/",
		"Get-FileHash",
		"X-Binary-SHA256",
		"LOCALAPPDATA",
		"codex-remote.exe",
		"node",
		"'pair'",
		"'install'",
		"node-linux-1",
		sess.Token,
	} {
		if !strings.Contains(psScript, want) {
			t.Fatalf("bootstrap.ps1 missing %q", want)
		}
	}

	// Control characters are rejected.
	if _, err := RenderBootstrapShell("http://127.0.0.1:9580", "pair_123\nrm -rf /", "", "", false); err == nil {
		t.Fatal("expected control chars rejected in RenderBootstrapShell")
	}
	if _, err := RenderBootstrapPS1("http://127.0.0.1:9580", "pair_123", "bad\r\nid", "", false); err == nil {
		t.Fatal("expected control chars rejected in RenderBootstrapPS1")
	}
}

func TestBootstrapShellExecutionVerifiesSHA256AndFailsClosed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh execution test skipped on windows")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl unavailable in test environment")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		if _, err2 := exec.LookPath("shasum"); err2 != nil {
			t.Skip("sha256sum/shasum unavailable in test environment")
		}
	}

	logFile := filepath.Join(t.TempDir(), "invocations.log")
	fakeBin := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %s\n", shSingleQuote(logFile))
	sum := sha256.Sum256([]byte(fakeBin))
	goodSHA := hex.EncodeToString(sum[:])

	var serveTampered atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, BinaryDownloadPrefix) {
			sha := goodSHA
			if serveTampered.Load() {
				sha = strings.Repeat("0", 64)
			}
			w.Header().Set(HeaderBinarySHA256, sha)
			_, _ = w.Write([]byte(fakeBin))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	script, err := RenderBootstrapShell(srv.URL, "pair_testtoken", "node-test-1", "Test Node", false)
	if err != nil {
		t.Fatal(err)
	}
	installDir := filepath.Join(t.TempDir(), "bin")
	scriptPath := filepath.Join(t.TempDir(), "bootstrap.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. Valid checksum -> downloads, installs, runs pair & install.
	cmd := exec.Command("sh", scriptPath, "--install-dir", installDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bootstrap.sh valid run failed: %v\n%s", err, out)
	}
	installedLog, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read invocations.log: %v", err)
	}
	logText := string(installedLog)
	if !strings.Contains(logText, "node pair --hub "+srv.URL+" --token pair_testtoken --node-id node-test-1 --name Test Node") {
		t.Fatalf("unexpected pair invocation: %s", logText)
	}
	if !strings.Contains(logText, "node install --binary "+filepath.Join(installDir, "codex-remote")) {
		t.Fatalf("unexpected install invocation: %s", logText)
	}

	// 2. Tampered X-Binary-SHA256 -> must fail closed and NOT overwrite target or execute.
	serveTampered.Store(true)
	badInstallDir := filepath.Join(t.TempDir(), "badbin")
	cmdBad := exec.Command("sh", scriptPath, "--install-dir", badInstallDir)
	badOut, badErr := cmdBad.CombinedOutput()
	if badErr == nil {
		t.Fatalf("expected bootstrap.sh to fail on SHA256 mismatch, output:\n%s", badOut)
	}
	if !strings.Contains(string(badOut), "SHA256 mismatch") {
		t.Fatalf("expected SHA256 mismatch error, got:\n%s", badOut)
	}
	if _, statErr := os.Stat(filepath.Join(badInstallDir, "codex-remote")); !os.IsNotExist(statErr) {
		t.Fatalf("tampered binary should never be installed, stat err=%v", statErr)
	}
	_ = time.Second
}
