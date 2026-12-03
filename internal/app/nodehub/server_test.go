package nodehub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

func openTestNodeHub(t *testing.T, allowCIDRs []string) (*Server, *team.Store) {
	t.Helper()
	store, err := team.OpenStore(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.DefaultNodeHubSettings()
	cfg.Enabled = true
	cfg.BindHost = "127.0.0.1"
	cfg.Port = 0
	if len(allowCIDRs) > 0 {
		cfg.AllowedCIDRs = allowCIDRs
	}
	srv, err := NewServer(cfg, store, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeNodeJSON(w, http.StatusOK, map[string]any{"proxied": true, "path": r.URL.Path})
	}))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Bind(); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = srv.Shutdown(context.Background())
	})
	go func() { _ = srv.Serve(ctx) }()
	return srv, store
}

func TestNodeHubCIDRAndBearerAuth(t *testing.T) {
	srv, store := openTestNodeHub(t, nil)

	// Unauthenticated health fails 401.
	resp, err := http.Get(srv.BaseURL() + HealthPath)
	if err != nil {
		t.Fatalf("GET health: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", resp.StatusCode)
	}

	// Strict CIDR handler denies non-matching IP with 403.
	restrictAllow, err := NewCIDRAllowlist([]string{"10.99.0.0/16"})
	if err != nil {
		t.Fatal(err)
	}
	if restrictAllow.AllowRemoteAddr("127.0.0.1:43210") {
		t.Fatal("expected 127.0.0.1 to be rejected by 10.99.0.0/16 allowlist")
	}

	// Pairing rejects node:local and consumes single-use token.
	tok, err := srv.Pairing().Issue(time.Minute, "", "Win Box")
	if err != nil {
		t.Fatal(err)
	}
	badBody, _ := json.Marshal(PairRequest{PairingToken: tok.Token, NodeID: team.LocalNodeID, OS: "windows", Arch: "amd64"})
	pairResp, err := http.Post(srv.BaseURL()+PairPath, "application/json", bytes.NewReader(badBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = pairResp.Body.Close()
	if pairResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting node:local, got %d", pairResp.StatusCode)
	}
	// Token was consumed on attempt; reuse fails 401.
	pairResp2, err := http.Post(srv.BaseURL()+PairPath, "application/json", bytes.NewReader(badBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = pairResp2.Body.Close()
	if pairResp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on reused pairing token, got %d", pairResp2.StatusCode)
	}

	// Valid pairing succeeds and verifies Bearer auth + WS RPC call.
	tok2, err := srv.Pairing().Issue(time.Minute, "win-dev-01", "Win Box")
	if err != nil {
		t.Fatal(err)
	}
	goodBody, _ := json.Marshal(PairRequest{
		PairingToken: tok2.Token,
		NodeID:       "win-dev-01",
		OS:           "windows",
		Arch:         "amd64",
		Hostname:     "WIN01",
		Backends:     []string{"codex"},
	})
	goodResp, err := http.Post(srv.BaseURL()+PairPath, "application/json", bytes.NewReader(goodBody))
	if err != nil {
		t.Fatal(err)
	}
	var paired PairResponse
	_ = json.NewDecoder(goodResp.Body).Decode(&paired)
	_ = goodResp.Body.Close()
	if goodResp.StatusCode != http.StatusOK || paired.NodeSecret == "" {
		t.Fatalf("expected 200 pair with secret, got status=%d resp=%+v", goodResp.StatusCode, paired)
	}

	// Authenticated health returns 200.
	req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+HealthPath, nil)
	req.Header.Set(HeaderNodeID, "win-dev-01")
	req.Header.Set(HeaderAuthorization, "Bearer "+paired.NodeSecret)
	healthResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = healthResp.Body.Close()
	if healthResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 authenticated health, got %d", healthResp.StatusCode)
	}

	// Connect WebSocket, register, verify Call RPC Hub -> Node -> Hub.
	wsURL := "ws" + strings.TrimPrefix(srv.BaseURL(), "http") + WSPath
	headers := http.Header{}
	headers.Set(HeaderNodeID, "win-dev-01")
	headers.Set(HeaderAuthorization, "Bearer "+paired.NodeSecret)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("WS Dial: %v", err)
	}
	defer conn.Close()

	regEnv, _ := NewEnvelope(EnvelopeReq, "reg-1", MethodNodeRegister, "win-dev-01", RegisterPayload{
		OS: "windows", Arch: "amd64", Hostname: "WIN01", AgentVersion: "1.0.0", Backends: []string{"codex"},
	}, nil)
	if err := conn.WriteJSON(regEnv); err != nil {
		t.Fatal(err)
	}
	var regAck Envelope
	if err := conn.ReadJSON(&regAck); err != nil {
		t.Fatal(err)
	}
	if regAck.Error != nil {
		t.Fatalf("unexpected register error: %v", regAck.Error)
	}
	if !srv.Registry().IsOnline("win-dev-01") {
		t.Fatal("expected win-dev-01 online in registry")
	}

	// Mock node responding to Hub Call.
	go func() {
		for {
			var in Envelope
			if err := conn.ReadJSON(&in); err != nil {
				return
			}
			if in.Type == EnvelopeReq && in.Method == MethodNodeDoctor {
				reply, _ := NewEnvelope(EnvelopeResp, in.ID, in.Method, "win-dev-01", map[string]any{"node_id": "win-dev-01", "state_writable": true}, nil)
				_ = conn.WriteJSON(reply)
			}
		}
	}()

	var doctor team.NodeDoctorReport
	callCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Registry().Call(callCtx, "win-dev-01", MethodNodeDoctor, map[string]any{}, &doctor); err != nil {
		t.Fatalf("Registry.Call doctor: %v", err)
	}
	if !doctor.StateWritable || doctor.NodeID != "win-dev-01" {
		t.Fatalf("unexpected doctor response: %+v", doctor)
	}

	// Team proxy HTTP rejects known node when X-Node-Secret is missing (fail-closed),
	// and rejects unknown node.
	for _, nid := range []string{"ghost-node", "win-dev-01"} {
		rec := httptest.NewRecorder()
		proxyReq := httptest.NewRequest(http.MethodPost, TeamAPIPrefix+"report", nil)
		proxyReq.RemoteAddr = "127.0.0.1:9999"
		proxyReq.Header.Set(HeaderNodeID, nid)
		srv.Mux().ServeHTTP(rec, proxyReq)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 from /api/team/v1 proxy for %s without secret, got %d", nid, rec.Code)
		}
	}

	// With valid X-Node-ID + X-Node-Secret, /api/team/v1/ passes auth (hits team_tool_unavailable since nil handler here).
	okRec := httptest.NewRecorder()
	okReq := httptest.NewRequest(http.MethodPost, TeamAPIPrefix+"msg/send", nil)
	okReq.RemoteAddr = "127.0.0.1:9999"
	okReq.Header.Set(HeaderNodeID, "win-dev-01")
	okReq.Header.Set(HeaderNodeSecret, paired.NodeSecret)
	srv.Mux().ServeHTTP(okRec, okReq)
	if okRec.Code == http.StatusUnauthorized {
		t.Fatalf("expected valid node secret to pass proxy auth, got 401")
	}
	_ = store
}
