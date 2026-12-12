package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func newTestNodeOTAMux(app *App) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/admin/nodes/{id}/self-upgrade", app.requireAdmin(app.handleAdminNodeSelfUpgrade))
	return mux
}

func TestAdminNodeSelfUpgradeValidationBusyAndForceSuccess(t *testing.T) {
	app, tr := setupAdminNodesTestApp(t, true)
	app.serverIdentity.Version = "v1.4.0"
	nh := app.activeNodeHub()

	selfBin := filepath.Join(t.TempDir(), "codex-remote-hub")
	selfBytes := []byte("hub-self-binary-v1.4.0")
	if err := os.WriteFile(selfBin, selfBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(selfBytes)
	wantSHA := hex.EncodeToString(sum[:])
	nh.ConfigureBinaryDistributor(nodehub.BinaryDistributorConfig{
		StateDir:         t.TempDir(),
		HubVersion:       "v1.4.0",
		SelfExecutableFn: func() (string, error) { return selfBin, nil },
	})

	hubCtx, hubCancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		hubCancel()
		_ = nh.Shutdown(context.Background())
	})
	go func() { _ = nh.Serve(hubCtx) }()

	mux := newTestNodeOTAMux(app)

	// 1. Rejects node:local.
	localRec := doMuxRequest(mux, http.MethodPost, "/api/admin/nodes/"+team.LocalNodeID+"/self-upgrade", `{}`)
	if localRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for node:local self-upgrade, got %d (%s)", localRec.Code, localRec.Body.String())
	}

	// 2. Missing node returns 404.
	missingRec := doMuxRequest(mux, http.MethodPost, "/api/admin/nodes/unknown-node/self-upgrade", `{}`)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown node, got %d (%s)", missingRec.Code, missingRec.Body.String())
	}

	// 3. Offline node returns 503.
	nodeSecret := "ota-node-secret"
	if _, err := tr.Store.UpsertNode(context.Background(), team.NodeRecord{
		ID:         "ota-node-1",
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		SecretHash: nodehub.HashNodeSecret(nodeSecret),
		Status:     team.NodeOffline,
	}); err != nil {
		t.Fatal(err)
	}
	offlineRec := doMuxRequest(mux, http.MethodPost, "/api/admin/nodes/ota-node-1/self-upgrade", `{}`)
	if offlineRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for offline node, got %d (%s)", offlineRec.Code, offlineRec.Body.String())
	}
	if !strings.Contains(offlineRec.Body.String(), "manualCommand") {
		t.Fatalf("expected offline self-upgrade response to include manualCommand details, got %s", offlineRec.Body.String())
	}

	// 4. Connect WS node and verify busy -> 409 and force -> 200.
	wsURL := "ws" + strings.TrimPrefix(nh.BaseURL(), "http") + nodehub.WSPath
	hdr := http.Header{}
	hdr.Set(nodehub.HeaderNodeID, "ota-node-1")
	hdr.Set(nodehub.HeaderAuthorization, "Bearer "+nodeSecret)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("WS dial: %v", err)
	}
	defer conn.Close()

	regEnv, _ := nodehub.NewEnvelope(nodehub.EnvelopeReq, "reg-1", nodehub.MethodNodeRegister, "ota-node-1", nodehub.RegisterPayload{
		OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: "ota-host", AgentVersion: "v1.3.0",
	}, nil)
	if err := conn.WriteJSON(regEnv); err != nil {
		t.Fatal(err)
	}
	var regAck nodehub.Envelope
	if err := conn.ReadJSON(&regAck); err != nil {
		t.Fatal(err)
	}

	reqCh := make(chan nodehub.NodeSelfUpgradeRequest, 4)
	go func() {
		for {
			var in nodehub.Envelope
			if rErr := conn.ReadJSON(&in); rErr != nil {
				return
			}
			if in.Type == nodehub.EnvelopeReq && in.Method == nodehub.MethodNodeSelfUpgrade {
				var req nodehub.NodeSelfUpgradeRequest
				_ = json.Unmarshal(in.Payload, &req)
				reqCh <- req
				if !req.Force {
					reply, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, in.ID, in.Method, "ota-node-1", nil, &nodehub.RPCError{
						Code:    "node_busy",
						Message: "node_busy: 1 active run(s) and 2 active session(s)",
					})
					_ = conn.WriteJSON(reply)
					continue
				}
				reply, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, in.ID, in.Method, "ota-node-1", nodehub.NodeSelfUpgradeResponse{
					Accepted:      true,
					TargetVersion: req.TargetVersion,
					Message:       "upgrade staged",
				}, nil)
				_ = conn.WriteJSON(reply)
			}
		}
	}()

	busyRec := doMuxRequest(mux, http.MethodPost, "/api/admin/nodes/ota-node-1/self-upgrade", `{}`)
	if busyRec.Code != http.StatusConflict || !strings.Contains(busyRec.Body.String(), "node_busy") {
		t.Fatalf("expected 409 node_busy, got %d (%s)", busyRec.Code, busyRec.Body.String())
	}
	var busyErr struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(busyRec.Body.Bytes(), &busyErr); err != nil {
		t.Fatal(err)
	}
	if busyErr.Error.Code != "node_busy" || busyErr.Error.Details["activeRuns"] != float64(1) || busyErr.Error.Details["activeSessions"] != float64(2) {
		t.Fatalf("expected structured busy details, got %+v", busyErr)
	}

	okRec := doMuxRequest(mux, http.MethodPost, "/api/admin/nodes/ota-node-1/self-upgrade", `{"force":true}`)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on forced self-upgrade, got %d (%s)", okRec.Code, okRec.Body.String())
	}
	var resp adminNodeSelfUpgradeResponse
	if err := json.Unmarshal(okRec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Accepted || resp.TargetVersion != "v1.4.0" || resp.Message != "upgrade staged" {
		t.Fatalf("unexpected NodeSelfUpgradeResponse: %+v", resp)
	}

	// Verify received RPC request fields.
	var lastReq nodehub.NodeSelfUpgradeRequest
	select {
	case lastReq = <-reqCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for first request")
	}
	select {
	case lastReq = <-reqCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for forced request")
	}
	if !lastReq.Force || lastReq.TargetVersion != "v1.4.0" || lastReq.SHA256 != wantSHA {
		t.Fatalf("unexpected RPC request payload: %+v (want sha=%s)", lastReq, wantSHA)
	}
	wantPrefix := nh.BaseURL() + nodehub.BinaryDownloadPrefix + runtime.GOOS + "/" + runtime.GOARCH
	if lastReq.DownloadURL != wantPrefix {
		t.Fatalf("DownloadURL = %q, want %q", lastReq.DownloadURL, wantPrefix)
	}

	// 5. Dev/unreleased cross-OS node without cached binary returns 404.
	crossOS := "windows"
	if runtime.GOOS == "windows" {
		crossOS = "linux"
	}
	app.serverIdentity.Version = "dev"
	nh.ConfigureBinaryDistributor(nodehub.BinaryDistributorConfig{
		StateDir:         t.TempDir(),
		HubVersion:       "dev",
		SelfExecutableFn: func() (string, error) { return selfBin, nil },
	})
	if _, err := tr.Store.UpsertNode(context.Background(), team.NodeRecord{
		ID:         "ota-cross-dev",
		OS:         crossOS,
		Arch:       "amd64",
		SecretHash: nodehub.HashNodeSecret(nodeSecret),
		Status:     team.NodeOnline,
	}); err != nil {
		t.Fatal(err)
	}
	crossConn, _, err := websocket.DefaultDialer.Dial(wsURL, func() http.Header {
		h := http.Header{}
		h.Set(nodehub.HeaderNodeID, "ota-cross-dev")
		h.Set(nodehub.HeaderAuthorization, "Bearer "+nodeSecret)
		return h
	}())
	if err != nil {
		t.Fatal(err)
	}
	defer crossConn.Close()
	regCross, _ := nodehub.NewEnvelope(nodehub.EnvelopeReq, "reg-cross", nodehub.MethodNodeRegister, "ota-cross-dev", nodehub.RegisterPayload{
		OS: crossOS, Arch: "amd64", Hostname: "cross-host", AgentVersion: "dev",
	}, nil)
	_ = crossConn.WriteJSON(regCross)
	var regCrossAck nodehub.Envelope
	_ = crossConn.ReadJSON(&regCrossAck)

	crossRec := doMuxRequest(mux, http.MethodPost, "/api/admin/nodes/ota-cross-dev/self-upgrade", `{}`)
	if crossRec.Code != http.StatusNotFound || !strings.Contains(crossRec.Body.String(), "cross_os_binary_unavailable") {
		t.Fatalf("expected 404 cross_os_binary_unavailable, got %d (%s)", crossRec.Code, crossRec.Body.String())
	}

	// 6. Legacy Protocol v1 node returning UNKNOWN_METHOD yields HTTP 200 requiresManual=true + one-line command,
	//    and DaemonCommandNodeSelfUpgrade renders Feishu cards for busy/accepted/manual outcomes.
	if _, err := tr.Store.UpsertNode(context.Background(), team.NodeRecord{
		ID:              "ota-legacy-v1",
		DisplayName:     "Legacy V1",
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		ProtocolVersion: 1,
		SecretHash:      nodehub.HashNodeSecret(nodeSecret),
		Status:          team.NodeOnline,
	}); err != nil {
		t.Fatal(err)
	}
	legacyConn, _, err := websocket.DefaultDialer.Dial(wsURL, func() http.Header {
		h := http.Header{}
		h.Set(nodehub.HeaderNodeID, "ota-legacy-v1")
		h.Set(nodehub.HeaderAuthorization, "Bearer "+nodeSecret)
		return h
	}())
	if err != nil {
		t.Fatal(err)
	}
	defer legacyConn.Close()
	regLegacy, _ := nodehub.NewEnvelope(nodehub.EnvelopeReq, "reg-legacy", nodehub.MethodNodeRegister, "ota-legacy-v1", nodehub.RegisterPayload{
		OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: "legacy-host", AgentVersion: "dev", ProtocolVersion: 1,
	}, nil)
	_ = legacyConn.WriteJSON(regLegacy)
	var regLegacyAck nodehub.Envelope
	_ = legacyConn.ReadJSON(&regLegacyAck)
	go func() {
		for {
			var in nodehub.Envelope
			if rErr := legacyConn.ReadJSON(&in); rErr != nil {
				return
			}
			if in.Type == nodehub.EnvelopeReq && in.Method == nodehub.MethodNodeSelfUpgrade {
				reply, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, in.ID, in.Method, "ota-legacy-v1", nil, &nodehub.RPCError{
					Code:    "UNKNOWN_METHOD",
					Message: "unknown method node.self_upgrade",
				})
				_ = legacyConn.WriteJSON(reply)
			}
		}
	}()

	legacyRec := doMuxRequest(mux, http.MethodPost, "/api/admin/nodes/ota-legacy-v1/self-upgrade", `{}`)
	if legacyRec.Code != http.StatusOK {
		t.Fatalf("expected 200 requiresManual for legacy v1, got %d (%s)", legacyRec.Code, legacyRec.Body.String())
	}
	var legacyResp adminNodeSelfUpgradeResponse
	if err := json.Unmarshal(legacyRec.Body.Bytes(), &legacyResp); err != nil {
		t.Fatal(err)
	}
	if legacyResp.Accepted || !legacyResp.RequiresManual || !strings.Contains(legacyResp.ManualCommand, "curl ") {
		t.Fatalf("expected requiresManual=true with curl command, got %+v", legacyResp)
	}

	// Daemon command for Feishu: legacy -> manual command card; busy -> force button; force=true -> accepted notice.
	app.mu.Lock()
	legacyEvs := app.handleNodeSelfUpgradeDaemonCommandLocked(control.DaemonCommand{
		Kind:             control.DaemonCommandNodeSelfUpgrade,
		GatewayID:        "gw-1",
		SurfaceSessionID: "feishu:gw-1:user:ou_1",
		NodeID:           "ota-legacy-v1",
	})
	busyEvs := app.handleNodeSelfUpgradeDaemonCommandLocked(control.DaemonCommand{
		Kind:             control.DaemonCommandNodeSelfUpgrade,
		GatewayID:        "gw-1",
		SurfaceSessionID: "feishu:gw-1:user:ou_1",
		NodeID:           "ota-node-1",
	})
	forceEvs := app.handleNodeSelfUpgradeDaemonCommandLocked(control.DaemonCommand{
		Kind:             control.DaemonCommandNodeSelfUpgrade,
		GatewayID:        "gw-1",
		SurfaceSessionID: "feishu:gw-1:user:ou_1",
		NodeID:           "ota-node-1",
		Force:            true,
	})
	app.mu.Unlock()
	if len(legacyEvs) != 1 || legacyEvs[0].Notice == nil || legacyEvs[0].Notice.Code != "node_self_upgrade_manual_required" || !strings.Contains(legacyEvs[0].Notice.Text, "curl ") {
		t.Fatalf("expected manual upgrade notice for legacy node, got %+v", legacyEvs)
	}
	if len(busyEvs) != 1 || busyEvs[0].Notice == nil || busyEvs[0].Notice.Code != "node_self_upgrade_busy" || len(busyEvs[0].Notice.ActionButtons) != 1 || busyEvs[0].Notice.ActionButtons[0].CommandText != "/node upgrade ota-node-1 --force" {
		t.Fatalf("expected busy notice with --force button, got %+v", busyEvs)
	}
	if len(forceEvs) != 1 || forceEvs[0].Notice == nil || forceEvs[0].Notice.Code != "node_self_upgrade_accepted" {
		t.Fatalf("expected accepted notice on force upgrade, got %+v", forceEvs)
	}
}

func TestLocalNodeBuildFingerprintMatchesEdgeBinaryIdentity(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "codex-remote")
	if err := os.WriteFile(binPath, []byte("identical-hub-edge-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	edgeID, err := relayruntime.BinaryIdentityForPathWithBranch(binPath, "dev", "")
	if err != nil {
		t.Fatalf("BinaryIdentityForPathWithBranch: %v", err)
	}
	if !strings.HasPrefix(edgeID.BuildFingerprint, "sha256:") {
		t.Fatalf("expected sha256: prefix, got %q", edgeID.BuildFingerprint)
	}

	app := &App{
		serverIdentity: agentproto.ServerIdentity{
			BinaryIdentity: agentproto.BinaryIdentity{Version: "dev"},
		},
		headlessRuntime: HeadlessRuntimeConfig{BinaryPath: binPath},
	}
	hubFP := app.localNodeBuildFingerprint()
	if hubFP != edgeID.BuildFingerprint {
		t.Fatalf("hubFP = %q, want edgeFP %q", hubFP, edgeID.BuildFingerprint)
	}

	compat, reason := nodeCompatibilityView(team.NodeRecord{
		ID:               "linux-edge",
		OS:               runtime.GOOS,
		Arch:             runtime.GOARCH,
		ProtocolVersion:  nodehub.ProtocolVersion,
		AgentVersion:     "dev",
		BuildFingerprint: edgeID.BuildFingerprint,
	}, "dev", hubFP)
	if compat != team.NodeCompatibilityCompatible {
		t.Fatalf("compat = %q (%q), want compatible", compat, reason)
	}
}

func TestNodeCatalogMatchesHubCompatibility(t *testing.T) {
	for _, tt := range []struct {
		name                       string
		protocol                   int
		version, arch, fingerprint string
		want                       team.NodeCompatibilityStatus
	}{
		{"below minimum", 1, "v2.1.0", runtime.GOARCH, "fp", team.NodeCompatibilityIncompatible},
		{"future protocol", nodehub.ProtocolVersion + 1, "v2.1.0", runtime.GOARCH, "fp", team.NodeCompatibilityUpdateRecommended},
		{"optional version prefix", nodehub.ProtocolVersion, "2.1.0", runtime.GOARCH, "fp", team.NodeCompatibilityCompatible},
		{"different platform", nodehub.ProtocolVersion, "v2.1.0", "other", "other-fp", team.NodeCompatibilityCompatible},
		{"same platform", nodehub.ProtocolVersion, "v2.1.0", runtime.GOARCH, "other-fp", team.NodeCompatibilityUpdateRecommended},
	} {
		t.Run(tt.name, func(t *testing.T) {
			record := team.NodeRecord{ID: "edge", OS: runtime.GOOS, Arch: tt.arch, ProtocolVersion: tt.protocol, AgentVersion: tt.version, BuildFingerprint: tt.fingerprint}
			hub := nodehub.ComputeNodeCompatibility("v2.1.0", "fp", record)
			option := (&App{}).remoteNodeOptionInfoFromRecord(record, nil, "v2.1.0", "fp")
			if hub.Status != tt.want || option.CompatibilityStatus != string(tt.want) || (option.CompatibilityReason == "") != (tt.want == team.NodeCompatibilityCompatible) {
				t.Errorf("want %s, Hub %s, catalog %s (%s)", tt.want, hub.Status, option.CompatibilityStatus, option.CompatibilityReason)
			}
		})
	}
}
