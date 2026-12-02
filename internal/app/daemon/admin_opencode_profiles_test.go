package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestAdminOpenCodeProfilesCRUDRevisionAndRedaction(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	app, configPath, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/opencode/profiles", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", rec.Code, rec.Body.String())
	}
	var listPayload struct {
		Profiles []adminOpenCodeProfileView `json:"profiles"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&listPayload); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listPayload.Profiles) != 1 || !listPayload.Profiles[0].BuiltIn || listPayload.Profiles[0].ID != config.OpenCodeDefaultProfileID {
		t.Fatalf("expected built-in OpenCode default profile, got %#v", listPayload.Profiles)
	}

	createBody := `{"name":"Team OpenCode","providerType":"google_gemini","apiKey":"secret-v1","model":"gemini-2.5-pro","smallModel":"gemini-2.5-flash","projectConfigMode":"disable"}`
	rec = performAdminRequest(t, app, http.MethodPost, "/api/admin/opencode/profiles", createBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	createETag := rec.Header().Get("ETag")
	if createETag == "" {
		t.Fatal("expected create response ETag")
	}
	var createPayload struct {
		Profile adminOpenCodeProfileView `json:"profile"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&createPayload); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	created := createPayload.Profile
	if !strings.HasPrefix(created.ID, "op_") || created.Name != "Team OpenCode" ||
		created.ProviderType != config.OpenCodeProviderTypeGoogleGemini || created.BaseURL != "" ||
		!created.HasAPIKey {
		t.Fatalf("unexpected created profile view: %#v", created)
	}
	if strings.Contains(rec.Body.String(), `"apiKey"`) || strings.Contains(rec.Body.String(), "secret-v1") {
		t.Fatalf("create response leaked secret: %s", rec.Body.String())
	}
	if profile, ok := findOpenCodeProfileSummary(app.service.OpenCodeProfiles(), created.ID); !ok ||
		profile.Revision != 1 || profile.Name != "Team OpenCode" || profile.Model != "gemini-2.5-pro" || !profile.Available {
		t.Fatalf("created profile was not materialized into orchestrator catalog: %#v ok=%t", profile, ok)
	}

	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	current, ok := config.CurrentOpenCodeAPIProfile(loaded.Config.OpenCode.Profiles[0])
	if !ok || current.APIKey != "secret-v1" || current.Revision != 1 {
		t.Fatalf("expected secret persisted in config only, got %#v ok=%t", current, ok)
	}

	updateBody := `{"name":"Team OpenCode","providerType":"openai_compatible_chat","baseURL":"https://proxy.example/v1","model":"kimi-k2-pro","smallModel":"kimi-small","projectConfigMode":"disable"}`
	rec = performAdminRequestWithIfMatch(t, app, http.MethodPut, "/api/admin/opencode/profiles/"+created.ID, updateBody, createETag)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d body=%s", rec.Code, rec.Body.String())
	}
	var updatePayload struct {
		Profile adminOpenCodeProfileView `json:"profile"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&updatePayload); err != nil {
		t.Fatalf("decode update: %v", err)
	}
	if updatePayload.Profile.Revision != 2 ||
		updatePayload.Profile.ProviderType != config.OpenCodeProviderTypeOpenAICompatibleChat ||
		updatePayload.Profile.Model != "kimi-k2-pro" || !updatePayload.Profile.HasAPIKey {
		t.Fatalf("unexpected updated profile view: %#v", updatePayload.Profile)
	}
	if profile, ok := findOpenCodeProfileSummary(app.service.OpenCodeProfiles(), created.ID); !ok ||
		profile.Revision != 2 || profile.Name != "Team OpenCode" || profile.Model != "kimi-k2-pro" || !profile.Available {
		t.Fatalf("updated profile was not materialized into orchestrator catalog: %#v ok=%t", profile, ok)
	}
	loaded, err = config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath after update: %v", err)
	}
	current, ok = config.CurrentOpenCodeAPIProfile(loaded.Config.OpenCode.Profiles[0])
	if !ok || current.ProviderType != config.OpenCodeProviderTypeOpenAICompatibleChat ||
		current.APIKey != "secret-v1" || current.Revision != 2 {
		t.Fatalf("expected update to preserve secret when apiKey omitted, got %#v ok=%t", current, ok)
	}
}

func TestAdminOpenCodeProfileUpdatePreservesOmittedHiddenFields(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	app, configPath, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)

	createBody := `{"name":"Team OpenCode","providerType":"google_gemini","apiKey":"secret-v1","model":"gemini-2.5-pro","smallModel":"gemini-2.5-flash","reviewModel":"kimi-review","subagentModel":"gemini-agent","instruction":"be precise","reasoningEffort":"high","contextWindow":1048576,"maxOutputTokens":65536,"projectConfigMode":"disable","dataIsolationMode":"process","permissionMode":"ask"}`
	rec := performAdminRequest(t, app, http.MethodPost, "/api/admin/opencode/profiles", createBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	createETag := rec.Header().Get("ETag")
	var createPayload struct {
		Profile adminOpenCodeProfileView `json:"profile"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&createPayload); err != nil {
		t.Fatalf("decode create: %v", err)
	}

	updateBody := `{"name":"Team OpenCode","model":"gemini-2.5-pro-latest","smallModel":"gemini-2.5-flash-2","subagentModel":"gemini-agent-2","reasoningEffort":"medium","contextWindow":500000,"maxOutputTokens":32768}`
	rec = performAdminRequestWithIfMatch(t, app, http.MethodPut, "/api/admin/opencode/profiles/"+createPayload.Profile.ID, updateBody, createETag)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d body=%s", rec.Code, rec.Body.String())
	}

	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath after update: %v", err)
	}
	current, ok := config.CurrentOpenCodeAPIProfile(loaded.Config.OpenCode.Profiles[0])
	if !ok {
		t.Fatal("CurrentOpenCodeAPIProfile() did not return updated profile")
	}
	if current.APIKey != "secret-v1" {
		t.Fatalf("APIKey = %q, want preserved secret", current.APIKey)
	}
	if current.ProviderType != config.OpenCodeProviderTypeGoogleGemini {
		t.Fatalf("ProviderType = %q, want preserved google_gemini", current.ProviderType)
	}
	if current.BaseURL != "" {
		t.Fatalf("BaseURL = %q, want preserved empty optional endpoint", current.BaseURL)
	}
	if current.ReviewModel != "kimi-review" {
		t.Fatalf("ReviewModel = %q, want preserved hidden review model", current.ReviewModel)
	}
	if current.ProjectConfigMode != config.OpenCodeProjectConfigDisable {
		t.Fatalf("ProjectConfigMode = %q, want preserved disable", current.ProjectConfigMode)
	}
	if current.DataIsolationMode != config.OpenCodeDataIsolationProcess {
		t.Fatalf("DataIsolationMode = %q, want preserved process", current.DataIsolationMode)
	}
	if current.PermissionMode != "ask" {
		t.Fatalf("PermissionMode = %q, want preserved ask", current.PermissionMode)
	}
	if current.Model != "gemini-2.5-pro-latest" || current.SmallModel != "gemini-2.5-flash-2" ||
		current.SubagentModel != "gemini-agent-2" || current.Instruction != "" ||
		current.ReasoningEffort != "medium" || current.ContextWindow != 500000 || current.MaxOutputTokens != 32768 {
		t.Fatalf("visible fields were not updated properly: %#v", current)
	}
}

func findOpenCodeProfileSummary(profiles []state.OpenCodeProfileSummary, profileID string) (state.OpenCodeProfileSummary, bool) {
	profileID = state.NormalizeOpenCodeProfileID(profileID)
	for _, profile := range profiles {
		if state.NormalizeOpenCodeProfileID(profile.ID) == profileID {
			return profile, true
		}
	}
	return state.OpenCodeProfileSummary{}, false
}

func TestAdminOpenCodeProfileReferencesBlockDelete(t *testing.T) {
	record, err := config.PrepareOpenCodeAPIProfileCreate(nil, config.OpenCodeAPIProfileInput{
		Name: "Team OpenCode", BaseURL: "https://proxy.example/v1", APIKey: "secret", Model: "kimi-k2",
	})
	if err != nil {
		t.Fatalf("PrepareOpenCodeAPIProfileCreate: %v", err)
	}
	current, ok := config.CurrentOpenCodeAPIProfile(record)
	if !ok {
		t.Fatal("CurrentOpenCodeAPIProfile() did not return current profile")
	}

	home := t.TempDir()
	setTestHome(t, home)
	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	app, configPath, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	loaded.Config.OpenCode.Profiles = []config.OpenCodeAPIProfileRecord{record}
	if err := config.WriteAppConfig(configPath, loaded.Config); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	app.service.MaterializeSurfaceResume("surface-1", "", "chat-1", "user-1", "normal", agentproto.BackendOpenCode, "", "", "")
	surface := app.service.Surface("surface-1")
	surface.OpenCodeProfileID = current.ID
	surface.OpenCodeAdmissionRef = &state.OpenCodeAdmissionRef{ProfileRef: state.OpenCodeProfileRef{ID: current.ID, Revision: current.Revision}}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:           "inst-opencode",
		Backend:              agentproto.BackendOpenCode,
		OpenCodeProfileID:    current.ID,
		OpenCodeAdmissionRef: surface.OpenCodeAdmissionRef,
		Threads:              map[string]*state.ThreadRecord{},
	})

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/opencode/profiles/"+current.ID+"/references", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("references status = %d body=%s", rec.Code, rec.Body.String())
	}
	var refsPayload opencodeProfileReferencesResponse
	if err := json.NewDecoder(rec.Body).Decode(&refsPayload); err != nil {
		t.Fatalf("decode references: %v", err)
	}
	if len(refsPayload.References) < 2 {
		t.Fatalf("expected surface and instance references, got %#v", refsPayload)
	}

	rec = performAdminRequestWithIfMatch(t, app, http.MethodDelete, "/api/admin/opencode/profiles/"+current.ID, "", state.OpenCodeProfileDefinitionETag(current.ID, current.Revision))
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete status = %d, want conflict body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "profile_in_use") {
		t.Fatalf("delete conflict body missing profile_in_use: %s", rec.Body.String())
	}
}

func TestAdminOpenCodeProfileTeamRoleReferenceBlocksDeleteAndDuplicateReturns409(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	app, _, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	create := performAdminRequest(t, app, http.MethodPost, "/api/admin/opencode/profiles", `{
  "name":"Team OC",
  "providerType":"google_gemini",
  "apiKey":"secret",
  "model":"gemini-2.5-pro"
}`)
	if create.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", create.Code, create.Body.String())
	}
	var created opencodeProfileResponse
	if err := json.NewDecoder(create.Body).Decode(&created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	dup := performAdminRequest(t, app, http.MethodPost, "/api/admin/opencode/profiles", `{
  "name":"Team OC",
  "providerType":"google_gemini",
  "apiKey":"secret",
  "model":"gemini-2.5-pro"
}`)
	if dup.Code != http.StatusConflict {
		t.Fatalf("duplicate create status = %d, want 409 body=%s", dup.Code, dup.Body.String())
	}

	if _, err := tr.Store.UpsertRole(context.Background(), team.Role{
		ID:               "reviewer",
		Name:             "Reviewer",
		Responsibilities: "Code review",
		Backend:          "opencode",
		ModelProfile:     created.Profile.ID,
	}); err != nil {
		t.Fatalf("UpsertRole: %v", err)
	}

	deleted := performAdminRequestWithIfMatch(t, app, http.MethodDelete, "/api/admin/opencode/profiles/"+created.Profile.ID, "", created.Profile.ETag)
	if deleted.Code != http.StatusConflict || !strings.Contains(deleted.Body.String(), `"team_role"`) {
		t.Fatalf("expected 409 team_role conflict, got status=%d body=%s", deleted.Code, deleted.Body.String())
	}
}

func TestAdminOpenCodeAndCodexProfileReferencesCoverRememberedAndPending(t *testing.T) {
	ocRec, err := config.PrepareOpenCodeAPIProfileCreate(nil, config.OpenCodeAPIProfileInput{
		Name: "Remembered OC", BaseURL: "https://proxy.example/v1", APIKey: "secret", Model: "kimi-k2",
	})
	if err != nil {
		t.Fatalf("PrepareOpenCodeAPIProfileCreate: %v", err)
	}
	codexRec, err := config.PrepareCodexAPIProfileCreate(nil, config.CodexAPIProfileInput{
		Kind: config.CodexProfileKindAPI, Name: "NilRef Codex", BaseURL: "https://cx.example/v1", APIKey: "sk-cx", Model: "gpt-5.4",
	})
	if err != nil {
		t.Fatalf("PrepareCodexAPIProfileCreate: %v", err)
	}
	cfg := config.DefaultAppConfig()
	cfg.OpenCode.Profiles = []config.OpenCodeAPIProfileRecord{ocRec}
	cfg.Codex.Profiles = []config.CodexAPIProfileRecord{codexRec}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	// OpenCode profile remembered on a surface currently running Codex + PendingHeadless.OpenCodeProfileID
	app.service.MaterializeSurfaceResume("surface-remembered", "", "chat-rem", "user-rem", state.ProductModeNormal, agentproto.BackendCodex, "", "", "")
	app.mu.Lock()
	sRem := app.service.Surface("surface-remembered")
	sRem.OpenCodeProfileID = ocRec.ID
	app.service.MaterializeSurfaceResume("surface-pending-oc", "", "chat-poc", "user-poc", state.ProductModeNormal, agentproto.BackendCodex, "", "", "")
	sPoc := app.service.Surface("surface-pending-oc")
	sPoc.PendingHeadless = &state.HeadlessLaunchRecord{
		InstanceID:        "inst-pending-oc",
		OpenCodeProfileID: ocRec.ID,
	}

	// Codex references with nil CodexAdmissionRef
	app.service.MaterializeSurfaceResume("surface-codex-nilref", "", "chat-cx1", "user-cx1", state.ProductModeNormal, agentproto.BackendCodex, "", "", "")
	sCx := app.service.Surface("surface-codex-nilref")
	sCx.CodexProfileID = codexRec.ID
	sCx.CodexAdmissionRef = nil
	sCx.PendingHeadless = &state.HeadlessLaunchRecord{
		InstanceID:     "inst-pending-cx",
		CodexProfileID: codexRec.ID,
	}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:     "inst-cx-nilref",
		Backend:        agentproto.BackendCodex,
		CodexProfileID: codexRec.ID,
	})
	app.mu.Unlock()

	listOC := performAdminRequest(t, app, http.MethodGet, "/api/admin/opencode/profiles", "")
	var listResp opencodeProfilesResponse
	if err := json.NewDecoder(listOC.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode opencode profiles: %v", err)
	}
	ocETag := ""
	for _, p := range listResp.Profiles {
		if p.ID == ocRec.ID {
			ocETag = p.ETag
			break
		}
	}
	delOC := performAdminRequestWithIfMatch(t, app, http.MethodDelete, "/api/admin/opencode/profiles/"+ocRec.ID, "", ocETag)
	if delOC.Code != http.StatusConflict || !strings.Contains(delOC.Body.String(), "profile_in_use") {
		t.Fatalf("expected 409 profile_in_use for remembered/pending OpenCode profile, got %d body=%s", delOC.Code, delOC.Body.String())
	}

	cxRefs := app.codexProfileReferencesLocked(codexRec.ID)
	hasKind := func(kind string) bool {
		for _, r := range cxRefs {
			if r.Kind == kind {
				return true
			}
		}
		return false
	}
	if !hasKind("surface_desired") || !hasKind("pending_headless") || !hasKind("active_instance") {
		t.Fatalf("expected surface_desired, pending_headless, active_instance refs for Codex with nil admission ref, got %#v", cxRefs)
	}
}
