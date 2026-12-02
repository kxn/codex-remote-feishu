package daemon

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type adminAntigravityProfileView struct {
	ID              string `json:"id"`
	Name            string `json:"name,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	Instruction     string `json:"instruction,omitempty"`
	BuiltIn         bool   `json:"builtIn,omitempty"`
	Available       bool   `json:"available"`
	StatusCode      string `json:"statusCode,omitempty"`
	Editable        bool   `json:"editable"`
	Deletable       bool   `json:"deletable"`
}

type antigravityProfilesResponse struct {
	Profiles []adminAntigravityProfileView `json:"profiles"`
}

type antigravityProfileResponse struct {
	Profile adminAntigravityProfileView `json:"profile"`
}

type antigravityProfileWriteRequest struct {
	Name            *string `json:"name"`
	Model           *string `json:"model"`
	ReasoningEffort *string `json:"reasoningEffort"`
	Instruction     *string `json:"instruction"`
}

func adminAntigravityProfileViews(cfg config.AppConfig, baseEnv []string) []adminAntigravityProfileView {
	avail := resolveAntigravityAvailability(baseEnv, cfg.Antigravity.BinaryPath)
	profiles := config.ListAntigravityProfiles(cfg)
	views := make([]adminAntigravityProfileView, 0, len(profiles))
	statusCode := ""
	available := true
	if avail.Checked && !avail.BinaryResolved {
		statusCode = "antigravity_binary_not_found"
		available = false
	}
	for _, profile := range profiles {
		views = append(views, adminAntigravityProfileViewFromConfig(profile, available, statusCode))
	}
	return views
}

func adminAntigravityProfileViewFromConfig(profile config.AntigravityProfile, available bool, statusCode string) adminAntigravityProfileView {
	return adminAntigravityProfileView{
		ID:              profile.ID,
		Name:            profile.Name,
		Model:           profile.Model,
		ReasoningEffort: profile.ReasoningEffort,
		Instruction:     profile.Instruction,
		BuiltIn:         profile.BuiltIn,
		Available:       available,
		StatusCode:      statusCode,
		Editable:        !profile.BuiltIn,
		Deletable:       !profile.BuiltIn,
	}
}

func (a *App) handleAntigravityProfilesList(w http.ResponseWriter, _ *http.Request) {
	baseEnv := a.effectiveHeadlessBaseEnv()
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
	writeJSON(w, http.StatusOK, antigravityProfilesResponse{
		Profiles: adminAntigravityProfileViews(loaded.Config, baseEnv),
	})
}

func (a *App) handleAntigravityProfileCreate(w http.ResponseWriter, r *http.Request) {
	var req antigravityProfileWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "failed to decode antigravity profile payload",
			Details: err.Error(),
		})
		return
	}
	baseEnv := a.effectiveHeadlessBaseEnv()
	a.adminConfigMu.Lock()
	view, err := a.createAntigravityProfileLocked(baseEnv, req)
	a.adminConfigMu.Unlock()
	if err != nil {
		writeAntigravityProfileServiceError(w, err)
		return
	}
	a.syncAntigravityProfilesFromConfig()
	writeJSON(w, http.StatusCreated, antigravityProfileResponse{Profile: view})
}

func (a *App) handleAntigravityProfileUpdate(w http.ResponseWriter, r *http.Request) {
	var req antigravityProfileWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "failed to decode antigravity profile payload",
			Details: err.Error(),
		})
		return
	}
	baseEnv := a.effectiveHeadlessBaseEnv()
	a.adminConfigMu.Lock()
	view, err := a.updateAntigravityProfileLocked(baseEnv, r.PathValue("id"), req)
	a.adminConfigMu.Unlock()
	if err != nil {
		writeAntigravityProfileServiceError(w, err)
		return
	}
	a.syncAntigravityProfilesFromConfig()
	affectedAGY := map[agentproto.Backend]map[string]bool{
		agentproto.BackendAntigravity: {canonicalBackendProfileID(agentproto.BackendAntigravity, view.ID): true},
	}
	a.evictIdleRuntimesForProfiles(affectedAGY)
	a.markNonCodexSurfacesRefreshPendingForProfiles(affectedAGY)
	writeJSON(w, http.StatusOK, antigravityProfileResponse{Profile: view})
}

func (a *App) handleAntigravityProfileDelete(w http.ResponseWriter, r *http.Request) {
	a.adminConfigMu.Lock()
	err := a.deleteAntigravityProfileLocked(r.PathValue("id"))
	a.adminConfigMu.Unlock()
	if err != nil {
		writeAntigravityProfileServiceError(w, err)
		return
	}
	a.syncAntigravityProfilesFromConfig()
	a.evictIdleRuntimesForProfiles(map[agentproto.Backend]map[string]bool{
		agentproto.BackendAntigravity: {canonicalBackendProfileID(agentproto.BackendAntigravity, r.PathValue("id")): true},
	})
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) handleAntigravityProfileReferences(w http.ResponseWriter, r *http.Request) {
	profileID := config.CanonicalAntigravityProfileID(r.PathValue("id"))
	baseEnv := a.effectiveHeadlessBaseEnv()
	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	_, found := findAntigravityProfileView(adminAntigravityProfileViews(loaded.Config, baseEnv), profileID)
	var references []profileReference
	if err == nil && !found {
		err = fmt.Errorf("profile_not_found")
	}
	if err == nil {
		references = a.antigravityProfileReferencesLocked(profileID)
	}
	a.adminConfigMu.Unlock()
	if err != nil {
		writeAntigravityProfileServiceError(w, err)
		return
	}
	if references == nil {
		references = []profileReference{}
	}
	writeJSON(w, http.StatusOK, profileReferencesResponse{
		ProfileID:  profileID,
		References: references,
	})
}

func (a *App) createAntigravityProfileLocked(baseEnv []string, req antigravityProfileWriteRequest) (adminAntigravityProfileView, error) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return adminAntigravityProfileView{}, fmt.Errorf("config_unavailable: %w", err)
	}
	created, err := config.PrepareAntigravityProfileCreate(loaded.Config.Antigravity.Profiles, config.AntigravityProfileInput{
		Name:            optionalStringValue(req.Name),
		Model:           optionalStringValue(req.Model),
		ReasoningEffort: optionalStringValue(req.ReasoningEffort),
		Instruction:     optionalStringValue(req.Instruction),
	})
	if err != nil {
		return adminAntigravityProfileView{}, err
	}
	updated := loaded.Config
	updated.Antigravity.Profiles = append(append([]config.AntigravityProfileConfig(nil), updated.Antigravity.Profiles...), created)
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return adminAntigravityProfileView{}, fmt.Errorf("config_write_failed: %w", err)
	}
	avail := resolveAntigravityAvailability(baseEnv, updated.Antigravity.BinaryPath)
	available, statusCode := true, ""
	if avail.Checked && !avail.BinaryResolved {
		available, statusCode = false, "antigravity_binary_not_found"
	}
	return adminAntigravityProfileViewFromConfig(config.AntigravityProfile{AntigravityProfileConfig: created}, available, statusCode), nil
}

func (a *App) updateAntigravityProfileLocked(baseEnv []string, rawID string, req antigravityProfileWriteRequest) (adminAntigravityProfileView, error) {
	profileID := config.CanonicalAntigravityProfileID(rawID)
	if config.IsBuiltInAntigravityProfileID(profileID) {
		return adminAntigravityProfileView{}, fmt.Errorf("antigravity_profile_read_only")
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return adminAntigravityProfileView{}, fmt.Errorf("config_unavailable: %w", err)
	}
	index := config.IndexOfAntigravityProfile(loaded.Config.Antigravity.Profiles, profileID)
	if index < 0 {
		return adminAntigravityProfileView{}, fmt.Errorf("profile_not_found")
	}
	current := loaded.Config.Antigravity.Profiles[index]
	input := config.AntigravityProfileInput{
		Name:            current.Name,
		Model:           current.Model,
		ReasoningEffort: current.ReasoningEffort,
		Instruction:     current.Instruction,
	}
	if req.Name != nil {
		input.Name = strings.TrimSpace(*req.Name)
	}
	if req.Model != nil {
		input.Model = strings.TrimSpace(*req.Model)
	}
	if req.ReasoningEffort != nil {
		input.ReasoningEffort = strings.TrimSpace(*req.ReasoningEffort)
	}
	if req.Instruction != nil {
		input.Instruction = strings.TrimSpace(*req.Instruction)
	}
	next, changed, err := config.PrepareAntigravityProfileUpdate(loaded.Config.Antigravity.Profiles, profileID, input)
	if err != nil {
		return adminAntigravityProfileView{}, err
	}
	if changed {
		updated := loaded.Config
		updated.Antigravity.Profiles = append([]config.AntigravityProfileConfig(nil), updated.Antigravity.Profiles...)
		updated.Antigravity.Profiles[index] = next
		if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
			return adminAntigravityProfileView{}, fmt.Errorf("config_write_failed: %w", err)
		}
		loaded.Config = updated
	}
	avail := resolveAntigravityAvailability(baseEnv, loaded.Config.Antigravity.BinaryPath)
	available, statusCode := true, ""
	if avail.Checked && !avail.BinaryResolved {
		available, statusCode = false, "antigravity_binary_not_found"
	}
	return adminAntigravityProfileViewFromConfig(config.AntigravityProfile{AntigravityProfileConfig: next}, available, statusCode), nil
}

func (a *App) deleteAntigravityProfileLocked(rawID string) error {
	profileID := config.CanonicalAntigravityProfileID(rawID)
	if config.IsBuiltInAntigravityProfileID(profileID) {
		return fmt.Errorf("antigravity_profile_read_only")
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return fmt.Errorf("config_unavailable: %w", err)
	}
	index := config.IndexOfAntigravityProfile(loaded.Config.Antigravity.Profiles, profileID)
	if index < 0 {
		return fmt.Errorf("profile_not_found")
	}
	if references := a.antigravityProfileReferencesLocked(profileID); len(references) > 0 {
		return &profileInUseError{
			Code:       "profile_in_use",
			Message:    "antigravity profile is still in use",
			ProfileID:  profileID,
			References: references,
		}
	}
	updated := loaded.Config
	updated.Antigravity.Profiles = append(append([]config.AntigravityProfileConfig(nil), updated.Antigravity.Profiles[:index]...), updated.Antigravity.Profiles[index+1:]...)
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return fmt.Errorf("config_write_failed: %w", err)
	}
	return nil
}

func findAntigravityProfileView(profiles []adminAntigravityProfileView, profileID string) (adminAntigravityProfileView, bool) {
	profileID = state.NormalizeAntigravityProfileID(profileID)
	for _, profile := range profiles {
		if state.NormalizeAntigravityProfileID(profile.ID) == profileID {
			return profile, true
		}
	}
	return adminAntigravityProfileView{}, false
}

func matchesAntigravityProfileReference(profileID string, backend agentproto.Backend, storedProfileID string) bool {
	if state.NormalizeAntigravityProfileID(storedProfileID) != profileID {
		return false
	}
	if config.IsBuiltInAntigravityProfileID(profileID) {
		return agentproto.NormalizeBackend(backend) == agentproto.BackendAntigravity
	}
	return true
}

func (a *App) antigravityProfileReferencesLocked(profileID string) []profileReference {
	profileID = state.NormalizeAntigravityProfileID(profileID)
	references := append([]profileReference(nil), a.teamRoleProfileReferences(agentproto.BackendAntigravity, profileID)...)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.botCapabilitySettingsState.store != nil {
		for _, record := range a.botCapabilitySettingsState.store.Entries() {
			if matchesAntigravityProfileReference(profileID, record.Backend, record.AntigravityProfileID) {
				references = append(references, profileReference{Kind: "bot_default", Name: record.GatewayID, Reason: "selected as bot default"})
			}
		}
	}
	seenSurfaceDesired := make(map[string]struct{})
	addSurfaceDesired := func(surfaceID string) {
		surfaceID = strings.TrimSpace(surfaceID)
		if surfaceID == "" {
			return
		}
		if _, exists := seenSurfaceDesired[surfaceID]; exists {
			return
		}
		seenSurfaceDesired[surfaceID] = struct{}{}
		references = append(references, profileReference{Kind: "surface_desired", Name: surfaceID, Reason: "selected for surface"})
	}
	if a.surfaceResumeRuntime.store != nil {
		for _, entry := range a.surfaceResumeRuntime.store.Entries() {
			if matchesAntigravityProfileReference(profileID, agentproto.Backend(entry.Backend), entry.AntigravityProfileID) {
				addSurfaceDesired(entry.SurfaceSessionID)
			}
		}
	}
	for _, surface := range a.service.Surfaces() {
		if surface == nil {
			continue
		}
		if matchesAntigravityProfileReference(profileID, surface.Backend, surface.AntigravityProfileID) {
			addSurfaceDesired(surface.SurfaceSessionID)
		}
		if pending := surface.PendingHeadless; pending != nil &&
			agentproto.NormalizeBackend(pending.Backend) == agentproto.BackendAntigravity &&
			state.NormalizeAntigravityProfileID(pending.AntigravityProfileID) == profileID {
			references = append(references, profileReference{Kind: "pending_headless", Name: xutil.FirstNonEmpty(pending.InstanceID, surface.SurfaceSessionID), Reason: "pending headless launch"})
		}
	}
	for _, inst := range a.service.Instances() {
		if inst == nil {
			continue
		}
		if agentproto.NormalizeBackend(inst.Backend) == agentproto.BackendAntigravity && state.NormalizeAntigravityProfileID(inst.AntigravityProfileID) == profileID {
			references = append(references, profileReference{Kind: "active_instance", Name: inst.InstanceID, Reason: "observed instance profile"})
		}
	}
	return references
}

var antigravityProfileErrorSpec = profileServiceErrorSpec{
	NotFoundCode:  "profile_not_found",
	NotFoundMsg:   "antigravity profile not found",
	DuplicateCode: "duplicate_antigravity_profile_name",
	DuplicateMsg:  "antigravity profile name already exists",
	LimitCode:     "antigravity_profile_limit_reached",
	LimitMsg:      "antigravity profile catalog limit reached",
	ReadOnlyCode:  "antigravity_profile_read_only",
	ReadOnlyMsg:   "this antigravity profile is read-only",
	InUseCode:     "profile_in_use",
	InUseMsg:      "antigravity profile is still in use",
	DegradedCode:  "profile_catalog_degraded",
	DegradedMsg:   "antigravity profile catalog is unavailable",
	WriteFailCode: "config_write_failed",
	WriteFailMsg:  "failed to save antigravity profile config",
	DefaultCode:   "invalid_antigravity_profile",
	DefaultMsg:    "invalid antigravity profile",
}

func writeAntigravityProfileServiceError(w http.ResponseWriter, err error) {
	writeProfileServiceError(w, antigravityProfileErrorSpec, err)
}
