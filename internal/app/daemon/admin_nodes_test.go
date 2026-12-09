package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/botcapabilitysettings"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/feishuroomstate"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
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
		{ID: "prov-keyed", Name: "Keyed Provider", Protocol: config.ModelProviderProtocolOpenAIResponses, BaseURL: "https://api.example.com/v1", APIKey: "sk-test-123"},
		{ID: "prov-chat", Name: "Chat Provider", Protocol: config.ModelProviderProtocolOpenAIChat, BaseURL: "https://api.example.com/v1", APIKey: "sk-chat-123"},
		{ID: "prov-nokey", Name: "Empty Key Provider", Protocol: config.ModelProviderProtocolOpenAIResponses, BaseURL: "https://api.example.com/v1", APIKey: ""},
	}
	configPath := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "config.json")

	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	installStubBackendsForTeamTest(t, app)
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

func TestEnableTeamRuntimeReconcilesPreexistingBoundRoleLegacySingleChatState(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	ctx := context.Background()

	// Pre-seed team.db with an already-bound team role (simulating a role bound before cutover cleanup existed).
	teamStore, err := team.OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if _, err := teamStore.UpsertRole(ctx, team.Role{
		ID:                "role-dev",
		Name:              "Android端与设计",
		Backend:           "claude",
		GatewayID:         "gw-role-legacy",
		DirectChatEnabled: true,
	}); err != nil {
		_ = teamStore.Close()
		t.Fatalf("UpsertRole: %v", err)
	}
	if err := teamStore.Close(); err != nil {
		t.Fatalf("Close store: %v", err)
	}

	// Pre-seed legacy single-chat resume & capability state for both the bound role gateway and a free gateway.
	resumeStore := surfaceresume.NewStore(surfaceresume.StatePath(stateDir))
	if err := resumeStore.Put(surfaceresume.Entry{
		SurfaceSessionID:   "feishu:gw-role-legacy:user:ou_1",
		GatewayID:          "gw-role-legacy",
		ChatID:             "oc_dm_1",
		ActorUserID:        "ou_1",
		ProductMode:        string(state.ProductModeNormal),
		Backend:            string(agentproto.BackendAntigravity),
		ResumeThreadID:     "thread-stale-1",
		ResumeThreadCWD:    "/tmp/simplefq",
		ResumeWorkspaceKey: "/tmp/simplefq",
		ResumeRouteMode:    string(state.RouteModePinned),
		ResumeHeadless:     true,
	}); err != nil {
		t.Fatalf("seed bound role resume: %v", err)
	}
	if err := resumeStore.Put(surfaceresume.Entry{
		SurfaceSessionID:   "feishu:gw-free:user:ou_2",
		GatewayID:          "gw-free",
		ChatID:             "oc_dm_2",
		ActorUserID:        "ou_2",
		ProductMode:        string(state.ProductModeNormal),
		Backend:            string(agentproto.BackendAntigravity),
		ResumeThreadID:     "thread-free-1",
		ResumeThreadCWD:    "/tmp/free-ws",
		ResumeWorkspaceKey: "/tmp/free-ws",
		ResumeRouteMode:    string(state.RouteModePinned),
		ResumeHeadless:     true,
	}); err != nil {
		t.Fatalf("seed free resume: %v", err)
	}

	capStore := botcapabilitysettings.NewStore(botcapabilitysettings.StatePath(stateDir))
	if err := capStore.Put(state.BotCapabilitySettingsRecord{
		GatewayID:   "gw-role-legacy",
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendAntigravity,
	}); err != nil {
		t.Fatalf("seed bound role cap: %v", err)
	}
	if err := capStore.Put(state.BotCapabilitySettingsRecord{
		GatewayID:   "gw-free",
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendAntigravity,
	}); err != nil {
		t.Fatalf("seed free cap: %v", err)
	}

	// Boot daemon in production order: SetHeadlessRuntime first, then EnableTeamRuntime.
	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	if _, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir}); err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	t.Cleanup(app.closeTeamRuntime)

	if count, workspaces := app.inspectSingleChatGatewayState("gw-role-legacy"); count != 0 || len(workspaces) != 0 {
		t.Fatalf("expected pre-existing bound role gateway reconciled clean, got count=%d workspaces=%v", count, workspaces)
	}
	if app.service.Surface("feishu:gw-role-legacy:user:ou_1") != nil {
		t.Fatal("expected legacy surface for bound role gateway purged from orchestrator")
	}
	app.mu.Lock()
	_, roleHasRecovery := app.surfaceResumeRuntime.recovery["feishu:gw-role-legacy:user:ou_1"]
	_, freeHasRecovery := app.surfaceResumeRuntime.recovery["feishu:gw-free:user:ou_2"]
	app.mu.Unlock()
	if roleHasRecovery {
		t.Fatal("expected background recovery entry for bound role gateway removed")
	}
	if !freeHasRecovery {
		t.Fatal("expected background recovery entry for unbound free gateway preserved")
	}
	if count, _ := app.inspectSingleChatGatewayState("gw-free"); count != 1 {
		t.Fatalf("expected unbound free gateway resume preserved, got count=%d", count)
	}

	reloadedResume, err := surfaceresume.LoadStore(surfaceresume.StatePath(stateDir))
	if err != nil {
		t.Fatalf("reload resume store: %v", err)
	}
	if _, ok := reloadedResume.Get("feishu:gw-role-legacy:user:ou_1"); ok {
		t.Fatal("expected bound role resume entry removed from disk")
	}
	if _, ok := reloadedResume.Get("feishu:gw-free:user:ou_2"); !ok {
		t.Fatal("expected free gateway resume entry kept on disk")
	}
	reloadedCaps, err := botcapabilitysettings.LoadStore(botcapabilitysettings.StatePath(stateDir))
	if err != nil {
		t.Fatalf("reload capability store: %v", err)
	}
	if _, ok := reloadedCaps.Get(state.BotCapabilitySettingsKey("gw-role-legacy")); ok {
		t.Fatal("expected bound role capability settings removed from disk")
	}
	if _, ok := reloadedCaps.Get(state.BotCapabilitySettingsKey("gw-free")); !ok {
		t.Fatal("expected free gateway capability settings kept on disk")
	}
}

func TestSetHeadlessRuntimeReconcilesBoundTeamRoleGatewaysWhenTeamAlreadyEnabled(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	ctx := context.Background()

	teamStore, err := team.OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if _, err := teamStore.UpsertRole(ctx, team.Role{
		ID:                "role-order2",
		Name:              "Order2",
		Backend:           "codex",
		GatewayID:         "gw-role-order2",
		DirectChatEnabled: true,
	}); err != nil {
		_ = teamStore.Close()
		t.Fatalf("UpsertRole: %v", err)
	}
	_ = teamStore.Close()

	resumeStore := surfaceresume.NewStore(surfaceresume.StatePath(stateDir))
	if err := resumeStore.Put(surfaceresume.Entry{
		SurfaceSessionID:   "feishu:gw-role-order2:user:ou_9",
		GatewayID:          "gw-role-order2",
		ChatID:             "oc_dm_9",
		ActorUserID:        "ou_9",
		ProductMode:        string(state.ProductModeNormal),
		Backend:            string(agentproto.BackendCodex),
		ResumeThreadID:     "thread-stale-9",
		ResumeThreadCWD:    "/tmp/fschannel2",
		ResumeWorkspaceKey: "/tmp/fschannel2",
		ResumeRouteMode:    string(state.RouteModePinned),
		ResumeHeadless:     true,
	}); err != nil {
		t.Fatalf("seed resume: %v", err)
	}

	// Reverse order: EnableTeamRuntime first, then SetHeadlessRuntime.
	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{})
	if _, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir}); err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	t.Cleanup(app.closeTeamRuntime)
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})

	if count, _ := app.inspectSingleChatGatewayState("gw-role-order2"); count != 0 {
		t.Fatalf("expected reverse-order startup reconciliation to clear bound role legacy state, got count=%d", count)
	}
	app.mu.Lock()
	_, hasRecovery := app.surfaceResumeRuntime.recovery["feishu:gw-role-order2:user:ou_9"]
	app.mu.Unlock()
	if hasRecovery {
		t.Fatal("expected background recovery cleared for reverse-order startup")
	}
}

func TestResetSingleChatGatewayStateStopsExclusiveManagedHeadlessProcesses(t *testing.T) {
	app, _ := setupAdminNodesTestApp(t, false)
	var stoppedPIDs []int
	app.mu.Lock()
	app.stopProcess = func(pid int, _ time.Duration) error {
		stoppedPIDs = append(stoppedPIDs, pid)
		return nil
	}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-role-headless",
		WorkspaceRoot: "/tmp/simplefq",
		WorkspaceKey:  "/tmp/simplefq",
		Backend:       agentproto.BackendAntigravity,
		Source:        string(state.InstanceSourceHeadless),
		Managed:       true,
		PID:           41001,
		Online:        true,
	})
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-other-headless",
		WorkspaceRoot: "/tmp/other-ws",
		WorkspaceKey:  "/tmp/other-ws",
		Backend:       agentproto.BackendAntigravity,
		Source:        string(state.InstanceSourceHeadless),
		Managed:       true,
		PID:           41002,
		Online:        true,
	})
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-vscode",
		WorkspaceRoot: "/tmp/vscode-ws",
		WorkspaceKey:  "/tmp/vscode-ws",
		Backend:       agentproto.BackendCodex,
		Source:        string(state.InstanceSourceVSCode),
		Managed:       false,
		PID:           41003,
		Online:        true,
	})
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-pool",
		WorkspaceRoot: "/tmp/pool",
		WorkspaceKey:  "/tmp/pool",
		Backend:       agentproto.BackendCodex,
		Source:        string(state.InstanceSourceHeadless),
		Managed:       true,
		PID:           41004,
		Online:        true,
	})
	app.managedHeadlessRuntime.Processes["inst-role-headless"] = &headlessruntime.Process{
		InstanceID: "inst-role-headless",
		Backend:    agentproto.BackendAntigravity,
		PID:        41001,
		Status:     headlessruntime.StatusOnline,
	}
	app.managedHeadlessRuntime.Processes["inst-other-headless"] = &headlessruntime.Process{
		InstanceID: "inst-other-headless",
		Backend:    agentproto.BackendAntigravity,
		PID:        41002,
		Status:     headlessruntime.StatusOnline,
	}
	app.managedHeadlessRuntime.Processes["inst-pool"] = &headlessruntime.Process{
		InstanceID: "inst-pool",
		Backend:    agentproto.BackendCodex,
		PID:        41004,
		Status:     headlessruntime.StatusIdle,
	}

	app.service.MaterializeSurfaceResumeWithAntigravityProfile("feishu:gw-role:user:ou_1", "gw-role", "oc_1", "ou_1", state.ProductModeNormal, agentproto.BackendAntigravity, "default", "", "/tmp/simplefq")
	sRole := app.service.Surface("feishu:gw-role:user:ou_1")
	sRole.AttachedInstanceID = "inst-role-headless"
	sRole.ClaimedWorkspaceKey = "/tmp/simplefq"

	app.service.MaterializeSurfaceResumeContract("feishu:gw-role:user:ou_3", "gw-role", "oc_3", "ou_3", state.SurfaceBackendContract{ProductMode: state.ProductModeVSCode, Backend: agentproto.BackendCodex}, "", "")
	sRoleVSCode := app.service.Surface("feishu:gw-role:user:ou_3")
	sRoleVSCode.AttachedInstanceID = "inst-vscode"

	app.service.MaterializeSurfaceResumeWithAntigravityProfile("feishu:gw-other:user:ou_2", "gw-other", "oc_2", "ou_2", state.ProductModeNormal, agentproto.BackendAntigravity, "default", "", "/tmp/other-ws")
	sOther := app.service.Surface("feishu:gw-other:user:ou_2")
	sOther.AttachedInstanceID = "inst-other-headless"
	sOther.ClaimedWorkspaceKey = "/tmp/other-ws"
	app.mu.Unlock()

	if err := app.resetSingleChatGatewayState("gw-role"); err != nil {
		t.Fatalf("resetSingleChatGatewayState: %v", err)
	}

	if len(stoppedPIDs) != 1 || stoppedPIDs[0] != 41001 {
		t.Fatalf("expected only exclusive managed headless PID 41001 stopped, got %v", stoppedPIDs)
	}
	if app.service.Instance("inst-role-headless") != nil {
		t.Fatal("expected inst-role-headless removed from orchestrator")
	}
	if app.service.Instance("inst-other-headless") == nil {
		t.Fatal("expected inst-other-headless preserved")
	}
	if app.service.Instance("inst-vscode") == nil {
		t.Fatal("expected non-managed vscode instance preserved")
	}
	if app.service.Instance("inst-pool") == nil {
		t.Fatal("expected unattached pool instance preserved")
	}
	app.mu.Lock()
	_, hasRoleProc := app.managedHeadlessRuntime.Processes["inst-role-headless"]
	_, hasOtherProc := app.managedHeadlessRuntime.Processes["inst-other-headless"]
	_, hasPoolProc := app.managedHeadlessRuntime.Processes["inst-pool"]
	app.mu.Unlock()
	if hasRoleProc {
		t.Fatal("expected inst-role-headless removed from managedHeadlessRuntime.Processes")
	}
	if !hasOtherProc || !hasPoolProc {
		t.Fatalf("expected other/pool processes preserved (other=%v pool=%v)", hasOtherProc, hasPoolProc)
	}
}
