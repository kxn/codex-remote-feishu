package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/botcapabilitysettings"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/feishufacts"
	headlessruntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/surfaceresume"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/renderer"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func newSingleChatSettingsTestMux(app *App) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/admin/single-chat-defaults", app.handleAdminSingleChatDefaultsGet)
	mux.HandleFunc("PUT /api/admin/single-chat-defaults", app.handleAdminSingleChatDefaultsPut)
	mux.HandleFunc("GET /api/admin/feishu/apps/{id}/single-chat-config", app.handleAdminFeishuAppSingleChatConfigGet)
	mux.HandleFunc("PUT /api/admin/feishu/apps/{id}/single-chat-config", app.handleAdminFeishuAppSingleChatConfigPut)
	return mux
}

func doSingleChatSettingsMuxRequest(t *testing.T, mux http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func setupSingleChatSettingsApp(t *testing.T, cfg config.AppConfig) (*App, string, string, *http.ServeMux) {
	t.Helper()
	stateDir := evalSymlinkForTest(t, t.TempDir())
	configPath := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "config.json")
	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	app := &App{
		service: orchestrator.NewService(time.Now, orchestrator.Config{
			TurnHandoffWait: 800 * time.Millisecond,
		}, renderer.NewPlanner()),
		gateway:                &fakeAdminGatewayController{},
		managedHeadlessRuntime: headlessruntime.NewState(),
		surfaceResumeRuntime:   newSurfaceResumeRuntimeState(),
		feishuRuntime:          newFeishuRuntimeState(),
		probeClaudeNative:      probeClaudeNativeAvailability,
		probeCodexNative:       probeCodexNativeAvailability,
		probeOpenCodeNative:    probeOpenCodeNativeAvailability,
	}
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	t.Cleanup(app.closeNodeStore)
	installStubBackendsForTeamTest(t, app)
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadAppConfigAtPath(configPath)
		},
		Services: defaultFeishuServices(),
	})
	return app, stateDir, configPath, newSingleChatSettingsTestMux(app)
}

func TestAdminSingleChatDefaultsGetAndPut(t *testing.T) {
	cfg := config.DefaultAppConfig()
	app, _, _, mux := setupSingleChatSettingsApp(t, cfg)
	_ = app

	rec := doSingleChatSettingsMuxRequest(t, mux, http.MethodGet, "/api/admin/single-chat-defaults", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET defaults status = %d body=%s", rec.Code, rec.Body.String())
	}
	var got adminSingleChatDefaultsResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode GET defaults: %v", err)
	}
	if got.Settings.DefaultAccessMode != "" || got.Settings.DefaultReasoningEffort != "" {
		t.Fatalf("expected empty initial defaults, got %+v", got.Settings)
	}

	// Valid PUT updates both
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/single-chat-defaults", `{
		"defaultAccessMode": "plan",
		"defaultReasoningEffort": "xhigh"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT defaults status = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode PUT defaults: %v", err)
	}
	if got.Settings.DefaultAccessMode != "plan" || got.Settings.DefaultReasoningEffort != "xhigh" {
		t.Fatalf("unexpected saved defaults: %+v", got.Settings)
	}

	// Partial PUT updates only defaultAccessMode and preserves defaultReasoningEffort
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/single-chat-defaults", `{
		"defaultAccessMode": "full_access"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("partial PUT status = %d body=%s", rec.Code, rec.Body.String())
	}
	_ = json.NewDecoder(rec.Body).Decode(&got)
	if got.Settings.DefaultAccessMode != "full_access" || got.Settings.DefaultReasoningEffort != "xhigh" {
		t.Fatalf("partial PUT clobbered fields: %+v", got.Settings)
	}

	// Subsequent GET reflects persisted state
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodGet, "/api/admin/single-chat-defaults", "")
	_ = json.NewDecoder(rec.Body).Decode(&got)
	if got.Settings.DefaultAccessMode != "full_access" || got.Settings.DefaultReasoningEffort != "xhigh" {
		t.Fatalf("GET after PUT = %+v", got.Settings)
	}

	// Invalid values rejected with 400
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/single-chat-defaults", `{"defaultAccessMode":"bogus"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_access_mode"`) {
		t.Fatalf("expected 400 invalid_access_mode, got %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/single-chat-defaults", `{"defaultReasoningEffort":"ultra"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_reasoning_effort"`) {
		t.Fatalf("expected 400 invalid_reasoning_effort, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminFeishuAppSingleChatConfigGetNotFoundAndFactsLookup(t *testing.T) {
	cfg := config.DefaultAppConfig()
	app, _, _, mux := setupSingleChatSettingsApp(t, cfg)

	rec := doSingleChatSettingsMuxRequest(t, mux, http.MethodGet, "/api/admin/feishu/apps/missing-bot/single-chat-config", "")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"feishu_app_not_found"`) {
		t.Fatalf("expected 404 feishu_app_not_found, got %d body=%s", rec.Code, rec.Body.String())
	}

	// App present only in gateway facts is discoverable
	if err := app.feishuFactsState.store.Put(feishufacts.Record{
		GatewayID: "facts-bot",
		AppID:     "cli_facts",
		AppName:   "Facts Bot",
	}); err != nil {
		t.Fatal(err)
	}
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodGet, "/api/admin/feishu/apps/facts-bot/single-chat-config", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET facts-bot status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp adminFeishuAppSingleChatConfigResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode GET single-chat-config: %v", err)
	}
	if resp.Config.GatewayID != "facts-bot" || resp.Config.NodeID != team.LocalNodeID ||
		resp.Config.NodeLockMode != state.BotNodeLockModeFlexible || resp.Config.Backend != "codex" ||
		resp.Config.RemoteModelSource != team.ModelSourceNodeLocal ||
		resp.Config.EffectiveAccessMode != agentproto.AccessModeConfirm {
		t.Fatalf("unexpected default config view: %+v", resp.Config)
	}
}

func TestAdminFeishuAppSingleChatConfigPutRejectsBusyBot409(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Feishu.Apps = []config.FeishuAppConfig{{
		ID:        "bot-free",
		Name:      "FreeBot",
		AppID:     "cli_free",
		AppSecret: "sec_free",
	}}
	app, _, _, mux := setupSingleChatSettingsApp(t, cfg)

	// 1. ActiveQueueItemID on a surface belonging to bot-free
	app.mu.Lock()
	app.service.MaterializeSurface("feishu:bot-free:user:ou_1", "bot-free", "oc_1", "ou_1")
	surface := app.service.Surface("feishu:bot-free:user:ou_1")
	surface.ActiveQueueItemID = "q-active"
	app.mu.Unlock()

	rec := doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-free/single-chat-config", `{"backend":"claude"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"bot_busy"`) {
		t.Fatalf("expected 409 bot_busy for active queue item, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Running QueueItem status even without ActiveQueueItemID
	app.mu.Lock()
	surface.ActiveQueueItemID = ""
	surface.QueueItems = map[string]*state.QueueItemRecord{
		"q-running": {ID: "q-running", Status: state.QueueItemRunning},
	}
	app.mu.Unlock()

	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-free/single-chat-config", `{"backend":"claude"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"bot_busy"`) {
		t.Fatalf("expected 409 bot_busy for running queue item, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. PendingRemoteTurns on a surface belonging to bot-free
	app.mu.Lock()
	surface.QueueItems = map[string]*state.QueueItemRecord{}
	surface.QueuedQueueItemIDs = nil
	app.service.MaterializeCodexProfiles([]state.CodexProfileSummary{{
		ID:        state.NativeCodexProfileID,
		Kind:      state.CodexProfileKindNative,
		Name:      "Native",
		Available: true,
	}})
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-1",
		DisplayName:             "inst-1",
		WorkspaceRoot:           "/tmp/ws",
		WorkspaceKey:            "/tmp/ws",
		ShortName:               "inst-1",
		Backend:                 agentproto.BackendCodex,
		CodexProfileID:          state.NativeCodexProfileID,
		Online:                  true,
		ObservedFocusedThreadID: "t-1",
		Threads: map[string]*state.ThreadRecord{
			"t-1": {ThreadID: "t-1", CWD: "/tmp/ws", Loaded: true},
		},
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "feishu:bot-free:user:ou_1",
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
		InstanceID:       "inst-1",
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: "feishu:bot-free:user:ou_1",
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
		ThreadID:         "t-1",
	})
	events := app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "feishu:bot-free:user:ou_1",
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
		MessageID:        "msg-pending-1",
		Text:             "hello",
	})
	// Clear queue pointers on surface so PendingRemoteTurns alone triggers bot_busy
	surface.ActiveQueueItemID = ""
	surface.QueuedQueueItemIDs = nil
	surface.QueueItems = map[string]*state.QueueItemRecord{}
	pending := app.service.PendingRemoteTurns()
	app.mu.Unlock()
	if len(pending) == 0 {
		t.Fatalf("expected pending remote turn to be created, events=%#v", events)
	}

	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-free/single-chat-config", `{"backend":"claude"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"bot_busy"`) {
		t.Fatalf("expected 409 bot_busy for pending remote turn, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminFeishuAppSingleChatConfigPutRejectsBoundTeamRole409(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Feishu.Apps = []config.FeishuAppConfig{{
		ID:        "bot-bound",
		Name:      "BoundBot",
		AppID:     "cli_bound",
		AppSecret: "sec_bound",
	}}
	app, stateDir, _, mux := setupSingleChatSettingsApp(t, cfg)
	for _, kv := range app.snapshotHeadlessRuntime().BaseEnv {
		if binDir, ok := strings.CutPrefix(kv, "PATH="); ok {
			if writeErr := os.WriteFile(filepath.Join(binDir, "node"), []byte("#!/bin/sh\necho \"v24.22.2\"\n"), 0o755); writeErr != nil {
				t.Fatalf("update stub node version: %v", writeErr)
			}
		}
	}

	store, err := team.OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if _, err := store.UpsertRole(context.Background(), team.Role{
		ID:        "role-1",
		Name:      "Backend Engineer",
		Backend:   "codex",
		GatewayID: "bot-bound",
	}); err != nil {
		_ = store.Close()
		t.Fatalf("UpsertRole: %v", err)
	}
	_ = store.Close()

	rec := doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-bound/single-chat-config", `{"backend":"claude"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"gateway_bound_to_team_role"`) {
		t.Fatalf("expected 409 gateway_bound_to_team_role, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminFeishuAppSingleChatConfigRemoteNodeAndHubDispatchValidation(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Feishu.Apps = []config.FeishuAppConfig{{
		ID:        "bot-remote",
		Name:      "RemoteBot",
		AppID:     "cli_remote",
		AppSecret: "sec_remote",
	}}
	cfg.ModelProviders = []config.ModelProviderConfig{
		{
			ID:                   "mp_keyed_openai",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Keyed OpenAI",
			Protocol:             config.ModelProviderProtocolOpenAIResponses,
			BaseURL:              "https://api.openai.com/v1",
			APIKey:               "sk-test-123",
		},
		{
			ID:                   "mp_oauth",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Keyless OAuth",
			Protocol:             config.ModelProviderProtocolOpenAIResponses,
			BaseURL:              "https://api.openai.com/v1",
			APIKey:               "",
		},
		{
			ID:                   "mp_anthropic",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Keyed Anthropic",
			Protocol:             config.ModelProviderProtocolAnthropicMessages,
			BaseURL:              "https://api.anthropic.com",
			APIKey:               "sk-ant-123",
		},
	}

	app, stateDir, _, mux := setupSingleChatSettingsApp(t, cfg)
	for _, kv := range app.snapshotHeadlessRuntime().BaseEnv {
		if binDir, ok := strings.CutPrefix(kv, "PATH="); ok {
			if writeErr := os.WriteFile(filepath.Join(binDir, "node"), []byte("#!/bin/sh\necho \"v24.22.2\"\n"), 0o755); writeErr != nil {
				t.Fatalf("update stub node version: %v", writeErr)
			}
		}
	}

	store, err := team.OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	backendsDetail, _ := json.Marshal([]team.NodeBackendCapability{
		{Backend: "codex", Installed: true, Version: "0.176.0"},
		{Backend: "claude", Installed: false, Reason: "claude binary missing"},
		{Backend: "antigravity", Installed: true},
	})
	if _, err := store.UpsertNode(context.Background(), team.NodeRecord{
		ID:                 "mac-studio",
		DisplayName:        "Mac Studio",
		BackendsJSON:       `["codex","antigravity"]`,
		BackendsDetailJSON: string(backendsDetail),
		Status:             team.NodeOnline,
	}); err != nil {
		_ = store.Close()
		t.Fatalf("UpsertNode: %v", err)
	}
	_ = store.Close()

	// Missing remote node -> 400 node_not_found
	rec := doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-remote/single-chat-config", `{
		"nodeId": "non-existent-node",
		"backend": "codex"
	}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"node_not_found"`) {
		t.Fatalf("expected 400 node_not_found, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Uninstalled backend on remote node -> 400 node_backend_not_installed
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-remote/single-chat-config", `{
		"nodeId": "mac-studio",
		"backend": "claude"
	}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"node_backend_not_installed"`) {
		t.Fatalf("expected 400 node_backend_not_installed, got %d body=%s", rec.Code, rec.Body.String())
	}

	// OAuth (keyless) provider in hub_dispatch -> 400 ERR_OAUTH_DISPATCH_FORBIDDEN
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-remote/single-chat-config", `{
		"nodeId": "mac-studio",
		"backend": "codex",
		"remoteModelSource": "hub_dispatch",
		"remoteHubProviderId": "mp_oauth",
		"remoteHubModel": "gpt-5.4"
	}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"ERR_OAUTH_DISPATCH_FORBIDDEN"`) {
		t.Fatalf("expected 400 ERR_OAUTH_DISPATCH_FORBIDDEN for OAuth provider, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Antigravity hub_dispatch forbidden -> 400 ERR_OAUTH_DISPATCH_FORBIDDEN
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-remote/single-chat-config", `{
		"nodeId": "mac-studio",
		"backend": "antigravity",
		"remoteModelSource": "hub_dispatch",
		"remoteHubProviderId": "mp_keyed_openai"
	}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"ERR_OAUTH_DISPATCH_FORBIDDEN"`) {
		t.Fatalf("expected 400 ERR_OAUTH_DISPATCH_FORBIDDEN for antigravity hub_dispatch, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Protocol mismatch -> 400 provider_backend_incompatible
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-remote/single-chat-config", `{
		"nodeId": "mac-studio",
		"backend": "codex",
		"remoteModelSource": "hub_dispatch",
		"remoteHubProviderId": "mp_anthropic",
		"remoteHubModel": "claude-sonnet-4-6"
	}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"provider_backend_incompatible"`) {
		t.Fatalf("expected 400 provider_backend_incompatible, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Valid hub_dispatch config succeeds
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-remote/single-chat-config", `{
		"nodeId": "mac-studio",
		"nodeLockMode": "pinned",
		"backend": "codex",
		"remoteModelSource": "hub_dispatch",
		"remoteHubProviderId": "mp_keyed_openai",
		"remoteHubModel": "gpt-5.4"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid hub_dispatch PUT status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp adminFeishuAppSingleChatConfigResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode valid PUT response: %v", err)
	}
	if resp.Config.NodeID != "mac-studio" || resp.Config.NodeLockMode != "pinned" ||
		resp.Config.RemoteModelSource != "hub_dispatch" || resp.Config.RemoteHubProviderID != "mp_keyed_openai" ||
		resp.Config.RemoteHubModel != "gpt-5.4" {
		t.Fatalf("unexpected saved remote config: %+v", resp.Config)
	}
}

func TestAdminFeishuAppSingleChatConfigPreservesDesiredPreferencesAndComputesMappingNotes(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Feishu.Apps = []config.FeishuAppConfig{{
		ID:        "bot-pref",
		Name:      "PrefBot",
		AppID:     "cli_pref",
		AppSecret: "sec_pref",
	}}
	cfg.ModelProviders = []config.ModelProviderConfig{{
		ID:                   "mp_ds_keyed",
		Revision:             1,
		CredentialGeneration: 1,
		ConnectionGeneration: 1,
		Name:                 "Keyed DeepSeek",
		Protocol:             config.ModelProviderProtocolOpenAIChat,
		BaseURL:              "https://api.deepseek.com/v1",
		APIKey:               "sk-ds-123",
	}}

	app, stateDir, _, mux := setupSingleChatSettingsApp(t, cfg)

	store, err := team.OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	backendsDetail, _ := json.Marshal([]team.NodeBackendCapability{
		{Backend: "codex", Installed: true},
		{Backend: "deepseek", Installed: true},
	})
	if _, err := store.UpsertNode(context.Background(), team.NodeRecord{
		ID:                 "gpu-box",
		DisplayName:        "GPU Box",
		BackendsJSON:       `["codex","deepseek"]`,
		BackendsDetailJSON: string(backendsDetail),
		Status:             team.NodeOnline,
	}); err != nil {
		_ = store.Close()
		t.Fatalf("UpsertNode: %v", err)
	}
	_ = store.Close()

	// Step 1: Set desired preferences on local antigravity (auto + xhigh -> exact match, no notes)
	rec := doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-pref/single-chat-config", `{
		"nodeId": "node:local",
		"backend": "antigravity",
		"desiredAccessMode": "auto",
		"desiredReasoningEffort": "xhigh"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("step 1 PUT status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp1 adminFeishuAppSingleChatConfigResponse
	_ = json.NewDecoder(rec.Body).Decode(&resp1)
	if resp1.Config.DesiredAccessMode != "auto" || resp1.Config.EffectiveAccessMode != "auto" ||
		resp1.Config.DesiredReasoningEffort != "xhigh" || resp1.Config.EffectiveReasoningEffort != "xhigh" ||
		len(resp1.Notes) != 0 {
		t.Fatalf("expected exact antigravity match without notes, got %+v notes=%v", resp1.Config, resp1.Notes)
	}

	// Step 2: Switch node & backend to gpu-box + deepseek + deepseek-v4-flash WITHOUT sending desiredAccessMode/desiredReasoningEffort
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-pref/single-chat-config", `{
		"nodeId": "gpu-box",
		"nodeLockMode": "pinned",
		"backend": "deepseek",
		"remoteModelSource": "hub_dispatch",
		"remoteHubProviderId": "mp_ds_keyed",
		"remoteHubModel": "deepseek-v4-flash"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("step 2 PUT status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp2 adminFeishuAppSingleChatConfigResponse
	_ = json.NewDecoder(rec.Body).Decode(&resp2)

	// Desired preferences MUST NOT be cleared!
	if resp2.Config.DesiredAccessMode != "auto" || resp2.Config.DesiredReasoningEffort != "xhigh" {
		t.Fatalf("desired preferences cleared across node/backend change: %+v", resp2.Config)
	}
	// Effective mapping: auto -> confirm (note); xhigh on deepseek-v4-flash [low, high, max] -> high (tie breaks lower, note)
	if resp2.Config.EffectiveAccessMode != "confirm" || resp2.Config.EffectivePlanMode || resp2.Config.AccessMappingNote == "" {
		t.Fatalf("expected mapped access mode confirm with note, got %+v", resp2.Config)
	}
	if resp2.Config.EffectiveReasoningEffort != "high" || resp2.Config.ReasoningMappingNote == "" {
		t.Fatalf("expected mapped reasoning effort high with note, got %+v", resp2.Config)
	}
	if len(resp2.Notes) != 2 {
		t.Fatalf("expected 2 mapping notes, got %#v", resp2.Notes)
	}

	// Verify persisted in botcapabilitysettings store on disk & materialized in service
	reloaded, err := botcapabilitysettings.LoadStore(botcapabilitysettings.StatePath(stateDir))
	if err != nil {
		t.Fatalf("LoadStore: %v", err)
	}
	persisted, ok := reloaded.Get(state.BotCapabilitySettingsKey("bot-pref"))
	if !ok {
		t.Fatal("expected bot-pref persisted in botcapabilitysettings store")
	}
	if persisted.NodeID != "gpu-box" || persisted.NodeLockMode != "pinned" ||
		persisted.RemoteModelSource != "hub_dispatch" || persisted.RemoteHubProviderID != "mp_ds_keyed" ||
		persisted.RemoteHubModel != "deepseek-v4-flash" ||
		persisted.DesiredAccessMode != "auto" || persisted.DesiredReasoningEffort != "xhigh" {
		t.Fatalf("persisted bot capability record mismatch: %#v", persisted)
	}

	// Verify buildBotSingleChatConfigView matches GET/PUT view
	loadedCfg, err := app.loadAdminConfig()
	if err != nil {
		t.Fatal(err)
	}
	view, notes := app.buildBotSingleChatConfigView("bot-pref", loadedCfg.Config)
	if view != resp2.Config || len(notes) != 2 {
		t.Fatalf("buildBotSingleChatConfigView mismatch: got (%+v, %v), want (%+v, %v)", view, notes, resp2.Config, resp2.Notes)
	}
}

func TestAdminFeishuAppSingleChatConfigLocalAndRemoteLocalProfileModelCards(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Feishu.Apps = []config.FeishuAppConfig{{
		ID:        "bot-cards",
		Name:      "CardBot",
		AppID:     "cli_cards",
		AppSecret: "sec_cards",
	}}
	cfg.SingleChatDefaults = config.SingleChatDefaultsSettings{
		DefaultAccessMode:      "plan",
		DefaultReasoningEffort: "medium",
	}
	cfg.DeepSeek.Profiles = []config.DeepSeekProfileConfig{{
		ID:         "ds-non-reasoning",
		Name:       "DS V3",
		SourceKind: config.DeepSeekSourceKindProvider,
		ProviderID: "mp_ds",
		Model:      "deepseek-v3-0324",
	}}
	cfg.ModelProviders = []config.ModelProviderConfig{{
		ID:                   "mp_ds",
		Revision:             1,
		CredentialGeneration: 1,
		ConnectionGeneration: 1,
		Name:                 "DeepSeek Provider",
		Protocol:             config.ModelProviderProtocolOpenAIChat,
		BaseURL:              "https://api.deepseek.com/v1",
		APIKey:               "sk-ds-card",
	}}

	app, stateDir, _, mux := setupSingleChatSettingsApp(t, cfg)
	for _, kv := range app.snapshotHeadlessRuntime().BaseEnv {
		if binDir, ok := strings.CutPrefix(kv, "PATH="); ok {
			if writeErr := os.WriteFile(filepath.Join(binDir, "node"), []byte("#!/bin/sh\necho \"v24.22.2\"\n"), 0o755); writeErr != nil {
				t.Fatalf("update stub node version: %v", writeErr)
			}
		}
	}

	store, err := team.OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	backendsDetail, _ := json.Marshal([]team.NodeBackendCapability{
		{Backend: "deepseek", Installed: true},
	})
	localProfilesDetail, _ := json.Marshal(map[string][]team.NodeLocalProfileSummary{
		"deepseek": {{
			ID:        "fast-ds",
			Name:      "fast-ds",
			Model:     "deepseek-v4-flash",
			Available: true,
		}},
	})
	if _, err := store.UpsertNode(context.Background(), team.NodeRecord{
		ID:                      "edge-node",
		DisplayName:             "Edge Node",
		BackendsJSON:            `["deepseek"]`,
		BackendsDetailJSON:      string(backendsDetail),
		LocalProfilesDetailJSON: string(localProfilesDetail),
		Status:                  team.NodeOnline,
	}); err != nil {
		_ = store.Close()
		t.Fatalf("UpsertNode: %v", err)
	}
	_ = store.Close()

	// 1. Local DeepSeek profile with non-reasoning model (deepseek-v3-0324) + global defaults (plan + medium):
	//    desiredReasoningEffort == "" -> no reasoning note; plan unsupported on DeepSeek -> access note
	rec := doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-cards/single-chat-config", `{
		"nodeId": "node:local",
		"backend": "deepseek",
		"deepSeekProfileId": "ds-non-reasoning"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("local PUT status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp1 adminFeishuAppSingleChatConfigResponse
	_ = json.NewDecoder(rec.Body).Decode(&resp1)
	if resp1.Config.DeepSeekProfileID != "ds-non-reasoning" ||
		resp1.Config.EffectiveAccessMode != "confirm" || resp1.Config.EffectivePlanMode || resp1.Config.AccessMappingNote == "" ||
		resp1.Config.EffectiveReasoningEffort != "" || resp1.Config.ReasoningMappingNote != "" {
		t.Fatalf("unexpected local non-reasoning + global plan view: %+v", resp1.Config)
	}

	// 2. Explicit desiredReasoningEffort = "high" on non-reasoning model -> empty effective with reasoning note
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-cards/single-chat-config", `{
		"desiredReasoningEffort": "high"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("explicit reasoning PUT status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp2 adminFeishuAppSingleChatConfigResponse
	_ = json.NewDecoder(rec.Body).Decode(&resp2)
	if resp2.Config.DesiredReasoningEffort != "high" || resp2.Config.EffectiveReasoningEffort != "" || resp2.Config.ReasoningMappingNote == "" {
		t.Fatalf("expected non-empty reasoning note for explicit desired on non-reasoning model, got %+v", resp2.Config)
	}

	// A named profile missing from the node's report must not replace the working config.
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-cards/single-chat-config", `{
       "nodeId":"edge-node","backend":"deepseek","remoteModelSource":"node_local","remoteLocalProfileName":"missing"
    }`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "node_profile_unavailable") {
		t.Fatalf("expected unavailable profile rejection, got %d: %s", rec.Code, rec.Body.String())
	}
	saved := doSingleChatSettingsMuxRequest(t, mux, http.MethodGet, "/api/admin/feishu/apps/bot-cards/single-chat-config", "")
	var snapshot adminFeishuAppSingleChatConfigResponse
	if saved.Code != http.StatusOK || json.NewDecoder(saved.Body).Decode(&snapshot) != nil || snapshot.Config.NodeID != team.LocalNodeID || snapshot.Config.DeepSeekProfileID != "ds-non-reasoning" {
		t.Fatalf("rejection affected existing configuration: %+v", snapshot.Config)
	}

	// 3. Switch to remote node_local profile ("fast-ds" -> deepseek-v4-flash [low, high, max]) + clear desiredReasoningEffort so global "medium" applies -> maps to "low" with note
	rec = doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-cards/single-chat-config", `{
		"nodeId": "edge-node",
		"backend": "deepseek",
		"remoteModelSource": "node_local",
		"remoteLocalProfileName": "fast-ds",
		"desiredReasoningEffort": ""
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("remote node_local PUT status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp3 adminFeishuAppSingleChatConfigResponse
	_ = json.NewDecoder(rec.Body).Decode(&resp3)
	if resp3.Config.RemoteModelSource != "node_local" || resp3.Config.RemoteLocalProfileName != "fast-ds" ||
		resp3.Config.EffectiveReasoningEffort != "low" || resp3.Config.ReasoningMappingNote == "" {
		t.Fatalf("expected remote node_local model card lookup to map medium -> low with note, got %+v", resp3.Config)
	}
}

func TestSurfaceResumeEntryNodeIDRoundTrip(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	store := surfaceresume.NewStore(surfaceresume.StatePath(stateDir))

	if err := store.Put(surfaceresume.Entry{
		SurfaceSessionID: "feishu:bot-1:user:ou_1",
		GatewayID:        "bot-1",
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
		NodeID:           " local ",
		ProductMode:      string(state.ProductModeNormal),
		Backend:          string(agentproto.BackendCodex),
	}); err != nil {
		t.Fatalf("Put local node entry: %v", err)
	}
	if err := store.Put(surfaceresume.Entry{
		SurfaceSessionID: "feishu:bot-2:user:ou_2",
		GatewayID:        "bot-2",
		ChatID:           "oc_2",
		ActorUserID:      "ou_2",
		NodeID:           " mac-studio ",
		ProductMode:      string(state.ProductModeNormal),
		Backend:          string(agentproto.BackendClaude),
	}); err != nil {
		t.Fatalf("Put remote node entry: %v", err)
	}

	reloaded, err := surfaceresume.LoadStore(surfaceresume.StatePath(stateDir))
	if err != nil {
		t.Fatalf("LoadStore: %v", err)
	}
	e1, ok := reloaded.Get("feishu:bot-1:user:ou_1")
	if !ok || e1.NodeID != "node:local" {
		t.Fatalf("e1.NodeID = %q (ok=%v), want node:local", e1.NodeID, ok)
	}
	e2, ok := reloaded.Get("feishu:bot-2:user:ou_2")
	if !ok || e2.NodeID != "mac-studio" {
		t.Fatalf("e2.NodeID = %q (ok=%v), want mac-studio", e2.NodeID, ok)
	}
}

func TestAdminSingleChatConfigPutNodeSwitchClearsStaleLocalSurfaceWorkspace(t *testing.T) {
	cfg := config.DefaultAppConfig()
	enabled := true
	cfg.Feishu.Apps = []config.FeishuAppConfig{{
		ID:      "bot-clear",
		Name:    "Bot Clear",
		Enabled: &enabled,
	}}
	app, stateDir, _, mux := setupSingleChatSettingsApp(t, cfg)

	store, err := team.OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	backendsDetail, _ := json.Marshal([]team.NodeBackendCapability{{Backend: "codex", Installed: true}})
	if _, err := store.UpsertNode(context.Background(), team.NodeRecord{
		ID:                 "edge-clear",
		DisplayName:        "Edge Clear",
		BackendsJSON:       `["codex"]`,
		BackendsDetailJSON: string(backendsDetail),
		Status:             team.NodeOnline,
	}); err != nil {
		_ = store.Close()
		t.Fatalf("UpsertNode: %v", err)
	}
	_ = store.Close()

	// Seed an idle single-chat surface with a Hub-local workspace binding.
	app.mu.Lock()
	surfaceID := "feishu:bot-clear:user:ou_clear"
	app.service.MaterializeSurfaceResumeContract(surfaceID, "bot-clear", "ou_clear", "ou_clear", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	surf := app.service.Surface(surfaceID)
	surf.ClaimedWorkspaceKey = "/home/demo/hub-local-repo"
	surf.PreparedThreadCWD = "/home/demo/hub-local-repo"
	surf.RouteMode = state.RouteModeNewThreadReady
	app.mu.Unlock()

	rec := doSingleChatSettingsMuxRequest(t, mux, http.MethodPut, "/api/admin/feishu/apps/bot-clear/single-chat-config", `{
		"nodeId": "edge-clear",
		"backend": "codex"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body=%s", rec.Code, rec.Body.String())
	}

	app.mu.Lock()
	after := app.service.Surface(surfaceID)
	app.mu.Unlock()
	if after == nil || after.ClaimedWorkspaceKey != "" || after.PreparedThreadCWD != "" || after.RouteMode != state.RouteModeUnbound {
		t.Fatalf("expected stale local surface workspace cleared after Web node switch, got %+v", after)
	}
}
