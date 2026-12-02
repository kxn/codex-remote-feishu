package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/codexprofile"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/profilecontextstate"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type codexProfilesResponse struct {
	Profiles []state.CodexProfileSummary `json:"profiles"`
}

type codexProfileResponse struct {
	Profile state.CodexProfileSummary `json:"profile"`
}

type adminCodexSettingsView struct {
	Profiles []state.CodexProfileSummary `json:"profiles,omitempty"`
}

type codexContextPreferenceResponse struct {
	ContextPreference state.ProfileContextPreference `json:"contextPreference"`
}

type codexProfileReference = profileReference

type codexProfileReferencesResponse = profileReferencesResponse

type codexProfileWriteRequest struct {
	Kind            *string `json:"kind"`
	ProviderID      *string `json:"providerId"`
	Name            *string `json:"name"`
	BaseURL         *string `json:"baseURL"`
	APIKey          *string `json:"apiKey"`
	ClearAPIKey     *bool   `json:"clearAPIKey"`
	Model           *string `json:"model"`
	ReviewModel     *string `json:"reviewModel"`
	SubagentModel   *string `json:"subagentModel"`
	Instruction     *string `json:"instruction"`
	ReasoningEffort *string `json:"reasoningEffort"`
	VisionSupported *bool   `json:"visionSupported"`
	ContextWindow   *int    `json:"contextWindow"`
	MaxOutputTokens *int    `json:"maxOutputTokens"`
}

type codexContextPreferenceWriteRequest struct {
	Mode string `json:"mode"`
}

func (a *App) handleCodexProfilesList(w http.ResponseWriter, _ *http.Request) {
	a.adminConfigMu.Lock()
	defer a.adminConfigMu.Unlock()
	profiles, err := a.codexProfileSummariesLocked()
	if err != nil {
		writeCodexProfileServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, codexProfilesResponse{Profiles: profiles})
}

func (a *App) handleCodexProfileCreate(w http.ResponseWriter, r *http.Request) {
	var req codexProfileWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid_request", Message: "failed to decode codex profile payload", Details: err.Error()})
		return
	}
	a.adminConfigMu.Lock()
	profile, err := a.createCodexProfileLocked(codexAPIProfileInputFromRequest(req, nil))
	a.adminConfigMu.Unlock()
	if err != nil {
		writeCodexProfileServiceError(w, err)
		return
	}
	w.Header().Set("ETag", profile.ETag)
	writeJSON(w, http.StatusCreated, codexProfileResponse{Profile: profile})
}

func (a *App) handleCodexProfileUpdate(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	if profileID == config.CodexNativeProfileID || profileID == config.CodexOAuthProfileID {
		writeAPIError(w, http.StatusConflict, apiError{Code: "codex_profile_read_only", Message: "this codex profile definition is read-only", Details: profileID})
		return
	}
	if strings.TrimSpace(r.Header.Get("If-Match")) == "" {
		writeAPIError(w, http.StatusPreconditionRequired, apiError{Code: "profile_revision_required", Message: "If-Match is required"})
		return
	}
	var req codexProfileWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid_request", Message: "failed to decode codex profile payload", Details: err.Error()})
		return
	}
	a.adminConfigMu.Lock()
	profile, currentETag, err := a.updateCodexProfileLocked(profileID, r.Header.Get("If-Match"), req)
	a.adminConfigMu.Unlock()
	if currentETag != "" {
		w.Header().Set("ETag", currentETag)
	}
	if err != nil {
		if errors.Is(err, profilecontextstate.ErrETagMismatch) {
			writeAPIError(w, http.StatusPreconditionFailed, apiError{
				Code: "profile_revision_conflict", Message: "the profile changed; reload and retry",
				Details: map[string]any{"profile": profile},
			})
			return
		}
		writeCodexProfileServiceError(w, err)
		return
	}
	a.evictIdleRuntimesForProfiles(map[agentproto.Backend]map[string]bool{
		agentproto.BackendCodex: {canonicalBackendProfileID(agentproto.BackendCodex, profile.ID): true},
	})
	w.Header().Set("ETag", profile.ETag)
	writeJSON(w, http.StatusOK, codexProfileResponse{Profile: profile})
}

func (a *App) handleCodexProfileDelete(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	if profileID == config.CodexNativeProfileID || profileID == config.CodexOAuthProfileID {
		writeAPIError(w, http.StatusConflict, apiError{Code: "codex_profile_read_only", Message: "this codex profile cannot be deleted", Details: profileID})
		return
	}
	if strings.TrimSpace(r.Header.Get("If-Match")) == "" {
		writeAPIError(w, http.StatusPreconditionRequired, apiError{Code: "profile_revision_required", Message: "If-Match is required"})
		return
	}
	a.adminConfigMu.Lock()
	profile, currentETag, err := a.deleteCodexProfileLocked(profileID, r.Header.Get("If-Match"))
	a.adminConfigMu.Unlock()
	if currentETag != "" {
		w.Header().Set("ETag", currentETag)
	}
	if err != nil {
		if errors.Is(err, profilecontextstate.ErrETagMismatch) {
			writeAPIError(w, http.StatusPreconditionFailed, apiError{
				Code: "profile_revision_conflict", Message: "the profile changed; reload and retry",
				Details: map[string]any{"profile": profile},
			})
			return
		}
		writeCodexProfileServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) handleCodexProfileReferences(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	a.adminConfigMu.Lock()
	profiles, err := a.codexProfileSummariesLocked()
	_, found := findCodexProfileSummary(profiles, profileID)
	var references []codexProfileReference
	if err == nil && !found {
		err = fmt.Errorf("profile_not_found")
	}
	if err == nil {
		references = a.codexProfileReferencesLocked(profileID)
	}
	a.adminConfigMu.Unlock()
	if err != nil {
		writeCodexProfileServiceError(w, err)
		return
	}
	if references == nil {
		references = []codexProfileReference{}
	}
	writeJSON(w, http.StatusOK, codexProfileReferencesResponse{ProfileID: profileID, References: references})
}

func (a *App) handleCodexContextPreferenceUpdate(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("If-Match")) == "" {
		writeAPIError(w, http.StatusPreconditionRequired, apiError{Code: "profile_preference_revision_required", Message: "If-Match is required"})
		return
	}
	var req codexContextPreferenceWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid_request", Message: "failed to decode codex context preference", Details: err.Error()})
		return
	}
	a.adminConfigMu.Lock()
	preference, currentETag, refreshedCfg, err := a.updateCodexContextPreferenceLocked(strings.TrimSpace(r.PathValue("id")), req.Mode, r.Header.Get("If-Match"))
	a.adminConfigMu.Unlock()
	if currentETag != "" {
		w.Header().Set("ETag", currentETag)
	}
	if err != nil {
		if errors.Is(err, profilecontextstate.ErrETagMismatch) {
			writeAPIError(w, http.StatusPreconditionFailed, apiError{
				Code: "profile_preference_revision_conflict", Message: "the preference changed; reload and retry",
				Details: map[string]any{"contextPreference": preference},
			})
			return
		}
		writeCodexProfileServiceError(w, err)
		return
	}
	if refreshedCfg != nil {
		a.mu.Lock()
		a.refreshCodexSurfaceRuntimeContractsLocked(*refreshedCfg)
		a.mu.Unlock()
		a.evictIdleRuntimesForProfiles(map[agentproto.Backend]map[string]bool{
			agentproto.BackendCodex: {canonicalBackendProfileID(agentproto.BackendCodex, preference.ProfileID): true},
		})
	}
	w.Header().Set("ETag", preference.ETag)
	writeJSON(w, http.StatusOK, codexContextPreferenceResponse{ContextPreference: preference})
}

func (a *App) codexProfileSummariesLocked() ([]state.CodexProfileSummary, error) {
	a.mu.Lock()
	migrationErr := a.profileCatalogMigrationErr
	oauth, hasOAuth := a.codexOAuthProfileState.current()
	nativeAvailable, nativeStatusCode := a.probeCodexNativeAvailabilityLocked()
	a.mu.Unlock()
	if migrationErr != nil {
		return nil, fmt.Errorf("profile_catalog_degraded: %w", migrationErr)
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return nil, fmt.Errorf("config_unavailable: %w", err)
	}
	preferenceStore, err := a.profileContextPreferenceStore()
	if err != nil {
		return nil, fmt.Errorf("profile_catalog_degraded: %w", err)
	}
	nativePreference, ok := preferenceStore.CodexCurrent(config.CodexNativeProfileID)
	if !ok {
		return nil, fmt.Errorf("profile_catalog_degraded: native context preference is missing")
	}
	profiles := []state.CodexProfileSummary{{
		ID:                config.CodexNativeProfileID,
		Kind:              state.CodexProfileKindNative,
		Name:              "本机默认",
		BuiltIn:           true,
		StatusCode:        strings.TrimSpace(nativeStatusCode),
		Available:         nativeAvailable,
		ContextEditable:   true,
		ContextPreference: nativePreference,
	}}
	if hasOAuth {
		oauthPreference, ok := preferenceStore.CodexCurrent(config.CodexOAuthProfileID)
		if !ok {
			return nil, fmt.Errorf("profile_catalog_degraded: oauth context preference is missing")
		}
		profiles = append(profiles, codexOAuthProfileSummary(oauth, oauthPreference))
	}
	for _, record := range config.NormalizeCodexAPIProfileRecords(loaded.Config.Codex.Profiles) {
		current, ok := config.CurrentCodexAPIProfile(record)
		if !ok {
			return nil, fmt.Errorf("profile_catalog_degraded: current revision missing for %s", record.ID)
		}
		preference, ok := preferenceStore.CodexCurrent(record.ID)
		if !ok {
			return nil, fmt.Errorf("profile_catalog_degraded: context preference missing for %s", record.ID)
		}
		profiles = append(profiles, codexAPIProfileSummaryWithRuntime(loaded.Config, current, preference, nativeAvailable, nativeStatusCode, oauth, hasOAuth))
	}
	a.applyCodexProfileObservedContext(profiles)
	return profiles, nil
}

func (a *App) applyCodexProfileObservedContext(profiles []state.CodexProfileSummary) {
	if a == nil || a.service == nil || len(profiles) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for index := range profiles {
		requested, effective, status, ok := a.service.CodexProfileContextEvidence(profiles[index].ID, profiles[index].ContextPreference.Revision)
		if !ok {
			continue
		}
		profiles[index].RequestedContextWindow = requested
		profiles[index].EffectiveContextWindow = effective
		profiles[index].ContextStatus = status
	}
}

func (a *App) createCodexProfileLocked(input config.CodexAPIProfileInput) (state.CodexProfileSummary, error) {
	if err := a.profileCatalogMutationError(); err != nil {
		return state.CodexProfileSummary{}, err
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return state.CodexProfileSummary{}, fmt.Errorf("config_unavailable: %w", err)
	}
	if err := validateCodexProviderReference(loaded.Config, input); err != nil {
		return state.CodexProfileSummary{}, err
	}
	record, err := config.PrepareCodexAPIProfileCreate(loaded.Config.Codex.Profiles, input)
	if err != nil {
		return state.CodexProfileSummary{}, err
	}
	preferenceStore, err := a.profileContextPreferenceStore()
	if err != nil {
		return state.CodexProfileSummary{}, fmt.Errorf("profile_catalog_degraded: %w", err)
	}
	if err := preferenceStore.EnsureCodexProfile(record.ID, state.CodexContextModeDefault); err != nil {
		return state.CodexProfileSummary{}, fmt.Errorf("profile_preference_write_failed: %w", err)
	}
	updated := loaded.Config
	updated.Codex.Profiles = append(updated.Codex.Profiles, record)
	updated.Codex.Providers = nil
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		if cleanupErr := preferenceStore.DeleteCodexProfile(record.ID); cleanupErr != nil {
			combined := fmt.Errorf("config_write_failed: %v; preference rollback failed: %w", err, cleanupErr)
			a.markProfileCatalogDegraded(combined)
			return state.CodexProfileSummary{}, combined
		}
		return state.CodexProfileSummary{}, fmt.Errorf("config_write_failed: %w", err)
	}
	current, _ := config.CurrentCodexAPIProfile(record)
	preference, _ := preferenceStore.CodexCurrent(record.ID)
	a.syncCodexProfilesAfterMutation(updated)
	return a.buildCodexProfileSummary(updated, current, preference), nil
}

func (a *App) updateCodexProfileLocked(profileID, expectedETag string, req codexProfileWriteRequest) (state.CodexProfileSummary, string, error) {
	if err := a.profileCatalogMutationError(); err != nil {
		return state.CodexProfileSummary{}, "", err
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return state.CodexProfileSummary{}, "", fmt.Errorf("config_unavailable: %w", err)
	}
	index := config.IndexOfCodexAPIProfile(loaded.Config.Codex.Profiles, profileID)
	if index < 0 {
		return state.CodexProfileSummary{}, "", fmt.Errorf("profile_not_found")
	}
	record := loaded.Config.Codex.Profiles[index]
	current, ok := config.CurrentCodexAPIProfile(record)
	if !ok {
		return state.CodexProfileSummary{}, "", fmt.Errorf("profile_catalog_degraded: current revision missing")
	}
	currentETag := state.CodexProfileDefinitionETag(profileID, current.Revision)
	preferenceStore, err := a.profileContextPreferenceStore()
	if err != nil {
		return state.CodexProfileSummary{}, currentETag, fmt.Errorf("profile_catalog_degraded: %w", err)
	}
	preference, ok := preferenceStore.CodexCurrent(profileID)
	if !ok {
		return state.CodexProfileSummary{}, currentETag, fmt.Errorf("profile_catalog_degraded: context preference missing")
	}
	currentSummary := a.buildCodexProfileSummary(loaded.Config, current, preference)
	if expectedETag != currentETag {
		return currentSummary, currentETag, profilecontextstate.ErrETagMismatch
	}
	input := codexAPIProfileInputFromRequest(req, &current)
	if err := validateCodexProviderReference(loaded.Config, input); err != nil {
		return state.CodexProfileSummary{}, currentETag, err
	}
	if err := config.ValidateCodexAPIProfileNameUnique(loaded.Config.Codex.Profiles, profileID, input.Name); err != nil {
		return state.CodexProfileSummary{}, currentETag, err
	}
	record, changed, err := config.PrepareCodexAPIProfileUpdate(record, input)
	if err != nil {
		return state.CodexProfileSummary{}, currentETag, err
	}
	if changed {
		updated := loaded.Config
		updated.Codex.Profiles[index] = config.PruneCodexAPIProfileHistory(record, a.codexProfileRetainedDefinitionRevisionsLocked(profileID))
		updated.Codex.Providers = nil
		if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
			return state.CodexProfileSummary{}, currentETag, fmt.Errorf("config_write_failed: %w", err)
		}
		record = updated.Codex.Profiles[index]
		loaded.Config = updated
		a.syncCodexProfilesAfterMutation(updated)
	}
	current, _ = config.CurrentCodexAPIProfile(record)
	return a.buildCodexProfileSummary(loaded.Config, current, preference), state.CodexProfileDefinitionETag(profileID, current.Revision), nil
}

func (a *App) deleteCodexProfileLocked(profileID, expectedETag string) (state.CodexProfileSummary, string, error) {
	if err := a.profileCatalogMutationError(); err != nil {
		return state.CodexProfileSummary{}, "", err
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return state.CodexProfileSummary{}, "", fmt.Errorf("config_unavailable: %w", err)
	}
	index := config.IndexOfCodexAPIProfile(loaded.Config.Codex.Profiles, profileID)
	if index < 0 {
		return state.CodexProfileSummary{}, "", fmt.Errorf("profile_not_found")
	}
	current, ok := config.CurrentCodexAPIProfile(loaded.Config.Codex.Profiles[index])
	if !ok {
		return state.CodexProfileSummary{}, "", fmt.Errorf("profile_catalog_degraded: current revision missing")
	}
	currentETag := state.CodexProfileDefinitionETag(profileID, current.Revision)
	preferenceStore, err := a.profileContextPreferenceStore()
	if err != nil {
		return state.CodexProfileSummary{}, currentETag, fmt.Errorf("profile_catalog_degraded: %w", err)
	}
	preference, ok := preferenceStore.CodexCurrent(profileID)
	if !ok {
		return state.CodexProfileSummary{}, currentETag, fmt.Errorf("profile_catalog_degraded: context preference missing")
	}
	currentSummary := a.buildCodexProfileSummary(loaded.Config, current, preference)
	if expectedETag != currentETag {
		return currentSummary, currentETag, profilecontextstate.ErrETagMismatch
	}
	if references := a.codexProfileReferencesLocked(profileID); len(references) > 0 {
		return currentSummary, currentETag, &profileInUseError{Code: "codex_profile_in_use", Message: "codex profile is still referenced", ProfileID: profileID, References: references}
	}
	updated := loaded.Config
	updated.Codex.Profiles = append(append([]config.CodexAPIProfileRecord{}, updated.Codex.Profiles[:index]...), updated.Codex.Profiles[index+1:]...)
	updated.Codex.Providers = nil
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return currentSummary, currentETag, fmt.Errorf("config_write_failed: %w", err)
	}
	if err := preferenceStore.DeleteCodexProfile(profileID); err != nil {
		rollbackErr := a.rollbackProfileConfig(loaded.Path, loaded.Config, fmt.Errorf("profile_preference_write_failed: %w", err))
		return currentSummary, currentETag, rollbackErr
	}
	a.syncCodexProfilesAfterMutation(updated)
	return currentSummary, currentETag, nil
}

func (a *App) codexProfileReferencesLocked(profileID string) []profileReference {
	profileID = strings.TrimSpace(profileID)
	references := append([]profileReference(nil), a.teamRoleProfileReferences(agentproto.BackendCodex, profileID)...)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.botCapabilitySettingsState.store != nil {
		for _, record := range a.botCapabilitySettingsState.store.Entries() {
			if strings.TrimSpace(record.CodexProfileID) == profileID {
				references = append(references, codexProfileReference{Kind: "bot_default", Name: record.GatewayID, Reason: "selected as bot default"})
			}
		}
	}
	if a.surfaceResumeRuntime.store != nil {
		for _, entry := range a.surfaceResumeRuntime.store.Entries() {
			if strings.TrimSpace(entry.CodexProfileID) == profileID {
				references = append(references, codexProfileReference{Kind: "surface_desired", Name: entry.SurfaceSessionID, Reason: "selected for surface"})
			}
			if entry.CodexAdmissionRef != nil && entry.CodexAdmissionRef.ProfileRef.ID == profileID {
				references = append(references, codexProfileReference{Kind: "surface_recovery", Name: entry.SurfaceSessionID, Reason: "retained for recovery"})
			}
		}
	}
	for _, surface := range a.service.Surfaces() {
		if surface == nil {
			continue
		}
		if codexAdmissionRefProfileID(surface.CodexAdmissionRef) == profileID {
			references = append(references, codexProfileReference{Kind: "surface_actual", Name: surface.SurfaceSessionID, Reason: "active route admission"})
		} else if strings.TrimSpace(surface.CodexProfileID) == profileID {
			references = append(references, codexProfileReference{Kind: "surface_desired", Name: surface.SurfaceSessionID, Reason: "selected for surface"})
		}
		if pending := surface.PendingHeadless; pending != nil &&
			(codexAdmissionRefProfileID(pending.CodexAdmissionRef) == profileID ||
				strings.TrimSpace(pending.CodexProfileID) == profileID) {
			references = append(references, codexProfileReference{Kind: "pending_headless", Name: xutil.FirstNonEmpty(pending.InstanceID, surface.SurfaceSessionID), Reason: "pending headless launch"})
		}
		for _, item := range surface.QueueItems {
			if item == nil || codexAdmissionRefProfileID(item.CodexAdmissionRef) != profileID {
				continue
			}
			kind := "queue_item"
			if item.ID == surface.ActiveQueueItemID {
				kind = "active_queue_item"
			}
			references = append(references, codexProfileReference{Kind: kind, Name: xutil.FirstNonEmpty(item.ID, surface.SurfaceSessionID), Reason: "queued prompt admission"})
		}
	}
	for _, inst := range a.service.Instances() {
		if inst == nil ||
			(codexAdmissionRefProfileID(inst.CodexAdmissionRef) != profileID &&
				strings.TrimSpace(inst.CodexProfileID) != profileID) {
			continue
		}
		references = append(references, codexProfileReference{Kind: "active_instance", Name: inst.InstanceID, Reason: "observed instance admission"})
	}
	return references
}

func (a *App) codexProfileRetainedDefinitionRevisionsLocked(profileID string) map[uint64]struct{} {
	retained := map[uint64]struct{}{}
	a.visitCodexAdmissionRefsLocked(profileID, func(ref state.CodexAdmissionRef) {
		retained[ref.ProfileRef.Revision] = struct{}{}
	})
	return retained
}

func (a *App) codexProfileRetainedPreferenceRevisionsLocked(profileID string) map[uint64]struct{} {
	retained := map[uint64]struct{}{}
	a.visitCodexAdmissionRefsLocked(profileID, func(ref state.CodexAdmissionRef) {
		retained[ref.ContextPreferenceRef.Revision] = struct{}{}
	})
	return retained
}

func (a *App) visitCodexAdmissionRefsLocked(profileID string, visit func(state.CodexAdmissionRef)) {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" || visit == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	visitRef := func(ref *state.CodexAdmissionRef) {
		ref = state.NormalizeCodexAdmissionRef(ref)
		if ref == nil || ref.ProfileRef.ID != profileID {
			return
		}
		visit(*ref)
	}
	if a.surfaceResumeRuntime.store != nil {
		for _, entry := range a.surfaceResumeRuntime.store.Entries() {
			visitRef(entry.CodexAdmissionRef)
		}
	}
	for _, surface := range a.service.Surfaces() {
		if surface == nil {
			continue
		}
		visitRef(surface.CodexAdmissionRef)
		if pending := surface.PendingHeadless; pending != nil {
			visitRef(pending.CodexAdmissionRef)
		}
		for _, item := range surface.QueueItems {
			if item != nil {
				visitRef(item.CodexAdmissionRef)
			}
		}
	}
	for _, inst := range a.service.Instances() {
		if inst != nil {
			visitRef(inst.CodexAdmissionRef)
		}
	}
}

func codexAdmissionRefProfileID(ref *state.CodexAdmissionRef) string {
	ref = state.NormalizeCodexAdmissionRef(ref)
	if ref == nil {
		return ""
	}
	return ref.ProfileRef.ID
}

func (a *App) updateCodexContextPreferenceLocked(profileID, mode, expectedETag string) (state.ProfileContextPreference, string, *config.AppConfig, error) {
	if err := a.profileCatalogMutationError(); err != nil {
		return state.ProfileContextPreference{}, "", nil, err
	}
	profiles, err := a.codexProfileSummariesLocked()
	if err != nil {
		return state.ProfileContextPreference{}, "", nil, err
	}
	found := false
	for _, profile := range profiles {
		if profile.ID == profileID {
			found = true
			break
		}
	}
	if !found {
		return state.ProfileContextPreference{}, "", nil, fmt.Errorf("profile_not_found")
	}
	preferenceStore, err := a.profileContextPreferenceStore()
	if err != nil {
		return state.ProfileContextPreference{}, "", nil, fmt.Errorf("profile_catalog_degraded: %w", err)
	}
	current, _ := preferenceStore.CodexCurrent(profileID)
	updated, _, err := preferenceStore.UpdateCodex(profileID, mode, expectedETag)
	if err != nil {
		return current, current.ETag, nil, err
	}
	if err := preferenceStore.PruneCodexHistory(profileID, a.codexProfileRetainedPreferenceRevisionsLocked(profileID)); err != nil {
		return updated, updated.ETag, nil, err
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return updated, updated.ETag, nil, err
	}
	return updated, updated.ETag, &loaded.Config, nil
}

func (a *App) buildCodexProfileSummary(cfg config.AppConfig, profile config.CodexAPIProfileSecretConfig, preference state.ProfileContextPreference) state.CodexProfileSummary {
	var (
		nativeAvailable  bool
		nativeStatusCode string
		oauth            state.CodexOAuthProfileState
		hasOAuth         bool
	)
	if a != nil {
		a.mu.Lock()
		oauth, hasOAuth = a.codexOAuthProfileState.current()
		nativeAvailable, nativeStatusCode = a.probeCodexNativeAvailabilityLocked()
		a.mu.Unlock()
	}
	return codexAPIProfileSummaryWithRuntime(cfg, profile, preference, nativeAvailable, nativeStatusCode, oauth, hasOAuth)
}

func codexAPIProfileSummaryWithRuntime(cfg config.AppConfig, profile config.CodexAPIProfileSecretConfig, preference state.ProfileContextPreference, nativeAvailable bool, nativeStatusCode string, oauth state.CodexOAuthProfileState, hasOAuth bool) state.CodexProfileSummary {
	resolved, provider, statusCode := config.ResolveCodexProfileSecret(cfg, profile)
	kind := state.CodexProfileKind(resolved.Kind)
	if kind == "" {
		kind = state.CodexProfileKindAPI
	}
	var providerName, providerProtocol string
	if provider != nil {
		providerName = provider.Name
		providerProtocol = provider.Protocol
	}
	available := statusCode == "" && resolved.APIKey != ""
	switch kind {
	case state.CodexProfileKindNative:
		statusCode = strings.TrimSpace(nativeStatusCode)
		available = nativeAvailable
	case state.CodexProfileKindOAuth:
		if hasOAuth {
			statusCode = strings.TrimSpace(xutil.FirstNonEmpty(oauth.AvailabilityCode, oauth.LastProbeErrorCode, oauth.Status))
			available = strings.TrimSpace(oauth.Status) == "detected" && strings.TrimSpace(oauth.AvailabilityCode) == ""
		} else {
			statusCode = codexprofile.ErrorOAuthProbeUnknown
			available = false
		}
	}
	return state.CodexProfileSummary{
		ID:                resolved.ID,
		Revision:          resolved.Revision,
		ETag:              state.CodexProfileDefinitionETag(resolved.ID, resolved.Revision),
		Kind:              kind,
		Name:              resolved.Name,
		BuiltIn:           false,
		ProviderID:        resolved.ProviderID,
		ProviderName:      providerName,
		ProviderProtocol:  providerProtocol,
		BaseURL:           config.PublicCodexAPIProfileBaseURL(resolved),
		Model:             resolved.Model,
		ReviewModel:       resolved.ReviewModel,
		SubagentModel:     resolved.SubagentModel,
		ReasoningEffort:   resolved.ReasoningEffort,
		VisionSupported:   resolved.VisionSupported,
		ContextWindow:     resolved.ContextWindow,
		MaxOutputTokens:   resolved.MaxOutputTokens,
		StatusCode:        statusCode,
		Available:         available,
		HasAPIKey:         resolved.APIKey != "",
		Editable:          true,
		Deletable:         true,
		ContextEditable:   true,
		ContextPreference: preference,
	}
}

func validateCodexProviderReference(cfg config.AppConfig, input config.CodexAPIProfileInput) error {
	if input.Kind != config.CodexProfileKindAPI && input.Kind != "" {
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
	if !config.ModelProviderSupportsBackend(provider.Protocol, "codex") {
		return fmt.Errorf("model_provider_protocol_incompatible: %s", provider.Protocol)
	}
	return nil
}

func codexAPIProfileInputFromRequest(req codexProfileWriteRequest, current *config.CodexAPIProfileSecretConfig) config.CodexAPIProfileInput {
	input := config.CodexAPIProfileInput{}
	if current != nil {
		input.Kind = current.Kind
		input.ProviderID = current.ProviderID
		input.Name = current.Name
		input.BaseURL = current.BaseURL
		input.Model = current.Model
		input.ReviewModel = current.ReviewModel
		input.SubagentModel = current.SubagentModel
		input.Instruction = current.Instruction
		input.ReasoningEffort = current.ReasoningEffort
		input.VisionSupported = current.VisionSupported
		input.ContextWindow = current.ContextWindow
		input.MaxOutputTokens = current.MaxOutputTokens
	}
	if req.Kind != nil {
		input.Kind = config.CodexProfileKind(strings.TrimSpace(*req.Kind))
	}
	if req.ProviderID != nil {
		input.ProviderID = strings.TrimSpace(*req.ProviderID)
	}
	if req.Name != nil {
		input.Name = optionalStringValue(req.Name)
	}
	if req.BaseURL != nil {
		input.BaseURL = optionalStringValue(req.BaseURL)
	}
	if req.ClearAPIKey != nil && *req.ClearAPIKey {
		input.APIKey = ""
	} else if req.APIKey != nil && *req.APIKey != "" {
		input.APIKey = rawOptionalStringValue(req.APIKey)
	}
	if req.Model != nil {
		input.Model = optionalStringValue(req.Model)
	}
	if req.ReviewModel != nil {
		input.ReviewModel = optionalStringValue(req.ReviewModel)
	}
	if req.SubagentModel != nil {
		input.SubagentModel = optionalStringValue(req.SubagentModel)
	}
	if req.ReasoningEffort != nil {
		input.ReasoningEffort = optionalStringValue(req.ReasoningEffort)
	}
	if req.VisionSupported != nil {
		input.VisionSupported = optionalBoolValue(req.VisionSupported)
	}
	if req.ContextWindow != nil {
		input.ContextWindow = optionalIntValue(req.ContextWindow)
	}
	if req.MaxOutputTokens != nil {
		input.MaxOutputTokens = optionalIntValue(req.MaxOutputTokens)
	}
	return input
}

func adminPersistedCodexSettingsView(cfg config.AppConfig) adminCodexSettingsView {
	if len(cfg.Codex.Profiles) == 0 {
		return adminCodexSettingsView{}
	}
	profiles := make([]state.CodexProfileSummary, 0, len(cfg.Codex.Profiles))
	for _, record := range config.NormalizeCodexAPIProfileRecords(cfg.Codex.Profiles) {
		profile, ok := config.CurrentCodexAPIProfile(record)
		if !ok {
			continue
		}
		profiles = append(profiles, codexAPIProfileSummaryWithRuntime(cfg, profile, state.ProfileContextPreference{}, false, "", state.CodexOAuthProfileState{}, false))
	}
	return adminCodexSettingsView{Profiles: profiles}
}

func findCodexProfileSummary(profiles []state.CodexProfileSummary, profileID string) (state.CodexProfileSummary, bool) {
	profileID = strings.TrimSpace(profileID)
	for _, profile := range profiles {
		if profile.ID == profileID {
			return profile, true
		}
	}
	return state.CodexProfileSummary{}, false
}

func rawOptionalStringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (a *App) syncCodexProfilesAfterMutation(cfg config.AppConfig) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncCodexProfilesCatalogLocked(cfg)
	a.refreshCodexSurfaceRuntimeContractsLocked(cfg)
}

func (a *App) refreshCodexSurfaceRuntimeContractsLocked(cfg config.AppConfig) {
	preferenceStore, err := a.profileContextPreferenceStore()
	if err != nil {
		return
	}
	nativeEvidence, reservedProviderIDs, nativeProviderEnvKeys, nativeConfigProbeFailed := a.effectiveCodexNativeConnectionLocked()
	resolver := codexprofile.RuntimeResolver{
		ModelProviders: cfg.ModelProviders,
		APIProfiles:    cfg.Codex.Profiles,
		Preference: func(ref state.CodexContextPreferenceRef) (state.ProfileContextPreference, bool) {
			return preferenceStore.CodexRevision(ref.ProfileID, ref.Revision)
		},
		Native:                  nativeEvidence,
		ReservedProviderIDs:     reservedProviderIDs,
		NativeProviderEnvKeys:   nativeProviderEnvKeys,
		NativeConfigProbeFailed: nativeConfigProbeFailed,
		CapabilitySet:           a.effectiveCodexRuntimeCapabilitySetLocked(),
	}
	if profile, ok := a.codexOAuthProfileState.current(); ok {
		oauth := profile
		resolver.OAuthState = &oauth
	} else {
		_ = a.ensureCodexOAuthProfileForLaunchLocked(context.Background())
		if profile, ok := a.codexOAuthProfileState.current(); ok {
			oauth := profile
			resolver.OAuthState = &oauth
		}
	}
	for _, surface := range a.service.Surfaces() {
		if surface == nil {
			continue
		}
		contract := state.SurfaceDesiredBackendContract(surface)
		if !state.IsHeadlessProductMode(contract.ProductMode) || contract.Backend != agentproto.BackendCodex {
			continue
		}
		profileID := state.EffectiveSurfaceCodexProfileID(contract)
		prevContractID := ""
		if surface.CodexConnectionContract != nil {
			prevContractID = strings.TrimSpace(surface.CodexConnectionContract.ConnectionContractID)
		}
		ref, ok := a.currentCodexAdmissionRefForProfileLocked(cfg, preferenceStore, nativeEvidence, profileID)
		if !ok {
			if prevContractID != "" {
				surface.ContractRefreshPending = true
			}
			surface.CodexAdmissionRef = nil
			surface.CodexConnectionContract = nil
			surface.CodexThreadPolicy = nil
			continue
		}
		surface.CodexAdmissionRef = state.NormalizeCodexAdmissionRef(&ref)
		projection, err := resolver.Resolve(ref)
		if err != nil {
			if prevContractID != "" {
				surface.ContractRefreshPending = true
			}
			surface.CodexConnectionContract = nil
			surface.CodexThreadPolicy = nil
			continue
		}
		if prevContractID != "" && prevContractID != strings.TrimSpace(projection.Connection.ConnectionContractID) {
			surface.ContractRefreshPending = true
		}
		surface.CodexConnectionContract = state.CloneCodexConnectionContract(&projection.Connection)
		surface.CodexThreadPolicy = state.CloneCodexThreadPolicy(&projection.Thread)
	}
}

func (a *App) currentCodexAdmissionRefForProfileLocked(cfg config.AppConfig, preferences *profilecontextstate.Store, nativeEvidence state.CodexNativeConnectionEvidence, profileID string) (state.CodexAdmissionRef, bool) {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		return state.CodexAdmissionRef{}, false
	}
	profileRevision := uint64(1)
	switch profileID {
	case config.CodexNativeProfileID:
		profileRevision = nativeEvidence.Revision
		if profileRevision == 0 {
			profileRevision = 1
		}
	case config.CodexOAuthProfileID:
		profile, ok := a.codexOAuthProfileState.current()
		if !ok || profile.Revision == 0 {
			return state.CodexAdmissionRef{}, false
		}
		profileRevision = profile.Revision
	default:
		index := config.IndexOfCodexAPIProfile(cfg.Codex.Profiles, profileID)
		if index < 0 {
			return state.CodexAdmissionRef{}, false
		}
		current, ok := config.CurrentCodexAPIProfile(cfg.Codex.Profiles[index])
		if !ok || current.Revision == 0 {
			return state.CodexAdmissionRef{}, false
		}
		profileRevision = current.Revision
	}
	preference, ok := preferences.CodexCurrent(profileID)
	if !ok || preference.Revision == 0 {
		return state.CodexAdmissionRef{}, false
	}
	return state.CodexAdmissionRef{
		ProfileRef:           state.CodexProfileRef{ID: profileID, Revision: profileRevision},
		ContextPreferenceRef: state.CodexContextPreferenceRef{ProfileID: profileID, Revision: preference.Revision},
	}, true
}

var codexProfileErrorSpec = profileServiceErrorSpec{
	NotFoundCode:  "codex_profile_not_found",
	NotFoundMsg:   "codex profile not found",
	DuplicateCode: "duplicate_codex_profile_name",
	DuplicateMsg:  "codex profile name already exists",
	LimitCode:     "codex_profile_limit_reached",
	LimitMsg:      "codex profile catalog limit reached",
	InUseCode:     "codex_profile_in_use",
	InUseMsg:      "codex profile is still referenced",
	DegradedCode:  "profile_catalog_degraded",
	DegradedMsg:   "codex profile catalog is unavailable",
	WriteFailCode: "profile_write_failed",
	WriteFailMsg:  "failed to save codex profile",
	DefaultCode:   "invalid_codex_profile",
	DefaultMsg:    "invalid codex profile",
}

func writeCodexProfileServiceError(w http.ResponseWriter, err error) {
	writeProfileServiceError(w, codexProfileErrorSpec, err)
}
