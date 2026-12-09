package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestAdminNodeHubConfigGetPutAndHotSwap(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	configPath := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "config.json")
	cfg := config.DefaultAppConfig()
	cfg.NodeHub.Enabled = false
	cfg.NodeHub.BindHost = "127.0.0.1"
	cfg.NodeHub.Port = 0
	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		t.Fatal(err)
	}

	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{
		BinaryIdentity: agentproto.BinaryIdentity{Version: "v1.2.3"},
	})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	installStubBackendsForTeamTest(t, app)
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadAppConfigAtPath(configPath)
		},
	})
	if _, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir}); err != nil {
		t.Fatal(err)
	}
	defer app.closeTeamRuntime()

	// Set active serveCtx to simulate App.Run live listener management.
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.nodeHubMu.Lock()
	app.nodeHubServeCtx = runCtx
	app.nodeHubMu.Unlock()
	defer func() {
		if nh := app.activeNodeHub(); nh != nil {
			_ = nh.Shutdown(context.Background())
		}
	}()

	recGet := doAdminTeamRequest(app, http.MethodGet, "/api/admin/node-hub", "")
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/node-hub failed: %d (%s)", recGet.Code, recGet.Body.String())
	}
	var got adminNodeHubConfigResponse
	if err := json.Unmarshal(recGet.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Settings.Enabled {
		t.Fatalf("expected nodeHub disabled initially, got %+v", got)
	}

	// Enable NodeHub via PUT and verify hot bind + publicBaseURL propagation.
	recPut := doAdminTeamRequest(app, http.MethodPut, "/api/admin/node-hub", `{
		"enabled": true,
		"listenAddr": "127.0.0.1:0",
		"publicBaseURL": "https://hub.example.test:9580",
		"allowedCIDRs": ["127.0.0.0/8", "10.0.0.0/8"]
	}`)
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/admin/node-hub enable failed: %d (%s)", recPut.Code, recPut.Body.String())
	}
	var enabledResp adminNodeHubConfigResponse
	if err := json.Unmarshal(recPut.Body.Bytes(), &enabledResp); err != nil {
		t.Fatal(err)
	}
	if !enabledResp.Settings.Enabled || enabledResp.ListenAddr == "" || enabledResp.BaseURL != "https://hub.example.test:9580" {
		t.Fatalf("expected live bound NodeHub with publicBaseURL, got %+v", enabledResp)
	}

	// Re-apply updated allowedCIDRs on live listener without address collision.
	recReapply := doAdminTeamRequest(app, http.MethodPut, "/api/admin/node-hub", `{
		"enabled": true,
		"bindHost": "127.0.0.1",
		"port": 0,
		"publicBaseURL": "",
		"allowedCIDRs": ["127.0.0.0/8"]
	}`)
	if recReapply.Code != http.StatusOK {
		t.Fatalf("PUT /api/admin/node-hub hot-swap failed: %d (%s)", recReapply.Code, recReapply.Body.String())
	}

	// Invalid publicBaseURL returns 400 and does NOT tear down live NodeHub.
	recInvalid := doAdminTeamRequest(app, http.MethodPut, "/api/admin/node-hub", `{
		"enabled": true,
		"publicBaseURL": "ftp://invalid"
	}`)
	if recInvalid.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid publicBaseURL, got %d (%s)", recInvalid.Code, recInvalid.Body.String())
	}
	if app.activeNodeHub() == nil {
		t.Fatal("invalid PUT unexpectedly tore down live NodeHub")
	}

	// Disable via PUT tears down active NodeHub cleanly.
	recDisable := doAdminTeamRequest(app, http.MethodPut, "/api/admin/node-hub", `{"enabled":false}`)
	if recDisable.Code != http.StatusOK {
		t.Fatalf("PUT disable failed: %d (%s)", recDisable.Code, recDisable.Body.String())
	}
	if app.activeNodeHub() != nil {
		t.Fatal("expected active NodeHub torn down after disable")
	}
}

func TestAdminNodeLocalProbeCompatibilityAndRoleValidation(t *testing.T) {
	app, tr := setupAdminNodesTestApp(t, true)
	ctx := context.Background()

	// Replace stubs with subset (only codex + claude, omit agy) to test strict backend gating.
	binDir := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "subset-bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"codex", "claude"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\necho \""+name+" 2.0.0\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	homeDir := evalSymlinkForTest(t, t.TempDir())
	app.mu.Lock()
	app.headlessRuntime.BaseEnv = []string{"HOME=" + homeDir, "PATH=" + binDir}
	app.mu.Unlock()

	recProbe := doAdminTeamRequest(app, http.MethodPost, "/api/admin/nodes/node:local/probe", "")
	if recProbe.Code != http.StatusOK {
		t.Fatalf("POST /api/admin/nodes/node:local/probe failed: %d (%s)", recProbe.Code, recProbe.Body.String())
	}
	var probeResp struct {
		OK   bool             `json:"ok"`
		Node adminNodeSummary `json:"node"`
	}
	if err := json.Unmarshal(recProbe.Body.Bytes(), &probeResp); err != nil {
		t.Fatal(err)
	}
	if !probeResp.OK || len(probeResp.Node.BackendsDetail) != 5 || probeResp.Node.Compatibility != team.NodeCompatibilityCompatible {
		t.Fatalf("unexpected local probe response: %+v", probeResp)
	}

	// Reject creating team role on node:local when requested backend (antigravity) is not installed.
	recMissing := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "MissingAgy",
		"backend": "agy"
	}`)
	if recMissing.Code != http.StatusBadRequest || !strings.Contains(recMissing.Body.String(), "node_backend_not_installed") {
		t.Fatalf("expected 400 node_backend_not_installed, got %d (%s)", recMissing.Code, recMissing.Body.String())
	}

	// Insert incompatible protocol v1 remote node with only opencode installed.
	if _, err := tr.Store.UpsertNode(ctx, team.NodeRecord{
		ID:              "win-node-1",
		DisplayName:     "Windows Dev",
		OS:              "windows",
		Arch:            "amd64",
		AgentVersion:    "v0.9.0",
		ProtocolVersion: 1,
		BackendsJSON:    `["opencode"]`,
		Status:          team.NodeOnline,
	}); err != nil {
		t.Fatal(err)
	}
	recList := doAdminTeamRequest(app, http.MethodGet, "/api/admin/nodes", "")
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/nodes failed: %d (%s)", recList.Code, recList.Body.String())
	}
	var listResp adminNodesListResponse
	_ = json.Unmarshal(recList.Body.Bytes(), &listResp)
	var winNode *adminNodeSummary
	for i := range listResp.Nodes {
		if listResp.Nodes[i].ID == "win-node-1" {
			winNode = &listResp.Nodes[i]
		}
	}
	if winNode == nil || winNode.Compatibility != team.NodeCompatibilityIncompatible {
		t.Fatalf("expected incompatible compatibility on legacy protocol v1 node, got %+v", winNode)
	}

	// Reject incompatible hub_dispatch provider protocol (codex requires openai_responses, prov-chat is openai_chat).
	installStubBackendsForTeamTest(t, app)
	recIncompat := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "BadProto",
		"backend": "codex",
		"modelSource": "hub_dispatch",
		"hubProviderId": "prov-chat"
	}`)
	if recIncompat.Code != http.StatusBadRequest || !strings.Contains(recIncompat.Body.String(), "provider_backend_incompatible") {
		t.Fatalf("expected 400 provider_backend_incompatible, got %d (%s)", recIncompat.Code, recIncompat.Body.String())
	}
}

func TestHandleNodeRestartNoticeTargetsActiveSurfacesOnly(t *testing.T) {
	gw := &teamTestGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{
		BinaryIdentity: agentproto.BinaryIdentity{Version: "v2.0.0"},
	})

	app.mu.Lock()
	// Active P2P surface targeting mac-01.
	app.service.MaterializeSurfaceResumeContract("feishu:gw-1:user:ou_1", "gw-1", "oc_1", "ou_1", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}, "", "")
	s1 := app.service.Surface("feishu:gw-1:user:ou_1")
	s1.ClaimedWorkspaceKey = "node:mac-01|/Users/demo/repo"

	// Active P2P surface targeting node:local (must NOT receive notice for mac-01).
	app.service.MaterializeSurfaceResumeContract("feishu:gw-2:user:ou_2", "gw-2", "oc_2", "ou_2", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}, "", "")
	s2 := app.service.Surface("feishu:gw-2:user:ou_2")
	s2.ClaimedWorkspaceKey = "/tmp/local-repo"
	app.mu.Unlock()

	app.handleNodeRestartNotice("mac-01", "Mac mini", "boot-2", "v1.0.0", "v2.0.0", "fp1", "fp2")

	ops := gw.snapshotOps()
	if len(ops) != 1 {
		t.Fatalf("expected exactly 1 restart notice op, got %d (%+v)", len(ops), ops)
	}
	elementsBytes, _ := json.Marshal(ops[0].CardElements)
	combined := ops[0].Text + "\n" + ops[0].CardTitle + "\n" + ops[0].CardBody + "\n" + string(elementsBytes)
	if !strings.Contains(combined, "v1.0.0 → v2.0.0") {
		t.Fatalf("expected version update notice text, got %+v", ops[0])
	}
}
