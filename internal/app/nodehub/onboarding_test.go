package nodehub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestOnboardingManagerLifecycleAndNonConsumingToken(t *testing.T) {
	srv, _ := openTestNodeHub(t, nil)
	srv.MountDistributionRoutes()

	selfBin := filepath.Join(t.TempDir(), "codex-remote-bin")
	if err := os.WriteFile(selfBin, []byte("fake-hub-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.ConfigureBinaryDistributor(BinaryDistributorConfig{
		StateDir:         t.TempDir(),
		HubVersion:       "v1.2.3",
		SelfExecutableFn: func() (string, error) { return selfBin, nil },
	})

	sess, err := srv.Onboarding().CreateSession(CreateOnboardingSessionOptions{
		TargetOS:    runtime.GOOS,
		HintNodeID:  "edge-node-01",
		DisplayName: "Edge Node 01",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.SessionID == "" || sess.Token == "" || sess.Status != OnboardingStatusWaiting {
		t.Fatalf("unexpected created session: %+v", sess)
	}
	if diff := sess.ExpiresAt.Sub(sess.CreatedAt); diff < 14*time.Minute || diff > 16*time.Minute {
		t.Fatalf("expected ~15m TTL, got %v", diff)
	}

	// Step 1: fetch bootstrap.sh — must NOT consume token.
	bsResp, err := http.Get(srv.BaseURL() + BootstrapShellPath + "?token=" + sess.Token)
	if err != nil {
		t.Fatalf("GET bootstrap.sh: %v", err)
	}
	_ = bsResp.Body.Close()
	if bsResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 bootstrap.sh, got %d", bsResp.StatusCode)
	}

	// Step 2: fetch binary — must NOT consume token.
	binResp, err := http.Get(srv.BaseURL() + BinaryDownloadPrefix + runtime.GOOS + "/" + runtime.GOARCH + "?token=" + sess.Token)
	if err != nil {
		t.Fatalf("GET binary: %v", err)
	}
	_ = binResp.Body.Close()
	if binResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 binary download, got %d", binResp.StatusCode)
	}

	// Step 3: token is still valid for POST /api/node/v1/pair!
	pairBody, _ := json.Marshal(PairRequest{
		PairingToken: sess.Token,
		NodeID:       "edge-node-01",
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		Hostname:     "edge-host",
		AgentVersion: "v1.2.3",
	})
	pairResp, err := http.Post(srv.BaseURL()+PairPath, "application/json", bytes.NewReader(pairBody))
	if err != nil {
		t.Fatalf("POST pair: %v", err)
	}
	_ = pairResp.Body.Close()
	if pairResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 pair after bootstrap+binary downloads, got %d", pairResp.StatusCode)
	}

	// Verify state transitions: waiting -> paired -> online_ready.
	pairedSess, ok := srv.Onboarding().MarkPaired(sess.Token, "edge-node-01", "Edge Node 01")
	if !ok || pairedSess.Status != OnboardingStatusPaired || pairedSess.NodeID != "edge-node-01" {
		t.Fatalf("expected paired session, got ok=%v sess=%+v", ok, pairedSess)
	}
	gotSess, ok := srv.Onboarding().GetSession(sess.SessionID)
	if !ok || gotSess.Status != OnboardingStatusPaired {
		t.Fatalf("GetSession after MarkPaired: ok=%v sess=%+v", ok, gotSess)
	}

	readySess, ok := srv.Onboarding().MarkOnlineReady("edge-node-01")
	if !ok || readySess.Status != OnboardingStatusOnlineReady {
		t.Fatalf("expected online_ready session, got ok=%v sess=%+v", ok, readySess)
	}
}

func TestOnboardingManagerSessionExpiry(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	pm := NewPairingManager()
	pm.now = func() time.Time { return now }
	om := NewOnboardingManager(pm)
	om.now = func() time.Time { return now }

	sess, err := om.CreateSession(CreateOnboardingSessionOptions{
		TargetOS:   "linux",
		HintNodeID: "expiring-node",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := om.ValidateToken(sess.Token); !ok {
		t.Fatal("expected freshly issued token valid")
	}

	// Advance past 15m TTL.
	now = now.Add(16 * time.Minute)
	if _, ok := om.ValidateToken(sess.Token); ok {
		t.Fatal("expected expired token rejected by ValidateToken")
	}
	got, ok := om.GetSession(sess.SessionID)
	if !ok || got.Status != OnboardingStatusExpired {
		t.Fatalf("expected expired status within retention grace, got ok=%v sess=%+v", ok, got)
	}

	// Verify bootstrap endpoint rejects expired token with 401.
	srv := &Server{
		pairing:   pm,
		allowlist: mustAllowAllCIDR(t),
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, BootstrapShellPath+"?token="+sess.Token, nil)
	srv.HandleBootstrapShell(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired token, got %d", rec.Code)
	}
}

func mustAllowAllCIDR(t *testing.T) *CIDRAllowlist {
	t.Helper()
	al, err := NewCIDRAllowlist([]string{"0.0.0.0/0", "::/0"})
	if err != nil {
		t.Fatal(err)
	}
	return al
}
