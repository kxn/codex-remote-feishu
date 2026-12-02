package daemon

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestPrepareAntigravityTeamLaunchProfileAndLegacyFallback(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Antigravity.PromptInjectionMode = config.AntigravityPromptInjectionAppend
	cfg.Antigravity.Profiles = []config.AntigravityProfileConfig{
		{
			ID:              "agp_architect",
			Name:            "架构师",
			Model:           "gemini-2.5-pro",
			ReasoningEffort: "high",
			Instruction:     "优先检查接口边界",
		},
	}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	stateDir := t.TempDir()

	// 1. Named agp_ profile injects profileID, model, effort, and merges instruction + standingPrompt.
	env, _, err := prepareAntigravityTeamLaunch(app, nil, stateDir, team.CarrierLaunchRequest{
		ProjectID:      "p1",
		RoleID:         "arch",
		InstanceID:     "inst-1",
		ModelProfile:   "agp_architect",
		StandingPrompt: "遵循团队规范",
	})
	if err != nil {
		t.Fatalf("prepareAntigravityTeamLaunch(agp_architect): %v", err)
	}
	if got := envLookup(env, config.AntigravityRuntimeProfileIDEnv); got != "agp_architect" {
		t.Fatalf("profile id env = %q, want agp_architect", got)
	}
	if got := envLookup(env, config.AntigravityModelEnv); got != "gemini-2.5-pro" {
		t.Fatalf("model env = %q, want gemini-2.5-pro", got)
	}
	if got := envLookup(env, config.AntigravityEffortEnv); got != "high" {
		t.Fatalf("effort env = %q, want high", got)
	}
	if got := envLookup(env, config.AntigravityAppendSystemPromptEnv); !strings.Contains(got, "优先检查接口边界") || !strings.Contains(got, "遵循团队规范") {
		t.Fatalf("expected merged append prompt, got %q", got)
	}

	// 2. Missing explicit agp_ fails closed.
	if _, _, err := prepareAntigravityTeamLaunch(app, nil, stateDir, team.CarrierLaunchRequest{
		ProjectID:    "p1",
		RoleID:       "arch",
		InstanceID:   "inst-2",
		ModelProfile: "agp_missing",
	}); err == nil {
		t.Fatalf("expected missing agp_missing profile to fail closed")
	}

	// 3. Legacy raw Antigravity model ID falls back gracefully (Pitfall #6).
	legacyEnv, _, err := prepareAntigravityTeamLaunch(app, nil, stateDir, team.CarrierLaunchRequest{
		ProjectID:    "p1",
		RoleID:       "coder",
		InstanceID:   "inst-3",
		ModelProfile: "gemini-4-neon",
	})
	if err != nil {
		t.Fatalf("prepareAntigravityTeamLaunch(legacy): %v", err)
	}
	if got := envLookup(legacyEnv, config.AntigravityModelEnv); got != "gemini-4-neon" {
		t.Fatalf("legacy model fallback env = %q, want gemini-4-neon", got)
	}
}

func TestTeamProfileFingerprintInvalidatesWarmSlotOnProviderEdit(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.ModelProviders = []config.ModelProviderConfig{
		{
			ID:                   "mp_oc_shared",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Shared Chat",
			Protocol:             config.ModelProviderProtocolOpenAIChat,
			BaseURL:              "https://one.example/v1",
			APIKey:               "sk-one",
		},
	}
	cfg.DeepSeek.Profiles = []config.DeepSeekProfileConfig{
		{
			ID:         "ds-team",
			Name:       "DS Team",
			SourceKind: config.DeepSeekSourceKindProvider,
			ProviderID: "mp_oc_shared",
			Model:      "deepseek-chat",
		},
	}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	fp1 := teamProfileFingerprint(app, agentproto.BackendDeepSeek, "ds-team")
	if fp1 == "" {
		t.Fatalf("expected non-empty profile fingerprint")
	}

	rt := &TeamCarrierRuntime{
		app:          app,
		idleSlots:    map[string]*teamCarrierSlot{},
		carrierSlots: map[string]*teamCarrierSlot{},
		slots:        map[string]*teamCarrierSlot{},
	}
	wsDir := t.TempDir()
	key := warmSlotKey("p1", "role-ds", "", false)
	rt.idleSlots[key] = &teamCarrierSlot{
		projectID:          "p1",
		roleID:             "role-ds",
		instanceID:         "old-inst",
		carrierInstanceID:  "old-carrier",
		backend:            agentproto.BackendDeepSeek,
		modelProfile:       "ds-team",
		profileFingerprint: fp1,
		worktreePath:       wsDir,
		worktreeInfo:       statOptionalDir(wsDir),
		tokenFilePath:      "/tmp/tok",
		connID:             42,
		pid:                999,
		idle:               true,
	}

	// Update linked ModelProvider -> fingerprint must change & warm slot must NOT be reused!
	updRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/model-providers/mp_oc_shared", `{
		"baseURL": "https://two.example/v1",
		"apiKey": "sk-two"
	}`)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update provider status = %d body=%s", updRec.Code, updRec.Body.String())
	}
	fp2 := teamProfileFingerprint(app, agentproto.BackendDeepSeek, "ds-team")
	if fp2 == fp1 {
		t.Fatalf("expected fingerprint to change after provider edit, got identical %q", fp2)
	}

	if _, reused := rt.tryAcquireWarmSlot(team.CarrierLaunchRequest{
		ProjectID:     "p1",
		RoleID:        "role-ds",
		InstanceID:    "new-inst",
		Backend:       agentproto.BackendDeepSeek,
		ModelProfile:  "ds-team",
		WorktreePath:  wsDir,
		TokenFilePath: "/tmp/tok",
	}, agentproto.BackendDeepSeek, nil); reused {
		t.Fatalf("expected warm slot to be retired after linked ModelProvider edit")
	}
}

func TestHarnessDerivedAndProviderProfilesAcrossAllFourHarnesses(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.ModelProviders = []config.ModelProviderConfig{
		{
			ID: "mp_resp", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1,
			Name: "OpenAI Responses", Protocol: config.ModelProviderProtocolOpenAIResponses,
			BaseURL: "https://resp.example/v1", APIKey: "sk-resp",
		},
		{
			ID: "mp_ant", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1,
			Name: "Anthropic", Protocol: config.ModelProviderProtocolAnthropicMessages,
			BaseURL: "https://ant.example", APIKey: "sk-ant",
		},
		{
			ID: "mp_gem", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1,
			Name: "Gemini", Protocol: config.ModelProviderProtocolGoogleGemini,
			APIKey: "AIza-gem",
		},
		{
			ID: "mp_chat", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1,
			Name: "OpenAI Chat", Protocol: config.ModelProviderProtocolOpenAIChat,
			BaseURL: "https://chat.example/v1", APIKey: "sk-chat", ExtraModels: []string{"deepseek-reasoner"},
		},
	}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	// 1. Codex: create derived native + provider-backed API profile.
	cNative := performAdminRequest(t, app, http.MethodPost, "/api/admin/codex/profiles", `{
		"kind": "native",
		"name": "Codex Native High",
		"model": "gpt-5.4",
		"reasoningEffort": "high"
	}`)
	if cNative.Code != http.StatusCreated {
		t.Fatalf("create codex derived native status = %d body=%s", cNative.Code, cNative.Body.String())
	}
	cProv := performAdminRequest(t, app, http.MethodPost, "/api/admin/codex/profiles", `{
		"kind": "api",
		"providerId": "mp_resp",
		"name": "Codex From Provider",
		"model": "gpt-5.4"
	}`)
	if cProv.Code != http.StatusCreated {
		t.Fatalf("create codex provider profile status = %d body=%s", cProv.Code, cProv.Body.String())
	}
	var cProvResp codexProfileResponse
	_ = json.NewDecoder(cProv.Body).Decode(&cProvResp)
	if cProvResp.Profile.ProviderID != "mp_resp" || cProvResp.Profile.ProviderProtocol != config.ModelProviderProtocolOpenAIResponses || !cProvResp.Profile.Available {
		t.Fatalf("unexpected codex provider summary: %#v", cProvResp.Profile)
	}

	// 2. Claude: multiple named inherit profiles + provider profile + reject incompatible provider.
	for _, nm := range []string{"Inherit Alpha", "Inherit Beta"} {
		rec := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{
			"name": "`+nm+`",
			"authMode": "inherit",
			"model": "claude-sonnet-4-5"
		}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create claude inherit %q status = %d body=%s", nm, rec.Code, rec.Body.String())
		}
	}
	clBad := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{
		"name": "Bad Proto",
		"authMode": "provider",
		"providerId": "mp_gem"
	}`)
	if clBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 binding gemini provider to claude, got %d body=%s", clBad.Code, clBad.Body.String())
	}

	// 3. OpenCode: native (validates provider/model & forces inherit data isolation) + Gemini provider.
	ocBadNative := performAdminRequest(t, app, http.MethodPost, "/api/admin/opencode/profiles", `{
		"name": "OC Native Invalid",
		"sourceKind": "native",
		"model": "bare-model-without-slash"
	}`)
	if ocBadNative.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 invalid native model ref, got %d body=%s", ocBadNative.Code, ocBadNative.Body.String())
	}
	ocNative := performAdminRequest(t, app, http.MethodPost, "/api/admin/opencode/profiles", `{
		"name": "OC Native Valid",
		"sourceKind": "native",
		"model": "openai/gpt-5",
		"dataIsolationMode": "process"
	}`)
	if ocNative.Code != http.StatusCreated {
		t.Fatalf("create opencode native status = %d body=%s", ocNative.Code, ocNative.Body.String())
	}
	var ocNativeResp opencodeProfileResponse
	_ = json.NewDecoder(ocNative.Body).Decode(&ocNativeResp)
	if ocNativeResp.Profile.SourceKind != config.OpenCodeSourceKindNative || ocNativeResp.Profile.DataIsolationMode != config.OpenCodeDataIsolationInherit {
		t.Fatalf("expected native profile with forced inherit isolation, got %#v", ocNativeResp.Profile)
	}
	ocGem := performAdminRequest(t, app, http.MethodPost, "/api/admin/opencode/profiles", `{
		"name": "OC Gemini",
		"sourceKind": "provider",
		"providerId": "mp_gem",
		"model": "gemini-2.5-pro"
	}`)
	if ocGem.Code != http.StatusCreated {
		t.Fatalf("create opencode gemini status = %d body=%s", ocGem.Code, ocGem.Body.String())
	}

	// 4. DeepSeek: derived native + openai_chat provider expanding ExtraModels.
	dsNative := performAdminRequest(t, app, http.MethodPost, "/api/admin/deepseek/profiles", `{
		"name": "DS Native Pro",
		"sourceKind": "native",
		"model": "deepseek-chat",
		"reasoningEffort": "high"
	}`)
	if dsNative.Code != http.StatusCreated {
		t.Fatalf("create deepseek native status = %d body=%s", dsNative.Code, dsNative.Body.String())
	}
	dsProv := performAdminRequest(t, app, http.MethodPost, "/api/admin/deepseek/profiles", `{
		"name": "DS Chat Provider",
		"sourceKind": "provider",
		"providerId": "mp_chat",
		"model": "deepseek-chat"
	}`)
	if dsProv.Code != http.StatusCreated {
		t.Fatalf("create deepseek provider status = %d body=%s", dsProv.Code, dsProv.Body.String())
	}
	var dsProvResp deepSeekProfileResponse
	_ = json.NewDecoder(dsProv.Body).Decode(&dsProvResp)
	if dsProvResp.Profile.ProviderID != "mp_chat" || len(dsProvResp.Profile.ExtraModels) != 1 || dsProvResp.Profile.ExtraModels[0] != "deepseek-reasoner" {
		t.Fatalf("expected expanded ExtraModels + providerId on deepseek view, got %#v", dsProvResp.Profile)
	}
}

func TestTeamProfileFingerprintChangesOnCodexClaudeContextPreference(t *testing.T) {
	cfg := config.DefaultAppConfig()
	codexRec, err := config.PrepareCodexAPIProfileCreate(nil, config.CodexAPIProfileInput{
		Kind: config.CodexProfileKindAPI, Name: "CX Pref", BaseURL: "https://cx.example/v1", APIKey: "sk-cx", Model: "gpt-5.4",
	})
	if err != nil {
		t.Fatalf("PrepareCodexAPIProfileCreate: %v", err)
	}
	cfg.Codex.Profiles = []config.CodexAPIProfileRecord{codexRec}
	cfg.Claude.Profiles = []config.ClaudeProfileConfig{
		{ID: "cl-pref", Name: "CL Pref", AuthMode: config.ClaudeAuthModeAuthToken, BaseURL: "https://cl.example", AuthToken: "sk-cl", Model: "claude-sonnet-4-5"},
	}

	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	prefStore, err := app.profileContextPreferenceStore()
	if err != nil {
		t.Fatalf("profileContextPreferenceStore: %v", err)
	}
	if err := prefStore.ApplyInitialPreferences(
		map[string]string{codexRec.ID: state.CodexContextModeDefault},
		map[string]string{"cl-pref": state.ClaudeContextModeDefault},
	); err != nil {
		t.Fatalf("ApplyInitialPreferences: %v", err)
	}

	cxBefore := teamProfileFingerprint(app, agentproto.BackendCodex, codexRec.ID)
	clBefore := teamProfileFingerprint(app, agentproto.BackendClaude, "cl-pref")

	cxPref, ok := prefStore.CodexCurrent(codexRec.ID)
	if !ok {
		t.Fatalf("expected CodexCurrent preference for %s", codexRec.ID)
	}
	clPref, ok := prefStore.ClaudeCurrent("cl-pref")
	if !ok {
		t.Fatalf("expected ClaudeCurrent preference for cl-pref")
	}
	if _, _, err := prefStore.UpdateCodex(codexRec.ID, state.CodexContextModeExtended, cxPref.ETag); err != nil {
		t.Fatalf("UpdateCodex: %v", err)
	}
	if _, _, err := prefStore.UpdateClaude("cl-pref", state.ClaudeContextModeExtended, clPref.ETag); err != nil {
		t.Fatalf("UpdateClaude: %v", err)
	}

	cxAfter := teamProfileFingerprint(app, agentproto.BackendCodex, codexRec.ID)
	clAfter := teamProfileFingerprint(app, agentproto.BackendClaude, "cl-pref")
	if cxAfter == cxBefore {
		t.Fatalf("expected Codex teamProfileFingerprint to change on context preference mode update (%q)", cxBefore)
	}
	if clAfter == clBefore {
		t.Fatalf("expected Claude teamProfileFingerprint to change on context preference mode update (%q)", clBefore)
	}
}

func TestPrepareAntigravityTeamLaunchStripsInheritedEnvAndOAuthFingerprintTracksState(t *testing.T) {
	cfg := config.DefaultAppConfig()
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	if app.codexOAuthProfileState.store == nil {
		app.SetHeadlessRuntime(HeadlessRuntimeConfig{
			CodexRealBinary: "fake-codex",
			Paths:           relayruntime.Paths{StateDir: t.TempDir()},
		})
	}
	baseEnv := []string{
		config.AntigravityModelEnv + "=stale-model",
		config.AntigravityEffortEnv + "=minimal",
	}
	env, _, err := prepareAntigravityTeamLaunch(app, baseEnv, t.TempDir(), team.CarrierLaunchRequest{
		ProjectID:    "p1",
		RoleID:       "role-default",
		InstanceID:   "inst-default",
		ModelProfile: config.AntigravityDefaultProfileID,
	})
	if err != nil {
		t.Fatalf("prepareAntigravityTeamLaunch: %v", err)
	}
	if v := envutil.LookupOrEmpty(env, config.AntigravityModelEnv); v != "" {
		t.Fatalf("expected %s stripped from default Antigravity launch, got %q", config.AntigravityModelEnv, v)
	}
	if v := envutil.LookupOrEmpty(env, config.AntigravityEffortEnv); v != "" {
		t.Fatalf("expected %s stripped from default Antigravity launch, got %q", config.AntigravityEffortEnv, v)
	}

	if _, _, err := app.codexOAuthProfileState.store.ApplyProbe(testDetectedOAuthObservation(), time.Now().UTC(), "lc-1", false); err != nil {
		t.Fatalf("ApplyProbe(1): %v", err)
	}
	app.codexOAuthProfileState.probeCompleted = true
	fpBefore := teamProfileFingerprint(app, agentproto.BackendCodex, state.OAuthCodexProfileID)
	if _, _, err := app.codexOAuthProfileState.store.ApplyProbe(testDetectedOAuthObservation(), time.Now().UTC().Add(time.Second), "lc-2", true); err != nil {
		t.Fatalf("ApplyProbe(2): %v", err)
	}
	fpAfter := teamProfileFingerprint(app, agentproto.BackendCodex, state.OAuthCodexProfileID)
	if fpAfter == fpBefore {
		t.Fatalf("expected Codex OAuth teamProfileFingerprint to change on state update (%q)", fpBefore)
	}
}
