package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func newTestNodesOnboardingMux(app *App) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/admin/nodes/onboarding", app.requireAdmin(app.handleAdminNodesOnboardingCreate))
	mux.HandleFunc("GET /api/admin/nodes/onboarding/{id}", app.requireAdmin(app.handleAdminNodesOnboardingGet))
	return mux
}

func doMuxRequest(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAdminNodesOnboardingCreateGetAndTransitions(t *testing.T) {
	appDisabled, _ := setupAdminNodesTestApp(t, false)
	muxDisabled := newTestNodesOnboardingMux(appDisabled)
	recDisabled := doMuxRequest(muxDisabled, http.MethodPost, "/api/admin/nodes/onboarding", `{}`)
	if recDisabled.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when nodeHub disabled, got %d (%s)", recDisabled.Code, recDisabled.Body.String())
	}

	app, tr := setupAdminNodesTestApp(t, true)
	nh := app.activeNodeHub()
	hubCtx, hubCancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		hubCancel()
		_ = nh.Shutdown(context.Background())
	})
	go func() { _ = nh.Serve(hubCtx) }()

	mux := newTestNodesOnboardingMux(app)

	// Invalid targetOS returns 400.
	badOS := doMuxRequest(mux, http.MethodPost, "/api/admin/nodes/onboarding", `{"targetOS":"plan9"}`)
	if badOS.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid targetOS, got %d (%s)", badOS.Code, badOS.Body.String())
	}

	// Windows targetOS returns PowerShell one-liner.
	winRec := doMuxRequest(mux, http.MethodPost, "/api/admin/nodes/onboarding", `{
		"targetOS":"windows",
		"hintNodeId":"win-box-1",
		"displayName":"Windows Box"
	}`)
	if winRec.Code != http.StatusOK {
		t.Fatalf("expected 200 windows onboarding, got %d (%s)", winRec.Code, winRec.Body.String())
	}
	var winView adminNodeOnboardingSession
	if err := json.Unmarshal(winRec.Body.Bytes(), &winView); err != nil {
		t.Fatal(err)
	}
	if winView.ID == "" || winView.TargetOS != "windows" || winView.Status != "waiting" {
		t.Fatalf("unexpected windows session: %+v", winView)
	}
	if !strings.Contains(winView.OneLineCommand, nodehub.BootstrapPS1Path) || !strings.Contains(winView.OneLineCommand, "irm") {
		t.Fatalf("expected PowerShell oneLineCommand, got %q", winView.OneLineCommand)
	}
	if !strings.Contains(winView.ManualPairCommand, "codex-remote node pair") || !strings.Contains(winView.ManualPairCommand, "--node-id win-box-1") {
		t.Fatalf("unexpected manualPairCommand: %q", winView.ManualPairCommand)
	}

	// Linux targetOS returns curl | sh one-liner and non-consuming token works on bootstrap.sh.
	linuxRec := doMuxRequest(mux, http.MethodPost, "/api/admin/nodes/onboarding", `{
		"targetOS":"linux",
		"hintNodeId":"linux-box-1",
		"displayName":"Linux Box"
	}`)
	if linuxRec.Code != http.StatusOK {
		t.Fatalf("expected 200 linux onboarding, got %d (%s)", linuxRec.Code, linuxRec.Body.String())
	}
	var linuxView adminNodeOnboardingSession
	if err := json.Unmarshal(linuxRec.Body.Bytes(), &linuxView); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(linuxView.OneLineCommand, nodehub.BootstrapShellPath) || !strings.Contains(linuxView.OneLineCommand, "curl -fsSL") {
		t.Fatalf("expected curl|sh oneLineCommand, got %q", linuxView.OneLineCommand)
	}
	if !strings.Contains(linuxView.LinuxCommand, nodehub.BootstrapShellPath) || !strings.Contains(linuxView.WindowsCommand, nodehub.BootstrapPS1Path) {
		t.Fatalf("expected both linuxCommand and windowsCommand populated: %+v", linuxView)
	}

	// Poll GET before pairing -> waiting.
	getWaiting := doMuxRequest(mux, http.MethodGet, "/api/admin/nodes/onboarding/"+linuxView.ID, "")
	if getWaiting.Code != http.StatusOK {
		t.Fatalf("GET onboarding failed: %d (%s)", getWaiting.Code, getWaiting.Body.String())
	}
	var polledWaiting adminNodeOnboardingSession
	_ = json.Unmarshal(getWaiting.Body.Bytes(), &polledWaiting)
	if polledWaiting.Status != "waiting" {
		t.Fatalf("expected waiting, got %+v", polledWaiting)
	}

	// Extract token and verify bootstrap.sh works without consuming token.
	sessInternal, ok := nh.Onboarding().GetSession(linuxView.ID)
	if !ok {
		t.Fatal("missing internal onboarding session")
	}
	bsResp, err := http.Get(nh.BaseURL() + nodehub.BootstrapShellPath + "?token=" + sessInternal.Token)
	if err != nil {
		t.Fatal(err)
	}
	_ = bsResp.Body.Close()
	if bsResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 bootstrap.sh, got %d", bsResp.StatusCode)
	}

	// Simulate pair completion -> paired.
	nh.Onboarding().MarkPaired(sessInternal.Token, "linux-box-1", "Linux Box")
	const nodeSecret = "paired-node-secret"
	if _, err := tr.Store.UpsertNode(context.Background(), team.NodeRecord{
		ID:         "linux-box-1",
		OS:         "linux",
		Arch:       "amd64",
		SecretHash: nodehub.HashNodeSecret(nodeSecret),
		Status:     team.NodeOffline,
	}); err != nil {
		t.Fatal(err)
	}

	getPaired := doMuxRequest(mux, http.MethodGet, "/api/admin/nodes/onboarding/"+linuxView.ID, "")
	var polledPaired adminNodeOnboardingSession
	_ = json.Unmarshal(getPaired.Body.Bytes(), &polledPaired)
	if polledPaired.Status != "paired" || polledPaired.PairedNodeID != "linux-box-1" || polledPaired.Node == nil {
		t.Fatalf("expected paired with node summary, got %+v", polledPaired)
	}

	// Connect WebSocket and register -> GET transitions to online_ready!
	wsURL := "ws" + strings.TrimPrefix(nh.BaseURL(), "http") + nodehub.WSPath
	hdr := http.Header{}
	hdr.Set(nodehub.HeaderNodeID, "linux-box-1")
	hdr.Set(nodehub.HeaderAuthorization, "Bearer "+nodeSecret)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("WS dial: %v", err)
	}
	defer conn.Close()
	regEnv, _ := nodehub.NewEnvelope(nodehub.EnvelopeReq, "reg-1", nodehub.MethodNodeRegister, "linux-box-1", nodehub.RegisterPayload{
		OS: "linux", Arch: "amd64", Hostname: "linux-box-1", AgentVersion: "1.0.0",
	}, nil)
	if err := conn.WriteJSON(regEnv); err != nil {
		t.Fatal(err)
	}
	var regAck nodehub.Envelope
	if err := conn.ReadJSON(&regAck); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var polledReady adminNodeOnboardingSession
	for time.Now().Before(deadline) {
		getReady := doMuxRequest(mux, http.MethodGet, "/api/admin/nodes/onboarding/"+linuxView.ID, "")
		_ = json.Unmarshal(getReady.Body.Bytes(), &polledReady)
		if polledReady.Status == "online_ready" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if polledReady.Status != "online_ready" || polledReady.Node == nil || !polledReady.Node.Online {
		t.Fatalf("expected online_ready with online node summary, got %+v", polledReady)
	}

	// Unknown session returns 404.
	notFound := doMuxRequest(mux, http.MethodGet, "/api/admin/nodes/onboarding/missing-id", "")
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown onboarding session, got %d", notFound.Code)
	}
}
