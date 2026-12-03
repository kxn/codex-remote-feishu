package node

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestRedactSecretsAndTailLogs(t *testing.T) {
	raw := `Authorization: Bearer supersecret123456
OPENAI_API_KEY=sk-proj-secretvalue987654
"nodeSecret":"hidden-node-secret-value"
safe line`
	redacted := RedactSecrets(raw)
	for _, leak := range []string{"supersecret123456", "sk-proj-secretvalue987654", "hidden-node-secret-value"} {
		if strings.Contains(redacted, leak) {
			t.Fatalf("leak %q still present in redacted output:\n%s", leak, redacted)
		}
	}
	if !strings.Contains(redacted, "safe line") || !strings.Contains(redacted, "[REDACTED]") {
		t.Fatalf("unexpected redaction result: %s", redacted)
	}

	tmp := t.TempDir()
	cfg := NodeConfig{NodeID: "n-dbg", StateDir: tmp}.Normalized("")
	appendNodeRunLog(cfg.StateDir, "run-1", "starting with Bearer my-secret-token-xyz")
	appendNodeRunLog(cfg.StateDir, "run-1", "done ok")

	lines, err := TailLogs(cfg, team.LogTailRequest{RunID: "run-1", MaxLines: 10})
	if err != nil {
		t.Fatalf("TailLogs: %v", err)
	}
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %#v", lines)
	}
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "my-secret-token-xyz") {
		t.Fatalf("secret leaked in TailLogs: %s", joined)
	}
}

func TestBundleUploadUpgradeGuardAndPortProxyE2E(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmp, store, srv, exch, _ := setupNodeTestHub(t, ctx)
	cfg := registerTestNodeConfig(t, ctx, store, srv, tmp, "node-p4")
	cfg.NodeSecret = "secret-node-p4"

	// Connect live WS agent.
	blockCh := make(chan struct{})
	ag := NewAgent(cfg, "1.0.0-p4")
	ag.SetExecutor(func(runCtx context.Context, _ NodeConfig, req team.RunDispatchRequest, _ *MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		appendNodeRunLog(cfg.StateDir, req.RunID, "sk-run-secret-key-999999")
		select {
		case <-blockCh:
			return &team.RunDispatchResult{RunID: req.RunID, Status: string(team.RunDone)}, nil
		case <-runCtx.Done():
			return &team.RunDispatchResult{RunID: req.RunID, Status: string(team.RunCanceled)}, runCtx.Err()
		}
	})
	ag.SetHarnessUpgrader(func(_ context.Context, backend, ver string) (string, error) {
		return "upgraded " + backend + "@" + ver, nil
	})
	agCtx, agCancel := context.WithCancel(context.Background())
	agDone := make(chan struct{})
	go func() {
		defer close(agDone)
		_ = ag.Run(agCtx)
	}()
	defer func() {
		agCancel()
		<-agDone
	}()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if srv.Registry().IsOnline("node-p4") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !srv.Registry().IsOnline("node-p4") {
		t.Fatal("node-p4 failed to register online")
	}

	// Start a dummy active run so UpgradeHarness blocks with ERR_BACKEND_BUSY.
	_, _, err := ag.RunManager().StartRun(ctx, team.RunDispatchRequest{
		RunID:    "run-busy-1",
		RoleID:   "role-1",
		Backend:  "codex",
		WorkDir:  tmp,
		RoleHome: filepath.Join(tmp, "rh"),
	}, nil)
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	provider := nodehub.NewRemoteNodeProvider("node-p4", srv.Registry(), srv.BaseURL())
	if _, uErr := provider.UpgradeHarness(ctx, &team.HarnessUpgradeRequest{Backend: "codex"}); uErr == nil || !strings.Contains(uErr.Error(), ErrBackendBusy.Error()) {
		t.Fatalf("expected ERR_BACKEND_BUSY while active run exists, got %v", uErr)
	}

	// Complete the active run -> UpgradeHarness now succeeds!
	close(blockCh)
	time.Sleep(80 * time.Millisecond)
	upRes, err := provider.UpgradeHarness(ctx, &team.HarnessUpgradeRequest{Backend: "codex", TargetVersion: "latest"})
	if err != nil || !upRes.Upgraded {
		t.Fatalf("UpgradeHarness after idle failed: res=%#v err=%v", upRes, err)
	}

	// ExportRunBundle -> uploaded to Hub Exchange zip with ZERO NodeSecret inside!
	bundleRef, err := provider.ExportRunBundle(ctx, "run-busy-1")
	if err != nil {
		t.Fatalf("ExportRunBundle: %v", err)
	}
	rc, _, err := exch.Open(ctx, bundleRef.ObjectID)
	if err != nil {
		t.Fatalf("Open uploaded bundle: %v", err)
	}
	zipBytes, _ := io.ReadAll(rc)
	_ = rc.Close()

	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	var sawDoctor, sawLogs bool
	for _, zf := range zr.File {
		r, _ := zf.Open()
		b, _ := io.ReadAll(r)
		_ = r.Close()
		content := string(b)
		if strings.Contains(content, cfg.NodeSecret) || strings.Contains(content, "sk-run-secret-key-999999") {
			t.Fatalf("secret leaked inside zip entry %s:\n%s", zf.Name, content)
		}
		if zf.Name == "doctor.json" {
			sawDoctor = true
		}
		if zf.Name == "logs.txt" {
			sawLogs = true
		}
	}
	if !sawDoctor || !sawLogs {
		t.Fatalf("expected doctor.json and logs.txt in bundle")
	}

	// Test controlled Edge Port Preview Tunnel over /ws/node.
	localPreviewSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Preview-OK", "yes")
		fmt.Fprintf(w, "edge-preview:%s", r.URL.Path)
	}))
	defer localPreviewSrv.Close()
	parsedURL, _ := url.Parse(localPreviewSrv.URL)
	port, _ := strconv.Atoi(parsedURL.Port())

	// Denied when port not allowlisted.
	denyRec := httptest.NewRecorder()
	srv.ProxyNodeHTTP(ctx, "node-p4", port, "/index.html", denyRec, httptest.NewRequest(http.MethodGet, "/index.html", nil))
	if denyRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unallowlisted port, got %d (%s)", denyRec.Code, denyRec.Body.String())
	}

	// Allowed once explicitly whitelisted with TTL.
	ag.PortAllowlist().Allow(port, time.Minute)
	okRec := httptest.NewRecorder()
	srv.ProxyNodeHTTP(ctx, "node-p4", port, "/app/view", okRec, httptest.NewRequest(http.MethodGet, "/app/view", nil))
	if okRec.Code != http.StatusOK || okRec.Header().Get("X-Preview-OK") != "yes" || okRec.Body.String() != "edge-preview:/app/view" {
		t.Fatalf("unexpected proxied response: status=%d hdr=%v body=%q", okRec.Code, okRec.Header(), okRec.Body.String())
	}
}
