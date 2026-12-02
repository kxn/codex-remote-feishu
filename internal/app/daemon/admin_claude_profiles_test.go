package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/botcapabilitysettings"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/claudeworkspaceprofile"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestAdminClaudeContextPreferenceUsesIndependentItemETag(t *testing.T) {
	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	list := performAdminRequest(t, app, http.MethodGet, "/api/admin/claude/profiles", "")
	if list.Code != http.StatusOK {
		t.Fatalf("initial list status = %d body=%s", list.Code, list.Body.String())
	}
	var listed claudeProfilesResponse
	if err := json.NewDecoder(list.Body).Decode(&listed); err != nil {
		t.Fatalf("decode initial list: %v", err)
	}
	if len(listed.Profiles) != 1 || listed.Profiles[0].ContextPreference.Revision != 1 || listed.Profiles[0].ContextPreference.ETag == "" {
		t.Fatalf("default Claude preference missing: %#v", listed.Profiles)
	}
	preference := listed.Profiles[0].ContextPreference
	path := "/api/admin/claude/profiles/default/context-preference"
	missing := performAdminRequest(t, app, http.MethodPut, path, `{"mode":"extended_1m"}`)
	if missing.Code != http.StatusPreconditionRequired {
		t.Fatalf("missing precondition status = %d body=%s", missing.Code, missing.Body.String())
	}
	assertAdminAPIErrorCode(t, missing, "profile_preference_revision_required")
	stale := performAdminRequestWithIfMatch(t, app, http.MethodPut, path, `{"mode":"extended_1m"}`, `"stale"`)
	if stale.Code != http.StatusPreconditionFailed || stale.Header().Get("ETag") != preference.ETag {
		t.Fatalf("stale precondition status = %d etag=%q body=%s", stale.Code, stale.Header().Get("ETag"), stale.Body.String())
	}
	staleError := assertAdminAPIErrorCode(t, stale, "profile_preference_revision_conflict")
	if staleError.Details == nil {
		t.Fatalf("stale preference omitted current state: %s", stale.Body.String())
	}
	updated := performAdminRequestWithIfMatch(t, app, http.MethodPut, path, `{"mode":"extended_1m"}`, preference.ETag)
	if updated.Code != http.StatusOK {
		t.Fatalf("context update status = %d body=%s", updated.Code, updated.Body.String())
	}
	var response claudeContextPreferenceResponse
	if err := json.NewDecoder(updated.Body).Decode(&response); err != nil {
		t.Fatalf("decode context update: %v", err)
	}
	if response.ContextPreference.Revision != 2 || response.ContextPreference.Mode != state.ClaudeContextModeExtended {
		t.Fatalf("unexpected context update: %#v", response.ContextPreference)
	}
	if response.ContextPreference.ETag == preference.ETag || updated.Header().Get("ETag") != response.ContextPreference.ETag {
		t.Fatalf("context ETag did not advance: old=%q response=%#v header=%q", preference.ETag, response, updated.Header().Get("ETag"))
	}

	reverted := performAdminRequestWithIfMatch(t, app, http.MethodPut, path, `{"mode":"claude_default"}`, response.ContextPreference.ETag)
	if reverted.Code != http.StatusOK {
		t.Fatalf("revert to claude_default status = %d body=%s", reverted.Code, reverted.Body.String())
	}
	var revertedResp claudeContextPreferenceResponse
	if err := json.NewDecoder(reverted.Body).Decode(&revertedResp); err != nil {
		t.Fatalf("decode revert: %v", err)
	}
	if revertedResp.ContextPreference.Mode != state.ClaudeContextModeDefault {
		t.Fatalf("reverted Mode = %q, want %q", revertedResp.ContextPreference.Mode, state.ClaudeContextModeDefault)
	}

	legacyCompat := performAdminRequestWithIfMatch(t, app, http.MethodPut, path, `{"mode":"default"}`, revertedResp.ContextPreference.ETag)
	if legacyCompat.Code != http.StatusOK {
		t.Fatalf("legacy default compat status = %d body=%s", legacyCompat.Code, legacyCompat.Body.String())
	}

	create := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{"name":"DevSeek","model":"claude-sonnet-4-5"}`)
	if create.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", create.Code, create.Body.String())
	}
	var created claudeProfileResponse
	if err := json.NewDecoder(create.Body).Decode(&created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if created.Profile.ContextPreference.Revision != 1 || created.Profile.ContextPreference.ETag == "" {
		t.Fatalf("Claude write response omitted context preference: %#v", created.Profile)
	}
}

func TestAdminClaudeProfilesCRUDAndRedaction(t *testing.T) {
	app, configPath := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	createRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{
  "name":"DevSeek",
  "baseURL":"https://proxy.internal/v1",
  "authToken":"secret-token",
  "model":"mimo-v2.5-pro",
  "smallModel":"mimo-v2.5-haiku",
  "reasoningEffort":"HIGH"
}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201 body=%s", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), "secret-token") {
		t.Fatalf("create response leaked auth token: %s", createRec.Body.String())
	}
	var createResp claudeProfileResponse
	if err := json.NewDecoder(createRec.Body).Decode(&createResp); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if createResp.Profile.ID != "devseek" || !createResp.Profile.HasAuthToken || createResp.Profile.ReasoningEffort != "high" || createResp.Profile.BuiltIn || createResp.Profile.ReadOnly {
		t.Fatalf("unexpected create response: %#v", createResp.Profile)
	}
	if got := app.service.ClaudeProfiles(); len(got) != 2 || got[1].ID != "devseek" || got[1].ReasoningEffort != "high" {
		t.Fatalf("expected runtime catalog to include default + devseek after create, got %#v", got)
	}

	retryRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{
  "name":"DevSeek",
  "baseURL":"https://proxy.retry/v1",
  "model":"mimo-v2.5-pro"
}`)
	if retryRec.Code != http.StatusCreated {
		t.Fatalf("retry create status = %d, want 201 body=%s", retryRec.Code, retryRec.Body.String())
	}

	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath after retry create: %v", err)
	}
	if len(loaded.Config.Claude.Profiles) != 1 {
		t.Fatalf("expected idempotent same-name create to keep one profile, got %#v", loaded.Config.Claude.Profiles)
	}
	if loaded.Config.Claude.Profiles[0].AuthToken != "secret-token" || loaded.Config.Claude.Profiles[0].BaseURL != "https://proxy.retry/v1" || loaded.Config.Claude.Profiles[0].ReasoningEffort != "high" {
		t.Fatalf("expected retry create to update visible fields and keep token, got %#v", loaded.Config.Claude.Profiles)
	}

	listRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/claude/profiles", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200 body=%s", listRec.Code, listRec.Body.String())
	}
	var listResp claudeProfilesResponse
	if err := json.NewDecoder(listRec.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(listResp.Profiles) != 2 {
		t.Fatalf("expected default + custom profile, got %#v", listResp.Profiles)
	}
	if listResp.Profiles[0].ID != config.ClaudeDefaultProfileID || !listResp.Profiles[0].BuiltIn || !listResp.Profiles[0].ReadOnly || listResp.Profiles[0].Persisted {
		t.Fatalf("unexpected built-in default profile view: %#v", listResp.Profiles[0])
	}
	if listResp.Profiles[1].ID != "devseek" || listResp.Profiles[1].BaseURL != "https://proxy.retry/v1" || listResp.Profiles[1].ReasoningEffort != "high" || !listResp.Profiles[1].Persisted {
		t.Fatalf("unexpected custom profile view: %#v", listResp.Profiles[1])
	}

	configRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/config", "")
	if configRec.Code != http.StatusOK {
		t.Fatalf("config status = %d, want 200 body=%s", configRec.Code, configRec.Body.String())
	}
	if strings.Contains(configRec.Body.String(), "secret-token") {
		t.Fatalf("config response leaked auth token: %s", configRec.Body.String())
	}
	var configResp adminConfigResponse
	if err := json.NewDecoder(configRec.Body).Decode(&configResp); err != nil {
		t.Fatalf("decode config response: %v", err)
	}
	if len(configResp.Config.Claude.Profiles) != 1 || !configResp.Config.Claude.Profiles[0].HasAuthToken {
		t.Fatalf("unexpected redacted claude config: %#v", configResp.Config.Claude)
	}

	updateRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/claude/profiles/devseek", `{
  "name":"DevSeek 2",
  "baseURL":"https://proxy.second/v1",
  "model":"",
  "smallModel":"",
  "reasoningEffort":""
}`)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("update status = %d, want 200 body=%s", updateRec.Code, updateRec.Body.String())
	}
	var updateResp claudeProfileResponse
	if err := json.NewDecoder(updateRec.Body).Decode(&updateResp); err != nil {
		t.Fatalf("decode update response: %v", err)
	}
	if updateResp.Profile.ID != "devseek-2" || updateResp.Profile.Name != "DevSeek 2" || updateResp.Profile.AuthMode != config.ClaudeAuthModeAuthToken || !updateResp.Profile.HasAuthToken {
		t.Fatalf("unexpected update response: %#v", updateResp.Profile)
	}
	if updateResp.Profile.BaseURL != "https://proxy.second/v1" || updateResp.Profile.Model != "" || updateResp.Profile.SmallModel != "" || updateResp.Profile.ReasoningEffort != "" {
		t.Fatalf("expected cleared override fields, got %#v", updateResp.Profile)
	}
	if got := app.service.ClaudeProfiles(); len(got) != 2 || got[1].ID != "devseek-2" || got[1].Name != "DevSeek 2" || got[1].ReasoningEffort != "" {
		t.Fatalf("expected runtime catalog to reflect update, got %#v", got)
	}

	loaded, err = config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath after update: %v", err)
	}
	if len(loaded.Config.Claude.Profiles) != 1 {
		t.Fatalf("unexpected profile count after update: %#v", loaded.Config.Claude.Profiles)
	}
	if loaded.Config.Claude.Profiles[0].ID != "devseek-2" || loaded.Config.Claude.Profiles[0].AuthToken != "secret-token" || loaded.Config.Claude.Profiles[0].BaseURL != "https://proxy.second/v1" {
		t.Fatalf("expected renamed profile to keep token and update base settings, got %#v", loaded.Config.Claude.Profiles[0])
	}

	readOnlyRec := performAdminRequest(t, app, http.MethodDelete, "/api/admin/claude/profiles/default", "")
	if readOnlyRec.Code != http.StatusConflict {
		t.Fatalf("default delete status = %d, want 409 body=%s", readOnlyRec.Code, readOnlyRec.Body.String())
	}

	deleteRec := performAdminRequest(t, app, http.MethodDelete, "/api/admin/claude/profiles/devseek-2", "")
	if deleteRec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, want 204 body=%s", deleteRec.Code, deleteRec.Body.String())
	}

	listRec = performAdminRequest(t, app, http.MethodGet, "/api/admin/claude/profiles", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("final list status = %d, want 200 body=%s", listRec.Code, listRec.Body.String())
	}
	if err := json.NewDecoder(listRec.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode final list response: %v", err)
	}
	if len(listResp.Profiles) != 1 || listResp.Profiles[0].ID != config.ClaudeDefaultProfileID {
		t.Fatalf("expected only built-in default profile after delete, got %#v", listResp.Profiles)
	}
	if got := app.service.ClaudeProfiles(); len(got) != 1 || got[0].ID != config.ClaudeDefaultProfileID {
		t.Fatalf("expected runtime catalog to drop deleted profile, got %#v", got)
	}
}

func TestAdminClaudeProfileUpdateVisionSupported(t *testing.T) {
	app, configPath := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	create := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{"name":"Vision Profile","model":"custom-model"}`)
	if create.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", create.Code, create.Body.String())
	}

	for _, step := range []struct {
		name    string
		payload string
		want    bool
	}{
		{name: "enable", payload: `{"visionSupported":true}`, want: true},
		{name: "preserve", payload: `{"model":"another-custom-model"}`, want: true},
		{name: "disable", payload: `{"visionSupported":false}`, want: false},
	} {
		if !t.Run(step.name, func(t *testing.T) {
			update := performAdminRequest(t, app, http.MethodPut, "/api/admin/claude/profiles/vision-profile", step.payload)
			if update.Code != http.StatusOK {
				t.Fatalf("update status = %d body=%s", update.Code, update.Body.String())
			}
			var response claudeProfileResponse
			if err := json.NewDecoder(update.Body).Decode(&response); err != nil {
				t.Fatalf("decode update response: %v", err)
			}
			if response.Profile.VisionSupported != step.want {
				t.Fatalf("response visionSupported = %t, want %t", response.Profile.VisionSupported, step.want)
			}

			loaded, err := config.LoadAppConfigAtPath(configPath)
			if err != nil {
				t.Fatalf("reload config: %v", err)
			}
			profile, ok := config.ResolveClaudeProfile(loaded.Config, "vision-profile")
			if !ok || profile.VisionSupported != step.want {
				t.Fatalf("persisted profile found = %t, visionSupported = %t, want %t", ok, profile.VisionSupported, step.want)
			}
		}) {
			return
		}
	}
}

func TestAdminClaudeProfilesSubagentModelRoundTrip(t *testing.T) {
	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	create := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{
  "name":"DevSeek",
  "baseURL":"https://proxy.internal/v1",
  "model":"mimo-v2.5-pro",
  "smallModel":"mimo-v2.5-haiku",
  "subagentModel":"mimo-v2.5-mini",
  "reasoningEffort":"high"
}`)
	if create.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", create.Code, create.Body.String())
	}
	var created claudeProfileResponse
	if err := json.NewDecoder(create.Body).Decode(&created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if created.Profile.SubagentModel != "mimo-v2.5-mini" {
		t.Fatalf("created SubagentModel = %q, want %q", created.Profile.SubagentModel, "mimo-v2.5-mini")
	}

	update := performAdminRequestWithIfMatch(t, app, http.MethodPut, "/api/admin/claude/profiles/"+created.Profile.ID, `{
  "name":"DevSeek",
  "baseURL":"https://proxy.internal/v1",
  "model":"mimo-v2.5-pro",
  "smallModel":"mimo-v2.5-haiku",
  "subagentModel":"mimo-v2.5-mini-2",
  "reasoningEffort":"high"
}`, created.Profile.ContextPreference.ETag)
	if update.Code != http.StatusOK {
		t.Fatalf("update status = %d body=%s", update.Code, update.Body.String())
	}
	var updated claudeProfileResponse
	if err := json.NewDecoder(update.Body).Decode(&updated); err != nil {
		t.Fatalf("decode update: %v", err)
	}
	if updated.Profile.SubagentModel != "mimo-v2.5-mini-2" {
		t.Fatalf("updated SubagentModel = %q, want %q", updated.Profile.SubagentModel, "mimo-v2.5-mini-2")
	}

	list := performAdminRequest(t, app, http.MethodGet, "/api/admin/claude/profiles", "")
	if list.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", list.Code, list.Body.String())
	}
	var listed claudeProfilesResponse
	if err := json.NewDecoder(list.Body).Decode(&listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	for _, profile := range listed.Profiles {
		if profile.ID == created.Profile.ID && profile.SubagentModel != "mimo-v2.5-mini-2" {
			t.Fatalf("listed SubagentModel = %q, want %q", profile.SubagentModel, "mimo-v2.5-mini-2")
		}
	}
}

func TestAdminClaudeProfilesTokenLimitsAndIgnoresLegacyInstruction(t *testing.T) {
	app, configPath := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	create := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{
  "name":"DevSeek",
  "baseURL":"https://proxy.internal/v1",
  "model":"mimo-v2.5-pro",
  "contextWindow":1048576,
  "maxOutputTokens":65536,
  "instruction":"legacy-ignored"
}`)
	if create.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", create.Code, create.Body.String())
	}
	var created claudeProfileResponse
	if err := json.NewDecoder(create.Body).Decode(&created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if created.Profile.ContextWindow != 1048576 || created.Profile.MaxOutputTokens != 65536 {
		t.Fatalf("unexpected token limits: %#v", created.Profile)
	}

	update := performAdminRequest(t, app, http.MethodPut, "/api/admin/claude/profiles/"+created.Profile.ID, `{
  "name":"DevSeek",
  "baseURL":"https://proxy.internal/v1",
  "model":"mimo-v2.5-pro",
  "contextWindow":200000,
  "maxOutputTokens":32768
}`)
	if update.Code != http.StatusOK {
		t.Fatalf("update status = %d body=%s", update.Code, update.Body.String())
	}
	var updated claudeProfileResponse
	if err := json.NewDecoder(update.Body).Decode(&updated); err != nil {
		t.Fatalf("decode update: %v", err)
	}
	if updated.Profile.ContextWindow != 200000 || updated.Profile.MaxOutputTokens != 32768 {
		t.Fatalf("updated token limits = %#v", updated.Profile)
	}

	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if len(loaded.Config.Claude.Profiles) != 1 || loaded.Config.Claude.Profiles[0].Instruction != "" ||
		loaded.Config.Claude.Profiles[0].ContextWindow != 200000 || loaded.Config.Claude.Profiles[0].MaxOutputTokens != 32768 {
		t.Fatalf("persisted profiles = %#v", loaded.Config.Claude.Profiles)
	}

	rejected := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{
  "name":"Bad Limits",
  "baseURL":"https://proxy.internal/v1",
  "contextWindow":-10
}`)
	if rejected.Code != http.StatusBadRequest {
		t.Fatalf("negative limit create status = %d body=%s", rejected.Code, rejected.Body.String())
	}
	assertAdminAPIErrorCode(t, rejected, "claude_profile_limits_invalid")
}

func TestAdminClaudeProfileNameRequired(t *testing.T) {
	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	createRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{
  "name":" ",
  "baseURL":"https://proxy.internal/v1"
}`)
	if createRec.Code != http.StatusBadRequest {
		t.Fatalf("create empty name status = %d, want 400 body=%s", createRec.Code, createRec.Body.String())
	}

	updateRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{
  "name":"中文配置",
  "baseURL":"https://proxy.internal/v1"
}`)
	if updateRec.Code != http.StatusCreated {
		t.Fatalf("create unicode name status = %d, want 201 body=%s", updateRec.Code, updateRec.Body.String())
	}
	var resp claudeProfileResponse
	if err := json.NewDecoder(updateRec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode unicode create response: %v", err)
	}
	if !strings.HasPrefix(resp.Profile.ID, "profile-") || resp.Profile.Name != "中文配置" {
		t.Fatalf("expected deterministic fallback id for unicode name, got %#v", resp.Profile)
	}

	emptyUpdateRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/claude/profiles/"+resp.Profile.ID, `{
  "name":" "
}`)
	if emptyUpdateRec.Code != http.StatusBadRequest {
		t.Fatalf("update empty name status = %d, want 400 body=%s", emptyUpdateRec.Code, emptyUpdateRec.Body.String())
	}
}

func TestAdminClaudeProfileDeleteReconcilesBotCapabilitySettings(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Claude.Profiles = []config.ClaudeProfileConfig{{
		ID:        "mimo",
		Name:      "mimo",
		AuthMode:  config.ClaudeAuthModeAuthToken,
		BaseURL:   "https://proxy.internal/v1",
		AuthToken: "token",
		Model:     "mimo-model",
	}}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	if err := app.ensureCommittedProfileContextPreferences(cfg); err != nil {
		t.Fatalf("ensureCommittedProfileContextPreferences: %v", err)
	}
	app.mu.Lock()
	app.syncClaudeProfilesCatalogLocked(cfg)
	app.service.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:       "Codex-6",
		ProductMode:     state.ProductModeNormal,
		Backend:         agentproto.BackendOpenCode,
		ClaudeProfileID: "mimo",
	}})
	snapshotKey := state.ClaudeWorkspaceProfileSnapshotStorageKey("/data/dl/ws", agentproto.BackendClaude, "mimo")
	app.service.MaterializeClaudeWorkspaceProfileSnapshots(map[string]state.ClaudeWorkspaceProfileSnapshotRecord{
		snapshotKey: {ReasoningEffort: "max", AccessMode: agentproto.AccessModeFullAccess},
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionStatus,
		SurfaceSessionID: "feishu:Codex-6:user:ou_user",
		GatewayID:        "Codex-6",
		ChatID:           "ou_user",
		ActorUserID:      "ou_user",
	})
	app.syncBotCapabilitySettingsStateLocked()
	app.syncClaudeWorkspaceProfileStateLocked()
	stateDir := app.headlessRuntime.Paths.StateDir
	app.mu.Unlock()

	deleteRec := performAdminRequest(t, app, http.MethodDelete, "/api/admin/claude/profiles/mimo", "")
	if deleteRec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, want 204 body=%s", deleteRec.Code, deleteRec.Body.String())
	}

	app.mu.Lock()
	surface := app.service.Surface("feishu:Codex-6:user:ou_user")
	records := app.service.BotCapabilitySettings()
	snapshots := app.service.ClaudeWorkspaceProfileSnapshots()
	app.mu.Unlock()
	if surface == nil || surface.ClaudeProfileID != "mimo" {
		t.Fatalf("expected surface ClaudeProfileID preserved as mimo for interactive repair, got %#v", surface)
	}
	if len(records) != 1 || records[0].ClaudeProfileID != "mimo" {
		t.Fatalf("expected bot capability settings to preserve stale mimo ID instead of silent fallback, got %#v", records)
	}
	if _, exists := snapshots[snapshotKey]; exists {
		t.Fatalf("expected deleted profile snapshot removed, got %#v", snapshots)
	}

	reloaded, err := botcapabilitysettings.LoadStore(botcapabilitysettings.StatePath(stateDir))
	if err != nil {
		t.Fatalf("reload bot capability settings: %v", err)
	}
	persisted, ok := reloaded.Get(state.BotCapabilitySettingsKey("Codex-6"))
	if !ok || persisted.ClaudeProfileID != "mimo" {
		t.Fatalf("expected persisted bot capability settings ClaudeProfileID=mimo, got %#v ok=%v", persisted, ok)
	}
	reloadedSnapshots, err := claudeworkspaceprofile.LoadStore(claudeworkspaceprofile.StatePath(stateDir))
	if err != nil {
		t.Fatalf("reload claude workspace profile snapshots: %v", err)
	}
	if _, exists := reloadedSnapshots.Get(snapshotKey); exists {
		t.Fatalf("expected persisted deleted profile snapshot removed")
	}
}

func TestAdminClaudeProfileRenameMigratesBotSettingsSurfaceAndSnapshots(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Claude.Profiles = []config.ClaudeProfileConfig{{
		ID:        "oldname",
		Name:      "oldname",
		AuthMode:  config.ClaudeAuthModeAuthToken,
		BaseURL:   "https://proxy.internal/v1",
		AuthToken: "token",
		Model:     "mimo-model",
	}}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	if err := app.ensureCommittedProfileContextPreferences(cfg); err != nil {
		t.Fatalf("ensureCommittedProfileContextPreferences: %v", err)
	}
	oldKey := state.ClaudeWorkspaceProfileSnapshotStorageKey("/data/dl/ws", agentproto.BackendClaude, "oldname")
	newKey := state.ClaudeWorkspaceProfileSnapshotStorageKey("/data/dl/ws", agentproto.BackendClaude, "newname")
	app.mu.Lock()
	app.syncClaudeProfilesCatalogLocked(cfg)
	app.service.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:       "Codex-6",
		ProductMode:     state.ProductModeNormal,
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: "oldname",
	}})
	app.service.MaterializeClaudeWorkspaceProfileSnapshots(map[string]state.ClaudeWorkspaceProfileSnapshotRecord{
		oldKey: {ReasoningEffort: "high", AccessMode: agentproto.AccessModeConfirm},
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionStatus,
		SurfaceSessionID: "feishu:Codex-6:user:ou_user",
		GatewayID:        "Codex-6",
		ChatID:           "ou_user",
		ActorUserID:      "ou_user",
	})
	app.syncBotCapabilitySettingsStateLocked()
	app.syncClaudeWorkspaceProfileStateLocked()
	stateDir := app.headlessRuntime.Paths.StateDir
	app.mu.Unlock()

	updateRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/claude/profiles/oldname", `{"name":"newname"}`)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("rename update status = %d, want 200 body=%s", updateRec.Code, updateRec.Body.String())
	}

	app.mu.Lock()
	surface := app.service.Surface("feishu:Codex-6:user:ou_user")
	records := app.service.BotCapabilitySettings()
	snapshots := app.service.ClaudeWorkspaceProfileSnapshots()
	app.mu.Unlock()
	if surface == nil || surface.ClaudeProfileID != "newname" {
		t.Fatalf("expected surface ClaudeProfileID migrated to newname, got %#v", surface)
	}
	if len(records) != 1 || records[0].ClaudeProfileID != "newname" {
		t.Fatalf("expected bot record migrated to newname, got %#v", records)
	}
	if _, oldExists := snapshots[oldKey]; oldExists {
		t.Fatalf("expected old snapshot key removed, got %#v", snapshots)
	}
	if got := snapshots[newKey]; got != (state.ClaudeWorkspaceProfileSnapshotRecord{ReasoningEffort: "high", AccessMode: agentproto.AccessModeConfirm}) {
		t.Fatalf("expected snapshot migrated to newname key, got %#v", got)
	}

	reloaded, err := botcapabilitysettings.LoadStore(botcapabilitysettings.StatePath(stateDir))
	if err != nil {
		t.Fatalf("reload bot capability settings: %v", err)
	}
	if persisted, ok := reloaded.Get(state.BotCapabilitySettingsKey("Codex-6")); !ok || persisted.ClaudeProfileID != "newname" {
		t.Fatalf("expected persisted ClaudeProfileID=newname, got %#v ok=%v", persisted, ok)
	}
}

func TestAdminClaudeProfileTeamRoleReferenceBlocksDelete(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Claude.Profiles = []config.ClaudeProfileConfig{{
		ID:        "teamclaude",
		Name:      "teamclaude",
		AuthMode:  config.ClaudeAuthModeAuthToken,
		BaseURL:   "https://proxy.internal/v1",
		AuthToken: "token",
		Model:     "claude-sonnet",
	}}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	if err := app.ensureCommittedProfileContextPreferences(cfg); err != nil {
		t.Fatalf("ensureCommittedProfileContextPreferences: %v", err)
	}
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()
	if _, err := tr.Store.UpsertRole(context.Background(), team.Role{
		ID:               "qa",
		Name:             "QA",
		Responsibilities: "Verification",
		Backend:          "claude",
		ModelProfile:     "teamclaude",
	}); err != nil {
		t.Fatalf("UpsertRole: %v", err)
	}

	deleted := performAdminRequest(t, app, http.MethodDelete, "/api/admin/claude/profiles/teamclaude", "")
	if deleted.Code != http.StatusConflict || !strings.Contains(deleted.Body.String(), `"team_role"`) {
		t.Fatalf("expected 409 team_role conflict, got status=%d body=%s", deleted.Code, deleted.Body.String())
	}
}

func TestAdminClaudeProfileSwitchProviderToAuthTokenPreservesInlineCredentials(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.ModelProviders = []config.ModelProviderConfig{{
		ID:                   "mp_ant_claude",
		Revision:             1,
		CredentialGeneration: 1,
		ConnectionGeneration: 1,
		Name:                 "Anthropic GW",
		Protocol:             config.ModelProviderProtocolAnthropicMessages,
		BaseURL:              "https://gw-ant.example",
		APIKey:               "sk-gw-ant",
	}}
	cfg.Claude.Profiles = []config.ClaudeProfileConfig{{
		ID:         "cl-switch",
		Name:       "cl-switch",
		AuthMode:   config.ClaudeAuthModeProvider,
		ProviderID: "mp_ant_claude",
		Model:      "claude-sonnet-4-5",
	}}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	if err := app.ensureCommittedProfileContextPreferences(cfg); err != nil {
		t.Fatalf("ensureCommittedProfileContextPreferences: %v", err)
	}

	// Switch from provider -> auth_token WITHOUT sending explicit "providerId": "".
	rec := performAdminRequest(t, app, http.MethodPut, "/api/admin/claude/profiles/cl-switch", `{
		"authMode": "auth_token",
		"baseURL": "https://direct-ant.example",
		"authToken": "sk-direct-ant"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("switch provider -> auth_token failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp claudeProfileResponse
	_ = json.NewDecoder(rec.Body).Decode(&resp)
	if resp.Profile.AuthMode != config.ClaudeAuthModeAuthToken || resp.Profile.ProviderID != "" || resp.Profile.BaseURL != "https://direct-ant.example" || !resp.Profile.HasAuthToken {
		t.Fatalf("expected inline auth_token credentials preserved and providerId cleared, got %#v", resp.Profile)
	}
}
