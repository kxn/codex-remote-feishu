package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/modelcard"
)

const (
	modelDiscoveryTimeout     = 12 * time.Second
	maxModelDiscoveryBodyByte = 2 << 20
)

type adminModelCardsResponse struct {
	SchemaVersion int              `json:"schemaVersion"`
	UpdatedAt     string           `json:"updatedAt,omitempty"`
	Source        string           `json:"source,omitempty"`
	Count         int              `json:"count"`
	Cards         []modelcard.Card `json:"cards"`
}

type adminModelCardsRefreshResponse struct {
	Updated       bool             `json:"updated"`
	SchemaVersion int              `json:"schemaVersion"`
	UpdatedAt     string           `json:"updatedAt,omitempty"`
	Source        string           `json:"source,omitempty"`
	Count         int              `json:"count"`
	Cards         []modelcard.Card `json:"cards"`
}

type modelDiscoverRequest struct {
	Backend      string `json:"backend"`
	ProviderType string `json:"providerType,omitempty"`
	ProviderID   string `json:"providerId,omitempty"`
	BaseURL      string `json:"baseURL"`
	Token        string `json:"token"`
	ProfileID    string `json:"profileID,omitempty"`
}

type discoveredModelItem struct {
	ID        string          `json:"id"`
	OwnedBy   string          `json:"ownedBy,omitempty"`
	Matched   bool            `json:"matched"`
	MatchKind string          `json:"matchKind,omitempty"`
	Card      *modelcard.Card `json:"card,omitempty"`
}

type modelDiscoverResponse struct {
	Models   []discoveredModelItem `json:"models"`
	Endpoint string                `json:"endpoint,omitempty"`
}

type discoveryTarget struct {
	URL     string
	Headers []http.Header
}

type discoveryHTTPError struct {
	Status int
	Detail string
}

func (e *discoveryHTTPError) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	return http.StatusText(e.Status)
}

func (a *App) configureModelCardStore(stateDir string) {
	remoteURL := modelcard.DefaultRemoteURL
	if override, ok := os.LookupEnv("CODEX_REMOTE_MODELCARDS_URL"); ok {
		remoteURL = strings.TrimSpace(override)
	}
	store := modelcard.NewStore(stateDir, remoteURL)
	a.modelCardMu.Lock()
	a.modelCardStore = store
	a.modelCardMu.Unlock()
	modelcard.SetDefaultStore(store)
}

func (a *App) activeModelCardStore() *modelcard.Store {
	a.modelCardMu.RLock()
	store := a.modelCardStore
	a.modelCardMu.RUnlock()
	return store
}

func (a *App) ensureModelCardStore() *modelcard.Store {
	if store := a.activeModelCardStore(); store != nil {
		return store
	}
	a.modelCardMu.Lock()
	defer a.modelCardMu.Unlock()
	if a.modelCardStore != nil {
		return a.modelCardStore
	}
	remoteURL := modelcard.DefaultRemoteURL
	if override, ok := os.LookupEnv("CODEX_REMOTE_MODELCARDS_URL"); ok {
		remoteURL = strings.TrimSpace(override)
	}
	store := modelcard.NewStore("", remoteURL)
	a.modelCardStore = store
	modelcard.SetDefaultStore(store)
	return store
}

func (a *App) modelCardSnapshot() modelcard.Snapshot {
	if store := a.activeModelCardStore(); store != nil {
		return store.Snapshot()
	}
	return modelcard.DefaultSnapshot()
}

func (a *App) runModelCardUpdates(ctx context.Context) {
	store := a.activeModelCardStore()
	if store == nil || store.RemoteURL() == "" || strings.EqualFold(store.RemoteURL(), "off") {
		return
	}
	initialTimer := time.NewTimer(15 * time.Second)
	defer initialTimer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-initialTimer.C:
		if active := a.activeModelCardStore(); active != nil {
			_, _ = active.Refresh(ctx)
		}
	}
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if active := a.activeModelCardStore(); active != nil {
				_, _ = active.Refresh(ctx)
			}
		}
	}
}

func (a *App) handleModelCardsGet(w http.ResponseWriter, _ *http.Request) {
	snap := a.modelCardSnapshot()
	writeJSON(w, http.StatusOK, adminModelCardsResponse{
		SchemaVersion: snap.SchemaVersion,
		UpdatedAt:     snap.UpdatedAt,
		Source:        snap.Source,
		Count:         len(snap.Cards),
		Cards:         snap.Cards,
	})
}

func (a *App) handleModelCardsRefresh(w http.ResponseWriter, r *http.Request) {
	store := a.ensureModelCardStore()
	result, err := store.Refresh(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, apiError{
			Code:    "modelcards_refresh_failed",
			Message: "拉取最新模型卡失败，将继续使用本地缓存快照",
			Details: err.Error(),
		})
		return
	}
	snap := store.Snapshot()
	writeJSON(w, http.StatusOK, adminModelCardsRefreshResponse{
		Updated:       result.Updated,
		SchemaVersion: snap.SchemaVersion,
		UpdatedAt:     snap.UpdatedAt,
		Source:        snap.Source,
		Count:         len(snap.Cards),
		Cards:         snap.Cards,
	})
}

func (a *App) handleModelsDiscover(w http.ResponseWriter, r *http.Request) {
	var req modelDiscoverRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "invalid JSON body",
			Details: err.Error(),
		})
		return
	}
	backend := strings.ToLower(strings.TrimSpace(req.Backend))
	providerType := strings.ToLower(strings.TrimSpace(req.ProviderType))
	baseURL := strings.TrimSpace(req.BaseURL)
	token := strings.TrimSpace(req.Token)
	protocol := ""
	if providerID := strings.TrimSpace(req.ProviderID); providerID != "" {
		a.adminConfigMu.Lock()
		loaded, loadErr := a.loadAdminConfig()
		a.adminConfigMu.Unlock()
		if loadErr != nil {
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "config_unavailable",
				Message: "failed to load config",
				Details: loadErr.Error(),
			})
			return
		}
		provider, ok := config.FindModelProvider(loaded.Config.ModelProviders, providerID)
		if !ok {
			writeAPIError(w, http.StatusNotFound, apiError{
				Code:    "model_provider_not_found",
				Message: "model provider not found",
			})
			return
		}
		protocol = provider.Protocol
		if baseURL == "" {
			baseURL = provider.BaseURL
		}
		if token == "" {
			token = provider.APIKey
		}
		backend, providerType = discoveryParamsForProviderProtocol(provider.Protocol)
	} else if token == "" && strings.TrimSpace(req.ProfileID) != "" {
		token = a.lookupPersistedProfileToken(backend, strings.TrimSpace(req.ProfileID))
	}
	a.executeModelDiscoveryResponse(w, r.Context(), backend, providerType, protocol, baseURL, token)
}

func (a *App) executeModelDiscoveryResponse(w http.ResponseWriter, ctx context.Context, backend, providerType, protocol, rawBaseURL, token string) {
	backend = strings.ToLower(strings.TrimSpace(backend))
	providerType = strings.ToLower(strings.TrimSpace(providerType))
	protocol = config.NormalizeModelProviderProtocol(protocol)
	token = strings.TrimSpace(token)
	explicitBaseURL := strings.TrimSpace(rawBaseURL)
	baseURL := explicitBaseURL
	if baseURL == "" {
		baseURL = defaultDiscoveryBaseURL(backend, providerType)
		if baseURL == "" {
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "discover_base_url_required",
				Message: "请先填写端点地址",
			})
			return
		}
	}
	requireToken := explicitBaseURL == "" ||
		protocol == config.ModelProviderProtocolLegacyDeepSeekOfficial ||
		(backend == "deepseek" && (providerType == "" || config.NormalizeDeepSeekProviderType(providerType) == config.DeepSeekProviderDeepSeekOfficial))
	if token == "" && requireToken {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "discover_token_required",
			Message: "请先填写认证 Token / API Key",
		})
		return
	}
	targets, err := buildModelDiscoveryTargets(backend, providerType, baseURL, token)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "discover_base_url_invalid",
			Message: "端点地址格式无效，仅支持 http:// 或 https://",
			Details: redactSecret(err.Error(), token),
		})
		return
	}
	rawModels, usedEndpoint, probeErr := a.probeModelDiscoveryTargets(ctx, targets)
	if probeErr != nil {
		status, code, msg := classifyDiscoveryProbeError(probeErr, token)
		writeAPIError(w, status, apiError{
			Code:    code,
			Message: msg,
			Details: redactSecret(probeErr.Error(), token),
		})
		return
	}
	snap := a.modelCardSnapshot()
	items := make([]discoveredModelItem, 0, len(rawModels))
	for _, entry := range rawModels {
		lookup := modelcard.LookupInSnapshot(snap, entry.ID)
		item := discoveredModelItem{
			ID:        entry.ID,
			OwnedBy:   entry.OwnedBy,
			Matched:   lookup.Matched,
			MatchKind: lookup.MatchKind,
		}
		if lookup.Matched {
			cardCopy := lookup.Card
			item.Card = &cardCopy
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, modelDiscoverResponse{
		Models:   items,
		Endpoint: redactSecret(usedEndpoint, token),
	})
}

func (a *App) lookupPersistedProfileToken(backend, profileID string) string {
	a.adminConfigMu.Lock()
	defer a.adminConfigMu.Unlock()
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return ""
	}
	switch backend {
	case "claude":
		idx := config.IndexOfClaudeProfile(loaded.Config.Claude.Profiles, profileID)
		if idx >= 0 {
			expanded, _, status := config.ExpandClaudeProfile(loaded.Config, loaded.Config.Claude.Profiles[idx])
			if status == "" {
				return strings.TrimSpace(expanded.AuthToken)
			}
		}
	case "codex":
		records := config.NormalizeCodexAPIProfileRecords(loaded.Config.Codex.Profiles)
		idx := config.IndexOfCodexAPIProfile(records, profileID)
		if idx >= 0 {
			if cur, ok := config.CurrentCodexAPIProfile(records[idx]); ok {
				resolved, _, status := config.ResolveCodexProfileSecret(loaded.Config, cur)
				if status == "" {
					return strings.TrimSpace(resolved.APIKey)
				}
			}
		}
	case "opencode":
		records := config.NormalizeOpenCodeAPIProfileRecords(loaded.Config.OpenCode.Profiles)
		idx := config.IndexOfOpenCodeAPIProfile(records, profileID)
		if idx >= 0 {
			if cur, ok := config.CurrentOpenCodeAPIProfile(records[idx]); ok {
				expanded, _, status := config.ExpandOpenCodeProfile(loaded.Config, cur)
				if status == "" {
					return strings.TrimSpace(expanded.APIKey)
				}
			}
		}
	case "deepseek":
		records := config.NormalizeDeepSeekProfiles(loaded.Config.DeepSeek.Profiles)
		idx := config.IndexOfDeepSeekProfile(records, profileID)
		if idx >= 0 {
			expanded, _, status := config.ExpandDeepSeekProfile(loaded.Config, records[idx])
			if status == "" {
				return strings.TrimSpace(expanded.APIKey)
			}
		}
	}
	return ""
}

func isGeminiProviderType(providerType string) bool {
	return providerType == config.OpenCodeProviderTypeGoogleGemini || providerType == "google-gemini" || providerType == "gemini"
}

func defaultDiscoveryBaseURL(backend, providerType string) string {
	switch backend {
	case "claude":
		return "https://api.anthropic.com"
	case "codex":
		return "https://api.openai.com/v1"
	case "opencode":
		if isGeminiProviderType(providerType) {
			return "https://generativelanguage.googleapis.com"
		}
	case "deepseek":
		if pt := config.NormalizeDeepSeekProviderType(providerType); pt == "" || pt == config.DeepSeekProviderDeepSeekOfficial {
			return "https://api.deepseek.com"
		}
	}
	return ""
}

func buildModelDiscoveryTargets(backend, providerType, rawBaseURL, token string) ([]discoveryTarget, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawBaseURL))
	if err != nil || !parsed.IsAbs() || strings.TrimSpace(parsed.Host) == "" {
		return nil, errors.New("invalid base url")
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("unsupported url scheme")
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	cleanPath := trimDiscoveryEndpointSuffix(parsed.Path)
	parsed.Path = cleanPath

	baseNoTrail := strings.TrimRight(parsed.String(), "/")
	lowerPath := strings.ToLower(strings.TrimRight(cleanPath, "/"))

	switch {
	case backend == "opencode" && isGeminiProviderType(providerType):
		paths := []string{"/v1beta/models", "/models"}
		if strings.HasSuffix(lowerPath, "/v1beta") || strings.HasSuffix(lowerPath, "/v1") {
			paths = []string{"/models"}
		}
		targets := make([]discoveryTarget, 0, len(paths))
		for _, suffix := range paths {
			u := baseNoTrail + suffix
			if token != "" {
				u += "?key=" + url.QueryEscape(token)
			}
			targets = append(targets, discoveryTarget{URL: u, Headers: []http.Header{{}}})
		}
		return targets, nil

	case backend == "claude", backend == "deepseek" && config.NormalizeDeepSeekProviderType(providerType) == config.DeepSeekProviderAnthropicCompatible:
		paths := []string{"/v1/models", "/models"}
		if strings.HasSuffix(lowerPath, "/v1") {
			paths = []string{"/models"}
		}
		headers := []http.Header{{}}
		if token != "" {
			dualHeader := http.Header{
				"x-api-key":         {token},
				"Authorization":     {"Bearer " + token},
				"anthropic-version": {"2023-06-01"},
			}
			keyOnlyHeader := http.Header{
				"x-api-key":         {token},
				"anthropic-version": {"2023-06-01"},
			}
			bearerOnlyHeader := http.Header{
				"Authorization":     {"Bearer " + token},
				"anthropic-version": {"2023-06-01"},
			}
			headers = []http.Header{dualHeader, keyOnlyHeader, bearerOnlyHeader}
		}
		targets := make([]discoveryTarget, 0, len(paths))
		for _, suffix := range paths {
			targets = append(targets, discoveryTarget{
				URL:     baseNoTrail + suffix,
				Headers: headers,
			})
		}
		return targets, nil

	default:
		headers := []http.Header{{}}
		if token != "" {
			headers = []http.Header{{"Authorization": {"Bearer " + token}}}
		}
		var paths []string
		switch {
		case strings.HasSuffix(lowerPath, "/v1") || strings.HasSuffix(lowerPath, "/v1beta") || strings.HasSuffix(lowerPath, "/v1alpha"):
			paths = []string{"/models"}
		case lowerPath == "":
			paths = []string{"/v1/models", "/models"}
		default:
			paths = []string{"/models", "/v1/models"}
		}
		targets := make([]discoveryTarget, 0, len(paths))
		for _, suffix := range paths {
			targets = append(targets, discoveryTarget{
				URL:     baseNoTrail + suffix,
				Headers: headers,
			})
		}
		return targets, nil
	}
}

func trimDiscoveryEndpointSuffix(rawPath string) string {
	trimmed := strings.TrimRight(rawPath, "/")
	lower := strings.ToLower(trimmed)
	for _, suffix := range []string{"/chat/completions", "/responses", "/messages", "/models"} {
		if strings.HasSuffix(lower, suffix) {
			return trimmed[:len(trimmed)-len(suffix)]
		}
	}
	return trimmed
}

type parsedModelEntry struct {
	ID      string
	OwnedBy string
}

func (a *App) discoveryHTTPClient() *http.Client {
	if a.modelDiscoverClient != nil {
		return a.modelDiscoverClient
	}
	return &http.Client{Timeout: modelDiscoveryTimeout}
}

func (a *App) probeModelDiscoveryTargets(ctx context.Context, targets []discoveryTarget) ([]parsedModelEntry, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, modelDiscoveryTimeout)
	defer cancel()
	client := a.discoveryHTTPClient()

	var lastErr error
	for _, target := range targets {
		models, err := probeOneTarget(probeCtx, client, target)
		if err == nil {
			return models, target.URL, nil
		}
		lastErr = err
		var httpErr *discoveryHTTPError
		if errors.As(err, &httpErr) && (httpErr.Status == http.StatusNotFound || httpErr.Status == http.StatusMethodNotAllowed) {
			continue
		}
		return nil, "", err
	}
	return nil, "", lastErr
}

func probeOneTarget(ctx context.Context, client *http.Client, target discoveryTarget) ([]parsedModelEntry, error) {
	var lastErr error
	for _, headers := range target.Headers {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.URL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		for k, vals := range headers {
			for _, v := range vals {
				req.Header.Set(k, v)
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxModelDiscoveryBodyByte))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			models, parseErr := parseDiscoveredModelsPayload(body)
			if parseErr != nil {
				return nil, parseErr
			}
			return models, nil
		}
		lastErr = &discoveryHTTPError{
			Status: resp.StatusCode,
			Detail: strings.TrimSpace(string(body)),
		}
		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

var errInvalidModelDiscoveryPayload = errors.New("invalid model discovery response payload")

func parseDiscoveredModelsPayload(raw []byte) ([]parsedModelEntry, error) {
	var envelope struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
		Models []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			DisplayName string `json:"displayName"`
		} `json:"models"`
	}
	seen := make(map[string]struct{})
	out := make([]parsedModelEntry, 0)
	add := func(id, ownedBy string) {
		id = strings.TrimSpace(id)
		id = strings.TrimPrefix(id, "models/")
		if id == "" {
			return
		}
		if _, exists := seen[id]; exists {
			return
		}
		seen[id] = struct{}{}
		out = append(out, parsedModelEntry{ID: id, OwnedBy: strings.TrimSpace(ownedBy)})
	}

	if err := json.Unmarshal(raw, &envelope); err == nil {
		if envelope.Data != nil {
			for _, item := range envelope.Data {
				add(item.ID, item.OwnedBy)
			}
			return out, nil
		}
		if envelope.Models != nil {
			for _, item := range envelope.Models {
				id := item.ID
				if id == "" {
					id = item.Name
				}
				add(id, "")
			}
			return out, nil
		}
	}

	var bareArray []struct {
		ID      string `json:"id"`
		OwnedBy string `json:"owned_by"`
	}
	if err := json.Unmarshal(raw, &bareArray); err == nil {
		for _, item := range bareArray {
			add(item.ID, item.OwnedBy)
		}
		return out, nil
	}
	return nil, errInvalidModelDiscoveryPayload
}

func classifyDiscoveryProbeError(err error, token string) (int, string, string) {
	if errors.Is(err, errInvalidModelDiscoveryPayload) {
		return http.StatusBadGateway, "discover_invalid_response", "端点返回格式不是标准模型列表，请手动输入模型名"
	}
	var httpErr *discoveryHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return http.StatusBadGateway, "discover_auth_failed", "认证失败（HTTP 401/403），请检查 Token / API Key"
		case http.StatusNotFound, http.StatusMethodNotAllowed:
			return http.StatusBadGateway, "discover_endpoint_not_found", "当前端点未开放模型列表接口，请直接手动输入模型名"
		default:
			return http.StatusBadGateway, "discover_upstream_error", "端点返回异常响应，请检查地址和认证信息"
		}
	}
	_ = redactSecret(err.Error(), token)
	return http.StatusBadGateway, "discover_unreachable", "无法连接到端点，请检查端点地址或本地网络/代理"
}

func redactSecret(text, secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return text
	}
	text = strings.ReplaceAll(text, secret, "***")
	if escaped := url.QueryEscape(secret); escaped != "" && escaped != secret {
		text = strings.ReplaceAll(text, escaped, "***")
	}
	return text
}
