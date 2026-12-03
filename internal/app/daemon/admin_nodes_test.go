package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/feishuroomstate"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/surfaceresume"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func setupAdminNodesTestApp(t *testing.T, nodeHubEnabled bool) (*App, *TeamRuntime) {
	t.Helper()
	stateDir := evalSymlinkForTest(t, t.TempDir())
	cfg := config.DefaultAppConfig()
	cfg.NodeHub.Enabled = nodeHubEnabled
	cfg.NodeHub.BindHost = "127.0.0.1"
	cfg.NodeHub.Port = 0
	cfg.ModelProviders = []config.ModelProviderConfig{
		{ID: "prov-keyed", Name: "Keyed Provider", Protocol: "openai", BaseURL: "https://api.example.com/v1", APIKey: "sk-test-123"},
		{ID: "prov-nokey", Name: "Empty Key Provider", Protocol: "openai", BaseURL: "https://api.example.com/v1", APIKey: ""},
	}
	configPath := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "config.json")

	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadedAppConfig{Path: configPath, Config: cfg}, nil
		},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.closeTeamRuntime)
	if nodeHubEnabled {
		if err := app.ConfigureNodeHub(cfg.NodeHub); err != nil {
			t.Fatal(err)
		}
		if err := app.activeNodeHub().Bind(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if nh := app.activeNodeHub(); nh != nil {
				_ = nh.Shutdown(context.Background())
			}
		})
	}
	return app, tr
}

func TestAdminNodesListPairingAndDeleteGuards(t *testing.T) {
	// Disabled NodeHub returns 400 on pairing token.
	appDisabled, _ := setupAdminNodesTestApp(t, false)
	recDisabled := doAdminTeamRequest(appDisabled, http.MethodPost, "/api/admin/nodes/pairing-token", `{}`)
	if recDisabled.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when nodeHub disabled, got %d (%s)", recDisabled.Code, recDisabled.Body.String())
	}

	app, tr := setupAdminNodesTestApp(t, true)
	ctx := context.Background()

	// Pairing token succeeds when enabled.
	recPair := doAdminTeamRequest(app, http.MethodPost, "/api/admin/nodes/pairing-token", `{"hintNodeId":"mac-01"}`)
	if recPair.Code != http.StatusOK {
		t.Fatalf("expected 200 pairing token, got %d (%s)", recPair.Code, recPair.Body.String())
	}
	var pairResp adminNodesPairingTokenResponse
	if err := json.Unmarshal(recPair.Body.Bytes(), &pairResp); err != nil {
		t.Fatal(err)
	}
	if pairResp.Token == "" || !strings.Contains(pairResp.Command, "codex-remote node pair") {
		t.Fatalf("unexpected pairing response: %+v", pairResp)
	}

	// Insert remote node and check list + delete protection.
	if _, err := tr.Store.UpsertNode(ctx, team.NodeRecord{ID: "mac-01", OS: "darwin", Arch: "arm64", Status: team.NodeOffline}); err != nil {
		t.Fatal(err)
	}
	recList := doAdminTeamRequest(app, http.MethodGet, "/api/admin/nodes", "")
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/nodes failed: %d (%s)", recList.Code, recList.Body.String())
	}
	var listResp adminNodesListResponse
	_ = json.Unmarshal(recList.Body.Bytes(), &listResp)
	if !listResp.NodeHubEnabled || len(listResp.Nodes) != 2 {
		t.Fatalf("expected 2 nodes with nodeHubEnabled, got %+v", listResp)
	}

	// Cannot delete node:local.
	if rec := doAdminTeamRequest(app, http.MethodDelete, "/api/admin/nodes/"+team.LocalNodeID, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting node:local, got %d", rec.Code)
	}

	// Bind role to mac-01 -> DELETE returns 409; delete role -> DELETE succeeds 200.
	if _, err := tr.Store.UpsertRole(ctx, team.Role{ID: "mac-eng", Name: "Mac Eng", Backend: "codex", NodeID: "mac-01"}); err != nil {
		t.Fatal(err)
	}
	if rec := doAdminTeamRequest(app, http.MethodDelete, "/api/admin/nodes/mac-01", ""); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 deleting bound node, got %d (%s)", rec.Code, rec.Body.String())
	}
	_ = tr.Store.DeleteRole(ctx, "mac-eng")
	if rec := doAdminTeamRequest(app, http.MethodDelete, "/api/admin/nodes/mac-01", ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting unbound node, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestAdminTeamRoleCutoverConfirmationAndOAuthGuard(t *testing.T) {
	app, _ := setupAdminNodesTestApp(t, true)

	// Seed legacy single-chat resume entry on gw-legacy.
	app.mu.Lock()
	err := app.surfaceResumeRuntime.store.Put(surfaceresume.Entry{
		SurfaceSessionID:   "feishu:gw-legacy:user:ou_1",
		GatewayID:          "gw-legacy",
		ChatID:             "oc_1",
		ResumeWorkspaceKey: "/tmp/old-single-chat",
		ResumeThreadCWD:    "/tmp/old-single-chat",
	})
	app.mu.Unlock()
	if err != nil {
		t.Fatalf("seed surface resume entry: %v", err)
	}

	// 1. First save without confirmResetSingleChat returns 409 confirm_reset_single_chat_required.
	rec409 := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "Dev",
		"backend": "codex",
		"gatewayId": "gw-legacy",
		"directChatEnabled": true
	}`)
	if rec409.Code != http.StatusConflict || !strings.Contains(rec409.Body.String(), "confirm_reset_single_chat_required") {
		t.Fatalf("expected 409 confirm_reset_single_chat_required, got %d (%s)", rec409.Code, rec409.Body.String())
	}

	// 2. Confirm cutover -> 200 OK and single-chat surface mapping is cleared.
	rec200 := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "Dev",
		"backend": "codex",
		"gatewayId": "gw-legacy",
		"directChatEnabled": true,
		"confirmResetSingleChat": true
	}`)
	if rec200.Code != http.StatusOK {
		t.Fatalf("expected 200 after confirmResetSingleChat, got %d (%s)", rec200.Code, rec200.Body.String())
	}
	var saved adminTeamRoleResponse
	_ = json.Unmarshal(rec200.Body.Bytes(), &saved)
	if saved.Role.BindingGeneration != 1 {
		t.Fatalf("expected bindingGeneration 1, got %d", saved.Role.BindingGeneration)
	}
	count, _ := app.inspectSingleChatGatewayState("gw-legacy")
	if count != 0 {
		t.Fatalf("expected legacy single-chat state cleared for gw-legacy, still have count=%d", count)
	}

	// 3. OAuth / non-API-key hub_dispatch guard returns 400 ERR_OAUTH_DISPATCH_FORBIDDEN.
	recAgy := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "Agy",
		"backend": "antigravity",
		"modelSource": "hub_dispatch",
		"hubProviderId": "prov-keyed"
	}`)
	if recAgy.Code != http.StatusBadRequest || !strings.Contains(recAgy.Body.String(), "ERR_OAUTH_DISPATCH_FORBIDDEN") {
		t.Fatalf("expected ERR_OAUTH_DISPATCH_FORBIDDEN for antigravity hub_dispatch, got %d (%s)", recAgy.Code, recAgy.Body.String())
	}

	recNoKey := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "NoKey",
		"backend": "codex",
		"modelSource": "hub_dispatch",
		"hubProviderId": "prov-nokey"
	}`)
	if recNoKey.Code != http.StatusBadRequest || !strings.Contains(recNoKey.Body.String(), "ERR_OAUTH_DISPATCH_FORBIDDEN") {
		t.Fatalf("expected ERR_OAUTH_DISPATCH_FORBIDDEN for empty-key provider, got %d (%s)", recNoKey.Code, recNoKey.Body.String())
	}

	recKeyed := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "Keyed",
		"backend": "codex",
		"modelSource": "hub_dispatch",
		"hubProviderId": "prov-keyed"
	}`)
	if recKeyed.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid API-key hub_dispatch provider, got %d (%s)", recKeyed.Code, recKeyed.Body.String())
	}
}

func TestResetSingleChatGatewayStatePurgesRoomsImportsAndAttention(t *testing.T) {
	app, _ := setupAdminNodesTestApp(t, false)
	stateDir := evalSymlinkForTest(t, t.TempDir())
	roomStore := feishuroomstate.NewStore(feishuroomstate.StatePath(stateDir))
	if err := roomStore.Put(state.FeishuRoomStateRecord{
		RoomID:           "feishu:chat:oc_target",
		ChatID:           "oc_target",
		PrimaryGatewayID: "gw-target",
		WorkspaceKey:     "/tmp/ws-keep",
	}); err != nil {
		t.Fatal(err)
	}
	if err := roomStore.Put(state.FeishuRoomStateRecord{
		RoomID:           "feishu:chat:oc_other",
		ChatID:           "oc_other",
		PrimaryGatewayID: "gw-other",
	}); err != nil {
		t.Fatal(err)
	}

	canceledImport := false
	app.mu.Lock()
	app.feishuRoomState.store = roomStore
	app.gitWorkspaceImports["feishu:gw-target:chat:oc_target::pick-1"] = &cancellablePickerRuntime{
		cancel: func() { canceledImport = true },
	}
	app.gitWorkspaceImports["feishu:gw-other:chat:oc_other::pick-2"] = &cancellablePickerRuntime{
		cancel: func() {},
	}
	app.feishuRuntime.attentionRequests["feishu:gw-target:chat:oc_target::req-1"] = time.Now()
	app.feishuRuntime.attentionRequests["feishu:gw-other:chat:oc_other::req-2"] = time.Now()
	app.mu.Unlock()

	if err := app.resetSingleChatGatewayState("gw-target"); err != nil {
		t.Fatalf("resetSingleChatGatewayState: %v", err)
	}

	entries := roomStore.Entries()
	var keptTargetRoom, keptOtherRoom bool
	for _, rec := range entries {
		switch rec.RoomID {
		case "feishu:chat:oc_target":
			keptTargetRoom = true
			if rec.PrimaryGatewayID != "" || rec.WorkspaceKey != "/tmp/ws-keep" {
				t.Fatalf("expected gw-target primary cleared while preserving WorkspaceKey, got %+v", rec)
			}
		case "feishu:chat:oc_other":
			keptOtherRoom = true
			if rec.PrimaryGatewayID != "gw-other" {
				t.Fatalf("expected gw-other untouched, got %+v", rec)
			}
		}
	}
	if !keptTargetRoom || !keptOtherRoom {
		t.Fatalf("expected both rooms preserved, entries=%+v", entries)
	}
	if !canceledImport {
		t.Fatal("expected in-flight gitWorkspaceImports for gw-target to be canceled")
	}
	app.mu.Lock()
	_, hasTargetImport := app.gitWorkspaceImports["feishu:gw-target:chat:oc_target::pick-1"]
	_, hasOtherImport := app.gitWorkspaceImports["feishu:gw-other:chat:oc_other::pick-2"]
	_, hasTargetAttn := app.feishuRuntime.attentionRequests["feishu:gw-target:chat:oc_target::req-1"]
	_, hasOtherAttn := app.feishuRuntime.attentionRequests["feishu:gw-other:chat:oc_other::req-2"]
	app.mu.Unlock()
	if hasTargetImport || hasTargetAttn {
		t.Fatalf("expected gw-target runtime import & attention removed (import=%v attn=%v)", hasTargetImport, hasTargetAttn)
	}
	if !hasOtherImport || !hasOtherAttn {
		t.Fatalf("expected gw-other runtime import & attention preserved (import=%v attn=%v)", hasOtherImport, hasOtherAttn)
	}
}
