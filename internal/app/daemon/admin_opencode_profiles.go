package daemon

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/profilecontextstate"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type adminOpenCodeProfileView struct {
	ID                string `json:"id"`
	Revision          uint64 `json:"revision,omitempty"`
	ETag              string `json:"etag,omitempty"`
	Name              string `json:"name,omitempty"`
	SourceKind        string `json:"sourceKind,omitempty"`
	ProviderID        string `json:"providerId,omitempty"`
	ProviderName      string `json:"providerName,omitempty"`
	ProviderProtocol  string `json:"providerProtocol,omitempty"`
	ProviderType      string `json:"providerType,omitempty"`
	BaseURL           string `json:"baseURL,omitempty"`
	HasAPIKey         bool   `json:"hasAPIKey"`
	Model             string `json:"model,omitempty"`
	SmallModel        string `json:"smallModel,omitempty"`
	ReviewModel       string `json:"reviewModel,omitempty"`
	SubagentModel     string `json:"subagentModel,omitempty"`
	ReasoningEffort   string `json:"reasoningEffort,omitempty"`
	ProjectConfigMode string `json:"projectConfigMode,omitempty"`
	DataIsolationMode string `json:"dataIsolationMode,omitempty"`
	PermissionMode    string `json:"permissionMode,omitempty"`
	VisionSupported   bool   `json:"visionSupported,omitempty"`
	ContextWindow     int    `json:"contextWindow,omitempty"`
	MaxOutputTokens   int    `json:"maxOutputTokens,omitempty"`
	Available         bool   `json:"available"`
	StatusCode        string `json:"statusCode,omitempty"`
	BuiltIn           bool   `json:"builtIn,omitempty"`
	Persisted         bool   `json:"persisted"`
	ReadOnly          bool   `json:"readOnly,omitempty"`
}

type opencodeProfilesResponse struct {
	Profiles []adminOpenCodeProfileView `json:"profiles"`
}

type opencodeProfileResponse struct {
	Profile adminOpenCodeProfileView `json:"profile"`
}

type opencodeProfileReference = profileReference

type opencodeProfileReferencesResponse = profileReferencesResponse

type opencodeProfileWriteRequest struct {
	Name              *string `json:"name"`
	SourceKind        *string `json:"sourceKind"`
	ProviderID        *string `json:"providerId"`
	ProviderType      *string `json:"providerType"`
	BaseURL           *string `json:"baseURL"`
	APIKey            *string `json:"apiKey"`
	Model             *string `json:"model"`
	SmallModel        *string `json:"smallModel"`
	ReviewModel       *string `json:"reviewModel"`
	SubagentModel     *string `json:"subagentModel"`
	ReasoningEffort   *string `json:"reasoningEffort"`
	ProjectConfigMode *string `json:"projectConfigMode"`
	DataIsolationMode *string `json:"dataIsolationMode"`
	PermissionMode    *string `json:"permissionMode"`
	VisionSupported   *bool   `json:"visionSupported"`
	ContextWindow     *int    `json:"contextWindow"`
	MaxOutputTokens   *int    `json:"maxOutputTokens"`
}

func (a *App) handleOpenCodeProfilesList(w http.ResponseWriter, _ *http.Request) {
	a.adminConfigMu.Lock()
	defer a.adminConfigMu.Unlock()
	loaded, err := a.loadAdminConfig()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{Code: "config_unavailable", Message: "failed to load config", Details: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, opencodeProfilesResponse{Profiles: adminOpenCodeProfileViews(loaded.Config)})
}

func (a *App) handleOpenCodeProfileCreate(w http.ResponseWriter, r *http.Request) {
	var req opencodeProfileWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid_request", Message: "failed to decode opencode profile payload", Details: err.Error()})
		return
	}
	a.adminConfigMu.Lock()
	profile, err := a.createOpenCodeProfileLocked(openCodeAPIProfileInputFromRequest(req))
	a.adminConfigMu.Unlock()
	if err != nil {
		writeOpenCodeProfileServiceError(w, err)
		return
	}
	a.syncOpenCodeProfilesCatalogFromConfig()
	w.Header().Set("ETag", profile.ETag)
	writeJSON(w, http.StatusCreated, opencodeProfileResponse{Profile: profile})
}

func (a *App) handleOpenCodeProfileUpdate(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("If-Match")) == "" {
		writeAPIError(w, http.StatusPreconditionRequired, apiError{Code: "profile_revision_required", Message: "If-Match is required"})
		return
	}
	var req opencodeProfileWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid_request", Message: "failed to decode opencode profile payload", Details: err.Error()})
		return
	}
	a.adminConfigMu.Lock()
	profile, currentETag, err := a.updateOpenCodeProfileLocked(r.PathValue("id"), r.Header.Get("If-Match"), req)
	a.adminConfigMu.Unlock()
	if currentETag != "" {
		w.Header().Set("ETag", currentETag)
	}
	if err != nil {
		if errors.Is(err, profilecontextstate.ErrETagMismatch) {
			writeAPIError(w, http.StatusPreconditionFailed, apiError{Code: "profile_revision_conflict", Message: "the profile changed; reload and retry", Details: map[string]any{"profile": profile}})
			return
		}
		writeOpenCodeProfileServiceError(w, err)
		return
	}
	a.syncOpenCodeProfilesCatalogFromConfig()
	a.evictIdleRuntimesForProfiles(map[agentproto.Backend]map[string]bool{
		agentproto.BackendOpenCode: {canonicalBackendProfileID(agentproto.BackendOpenCode, profile.ID): true},
	})
	a.refreshOpenCodeSurfacesAfterProfileUpdate(profile.ID, profile.Revision)
	w.Header().Set("ETag", profile.ETag)
	writeJSON(w, http.StatusOK, opencodeProfileResponse{Profile: profile})
}

func (a *App) refreshOpenCodeSurfacesAfterProfileUpdate(profileID string, revision uint64) {
	if a == nil || a.service == nil || revision == 0 {
		return
	}
	normalizedID := config.NormalizeOpenCodeProfileID(profileID)
	nextRef := &state.OpenCodeAdmissionRef{
		ProfileRef: state.OpenCodeProfileRef{ID: normalizedID, Revision: revision},
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, surface := range a.service.Surfaces() {
		if surface == nil {
			continue
		}
		contract := state.SurfaceDesiredBackendContract(surface)
		if !state.IsHeadlessProductMode(contract.ProductMode) || contract.Backend != agentproto.BackendOpenCode {
			continue
		}
		if config.NormalizeOpenCodeProfileID(contract.OpenCodeProfileID) != normalizedID {
			continue
		}
		surface.OpenCodeAdmissionRef = state.NormalizeOpenCodeAdmissionRef(nextRef)
		if attachedID := strings.TrimSpace(surface.AttachedInstanceID); attachedID != "" || surface.PendingHeadless != nil {
			surface.ContractRefreshPending = true
			if attachedID != "" {
				surface.ContractRefreshInstanceID = attachedID
			}
		}
	}
	a.syncSurfaceResumeStateLocked(nil)
}

func (a *App) handleOpenCodeProfileDelete(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("If-Match")) == "" {
		writeAPIError(w, http.StatusPreconditionRequired, apiError{Code: "profile_revision_required", Message: "If-Match is required"})
		return
	}
	a.adminConfigMu.Lock()
	profile, currentETag, err := a.deleteOpenCodeProfileLocked(r.PathValue("id"), r.Header.Get("If-Match"))
	a.adminConfigMu.Unlock()
	if currentETag != "" {
		w.Header().Set("ETag", currentETag)
	}
	if err != nil {
		if errors.Is(err, profilecontextstate.ErrETagMismatch) {
			writeAPIError(w, http.StatusPreconditionFailed, apiError{Code: "profile_revision_conflict", Message: "the profile changed; reload and retry", Details: map[string]any{"profile": profile}})
			return
		}
		writeOpenCodeProfileServiceError(w, err)
		return
	}
	a.syncOpenCodeProfilesCatalogFromConfig()
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) handleOpenCodeProfileReferences(w http.ResponseWriter, r *http.Request) {
	profileID := config.NormalizeOpenCodeProfileID(r.PathValue("id"))
	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	_, found := findOpenCodeProfileView(adminOpenCodeProfileViews(loaded.Config), profileID)
	var references []opencodeProfileReference
	if err == nil && !found {
		err = fmt.Errorf("profile_not_found")
	}
	if err == nil {
		references = a.openCodeProfileReferencesLocked(profileID)
	}
	a.adminConfigMu.Unlock()
	if err != nil {
		writeOpenCodeProfileServiceError(w, err)
		return
	}
	if references == nil {
		references = []opencodeProfileReference{}
	}
	writeJSON(w, http.StatusOK, opencodeProfileReferencesResponse{ProfileID: profileID, References: references})
}

func (a *App) createOpenCodeProfileLocked(input config.OpenCodeAPIProfileInput) (adminOpenCodeProfileView, error) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return adminOpenCodeProfileView{}, fmt.Errorf("config_unavailable: %w", err)
	}
	if err := validateOpenCodeProviderReference(loaded.Config, input); err != nil {
		return adminOpenCodeProfileView{}, err
	}
	record, err := config.PrepareOpenCodeAPIProfileCreate(loaded.Config.OpenCode.Profiles, input)
	if err != nil {
		return adminOpenCodeProfileView{}, err
	}
	updated := loaded.Config
	updated.OpenCode.Profiles = append(updated.OpenCode.Profiles, record)
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return adminOpenCodeProfileView{}, fmt.Errorf("config_write_failed: %w", err)
	}
	current, _ := config.CurrentOpenCodeAPIProfile(record)
	return adminOpenCodeProfileViewFromConfig(updated, config.OpenCodeProfile{OpenCodeAPIProfileSecretConfig: current}), nil
}

func (a *App) updateOpenCodeProfileLocked(profileID, expectedETag string, req opencodeProfileWriteRequest) (adminOpenCodeProfileView, string, error) {
	profileID = config.NormalizeOpenCodeProfileID(profileID)
	if profileID == config.OpenCodeDefaultProfileID {
		return adminOpenCodeProfileView{}, "", fmt.Errorf("opencode_profile_read_only")
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return adminOpenCodeProfileView{}, "", fmt.Errorf("config_unavailable: %w", err)
	}
	index := config.IndexOfOpenCodeAPIProfile(loaded.Config.OpenCode.Profiles, profileID)
	if index < 0 {
		return adminOpenCodeProfileView{}, "", fmt.Errorf("profile_not_found")
	}
	record := loaded.Config.OpenCode.Profiles[index]
	current, ok := config.CurrentOpenCodeAPIProfile(record)
	if !ok {
		return adminOpenCodeProfileView{}, "", fmt.Errorf("profile_catalog_degraded: current revision missing")
	}
	currentView := adminOpenCodeProfileViewFromConfig(loaded.Config, config.OpenCodeProfile{OpenCodeAPIProfileSecretConfig: current})
	currentETag := currentView.ETag
	if expectedETag != currentETag {
		return currentView, currentETag, profilecontextstate.ErrETagMismatch
	}
	input := openCodeAPIProfileUpdateInputFromRequest(current, req)
	if err := validateOpenCodeProviderReference(loaded.Config, input); err != nil {
		return adminOpenCodeProfileView{}, currentETag, err
	}
	if err := config.ValidateOpenCodeAPIProfileNameUnique(loaded.Config.OpenCode.Profiles, profileID, input.Name); err != nil {
		return adminOpenCodeProfileView{}, currentETag, err
	}
	record, changed, err := config.PrepareOpenCodeAPIProfileUpdate(record, input)
	if err != nil {
		return adminOpenCodeProfileView{}, currentETag, err
	}
	if changed {
		updated := loaded.Config
		updated.OpenCode.Profiles[index] = record
		if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
			return adminOpenCodeProfileView{}, currentETag, fmt.Errorf("config_write_failed: %w", err)
		}
		loaded.Config = updated
		record = updated.OpenCode.Profiles[index]
	}
	current, _ = config.CurrentOpenCodeAPIProfile(record)
	view := adminOpenCodeProfileViewFromConfig(loaded.Config, config.OpenCodeProfile{OpenCodeAPIProfileSecretConfig: current})
	return view, view.ETag, nil
}

func (a *App) deleteOpenCodeProfileLocked(profileID, expectedETag string) (adminOpenCodeProfileView, string, error) {
	profileID = config.NormalizeOpenCodeProfileID(profileID)
	if profileID == config.OpenCodeDefaultProfileID {
		return adminOpenCodeProfileView{}, "", fmt.Errorf("opencode_profile_read_only")
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return adminOpenCodeProfileView{}, "", fmt.Errorf("config_unavailable: %w", err)
	}
	index := config.IndexOfOpenCodeAPIProfile(loaded.Config.OpenCode.Profiles, profileID)
	if index < 0 {
		return adminOpenCodeProfileView{}, "", fmt.Errorf("profile_not_found")
	}
	current, ok := config.CurrentOpenCodeAPIProfile(loaded.Config.OpenCode.Profiles[index])
	if !ok {
		return adminOpenCodeProfileView{}, "", fmt.Errorf("profile_catalog_degraded: current revision missing")
	}
	currentView := adminOpenCodeProfileViewFromConfig(loaded.Config, config.OpenCodeProfile{OpenCodeAPIProfileSecretConfig: current})
	if expectedETag != currentView.ETag {
		return currentView, currentView.ETag, profilecontextstate.ErrETagMismatch
	}
	if references := a.openCodeProfileReferencesLocked(profileID); len(references) > 0 {
		return currentView, currentView.ETag, &profileInUseError{Code: "profile_in_use", Message: "opencode profile is still in use", ProfileID: profileID, References: references}
	}
	updated := loaded.Config
	updated.OpenCode.Profiles = append(append([]config.OpenCodeAPIProfileRecord{}, updated.OpenCode.Profiles[:index]...), updated.OpenCode.Profiles[index+1:]...)
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return currentView, currentView.ETag, fmt.Errorf("config_write_failed: %w", err)
	}
	return currentView, currentView.ETag, nil
}

func adminOpenCodeProfileViews(cfg config.AppConfig) []adminOpenCodeProfileView {
	profiles := config.ListOpenCodeProfiles(cfg)
	views := make([]adminOpenCodeProfileView, 0, len(profiles))
	for _, profile := range profiles {
		views = append(views, adminOpenCodeProfileViewFromConfig(cfg, profile))
	}
	return views
}

func adminOpenCodeProfileViewFromProfile(profile config.OpenCodeProfile) adminOpenCodeProfileView {
	return adminOpenCodeProfileViewFromConfig(config.AppConfig{}, profile)
}

func adminOpenCodeProfileViewFromConfig(cfg config.AppConfig, profile config.OpenCodeProfile) adminOpenCodeProfileView {
	expanded := profile.OpenCodeAPIProfileSecretConfig
	var provider *config.ModelProviderConfig
	status := ""
	if !profile.BuiltIn {
		expanded, provider, status = config.ExpandOpenCodeProfile(cfg, profile.OpenCodeAPIProfileSecretConfig)
	}
	available := status == ""
	var providerName, providerProtocol string
	if provider != nil {
		providerName = provider.Name
		providerProtocol = provider.Protocol
	}
	view := adminOpenCodeProfileView{
		ID:                expanded.ID,
		Revision:          expanded.Revision,
		ETag:              state.OpenCodeProfileDefinitionETag(expanded.ID, expanded.Revision),
		Name:              expanded.Name,
		SourceKind:        expanded.SourceKind,
		ProviderID:        expanded.ProviderID,
		ProviderName:      providerName,
		ProviderProtocol:  providerProtocol,
		ProviderType:      expanded.ProviderType,
		BaseURL:           expanded.BaseURL,
		HasAPIKey:         strings.TrimSpace(expanded.APIKey) != "",
		Model:             expanded.Model,
		SmallModel:        expanded.SmallModel,
		ReviewModel:       expanded.ReviewModel,
		SubagentModel:     expanded.SubagentModel,
		ReasoningEffort:   expanded.ReasoningEffort,
		ProjectConfigMode: expanded.ProjectConfigMode,
		DataIsolationMode: expanded.DataIsolationMode,
		PermissionMode:    expanded.PermissionMode,
		VisionSupported:   expanded.VisionSupported,
		ContextWindow:     expanded.ContextWindow,
		MaxOutputTokens:   expanded.MaxOutputTokens,
		Available:         available,
		StatusCode:        status,
		BuiltIn:           profile.BuiltIn,
		Persisted:         !profile.BuiltIn,
		ReadOnly:          profile.BuiltIn,
	}
	return view
}

func validateOpenCodeProviderReference(cfg config.AppConfig, input config.OpenCodeAPIProfileInput) error {
	if strings.EqualFold(strings.TrimSpace(input.SourceKind), config.OpenCodeSourceKindNative) {
		return nil
	}
	providerID := strings.TrimSpace(input.ProviderID)
	if providerID == "" {
		return nil
	}
	provider, ok := config.FindModelProvider(cfg.ModelProviders, providerID)
	if !ok {
		return fmt.Errorf("model_provider_not_found: %s", providerID)
	}
	if !config.ModelProviderSupportsBackend(provider.Protocol, "opencode") {
		return fmt.Errorf("model_provider_protocol_incompatible: %s", provider.Protocol)
	}
	return nil
}

func openCodeAPIProfileInputFromRequest(req opencodeProfileWriteRequest) config.OpenCodeAPIProfileInput {
	return config.OpenCodeAPIProfileInput{
		Name:              optionalStringValue(req.Name),
		SourceKind:        optionalStringValue(req.SourceKind),
		ProviderID:        optionalStringValue(req.ProviderID),
		ProviderType:      optionalStringValue(req.ProviderType),
		BaseURL:           optionalStringValue(req.BaseURL),
		APIKey:            optionalStringValue(req.APIKey),
		Model:             optionalStringValue(req.Model),
		SmallModel:        optionalStringValue(req.SmallModel),
		ReviewModel:       optionalStringValue(req.ReviewModel),
		SubagentModel:     optionalStringValue(req.SubagentModel),
		ReasoningEffort:   optionalStringValue(req.ReasoningEffort),
		ProjectConfigMode: optionalStringValue(req.ProjectConfigMode),
		DataIsolationMode: optionalStringValue(req.DataIsolationMode),
		PermissionMode:    optionalStringValue(req.PermissionMode),
		VisionSupported:   optionalBoolValue(req.VisionSupported),
		ContextWindow:     optionalIntValue(req.ContextWindow),
		MaxOutputTokens:   optionalIntValue(req.MaxOutputTokens),
	}
}

func openCodeAPIProfileUpdateInputFromRequest(current config.OpenCodeAPIProfileSecretConfig, req opencodeProfileWriteRequest) config.OpenCodeAPIProfileInput {
	input := config.OpenCodeAPIProfileInput{
		Name:              current.Name,
		SourceKind:        current.SourceKind,
		ProviderID:        current.ProviderID,
		ProviderType:      current.ProviderType,
		BaseURL:           current.BaseURL,
		APIKey:            current.APIKey,
		Model:             current.Model,
		SmallModel:        current.SmallModel,
		ReviewModel:       current.ReviewModel,
		SubagentModel:     current.SubagentModel,
		ReasoningEffort:   current.ReasoningEffort,
		ProjectConfigMode: current.ProjectConfigMode,
		DataIsolationMode: current.DataIsolationMode,
		PermissionMode:    current.PermissionMode,
		VisionSupported:   current.VisionSupported,
		ContextWindow:     current.ContextWindow,
		MaxOutputTokens:   current.MaxOutputTokens,
	}
	if req.Name != nil {
		input.Name = *req.Name
	}
	if req.SourceKind != nil {
		input.SourceKind = *req.SourceKind
	}
	if req.ProviderID != nil {
		input.ProviderID = *req.ProviderID
	}
	if req.ProviderType != nil {
		input.ProviderType = *req.ProviderType
	}
	if req.BaseURL != nil {
		input.BaseURL = *req.BaseURL
	}
	if req.APIKey != nil && strings.TrimSpace(*req.APIKey) != "" {
		input.APIKey = *req.APIKey
	}
	if req.Model != nil {
		input.Model = *req.Model
	}
	if req.SmallModel != nil {
		input.SmallModel = *req.SmallModel
	}
	if req.ReviewModel != nil {
		input.ReviewModel = *req.ReviewModel
	}
	if req.SubagentModel != nil {
		input.SubagentModel = *req.SubagentModel
	}
	if req.ReasoningEffort != nil {
		input.ReasoningEffort = *req.ReasoningEffort
	}
	if req.ProjectConfigMode != nil {
		input.ProjectConfigMode = *req.ProjectConfigMode
	}
	if req.DataIsolationMode != nil {
		input.DataIsolationMode = *req.DataIsolationMode
	}
	if req.PermissionMode != nil {
		input.PermissionMode = *req.PermissionMode
	}
	if req.VisionSupported != nil {
		input.VisionSupported = *req.VisionSupported
	}
	if req.ContextWindow != nil {
		input.ContextWindow = *req.ContextWindow
	}
	if req.MaxOutputTokens != nil {
		input.MaxOutputTokens = *req.MaxOutputTokens
	}
	return input
}

func findOpenCodeProfileView(profiles []adminOpenCodeProfileView, profileID string) (adminOpenCodeProfileView, bool) {
	profileID = config.NormalizeOpenCodeProfileID(profileID)
	for _, profile := range profiles {
		if config.NormalizeOpenCodeProfileID(profile.ID) == profileID {
			return profile, true
		}
	}
	return adminOpenCodeProfileView{}, false
}

func (a *App) openCodeProfileReferencesLocked(profileID string) []profileReference {
	profileID = config.NormalizeOpenCodeProfileID(profileID)
	references := append([]profileReference(nil), a.teamRoleProfileReferences(agentproto.BackendOpenCode, profileID)...)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.botCapabilitySettingsState.store != nil {
		for _, record := range a.botCapabilitySettingsState.store.Entries() {
			if config.NormalizeOpenCodeProfileID(record.OpenCodeProfileID) == profileID {
				references = append(references, profileReference{Kind: "bot_default", Name: record.GatewayID, Reason: "selected as bot default"})
			}
		}
	}
	if a.surfaceResumeRuntime.store != nil {
		for _, entry := range a.surfaceResumeRuntime.store.Entries() {
			if config.NormalizeOpenCodeProfileID(entry.OpenCodeProfileID) == profileID {
				references = append(references, profileReference{Kind: "surface_desired", Name: entry.SurfaceSessionID, Reason: "selected for surface"})
			}
			if openCodeAdmissionRefProfileID(entry.OpenCodeAdmissionRef) == profileID {
				references = append(references, profileReference{Kind: "surface_recovery", Name: entry.SurfaceSessionID, Reason: "retained for recovery"})
			}
		}
	}
	for _, surface := range a.service.Surfaces() {
		if surface == nil {
			continue
		}
		if config.NormalizeOpenCodeProfileID(surface.OpenCodeProfileID) == profileID {
			references = append(references, opencodeProfileReference{Kind: "surface_desired", Name: surface.SurfaceSessionID, Reason: "selected for surface"})
		}
		if openCodeAdmissionRefProfileID(surface.OpenCodeAdmissionRef) == profileID {
			references = append(references, opencodeProfileReference{Kind: "surface_actual", Name: surface.SurfaceSessionID, Reason: "active route admission"})
		}
		if pending := surface.PendingHeadless; pending != nil &&
			(openCodeAdmissionRefProfileID(pending.OpenCodeAdmissionRef) == profileID ||
				config.NormalizeOpenCodeProfileID(pending.OpenCodeProfileID) == profileID) {
			references = append(references, opencodeProfileReference{Kind: "pending_headless", Name: xutil.FirstNonEmpty(pending.InstanceID, surface.SurfaceSessionID), Reason: "pending headless launch"})
		}
		for _, item := range surface.QueueItems {
			if item == nil || openCodeAdmissionRefProfileID(item.OpenCodeAdmissionRef) != profileID {
				continue
			}
			kind := "queue_item"
			if item.ID == surface.ActiveQueueItemID {
				kind = "active_queue_item"
			}
			references = append(references, opencodeProfileReference{Kind: kind, Name: xutil.FirstNonEmpty(item.ID, surface.SurfaceSessionID), Reason: "queued prompt admission"})
		}
	}
	for _, inst := range a.service.Instances() {
		if inst == nil {
			continue
		}
		if agentproto.NormalizeBackend(inst.Backend) == agentproto.BackendOpenCode && config.NormalizeOpenCodeProfileID(inst.OpenCodeProfileID) == profileID {
			references = append(references, opencodeProfileReference{Kind: "active_instance", Name: inst.InstanceID, Reason: "observed instance profile"})
			continue
		}
		if openCodeAdmissionRefProfileID(inst.OpenCodeAdmissionRef) == profileID {
			references = append(references, opencodeProfileReference{Kind: "active_instance", Name: inst.InstanceID, Reason: "observed instance admission"})
		}
	}
	return references
}

func openCodeAdmissionRefProfileID(ref *state.OpenCodeAdmissionRef) string {
	ref = state.NormalizeOpenCodeAdmissionRef(ref)
	if ref == nil {
		return ""
	}
	return config.NormalizeOpenCodeProfileID(ref.ProfileRef.ID)
}

var openCodeProfileErrorSpec = profileServiceErrorSpec{
	NotFoundCode:  "profile_not_found",
	NotFoundMsg:   "opencode profile not found",
	DuplicateCode: "duplicate_opencode_profile_name",
	DuplicateMsg:  "opencode profile name already exists",
	LimitCode:     "opencode_profile_limit_reached",
	LimitMsg:      "opencode profile catalog limit reached",
	ReadOnlyCode:  "opencode_profile_read_only",
	ReadOnlyMsg:   "this opencode profile is read-only",
	InUseCode:     "profile_in_use",
	InUseMsg:      "opencode profile is still in use",
	DegradedCode:  "profile_catalog_degraded",
	DegradedMsg:   "opencode profile catalog is unavailable",
	WriteFailCode: "config_write_failed",
	WriteFailMsg:  "failed to save opencode profile config",
	DefaultCode:   "invalid_opencode_profile",
	DefaultMsg:    "invalid opencode profile",
}

func writeOpenCodeProfileServiceError(w http.ResponseWriter, err error) {
	writeProfileServiceError(w, openCodeProfileErrorSpec, err)
}
