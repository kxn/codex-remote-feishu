package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestAdminModelProvidersCRUDProtocolRestrictionsAndSecrets(t *testing.T) {
	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	// Reject creating hidden legacy deepseek_official protocol.
	rejectLegacy := performAdminRequest(t, app, http.MethodPost, "/api/admin/model-providers", `{
		"name": "Legacy DS",
		"protocol": "deepseek_official",
		"apiKey": "sk-legacy"
	}`)
	if rejectLegacy.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting deepseek_official create, got %d body=%s", rejectLegacy.Code, rejectLegacy.Body.String())
	}

	// Create valid Google Gemini provider without baseURL and local openai_chat without apiKey.
	createGemini := performAdminRequest(t, app, http.MethodPost, "/api/admin/model-providers", `{
		"name": "Gemini Main",
		"protocol": "google_gemini",
		"apiKey": "AIza-super-secret",
		"extraModels": ["gemini-2.5-pro", "gemini-2.5-flash"]
	}`)
	if createGemini.Code != http.StatusCreated {
		t.Fatalf("createGemini status = %d body=%s", createGemini.Code, createGemini.Body.String())
	}
	if strings.Contains(createGemini.Body.String(), "AIza-super-secret") {
		t.Fatalf("API key leaked in create response: %s", createGemini.Body.String())
	}
	var gemResp modelProviderResponse
	if err := json.NewDecoder(createGemini.Body).Decode(&gemResp); err != nil {
		t.Fatalf("decode gemini create: %v", err)
	}
	if gemResp.Provider.Protocol != config.ModelProviderProtocolGoogleGemini || !gemResp.Provider.HasAPIKey || len(gemResp.Provider.ExtraModels) != 2 {
		t.Fatalf("unexpected gemini provider: %#v", gemResp.Provider)
	}

	createLocal := performAdminRequest(t, app, http.MethodPost, "/api/admin/model-providers", `{
		"name": "Local Ollama",
		"protocol": "openai_chat",
		"baseURL": "http://127.0.0.1:11434/v1"
	}`)
	if createLocal.Code != http.StatusCreated {
		t.Fatalf("createLocal status = %d body=%s", createLocal.Code, createLocal.Body.String())
	}

	// GET list must mask secrets and return created providers.
	listRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/model-providers", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", listRec.Code, listRec.Body.String())
	}
	if strings.Contains(listRec.Body.String(), "AIza-super-secret") {
		t.Fatalf("API key leaked in list response: %s", listRec.Body.String())
	}
	var listResp modelProvidersResponse
	if err := json.NewDecoder(listRec.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Providers) != 2 {
		t.Fatalf("expected 2 providers, got %#v", listResp.Providers)
	}

	// Delete unreferenced local provider succeeds cleanly.
	var localID string
	for _, p := range listResp.Providers {
		if p.Name == "Local Ollama" {
			localID = p.ID
		}
	}
	delRec := performAdminRequest(t, app, http.MethodDelete, "/api/admin/model-providers/"+localID, "")
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d body=%s", delRec.Code, delRec.Body.String())
	}
}

func TestAdminModelProviderProtocolConflictAndLegacyEdit(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.ModelProviders = []config.ModelProviderConfig{
		{
			ID:                   "mp_shared_chat",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Shared Chat",
			Protocol:             config.ModelProviderProtocolOpenAIChat,
			BaseURL:              "https://chat.example/v1",
			APIKey:               "sk-chat",
		},
		{
			ID:                   "mp_legacy_ds",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Legacy Official",
			Protocol:             config.ModelProviderProtocolLegacyDeepSeekOfficial,
			APIKey:               "sk-legacy-ds",
		},
	}
	cfg.DeepSeek.Profiles = []config.DeepSeekProfileConfig{
		{
			ID:         "dsh-chat",
			Name:       "DS Chat",
			SourceKind: config.DeepSeekSourceKindProvider,
			ProviderID: "mp_shared_chat",
			Model:      "deepseek-chat",
		},
	}
	cfg.VisionAssist = config.VisionAssistSettings{
		ProviderID: "mp_shared_chat",
		Model:      "gpt-4o",
	}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	// Pitfall #16: switching mp_shared_chat -> anthropic_messages must fail 409 because vision_assist or wait: vision supports anthropic, deepseek supports anthropic!
	// Switching mp_shared_chat -> google_gemini MUST fail 409 because DeepSeek does not support google_gemini.
	conflictRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/model-providers/mp_shared_chat", `{
		"protocol": "google_gemini"
	}`)
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict changing protocol to google_gemini, got %d body=%s", conflictRec.Code, conflictRec.Body.String())
	}
	assertAdminAPIErrorCode(t, conflictRec, "model_provider_protocol_conflict")

	// Deleting referenced provider must fail 409.
	inUseRec := performAdminRequest(t, app, http.MethodDelete, "/api/admin/model-providers/mp_shared_chat", "")
	if inUseRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 in-use delete, got %d body=%s", inUseRec.Code, inUseRec.Body.String())
	}
	assertAdminAPIErrorCode(t, inUseRec, "model_provider_in_use")

	// References endpoint lists both deepseek_profile and vision_assist.
	refsRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/model-providers/mp_shared_chat/references", "")
	if refsRec.Code != http.StatusOK {
		t.Fatalf("refs status = %d body=%s", refsRec.Code, refsRec.Body.String())
	}
	var refs profileReferencesResponse
	if err := json.NewDecoder(refsRec.Body).Decode(&refs); err != nil {
		t.Fatalf("decode refs: %v", err)
	}
	if len(refs.References) != 2 {
		t.Fatalf("expected 2 references, got %#v", refs.References)
	}

	// Updating existing legacy deepseek_official provider while preserving its protocol works, but switching another provider TO deepseek_official fails.
	editLegacy := performAdminRequest(t, app, http.MethodPut, "/api/admin/model-providers/mp_legacy_ds", `{
		"name": "Legacy Renamed",
		"protocol": "deepseek_official",
		"extraModels": ["deepseek-reasoner"]
	}`)
	if editLegacy.Code != http.StatusOK {
		t.Fatalf("editLegacy status = %d body=%s", editLegacy.Code, editLegacy.Body.String())
	}
	switchToLegacy := performAdminRequest(t, app, http.MethodPut, "/api/admin/model-providers/mp_shared_chat", `{
		"protocol": "deepseek_official"
	}`)
	if switchToLegacy.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 switching to deepseek_official, got %d body=%s", switchToLegacy.Code, switchToLegacy.Body.String())
	}
}

func TestAdminModelProviderDiscoverModelsLocalAndSavedProvider(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen2.5-coder:32b"}]}`))
		case "/v1beta/models":
			if got := r.URL.Query().Get("key"); got != "saved-gem-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := config.DefaultAppConfig()
	cfg.ModelProviders = []config.ModelProviderConfig{{
		ID:                   "mp_gem_saved",
		Revision:             1,
		CredentialGeneration: 1,
		ConnectionGeneration: 1,
		Name:                 "Saved Gemini",
		Protocol:             config.ModelProviderProtocolGoogleGemini,
		BaseURL:              server.URL,
		APIKey:               "saved-gem-key",
	}}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.modelDiscoverClient = server.Client()

	// Local openai_chat without API key (Pitfall #10).
	localRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/model-providers/discover-models", `{
		"protocol": "openai_chat",
		"baseURL": "`+server.URL+`/v1"
	}`)
	if localRec.Code != http.StatusOK {
		t.Fatalf("local discover status = %d body=%s", localRec.Code, localRec.Body.String())
	}
	if !strings.Contains(localRec.Body.String(), "qwen2.5-coder:32b") {
		t.Fatalf("missing local model in discovery response: %s", localRec.Body.String())
	}

	// Discover using persisted providerId without resending APIKey, ensuring key is not leaked.
	savedRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/model-providers/discover-models", `{
		"providerId": "mp_gem_saved"
	}`)
	if savedRec.Code != http.StatusOK {
		t.Fatalf("saved provider discover status = %d body=%s", savedRec.Code, savedRec.Body.String())
	}
	if strings.Contains(savedRec.Body.String(), "saved-gem-key") {
		t.Fatalf("saved API key leaked in discovery response: %s", savedRec.Body.String())
	}
	if !strings.Contains(savedRec.Body.String(), "gemini-2.5-pro") {
		t.Fatalf("missing gemini model in discovery response: %s", savedRec.Body.String())
	}
}

func TestAdminModelProviderUpdateMarksCodexSurfaceContractRefreshPending(t *testing.T) {
	codexRec, err := config.PrepareCodexAPIProfileCreate(nil, config.CodexAPIProfileInput{
		Kind:            config.CodexProfileKindAPI,
		Name:            "Codex Bound",
		ProviderID:      "mp_codex",
		Model:           "gpt-5.4",
		ReasoningEffort: "medium",
	})
	if err != nil {
		t.Fatalf("PrepareCodexAPIProfileCreate: %v", err)
	}
	cfg := config.DefaultAppConfig()
	cfg.ModelProviders = []config.ModelProviderConfig{{
		ID:                   "mp_codex",
		Revision:             1,
		CredentialGeneration: 1,
		ConnectionGeneration: 1,
		Name:                 "Codex Gateway",
		Protocol:             config.ModelProviderProtocolOpenAIResponses,
		BaseURL:              "https://old.example/v1",
		APIKey:               "sk-old",
	}}
	cfg.Codex.Profiles = []config.CodexAPIProfileRecord{codexRec}

	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.service.MaterializeSurfaceResumeWithCodexProfile("feishu:gw:user:u1", "gw", "u1", "u1", state.ProductModeNormal, agentproto.BackendCodex, codexRec.ID, "", "", "")
	app.mu.Lock()
	app.refreshCodexSurfaceRuntimeContractsLocked(cfg)
	surface := app.service.Surface("feishu:gw:user:u1")
	if surface == nil || surface.CodexConnectionContract == nil {
		app.mu.Unlock()
		t.Fatalf("expected initial CodexConnectionContract on surface, got %#v", surface)
	}
	prevContractID := surface.CodexConnectionContract.ConnectionContractID
	app.mu.Unlock()

	getRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/model-providers", "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("list providers failed: %d %s", getRec.Code, getRec.Body.String())
	}
	var listResp modelProvidersResponse
	if err := json.NewDecoder(getRec.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode providers: %v", err)
	}
	updateRec := performAdminRequestWithIfMatch(t, app, http.MethodPut, "/api/admin/model-providers/mp_codex", `{
		"baseURL": "https://new.example/v1",
		"apiKey": "sk-new"
	}`, listResp.Providers[0].ETag)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("update provider status = %d body=%s", updateRec.Code, updateRec.Body.String())
	}

	app.mu.Lock()
	defer app.mu.Unlock()
	if !surface.ContractRefreshPending {
		t.Fatalf("expected ContractRefreshPending=true after ModelProvider BaseURL/APIKey update")
	}
	if surface.CodexConnectionContract == nil || surface.CodexConnectionContract.ConnectionContractID == prevContractID {
		t.Fatalf("expected ConnectionContractID to change from %q, got %#v", prevContractID, surface.CodexConnectionContract)
	}
}

func TestAdminModelProviderUpdateEvictsIdleHeadlessRuntimesOnly(t *testing.T) {
	ocRec, err := config.PrepareOpenCodeAPIProfileCreate(nil, config.OpenCodeAPIProfileInput{
		Name:       "OC Chat",
		SourceKind: config.OpenCodeSourceKindProvider,
		ProviderID: "mp_chat",
		Model:      "qwen3-coder",
	})
	if err != nil {
		t.Fatalf("PrepareOpenCodeAPIProfileCreate: %v", err)
	}
	cfg := config.DefaultAppConfig()
	cfg.ModelProviders = []config.ModelProviderConfig{{
		ID:                   "mp_chat",
		Revision:             1,
		CredentialGeneration: 1,
		ConnectionGeneration: 1,
		Name:                 "Shared Chat",
		Protocol:             config.ModelProviderProtocolOpenAIChat,
		BaseURL:              "https://chat-v1.example/v1",
		APIKey:               "sk-v1",
	}}
	cfg.OpenCode.Profiles = []config.OpenCodeAPIProfileRecord{ocRec}
	cfg.DeepSeek.Profiles = []config.DeepSeekProfileConfig{{
		ID:         "dsp-bound",
		Name:       "DS Bound",
		SourceKind: config.DeepSeekSourceKindProvider,
		ProviderID: "mp_chat",
		Model:      "deepseek-chat",
	}}

	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	var stoppedPIDs []int
	app.stopProcess = func(pid int, _ time.Duration) error {
		stoppedPIDs = append(stoppedPIDs, pid)
		return nil
	}

	app.mu.Lock()
	app.managedHeadlessRuntime.Processes["inst-oc-idle"] = &headlessruntime.Process{InstanceID: "inst-oc-idle", Backend: agentproto.BackendOpenCode, PID: 101}
	app.service.UpsertInstance(&state.InstanceRecord{InstanceID: "inst-oc-idle", Backend: agentproto.BackendOpenCode, OpenCodeProfileID: ocRec.ID, Managed: true, Online: true, PID: 101})

	app.managedHeadlessRuntime.Processes["inst-ds-idle"] = &headlessruntime.Process{InstanceID: "inst-ds-idle", Backend: agentproto.BackendDeepSeek, PID: 102}
	app.service.UpsertInstance(&state.InstanceRecord{InstanceID: "inst-ds-idle", Backend: agentproto.BackendDeepSeek, DeepSeekProfileID: "dsp-bound", Managed: true, Online: true, PID: 102})

	app.managedHeadlessRuntime.Processes["inst-ds-busy"] = &headlessruntime.Process{InstanceID: "inst-ds-busy", Backend: agentproto.BackendDeepSeek, PID: 103}
	app.service.UpsertInstance(&state.InstanceRecord{InstanceID: "inst-ds-busy", Backend: agentproto.BackendDeepSeek, DeepSeekProfileID: "dsp-bound", ActiveTurnID: "turn-1", Managed: true, Online: true, PID: 103})

	app.managedHeadlessRuntime.Processes["inst-oc-other"] = &headlessruntime.Process{InstanceID: "inst-oc-other", Backend: agentproto.BackendOpenCode, PID: 104}
	app.service.UpsertInstance(&state.InstanceRecord{InstanceID: "inst-oc-other", Backend: agentproto.BackendOpenCode, OpenCodeProfileID: config.OpenCodeDefaultProfileID, Managed: true, Online: true, PID: 104})
	app.mu.Unlock()

	getRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/model-providers", "")
	var listResp modelProvidersResponse
	if err := json.NewDecoder(getRec.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode providers: %v", err)
	}
	updateRec := performAdminRequestWithIfMatch(t, app, http.MethodPut, "/api/admin/model-providers/mp_chat", `{
		"baseURL": "https://chat-v2.example/v1"
	}`, listResp.Providers[0].ETag)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("update provider status = %d body=%s", updateRec.Code, updateRec.Body.String())
	}

	if len(stoppedPIDs) != 2 {
		t.Fatalf("expected 2 idle bound instances evicted, stoppedPIDs=%v", stoppedPIDs)
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.managedHeadlessRuntime.Processes["inst-oc-idle"] != nil || app.managedHeadlessRuntime.Processes["inst-ds-idle"] != nil {
		t.Fatalf("expected idle bound processes deleted, got %#v", app.managedHeadlessRuntime.Processes)
	}
	if app.managedHeadlessRuntime.Processes["inst-ds-busy"] == nil || app.managedHeadlessRuntime.Processes["inst-oc-other"] == nil {
		t.Fatalf("expected busy and unrelated processes kept alive, got %#v", app.managedHeadlessRuntime.Processes)
	}
}

func TestAdminProviderAndOpenCodeProfileUpdatesSyncSurfacesAndEvict(t *testing.T) {
	ocRec, err := config.PrepareOpenCodeAPIProfileCreate(nil, config.OpenCodeAPIProfileInput{
		Name:       "OC Sync",
		SourceKind: config.OpenCodeSourceKindProvider,
		ProviderID: "mp_chat_sync",
		Model:      "qwen3-coder",
	})
	if err != nil {
		t.Fatalf("PrepareOpenCodeAPIProfileCreate: %v", err)
	}
	cfg := config.DefaultAppConfig()
	cfg.ModelProviders = []config.ModelProviderConfig{{
		ID:                   "mp_chat_sync",
		Revision:             1,
		CredentialGeneration: 1,
		ConnectionGeneration: 1,
		Name:                 "Sync Chat",
		Protocol:             config.ModelProviderProtocolOpenAIChat,
		BaseURL:              "https://sync-v1.example/v1",
		APIKey:               "sk-sync-v1",
	}}
	cfg.OpenCode.Profiles = []config.OpenCodeAPIProfileRecord{ocRec}

	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	var stoppedPIDs []int
	app.stopProcess = func(pid int, _ time.Duration) error {
		stoppedPIDs = append(stoppedPIDs, pid)
		return nil
	}

	wsBusy := evalSymlinkForTest(t, t.TempDir())
	app.mu.Lock()
	app.service.MaterializeSurfaceResumeWithOpenCodeProfile("surface-oc-busy", "gw-1", "chat-1", "user-1", state.ProductModeNormal, agentproto.BackendOpenCode, ocRec.ID, "", "")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:           "inst-oc-busy",
		Backend:              agentproto.BackendOpenCode,
		Source:               "headless",
		OpenCodeProfileID:    ocRec.ID,
		OpenCodeAdmissionRef: &state.OpenCodeAdmissionRef{ProfileRef: state.OpenCodeProfileRef{ID: ocRec.ID, Revision: ocRec.CurrentRevision}},
		WorkspaceRoot:        wsBusy,
		WorkspaceKey:         wsBusy,
		Managed:              true,
		Online:               true,
		PID:                  201,
		ActiveTurnID:         "turn-busy-1",
		Threads:              map[string]*state.ThreadRecord{"thread-oc-1": {ThreadID: "thread-oc-1", CWD: wsBusy, Loaded: true}},
	})
	app.managedHeadlessRuntime.Processes["inst-oc-busy"] = &headlessruntime.Process{InstanceID: "inst-oc-busy", Backend: agentproto.BackendOpenCode, PID: 201}
	sBusy := app.service.Surface("surface-oc-busy")
	sBusy.AttachedInstanceID = "inst-oc-busy"
	sBusy.ClaimedWorkspaceKey = wsBusy
	sBusy.SelectedThreadID = "thread-oc-1"
	sBusy.RouteMode = state.RouteModePinned
	sBusy.OpenCodeAdmissionRef = &state.OpenCodeAdmissionRef{
		ProfileRef: state.OpenCodeProfileRef{
			ID:       ocRec.ID,
			Revision: ocRec.CurrentRevision,
		},
	}

	app.service.MaterializeSurfaceResumeWithOpenCodeProfile("surface-oc-idle", "gw-1", "chat-3", "user-3", state.ProductModeNormal, agentproto.BackendOpenCode, ocRec.ID, "", "")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:        "inst-oc-idle",
		Backend:           agentproto.BackendOpenCode,
		Source:            "headless",
		OpenCodeProfileID: ocRec.ID,
		Managed:           true,
		Online:            true,
		PID:               202,
	})
	app.managedHeadlessRuntime.Processes["inst-oc-idle"] = &headlessruntime.Process{InstanceID: "inst-oc-idle", Backend: agentproto.BackendOpenCode, PID: 202}
	app.service.Surface("surface-oc-idle").AttachedInstanceID = "inst-oc-idle"

	app.service.MaterializeSurfaceResumeWithOpenCodeProfile("surface-oc-detached", "gw-1", "chat-2", "user-2", state.ProductModeNormal, agentproto.BackendOpenCode, ocRec.ID, "", "")
	sDet := app.service.Surface("surface-oc-detached")
	sDet.OpenCodeAdmissionRef = &state.OpenCodeAdmissionRef{
		ProfileRef: state.OpenCodeProfileRef{
			ID:       ocRec.ID,
			Revision: ocRec.CurrentRevision,
		},
	}
	app.mu.Unlock()

	provListRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/model-providers", "")
	var provList modelProvidersResponse
	_ = json.NewDecoder(provListRec.Body).Decode(&provList)
	provPutRec := performAdminRequestWithIfMatch(t, app, http.MethodPut, "/api/admin/model-providers/mp_chat_sync", `{"baseURL":"https://sync-v2.example/v1"}`, provList.Providers[0].ETag)
	if provPutRec.Code != http.StatusOK {
		t.Fatalf("update provider status = %d body=%s", provPutRec.Code, provPutRec.Body.String())
	}

	app.mu.Lock()
	sBusyAfterProv := app.service.Surface("surface-oc-busy")
	busyPendingProv := sBusyAfterProv.ContractRefreshPending
	busyInstProv := sBusyAfterProv.ContractRefreshInstanceID
	idleEvictedProv := app.managedHeadlessRuntime.Processes["inst-oc-idle"] == nil
	app.mu.Unlock()
	if !idleEvictedProv {
		t.Fatal("expected idle OpenCode runtime evicted immediately on bound provider update")
	}
	if !busyPendingProv || busyInstProv != "inst-oc-busy" {
		t.Fatalf("expected busy OpenCode surface marked ContractRefreshPending=true instance=inst-oc-busy, got pending=%v inst=%q", busyPendingProv, busyInstProv)
	}

	// Finish turn and send message -> must trigger headless restart for inst-oc-busy and clear flags.
	app.mu.Lock()
	app.service.Instance("inst-oc-busy").ActiveTurnID = ""
	eventsProv := app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-oc-busy",
		GatewayID:        "gw-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-oc-1",
		Text:             "resume with new provider",
	})
	sBusyPostProv := app.service.Surface("surface-oc-busy")
	pendingClearedProv := !sBusyPostProv.ContractRefreshPending && sBusyPostProv.ContractRefreshInstanceID == ""
	pendingTextSaved := sBusyPostProv.PendingTextInput != nil && sBusyPostProv.PendingTextInput.Text == "resume with new provider"
	pendingHeadlessOK := sBusyPostProv.PendingHeadless != nil && sBusyPostProv.PendingHeadless.OpenCodeProfileID == ocRec.ID
	app.mu.Unlock()
	if !pendingClearedProv || !pendingTextSaved || !pendingHeadlessOK {
		t.Fatalf("expected ContractRefreshPending cleared and PendingTextInput/PendingHeadless queued, got pending=%v inst=%q text=%#v headless=%#v", sBusyPostProv.ContractRefreshPending, sBusyPostProv.ContractRefreshInstanceID, sBusyPostProv.PendingTextInput, sBusyPostProv.PendingHeadless)
	}
	restartedProv := false
	for _, ev := range eventsProv {
		if ev.DaemonCommand != nil && ev.DaemonCommand.Kind == control.DaemonCommandStartHeadless && ev.DaemonCommand.SurfaceSessionID == "surface-oc-busy" && ev.DaemonCommand.OpenCodeProfileID == ocRec.ID {
			restartedProv = true
		}
	}
	if !restartedProv {
		t.Fatalf("expected DaemonCommandStartHeadless restarting surface-oc-busy after turn finishes, got events=%#v", eventsProv)
	}

	// Attach a new busy instance and update OpenCode profile -> evicts idle, marks busy & updates OpenCodeAdmissionRef on both.
	app.mu.Lock()
	sBusyPostProv.PendingHeadless = nil
	sBusyPostProv.PendingTextInput = nil
	sBusyPostProv.AttachedInstanceID = "inst-oc-busy-2"
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:           "inst-oc-busy-2",
		Backend:              agentproto.BackendOpenCode,
		Source:               "headless",
		OpenCodeProfileID:    ocRec.ID,
		OpenCodeAdmissionRef: &state.OpenCodeAdmissionRef{ProfileRef: state.OpenCodeProfileRef{ID: ocRec.ID, Revision: ocRec.CurrentRevision}},
		WorkspaceRoot:        wsBusy,
		WorkspaceKey:         wsBusy,
		Managed:              true,
		Online:               true,
		PID:                  203,
		ActiveTurnID:         "turn-busy-2",
		Threads:              map[string]*state.ThreadRecord{"thread-oc-1": {ThreadID: "thread-oc-1", CWD: wsBusy, Loaded: true}},
	})
	app.managedHeadlessRuntime.Processes["inst-oc-busy-2"] = &headlessruntime.Process{InstanceID: "inst-oc-busy-2", Backend: agentproto.BackendOpenCode, PID: 203}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:        "inst-oc-idle-2",
		Backend:           agentproto.BackendOpenCode,
		Source:            "headless",
		OpenCodeProfileID: ocRec.ID,
		Managed:           true,
		Online:            true,
		PID:               204,
	})
	app.managedHeadlessRuntime.Processes["inst-oc-idle-2"] = &headlessruntime.Process{InstanceID: "inst-oc-idle-2", Backend: agentproto.BackendOpenCode, PID: 204}
	app.mu.Unlock()

	ocListRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/opencode/profiles", "")
	var ocList opencodeProfilesResponse
	_ = json.NewDecoder(ocListRec.Body).Decode(&ocList)
	ocETag := ""
	for _, p := range ocList.Profiles {
		if p.ID == ocRec.ID {
			ocETag = p.ETag
			break
		}
	}
	ocPutRec := performAdminRequestWithIfMatch(t, app, http.MethodPut, "/api/admin/opencode/profiles/"+ocRec.ID, `{"model":"qwen3-max"}`, ocETag)
	if ocPutRec.Code != http.StatusOK {
		t.Fatalf("update opencode profile status = %d body=%s", ocPutRec.Code, ocPutRec.Body.String())
	}

	app.mu.Lock()
	sBusyAfterOC := app.service.Surface("surface-oc-busy")
	sDetAfter := app.service.Surface("surface-oc-detached")
	evictedIdle2 := app.managedHeadlessRuntime.Processes["inst-oc-idle-2"] == nil
	busy2Kept := app.managedHeadlessRuntime.Processes["inst-oc-busy-2"] != nil
	app.mu.Unlock()
	if !evictedIdle2 || !busy2Kept {
		t.Fatalf("expected idle-2 evicted (%v) and busy-2 kept (%v)", evictedIdle2, busy2Kept)
	}
	if !sBusyAfterOC.ContractRefreshPending || sBusyAfterOC.ContractRefreshInstanceID != "inst-oc-busy-2" {
		t.Fatalf("expected busy surface ContractRefreshPending=true instance=inst-oc-busy-2, got pending=%v inst=%q", sBusyAfterOC.ContractRefreshPending, sBusyAfterOC.ContractRefreshInstanceID)
	}
	if sBusyAfterOC.OpenCodeAdmissionRef == nil || sBusyAfterOC.OpenCodeAdmissionRef.ProfileRef.Revision <= ocRec.CurrentRevision {
		t.Fatalf("expected attached OpenCode surface admission revision bumped > %d, got %#v", ocRec.CurrentRevision, sBusyAfterOC.OpenCodeAdmissionRef)
	}
	if sDetAfter.OpenCodeAdmissionRef == nil || sDetAfter.OpenCodeAdmissionRef.ProfileRef.Revision <= ocRec.CurrentRevision {
		t.Fatalf("expected detached OpenCode surface admission revision bumped > %d, got %#v", ocRec.CurrentRevision, sDetAfter.OpenCodeAdmissionRef)
	}
}

func TestAdminModelProviderDeleteBlockedByRetainedCodexRevision(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.ModelProviders = []config.ModelProviderConfig{
		{
			ID:                   "mp_rev1",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Provider Rev1",
			Protocol:             config.ModelProviderProtocolOpenAIResponses,
			BaseURL:              "https://rev1.example/v1",
			APIKey:               "sk-rev1",
		},
		{
			ID:                   "mp_rev2",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Provider Rev2",
			Protocol:             config.ModelProviderProtocolOpenAIResponses,
			BaseURL:              "https://rev2.example/v1",
			APIKey:               "sk-rev2",
		},
	}
	cfg.Codex.Profiles = []config.CodexAPIProfileRecord{{
		ID:              "cp_multi_rev",
		CurrentRevision: 2,
		Revisions: []config.CodexAPIProfileSecretConfig{
			{
				ID:                   "cp_multi_rev",
				Revision:             1,
				CredentialGeneration: 1,
				ConnectionGeneration: 1,
				Kind:                 config.CodexProfileKindAPI,
				ProviderID:           "mp_rev1",
				Name:                 "Codex Rev1",
				Model:                "gpt-5.4",
			},
			{
				ID:                   "cp_multi_rev",
				Revision:             2,
				CredentialGeneration: 2,
				ConnectionGeneration: 2,
				Kind:                 config.CodexProfileKindAPI,
				ProviderID:           "mp_rev2",
				Name:                 "Codex Rev2",
				Model:                "gpt-5.4",
			},
		},
	}}

	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	listRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/model-providers", "")
	var listResp modelProvidersResponse
	_ = json.NewDecoder(listRec.Body).Decode(&listResp)
	var rev1ETag string
	for _, p := range listResp.Providers {
		if p.ID == "mp_rev1" {
			rev1ETag = p.ETag
			break
		}
	}
	delRec := performAdminRequestWithIfMatch(t, app, http.MethodDelete, "/api/admin/model-providers/mp_rev1", "", rev1ETag)
	if delRec.Code != http.StatusConflict || !strings.Contains(delRec.Body.String(), "model_provider_in_use") {
		t.Fatalf("expected 409 model_provider_in_use for retained Codex revision 1, got %d body=%s", delRec.Code, delRec.Body.String())
	}
}
