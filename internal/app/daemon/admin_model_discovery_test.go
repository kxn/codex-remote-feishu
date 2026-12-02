package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/modelcard"
)

func TestAdminModelCardsGetAndRefresh(t *testing.T) {
	failFetch := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failFetch {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		if r.Header.Get("If-None-Match") == `"snap-v2"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"snap-v2"`)
		_ = json.NewEncoder(w).Encode(modelcard.Snapshot{
			SchemaVersion: 1,
			UpdatedAt:     "2026-11-29T12:00:00Z",
			Source:        "remote-test",
			Cards: []modelcard.Card{
				{
					ID:              "test-frontier-9",
					DisplayName:     "Test Frontier 9",
					Family:          "test",
					ContextWindow:   512000,
					MaxOutputTokens: 65536,
					Vision:          true,
					Reasoning:       true,
					ReasoningEfforts: []string{
						"low", "high",
					},
					DefaultReasoningEffort: "high",
				},
			},
		})
	}))
	defer server.Close()

	t.Setenv("CODEX_REMOTE_MODELCARDS_URL", server.URL)
	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.configureModelCardStore(t.TempDir())
	t.Cleanup(func() { modelcard.SetDefaultStore(nil) })

	listRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/modelcards", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/modelcards status = %d body=%s", listRec.Code, listRec.Body.String())
	}
	var listed adminModelCardsResponse
	if err := json.NewDecoder(listRec.Body).Decode(&listed); err != nil {
		t.Fatalf("decode modelcards: %v", err)
	}
	if listed.Count < 200 || len(listed.Cards) != listed.Count {
		t.Fatalf("unexpected embedded card count: count=%d len=%d", listed.Count, len(listed.Cards))
	}

	refreshRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/modelcards/refresh", `{}`)
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("POST /api/admin/modelcards/refresh status = %d body=%s", refreshRec.Code, refreshRec.Body.String())
	}
	var refreshed adminModelCardsRefreshResponse
	if err := json.NewDecoder(refreshRec.Body).Decode(&refreshed); err != nil {
		t.Fatalf("decode refresh: %v", err)
	}
	if !refreshed.Updated || refreshed.Source != "remote-test" {
		t.Fatalf("unexpected refresh payload: %#v", refreshed)
	}
	foundNewCard := false
	for _, card := range refreshed.Cards {
		if card.ID == "test-frontier-9" && card.ContextWindow == 512000 {
			foundNewCard = true
			break
		}
	}
	if !foundNewCard {
		t.Fatalf("refreshed cards missing test-frontier-9: %#v", refreshed.Cards)
	}

	etagRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/modelcards/refresh", `{}`)
	if etagRec.Code != http.StatusOK {
		t.Fatalf("ETag refresh status = %d body=%s", etagRec.Code, etagRec.Body.String())
	}
	var notModified adminModelCardsRefreshResponse
	if err := json.NewDecoder(etagRec.Body).Decode(&notModified); err != nil {
		t.Fatalf("decode etag refresh: %v", err)
	}
	if notModified.Updated {
		t.Fatalf("expected 304 notModified updated=false, got %#v", notModified)
	}

	failFetch = true
	failRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/modelcards/refresh", `{}`)
	if failRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on upstream failure, got %d body=%s", failRec.Code, failRec.Body.String())
	}
	assertAdminAPIErrorCode(t, failRec, "modelcards_refresh_failed")

	afterFailRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/modelcards", "")
	if afterFailRec.Code != http.StatusOK {
		t.Fatalf("GET after failed refresh = %d", afterFailRec.Code)
	}
	var afterFail adminModelCardsResponse
	_ = json.NewDecoder(afterFailRec.Body).Decode(&afterFail)
	if afterFail.Source != "remote-test" {
		t.Fatalf("expected cached remote-test snapshot preserved, got %#v", afterFail.Source)
	}
}

func TestAdminModelsDiscoverOpenAIWithFallbackAndEnrichment(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret-xyz" {
			http.Error(w, "bad auth", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"group/deepseek-v4.1-flash","owned_by":"magpie"},{"id":"auto/kimi-k3.1-pro","owned_by":"router"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.modelDiscoverClient = server.Client()

	rec := performAdminRequest(t, app, http.MethodPost, "/api/admin/models/discover", `{
		"backend": "codex",
		"baseURL": "`+server.URL+`/chat/completions",
		"token": "secret-xyz"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("discover status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp modelDiscoverResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode discover: %v", err)
	}
	if len(resp.Models) != 2 {
		t.Fatalf("models = %#v", resp.Models)
	}
	if resp.Models[0].ID != "group/deepseek-v4.1-flash" || !resp.Models[0].Matched || resp.Models[0].Card == nil {
		t.Fatalf("first model enrichment failed: %#v", resp.Models[0])
	}
	if resp.Models[0].Card.ContextWindow < 1000000 || !resp.Models[0].Card.Vision {
		t.Fatalf("unexpected card for deepseek-v4.1-flash: %#v", resp.Models[0].Card)
	}
	if resp.Models[1].ID != "auto/kimi-k3.1-pro" || !resp.Models[1].Matched || resp.Models[1].Card == nil || resp.Models[1].Card.ID != "kimi-k3.1-pro" {
		t.Fatalf("second model enrichment failed: %#v", resp.Models[1])
	}
}

func TestAdminModelsDiscoverClaudeHeadersPersistedSecretAndErrors(t *testing.T) {
	const savedSecret = "sk-saved-secret-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("x-api-key") != savedSecret || r.Header.Get("anthropic-version") == "" {
			http.Error(w, "rejected "+r.Header.Get("x-api-key"), http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-6"}]}`))
	}))
	defer server.Close()

	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.modelDiscoverClient = server.Client()

	createRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/claude/profiles", `{
		"name": "Proxy Claude",
		"baseURL": "`+server.URL+`",
		"authToken": "`+savedSecret+`",
		"model": "claude-sonnet-4-6"
	}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create claude profile status = %d body=%s", createRec.Code, createRec.Body.String())
	}
	var created claudeProfileResponse
	if err := json.NewDecoder(createRec.Body).Decode(&created); err != nil {
		t.Fatalf("decode created profile: %v", err)
	}

	discoverRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/models/discover", `{
		"backend": "claude",
		"baseURL": "`+server.URL+`",
		"token": "",
		"profileID": "`+created.Profile.ID+`"
	}`)
	if discoverRec.Code != http.StatusOK {
		t.Fatalf("discover with saved profile secret status = %d body=%s", discoverRec.Code, discoverRec.Body.String())
	}
	if strings.Contains(discoverRec.Body.String(), savedSecret) {
		t.Fatalf("secret leaked in discover response: %s", discoverRec.Body.String())
	}
	var resp modelDiscoverResponse
	if err := json.NewDecoder(discoverRec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode discover: %v", err)
	}
	if len(resp.Models) != 1 || resp.Models[0].ID != "claude-sonnet-4-6" || !resp.Models[0].Matched || !resp.Models[0].Card.Vision {
		t.Fatalf("unexpected claude discover models: %#v", resp.Models)
	}

	badAuthRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/models/discover", `{
		"backend": "claude",
		"baseURL": "`+server.URL+`",
		"token": "wrong-key-secret"
	}`)
	if badAuthRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on 401, got %d body=%s", badAuthRec.Code, badAuthRec.Body.String())
	}
	assertAdminAPIErrorCode(t, badAuthRec, "discover_auth_failed")
	if strings.Contains(badAuthRec.Body.String(), "wrong-key-secret") {
		t.Fatalf("secret leaked in error body: %s", badAuthRec.Body.String())
	}
}

func TestAdminModelsDiscoverGeminiAndValidationErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1beta/models" && r.URL.Query().Get("key") == "gem+key" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro"},{"name":"models/gemini-2.5-pro"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.modelDiscoverClient = server.Client()

	rec := performAdminRequest(t, app, http.MethodPost, "/api/admin/models/discover", `{
		"backend": "opencode",
		"providerType": "google-gemini",
		"baseURL": "`+server.URL+`",
		"token": "gem+key"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("gemini discover status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "gem+key") || strings.Contains(rec.Body.String(), "gem%2Bkey") {
		t.Fatalf("gemini API key leaked in response: %s", rec.Body.String())
	}
	var resp modelDiscoverResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode gemini discover: %v", err)
	}
	if len(resp.Models) != 1 || resp.Models[0].ID != "gemini-2.5-pro" || !resp.Models[0].Matched {
		t.Fatalf("unexpected gemini models: %#v", resp.Models)
	}

	invalidURLRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/models/discover", `{
		"backend": "opencode",
		"baseURL": "ftp://invalid.example",
		"token": "tok"
	}`)
	if invalidURLRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 invalid url, got %d body=%s", invalidURLRec.Code, invalidURLRec.Body.String())
	}
	assertAdminAPIErrorCode(t, invalidURLRec, "discover_base_url_invalid")

	notFoundRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/models/discover", `{
		"backend": "opencode",
		"providerType": "google-gemini",
		"baseURL": "`+server.URL+`/custom",
		"token": "gem+key"
	}`)
	if notFoundRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 not found, got %d body=%s", notFoundRec.Code, notFoundRec.Body.String())
	}
	assertAdminAPIErrorCode(t, notFoundRec, "discover_endpoint_not_found")
}

func TestAdminModelsDiscoverByProviderProtocolAndNoCrossProviderKeyLeak(t *testing.T) {
	geminiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1beta/models" && r.URL.Query().Get("key") == "gem-secret" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-flash"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer geminiServer.Close()

	anthropicServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" && r.Header.Get("x-api-key") == "anth-secret" && r.Header.Get("anthropic-version") == "2023-06-01" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer anthropicServer.Close()

	var localSawAuth string
	localServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localSawAuth = r.Header.Get("Authorization")
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"local-qwen"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer localServer.Close()

	cfg := config.DefaultAppConfig()
	cfg.ModelProviders = []config.ModelProviderConfig{
		{
			ID:                   "mp_gemini",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Gemini Provider",
			Protocol:             config.ModelProviderProtocolGoogleGemini,
			BaseURL:              geminiServer.URL,
			APIKey:               "gem-secret",
		},
		{
			ID:                   "mp_anth",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Anthropic Provider",
			Protocol:             config.ModelProviderProtocolAnthropicMessages,
			BaseURL:              anthropicServer.URL,
			APIKey:               "anth-secret",
		},
		{
			ID:                   "mp_local_keyless",
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 "Local Ollama",
			Protocol:             config.ModelProviderProtocolOpenAIChat,
			BaseURL:              localServer.URL,
			APIKey:               "",
		},
	}
	cfg.DeepSeek.Profiles = []config.DeepSeekProfileConfig{
		{
			ID:           "dsp_other",
			Name:         "Other DeepSeek",
			ProviderType: config.DeepSeekProviderOpenAICompatible,
			BaseURL:      localServer.URL,
			APIKey:       "leaked-profile-secret",
			Model:        "m1",
		},
	}

	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.modelDiscoverClient = geminiServer.Client()

	// 1. OpenCode + Google Gemini provider must force gemini discovery path even when backend="opencode" is passed.
	gemRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/models/discover", `{
		"backend": "opencode",
		"providerId": "mp_gemini"
	}`)
	if gemRec.Code != http.StatusOK {
		t.Fatalf("opencode gemini provider discover status = %d body=%s", gemRec.Code, gemRec.Body.String())
	}
	var gemResp modelDiscoverResponse
	if err := json.NewDecoder(gemRec.Body).Decode(&gemResp); err != nil {
		t.Fatalf("decode gemResp: %v", err)
	}
	if len(gemResp.Models) != 1 || gemResp.Models[0].ID != "gemini-2.5-flash" {
		t.Fatalf("unexpected gemini provider models: %#v", gemResp.Models)
	}

	// 2. DeepSeek + Anthropic provider must probe /v1/models with Anthropic headers even when backend="deepseek" is passed.
	anthRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/models/discover", `{
		"backend": "deepseek",
		"providerId": "mp_anth"
	}`)
	if anthRec.Code != http.StatusOK {
		t.Fatalf("deepseek anthropic provider discover status = %d body=%s", anthRec.Code, anthRec.Body.String())
	}
	var anthResp modelDiscoverResponse
	if err := json.NewDecoder(anthRec.Body).Decode(&anthResp); err != nil {
		t.Fatalf("decode anthResp: %v", err)
	}
	if len(anthResp.Models) != 1 || anthResp.Models[0].ID != "claude-sonnet-4-5" {
		t.Fatalf("unexpected anthropic provider models: %#v", anthResp.Models)
	}

	// 3. Keyless provider with stale profileId must NOT leak profileId's API key.
	localRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/models/discover", `{
		"backend": "deepseek",
		"providerId": "mp_local_keyless",
		"profileId": "dsp_other"
	}`)
	if localRec.Code != http.StatusOK {
		t.Fatalf("keyless local provider discover status = %d body=%s", localRec.Code, localRec.Body.String())
	}
	if localSawAuth != "" {
		t.Fatalf("expected no Authorization header for keyless provider, leaked %q", localSawAuth)
	}

	// 4. Unknown providerId returns 404 instead of silently probing with fallback profile token.
	missingRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/models/discover", `{
		"backend": "deepseek",
		"providerId": "mp_missing",
		"profileId": "dsp_other"
	}`)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown providerId, got %d body=%s", missingRec.Code, missingRec.Body.String())
	}
	assertAdminAPIErrorCode(t, missingRec, "model_provider_not_found")
}
