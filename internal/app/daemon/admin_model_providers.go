package daemon

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/profilecontextstate"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type adminModelProviderView struct {
	ID                string   `json:"id"`
	Revision          uint64   `json:"revision"`
	ETag              string   `json:"etag,omitempty"`
	Name              string   `json:"name"`
	Protocol          string   `json:"protocol"`
	LegacyProtocol    bool     `json:"legacyProtocol,omitempty"`
	SupportedBackends []string `json:"supportedBackends"`
	BaseURL           string   `json:"baseURL,omitempty"`
	HasAPIKey         bool     `json:"hasAPIKey"`
	ExtraModels       []string `json:"extraModels,omitempty"`
	ReferenceCount    int      `json:"referenceCount"`
}

type modelProvidersResponse struct {
	Providers []adminModelProviderView `json:"providers"`
}

type modelProviderResponse struct {
	Provider adminModelProviderView `json:"provider"`
}

type modelProviderWriteRequest struct {
	Name        *string   `json:"name"`
	Protocol    *string   `json:"protocol"`
	BaseURL     *string   `json:"baseURL"`
	APIKey      *string   `json:"apiKey"`
	ClearAPIKey *bool     `json:"clearAPIKey"`
	ExtraModels *[]string `json:"extraModels"`
}

type modelProviderDiscoverRequest struct {
	ProviderID string `json:"providerId,omitempty"`
	Protocol   string `json:"protocol,omitempty"`
	BaseURL    string `json:"baseURL,omitempty"`
	APIKey     string `json:"apiKey,omitempty"`
	Token      string `json:"token,omitempty"`
}

type modelProviderProtocolConflictError struct {
	ProviderID string
	References []profileReference
}

func (e *modelProviderProtocolConflictError) Error() string {
	return "model_provider_protocol_conflict"
}

func adminModelProviderViewFromConfig(cfg config.AppConfig, provider config.ModelProviderConfig) adminModelProviderView {
	norm := config.NormalizeModelProviderConfig(provider)
	refs := modelProviderReferences(cfg, norm.ID)
	publicBaseURL := config.SanitizePublicBaseURL(norm.BaseURL)
	return adminModelProviderView{
		ID:                norm.ID,
		Revision:          norm.Revision,
		ETag:              config.ModelProviderETag(norm.ID, norm.Revision),
		Name:              norm.Name,
		Protocol:          norm.Protocol,
		LegacyProtocol:    config.IsLegacyModelProviderProtocol(norm.Protocol),
		SupportedBackends: config.ModelProviderSupportedBackends(norm.Protocol),
		BaseURL:           publicBaseURL,
		HasAPIKey:         norm.APIKey != "",
		ExtraModels:       append([]string(nil), norm.ExtraModels...),
		ReferenceCount:    len(refs),
	}
}

func modelProviderReferences(cfg config.AppConfig, providerID string) []profileReference {
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return nil
	}
	var refs []profileReference
	for _, record := range config.NormalizeCodexAPIProfileRecords(cfg.Codex.Profiles) {
		current, hasCurrent := config.CurrentCodexAPIProfile(record)
		profileName := strings.TrimSpace(record.ID)
		if hasCurrent {
			profileName = xutil.FirstNonEmpty(strings.TrimSpace(current.Name), profileName)
		}
		matchedCurrent := false
		matchedHistorical := false
		for _, rev := range record.Revisions {
			if rev.Kind != config.CodexProfileKindAPI || strings.TrimSpace(rev.ProviderID) != providerID {
				continue
			}
			if hasCurrent && rev.Revision == current.Revision {
				matchedCurrent = true
			} else {
				matchedHistorical = true
			}
		}
		if matchedCurrent {
			refs = append(refs, profileReference{
				Kind:   "codex_profile",
				Name:   profileName,
				Reason: "used by Codex profile",
			})
		} else if matchedHistorical {
			refs = append(refs, profileReference{
				Kind:   "codex_profile",
				Name:   profileName,
				Reason: "retained by Codex profile revision",
			})
		}
	}
	for _, profile := range config.NormalizeClaudeProfiles(cfg.Claude.Profiles) {
		if config.NormalizeClaudeAuthMode(profile.AuthMode) == config.ClaudeAuthModeInherit || strings.TrimSpace(profile.ProviderID) != providerID {
			continue
		}
		refs = append(refs, profileReference{
			Kind:   "claude_profile",
			Name:   xutil.FirstNonEmpty(strings.TrimSpace(profile.Name), profile.ID),
			Reason: "used by Claude profile",
		})
	}
	for _, record := range config.NormalizeOpenCodeAPIProfileRecords(cfg.OpenCode.Profiles) {
		current, hasCurrent := config.CurrentOpenCodeAPIProfile(record)
		profileName := strings.TrimSpace(record.ID)
		if hasCurrent {
			profileName = xutil.FirstNonEmpty(strings.TrimSpace(current.Name), profileName)
		}
		matchedCurrent := false
		matchedHistorical := false
		for _, rev := range record.Revisions {
			if rev.SourceKind == config.OpenCodeSourceKindNative || strings.TrimSpace(rev.ProviderID) != providerID {
				continue
			}
			if hasCurrent && rev.Revision == current.Revision {
				matchedCurrent = true
			} else {
				matchedHistorical = true
			}
		}
		if matchedCurrent {
			refs = append(refs, profileReference{
				Kind:   "opencode_profile",
				Name:   profileName,
				Reason: "used by OpenCode profile",
			})
		} else if matchedHistorical {
			refs = append(refs, profileReference{
				Kind:   "opencode_profile",
				Name:   profileName,
				Reason: "retained by OpenCode profile revision",
			})
		}
	}
	for _, profile := range config.NormalizeDeepSeekProfiles(cfg.DeepSeek.Profiles) {
		if strings.EqualFold(strings.TrimSpace(profile.SourceKind), config.DeepSeekSourceKindNative) || strings.TrimSpace(profile.ProviderID) != providerID {
			continue
		}
		refs = append(refs, profileReference{
			Kind:   "deepseek_profile",
			Name:   xutil.FirstNonEmpty(strings.TrimSpace(profile.Name), profile.ID),
			Reason: "used by DeepSeek profile",
		})
	}
	if strings.TrimSpace(cfg.VisionAssist.ProviderID) == providerID {
		refs = append(refs, profileReference{
			Kind:   "vision_assist",
			Name:   "视觉辅助",
			Reason: "assigned to Vision Assist",
		})
	}
	return refs
}

func incompatibleModelProviderReferences(cfg config.AppConfig, providerID, nextProtocol string) []profileReference {
	all := modelProviderReferences(cfg, providerID)
	var incompatible []profileReference
	for _, ref := range all {
		var backend string
		switch ref.Kind {
		case "codex_profile":
			backend = "codex"
		case "claude_profile":
			backend = "claude"
		case "opencode_profile":
			backend = "opencode"
		case "deepseek_profile":
			backend = "deepseek"
		case "vision_assist":
			backend = "vision"
		default:
			continue
		}
		if !config.ModelProviderSupportsBackend(nextProtocol, backend) {
			incompatible = append(incompatible, ref)
		}
	}
	return incompatible
}

func (a *App) handleModelProvidersList(w http.ResponseWriter, _ *http.Request) {
	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	a.adminConfigMu.Unlock()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	providers := config.NormalizeModelProviders(loaded.Config.ModelProviders)
	views := make([]adminModelProviderView, 0, len(providers))
	for _, provider := range providers {
		views = append(views, adminModelProviderViewFromConfig(loaded.Config, provider))
	}
	writeJSON(w, http.StatusOK, modelProvidersResponse{Providers: views})
}

func (a *App) handleModelProviderCreate(w http.ResponseWriter, r *http.Request) {
	var req modelProviderWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "failed to decode model provider payload",
			Details: err.Error(),
		})
		return
	}
	rawProtocol := optionalStringValue(req.Protocol)
	if !config.IsSelectableModelProviderProtocol(rawProtocol) {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_model_provider_protocol",
			Message: "unsupported or non-selectable model provider protocol",
			Details: rawProtocol,
		})
		return
	}

	input := modelProviderInputFromRequest(req, nil)
	a.adminConfigMu.Lock()
	created, _, err := a.createModelProviderLocked(input)
	a.adminConfigMu.Unlock()
	if err != nil {
		writeModelProviderError(w, err)
		return
	}
	w.Header().Set("ETag", created.ETag)
	writeJSON(w, http.StatusCreated, modelProviderResponse{Provider: created})
}

func (a *App) handleModelProviderUpdate(w http.ResponseWriter, r *http.Request) {
	providerID := strings.TrimSpace(r.PathValue("id"))
	var req modelProviderWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "failed to decode model provider payload",
			Details: err.Error(),
		})
		return
	}

	a.adminConfigMu.Lock()
	updatedCfg, updatedView, currentETag, err := a.updateModelProviderLocked(providerID, r.Header.Get("If-Match"), req)
	a.adminConfigMu.Unlock()
	if currentETag != "" {
		w.Header().Set("ETag", currentETag)
	}
	if err != nil {
		if errors.Is(err, profilecontextstate.ErrETagMismatch) {
			writeAPIError(w, http.StatusPreconditionFailed, apiError{
				Code:    "model_provider_revision_conflict",
				Message: "the model provider changed; reload and retry",
				Details: map[string]any{"provider": updatedView},
			})
			return
		}
		var protoConflict *modelProviderProtocolConflictError
		if errors.As(err, &protoConflict) {
			writeProfileInUseError(w, "model_provider_protocol_conflict", "new protocol is incompatible with referencing profiles", protoConflict.ProviderID, protoConflict.References)
			return
		}
		writeModelProviderError(w, err)
		return
	}
	// Release adminConfigMu before acquiring App.mu to preserve lock ordering (Pitfall #15).
	a.syncAllProfileCatalogsAfterProviderChange(updatedCfg)
	a.evictIdleRuntimesForProvider(updatedCfg, providerID)
	a.markNonCodexSurfacesRefreshPendingForProvider(updatedCfg, providerID)
	w.Header().Set("ETag", updatedView.ETag)
	writeJSON(w, http.StatusOK, modelProviderResponse{Provider: updatedView})
}

func (a *App) handleModelProviderDelete(w http.ResponseWriter, r *http.Request) {
	providerID := strings.TrimSpace(r.PathValue("id"))
	a.adminConfigMu.Lock()
	updatedCfg, currentETag, err := a.deleteModelProviderLocked(providerID, r.Header.Get("If-Match"))
	a.adminConfigMu.Unlock()
	if currentETag != "" {
		w.Header().Set("ETag", currentETag)
	}
	if err != nil {
		if errors.Is(err, profilecontextstate.ErrETagMismatch) {
			writeAPIError(w, http.StatusPreconditionFailed, apiError{
				Code:    "model_provider_revision_conflict",
				Message: "the model provider changed; reload and retry",
			})
			return
		}
		writeModelProviderError(w, err)
		return
	}
	a.syncAllProfileCatalogsAfterProviderChange(updatedCfg)
	a.evictIdleDeepSeekRuntimes()
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) handleModelProviderReferences(w http.ResponseWriter, r *http.Request) {
	providerID := strings.TrimSpace(r.PathValue("id"))
	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	a.adminConfigMu.Unlock()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	if _, ok := config.FindModelProvider(loaded.Config.ModelProviders, providerID); !ok {
		writeAPIError(w, http.StatusNotFound, apiError{
			Code:    "model_provider_not_found",
			Message: "model provider not found",
		})
		return
	}
	refs := modelProviderReferences(loaded.Config, providerID)
	if refs == nil {
		refs = []profileReference{}
	}
	writeJSON(w, http.StatusOK, profileReferencesResponse{
		ProfileID:  providerID,
		References: refs,
	})
}

func (a *App) handleModelProviderDiscoverModels(w http.ResponseWriter, r *http.Request) {
	var req modelProviderDiscoverRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "failed to decode discovery request",
			Details: err.Error(),
		})
		return
	}
	protocol := config.NormalizeModelProviderProtocol(req.Protocol)
	baseURL := strings.TrimSpace(req.BaseURL)
	token := strings.TrimSpace(xutil.FirstNonEmpty(req.APIKey, req.Token))
	providerID := strings.TrimSpace(req.ProviderID)

	if providerID != "" {
		a.adminConfigMu.Lock()
		loaded, err := a.loadAdminConfig()
		a.adminConfigMu.Unlock()
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "config_unavailable",
				Message: "failed to load config",
				Details: err.Error(),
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
		if protocol == "" {
			protocol = provider.Protocol
		}
		if baseURL == "" {
			baseURL = provider.BaseURL
		}
		if token == "" {
			token = provider.APIKey
		}
	}

	if protocol == "" || (!config.IsSelectableModelProviderProtocol(protocol) && !(providerID != "" && config.IsLegacyModelProviderProtocol(protocol))) {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_model_provider_protocol",
			Message: "unsupported model provider protocol",
			Details: req.Protocol,
		})
		return
	}

	backend, providerType := discoveryParamsForProviderProtocol(protocol)
	a.executeModelDiscoveryResponse(w, r.Context(), backend, providerType, protocol, baseURL, token)
}

func discoveryParamsForProviderProtocol(protocol string) (backend, providerType string) {
	switch config.NormalizeModelProviderProtocol(protocol) {
	case config.ModelProviderProtocolOpenAIResponses:
		return "codex", ""
	case config.ModelProviderProtocolOpenAIChat:
		return "opencode", config.OpenCodeProviderTypeOpenAICompatibleChat
	case config.ModelProviderProtocolAnthropicMessages:
		return "claude", ""
	case config.ModelProviderProtocolGoogleGemini:
		return "opencode", config.OpenCodeProviderTypeGoogleGemini
	case config.ModelProviderProtocolLegacyDeepSeekOfficial:
		return "deepseek", config.DeepSeekProviderDeepSeekOfficial
	default:
		return "", ""
	}
}

func (a *App) createModelProviderLocked(input config.ModelProviderInput) (adminModelProviderView, config.AppConfig, error) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return adminModelProviderView{}, config.AppConfig{}, fmt.Errorf("config_unavailable: %w", err)
	}
	created, err := config.PrepareModelProviderCreate(loaded.Config.ModelProviders, input)
	if err != nil {
		return adminModelProviderView{}, config.AppConfig{}, err
	}
	updated := loaded.Config
	updated.ModelProviders = append(append([]config.ModelProviderConfig(nil), updated.ModelProviders...), created)
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return adminModelProviderView{}, config.AppConfig{}, fmt.Errorf("config_write_failed: %w", err)
	}
	return adminModelProviderViewFromConfig(updated, created), updated, nil
}

func (a *App) updateModelProviderLocked(providerID, expectedETag string, req modelProviderWriteRequest) (config.AppConfig, adminModelProviderView, string, error) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return config.AppConfig{}, adminModelProviderView{}, "", fmt.Errorf("config_unavailable: %w", err)
	}
	index := config.IndexOfModelProvider(loaded.Config.ModelProviders, providerID)
	if index < 0 {
		return config.AppConfig{}, adminModelProviderView{}, "", fmt.Errorf("model_provider_not_found")
	}
	current := config.NormalizeModelProviderConfig(loaded.Config.ModelProviders[index])
	currentETag := config.ModelProviderETag(current.ID, current.Revision)
	currentView := adminModelProviderViewFromConfig(loaded.Config, current)
	if trimmed := strings.TrimSpace(expectedETag); trimmed != "" && trimmed != currentETag {
		return config.AppConfig{}, currentView, currentETag, profilecontextstate.ErrETagMismatch
	}
	if req.Protocol != nil {
		nextProto := config.NormalizeModelProviderProtocol(*req.Protocol)
		if nextProto == "" || (!config.IsSelectableModelProviderProtocol(nextProto) && !(config.IsLegacyModelProviderProtocol(nextProto) && nextProto == current.Protocol)) {
			return config.AppConfig{}, currentView, currentETag, fmt.Errorf("invalid_model_provider_protocol: %s", *req.Protocol)
		}
		if nextProto != current.Protocol {
			if incompatible := incompatibleModelProviderReferences(loaded.Config, current.ID, nextProto); len(incompatible) > 0 {
				return config.AppConfig{}, currentView, currentETag, &modelProviderProtocolConflictError{
					ProviderID: current.ID,
					References: incompatible,
				}
			}
		}
	}
	input := modelProviderInputFromRequest(req, &current)
	next, changed, err := config.PrepareModelProviderUpdate(loaded.Config.ModelProviders, current.ID, input)
	if err != nil {
		return config.AppConfig{}, currentView, currentETag, err
	}
	if !changed {
		return loaded.Config, currentView, currentETag, nil
	}
	updated := loaded.Config
	updated.ModelProviders = append([]config.ModelProviderConfig(nil), updated.ModelProviders...)
	updated.ModelProviders[index] = next
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return config.AppConfig{}, currentView, currentETag, fmt.Errorf("config_write_failed: %w", err)
	}
	return updated, adminModelProviderViewFromConfig(updated, next), config.ModelProviderETag(next.ID, next.Revision), nil
}

func (a *App) deleteModelProviderLocked(providerID, expectedETag string) (config.AppConfig, string, error) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return config.AppConfig{}, "", fmt.Errorf("config_unavailable: %w", err)
	}
	index := config.IndexOfModelProvider(loaded.Config.ModelProviders, providerID)
	if index < 0 {
		return config.AppConfig{}, "", fmt.Errorf("model_provider_not_found")
	}
	current := config.NormalizeModelProviderConfig(loaded.Config.ModelProviders[index])
	currentETag := config.ModelProviderETag(current.ID, current.Revision)
	if trimmed := strings.TrimSpace(expectedETag); trimmed != "" && trimmed != currentETag {
		return config.AppConfig{}, currentETag, profilecontextstate.ErrETagMismatch
	}
	if refs := modelProviderReferences(loaded.Config, current.ID); len(refs) > 0 {
		return config.AppConfig{}, currentETag, &profileInUseError{
			Code:       "model_provider_in_use",
			Message:    "model provider is still referenced",
			ProfileID:  current.ID,
			References: refs,
		}
	}
	updated := loaded.Config
	updated.ModelProviders = append(append([]config.ModelProviderConfig(nil), updated.ModelProviders[:index]...), updated.ModelProviders[index+1:]...)
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return config.AppConfig{}, currentETag, fmt.Errorf("config_write_failed: %w", err)
	}
	return updated, currentETag, nil
}

func modelProviderInputFromRequest(req modelProviderWriteRequest, existing *config.ModelProviderConfig) config.ModelProviderInput {
	input := config.ModelProviderInput{}
	if existing != nil {
		input.Name = existing.Name
		input.Protocol = existing.Protocol
		input.BaseURL = existing.BaseURL
		input.ExtraModels = append([]string(nil), existing.ExtraModels...)
	}
	if req.Name != nil {
		input.Name = strings.TrimSpace(*req.Name)
	}
	if req.Protocol != nil {
		input.Protocol = strings.TrimSpace(*req.Protocol)
	}
	if req.BaseURL != nil {
		input.BaseURL = strings.TrimSpace(*req.BaseURL)
	}
	if req.ClearAPIKey != nil {
		input.ClearAPIKey = *req.ClearAPIKey
	}
	if req.APIKey != nil {
		input.APIKey = *req.APIKey
	}
	if req.ExtraModels != nil {
		input.ExtraModels = append([]string(nil), (*req.ExtraModels)...)
	}
	return input
}

func (a *App) syncAllProfileCatalogsAfterProviderChange(cfg config.AppConfig) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncCodexProfilesCatalogLocked(cfg)
	a.syncClaudeProfilesCatalogLocked(cfg)
	a.syncOpenCodeProfilesCatalogLocked(cfg)
	a.syncDeepSeekProfilesCatalogLocked(cfg)
	a.refreshCodexSurfaceRuntimeContractsLocked(cfg)
}

func canonicalBackendProfileID(backend agentproto.Backend, id string) string {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendCodex:
		return state.NormalizeCodexProfileID(id)
	case agentproto.BackendClaude:
		if state.NormalizeClaudeProfileID(id) == state.DefaultClaudeProfileID {
			return state.DefaultClaudeProfileID
		}
		return config.CanonicalClaudeProfileID(id)
	case agentproto.BackendOpenCode:
		return config.NormalizeOpenCodeProfileID(id)
	case agentproto.BackendDeepSeek:
		if config.IsBuiltInDeepSeekProfileID(id) || state.NormalizeDeepSeekProfileID(id) == state.DefaultDeepSeekProfileID {
			return state.DefaultDeepSeekProfileID
		}
		return config.CanonicalDeepSeekProfileID(id)
	case agentproto.BackendAntigravity:
		return state.NormalizeAntigravityProfileID(id)
	default:
		return strings.TrimSpace(id)
	}
}

func providerBoundProfilesByBackend(cfg config.AppConfig, providerID string) map[agentproto.Backend]map[string]bool {
	providerID = strings.TrimSpace(providerID)
	out := map[agentproto.Backend]map[string]bool{}
	if providerID == "" {
		return out
	}
	add := func(backend agentproto.Backend, id string) {
		id = canonicalBackendProfileID(backend, id)
		if id == "" {
			return
		}
		set := out[backend]
		if set == nil {
			set = map[string]bool{}
			out[backend] = set
		}
		set[id] = true
	}
	for _, record := range cfg.Codex.Profiles {
		if cur, ok := config.CurrentCodexAPIProfile(record); ok && strings.TrimSpace(cur.ProviderID) == providerID {
			add(agentproto.BackendCodex, record.ID)
		}
	}
	for _, p := range cfg.Claude.Profiles {
		if strings.TrimSpace(p.ProviderID) == providerID {
			add(agentproto.BackendClaude, p.ID)
		}
	}
	for _, record := range cfg.OpenCode.Profiles {
		if cur, ok := config.CurrentOpenCodeAPIProfile(record); ok && strings.TrimSpace(cur.ProviderID) == providerID {
			add(agentproto.BackendOpenCode, record.ID)
		}
	}
	for _, p := range cfg.DeepSeek.Profiles {
		if strings.TrimSpace(p.ProviderID) == providerID {
			add(agentproto.BackendDeepSeek, p.ID)
		}
	}
	return out
}

func instanceProfileIDForBackend(backend agentproto.Backend, inst *state.InstanceRecord) string {
	if inst == nil {
		return ""
	}
	switch backend {
	case agentproto.BackendCodex:
		if inst.CodexAdmissionRef != nil && strings.TrimSpace(inst.CodexAdmissionRef.ProfileRef.ID) != "" {
			return canonicalBackendProfileID(backend, inst.CodexAdmissionRef.ProfileRef.ID)
		}
		return canonicalBackendProfileID(backend, inst.CodexProfileID)
	case agentproto.BackendClaude:
		return canonicalBackendProfileID(backend, inst.ClaudeProfileID)
	case agentproto.BackendOpenCode:
		if inst.OpenCodeAdmissionRef != nil && strings.TrimSpace(inst.OpenCodeAdmissionRef.ProfileRef.ID) != "" {
			return canonicalBackendProfileID(backend, inst.OpenCodeAdmissionRef.ProfileRef.ID)
		}
		return canonicalBackendProfileID(backend, inst.OpenCodeProfileID)
	case agentproto.BackendDeepSeek:
		return canonicalBackendProfileID(backend, inst.DeepSeekProfileID)
	case agentproto.BackendAntigravity:
		return canonicalBackendProfileID(backend, inst.AntigravityProfileID)
	default:
		return ""
	}
}

func (a *App) markNonCodexSurfacesRefreshPendingForProvider(cfg config.AppConfig, providerID string) {
	a.markNonCodexSurfacesRefreshPendingForProfiles(providerBoundProfilesByBackend(cfg, providerID))
}

func (a *App) markNonCodexSurfacesRefreshPendingForProfiles(affected map[agentproto.Backend]map[string]bool) {
	if a == nil || a.service == nil || len(affected) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, surface := range a.service.Surfaces() {
		if surface == nil {
			continue
		}
		contract := state.SurfaceDesiredBackendContract(surface)
		if !state.IsHeadlessProductMode(contract.ProductMode) {
			continue
		}
		backend := agentproto.NormalizeBackend(contract.Backend)
		if backend == agentproto.BackendCodex {
			continue
		}
		allowed := affected[backend]
		if len(allowed) == 0 {
			continue
		}
		attachedID := strings.TrimSpace(surface.AttachedInstanceID)
		if attachedID == "" && surface.PendingHeadless == nil {
			continue
		}
		var profileID string
		switch backend {
		case agentproto.BackendClaude:
			profileID = canonicalBackendProfileID(backend, contract.ClaudeProfileID)
		case agentproto.BackendOpenCode:
			profileID = canonicalBackendProfileID(backend, contract.OpenCodeProfileID)
		case agentproto.BackendDeepSeek:
			profileID = canonicalBackendProfileID(backend, contract.DeepSeekProfileID)
		case agentproto.BackendAntigravity:
			profileID = canonicalBackendProfileID(backend, contract.AntigravityProfileID)
		}
		if profileID != "" && allowed[profileID] {
			surface.ContractRefreshPending = true
			if attachedID != "" {
				surface.ContractRefreshInstanceID = attachedID
			}
		}
	}
}

func (a *App) evictIdleRuntimesForProvider(cfg config.AppConfig, providerID string) {
	a.evictIdleRuntimesForProfiles(providerBoundProfilesByBackend(cfg, providerID))
}

func (a *App) evictIdleRuntimesForProfiles(affected map[agentproto.Backend]map[string]bool) {
	if a == nil || len(affected) == 0 {
		return
	}
	if tr := a.activeTeamRuntime(); tr != nil && tr.Carrier != nil {
		for backend := range affected {
			tr.Carrier.StopIdleSlotsForBackend(backend, 2*time.Second)
		}
	}
	a.mu.Lock()
	idleTargets := a.collectIdleProviderTargetsLocked(affected)
	a.mu.Unlock()
	a.stopManagedHeadlessTargets(idleTargets, nil)
}

func (a *App) collectIdleProviderTargetsLocked(affected map[agentproto.Backend]map[string]bool) []managedHeadlessStopTarget {
	busyInstances := map[string]bool{}
	for _, inst := range a.service.Instances() {
		if inst != nil && strings.TrimSpace(inst.ActiveTurnID) != "" {
			busyInstances[inst.InstanceID] = true
		}
	}
	for _, pending := range a.service.PendingRemoteTurns() {
		if id := strings.TrimSpace(pending.InstanceID); id != "" {
			busyInstances[id] = true
		}
	}
	for _, lease := range a.service.GoalInterlockLeases() {
		if lease.Phase != orchestrator.GoalInterlockNone {
			if id := strings.TrimSpace(lease.InstanceID); id != "" {
				busyInstances[id] = true
			}
		}
	}
	for _, readReq := range a.pendingThreadHistoryReads {
		if id := strings.TrimSpace(readReq.InstanceID); id != "" {
			busyInstances[id] = true
		}
	}
	for _, oauthReq := range a.pendingMCPOAuthLogins {
		if id := strings.TrimSpace(oauthReq.InstanceID); id != "" {
			busyInstances[id] = true
		}
	}
	for _, surface := range a.service.Surfaces() {
		if surface == nil || backendUpgradeSurfaceBusyReason(a.service, surface) == "" {
			continue
		}
		if id := strings.TrimSpace(surface.AttachedInstanceID); id != "" {
			busyInstances[id] = true
		}
		if surface.PendingHeadless != nil {
			if id := strings.TrimSpace(surface.PendingHeadless.InstanceID); id != "" {
				busyInstances[id] = true
			}
		}
	}

	var targets []managedHeadlessStopTarget
	for _, inst := range a.service.Instances() {
		if inst == nil || strings.TrimSpace(inst.InstanceID) == "" {
			continue
		}
		if a.isRemoteSession(inst.InstanceID) || a.isRemoteNodeIDValue(inst.NodeID) {
			continue
		}
		managedProc := a.managedHeadlessRuntime.Processes[inst.InstanceID]
		if !inst.Managed && managedProc == nil {
			continue
		}
		backend := normalizeDaemonBackend(inst.Backend)
		if backend == agentproto.BackendCodex && state.IsVSCodeOrDefaultSource(inst.Source) {
			continue
		}
		allowedProfiles := affected[backend]
		if len(allowedProfiles) == 0 {
			continue
		}
		if !allowedProfiles[instanceProfileIDForBackend(backend, inst)] {
			continue
		}
		if busyInstances[inst.InstanceID] {
			continue
		}
		pid := inst.PID
		if pid <= 0 && managedProc != nil {
			pid = managedProc.PID
		}
		if pid <= 0 {
			continue
		}
		targets = append(targets, managedHeadlessStopTarget{
			InstanceID: inst.InstanceID,
			PID:        pid,
		})
	}
	return targets
}

var modelProviderErrorSpec = profileServiceErrorSpec{
	NotFoundCode:  "model_provider_not_found",
	NotFoundMsg:   "model provider not found",
	DuplicateCode: "duplicate_model_provider_name",
	DuplicateMsg:  "model provider name already exists",
	LimitCode:     "model_provider_limit_reached",
	LimitMsg:      "model provider catalog limit reached",
	InUseCode:     "model_provider_in_use",
	InUseMsg:      "model provider is still referenced",
	DegradedCode:  "config_unavailable",
	DegradedMsg:   "failed to load config",
	WriteFailCode: "config_write_failed",
	WriteFailMsg:  "failed to save model provider",
	DefaultCode:   "invalid_model_provider",
	DefaultMsg:    "invalid model provider",
}

func writeModelProviderError(w http.ResponseWriter, err error) {
	if err != nil && strings.Contains(err.Error(), "model_provider_not_found") {
		writeAPIError(w, http.StatusNotFound, apiError{Code: modelProviderErrorSpec.NotFoundCode, Message: modelProviderErrorSpec.NotFoundMsg})
		return
	}
	if err != nil && strings.Contains(err.Error(), "invalid_model_provider_protocol") {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_model_provider_protocol",
			Message: "unsupported or non-selectable model provider protocol",
			Details: err.Error(),
		})
		return
	}
	writeProfileServiceError(w, modelProviderErrorSpec, err)
}
