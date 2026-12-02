package daemon

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestAdminAntigravityProfilesCRUDAndCatalogSync(t *testing.T) {
	cfg := config.DefaultAppConfig()
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	listRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/antigravity/profiles", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", listRec.Code, listRec.Body.String())
	}
	var listResp antigravityProfilesResponse
	if err := json.NewDecoder(listRec.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Profiles) != 1 || listResp.Profiles[0].ID != config.AntigravityDefaultProfileID || !listResp.Profiles[0].BuiltIn {
		t.Fatalf("unexpected initial antigravity profiles: %#v", listResp.Profiles)
	}

	// Built-in default cannot be edited or deleted.
	editDefault := performAdminRequest(t, app, http.MethodPut, "/api/admin/antigravity/profiles/default", `{"name":"Hack"}`)
	if editDefault.Code != http.StatusConflict {
		t.Fatalf("expected 409 editing default profile, got %d body=%s", editDefault.Code, editDefault.Body.String())
	}
	delDefault := performAdminRequest(t, app, http.MethodDelete, "/api/admin/antigravity/profiles/default", "")
	if delDefault.Code != http.StatusConflict {
		t.Fatalf("expected 409 deleting default profile, got %d body=%s", delDefault.Code, delDefault.Body.String())
	}

	// Create custom profile.
	createRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/antigravity/profiles", `{
		"name": "深度思考",
		"model": "gemini-2.5-pro",
		"reasoningEffort": "high",
		"instruction": "始终先检查边界条件"
	}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", createRec.Code, createRec.Body.String())
	}
	var createdResp antigravityProfileResponse
	if err := json.NewDecoder(createRec.Body).Decode(&createdResp); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	createdID := createdResp.Profile.ID
	if createdID == "" || createdResp.Profile.ReasoningEffort != "high" || createdResp.Profile.BuiltIn {
		t.Fatalf("unexpected created profile: %#v", createdResp.Profile)
	}

	// Orchestrator catalog must be synced immediately.
	foundInSvc := false
	for _, summary := range app.service.AntigravityProfiles() {
		if summary.ID == createdID && summary.Model == "gemini-2.5-pro" && summary.ReasoningEffort == "high" {
			foundInSvc = true
			break
		}
	}
	if !foundInSvc {
		t.Fatalf("created profile not synced to orchestrator catalog: %#v", app.service.AntigravityProfiles())
	}

	// Update profile.
	updateRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/antigravity/profiles/"+createdID, `{
		"name": "轻量快答",
		"model": "gemini-2.5-flash",
		"reasoningEffort": "low",
		"instruction": "简明回复"
	}`)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("update status = %d body=%s", updateRec.Code, updateRec.Body.String())
	}

	// Referenced profile cannot be deleted.
	app.mu.Lock()
	app.service.MaterializeSurfaceResumeWithAntigravityProfile("surface-agy-ref", "gw-1", "chat-1", "u-1", state.ProductModeNormal, agentproto.BackendAntigravity, createdID, "", "")
	app.mu.Unlock()

	refsRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/antigravity/profiles/"+createdID+"/references", "")
	if refsRec.Code != http.StatusOK {
		t.Fatalf("refs status = %d body=%s", refsRec.Code, refsRec.Body.String())
	}
	var refs profileReferencesResponse
	if err := json.NewDecoder(refsRec.Body).Decode(&refs); err != nil {
		t.Fatalf("decode refs: %v", err)
	}
	if len(refs.References) == 0 {
		t.Fatalf("expected non-empty references for surface-agy-ref")
	}
	delBusy := performAdminRequest(t, app, http.MethodDelete, "/api/admin/antigravity/profiles/"+createdID, "")
	if delBusy.Code != http.StatusConflict {
		t.Fatalf("expected 409 deleting referenced profile, got %d body=%s", delBusy.Code, delBusy.Body.String())
	}
}
