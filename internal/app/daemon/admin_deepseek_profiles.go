package daemon

import (
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type adminDeepSeekSettingsView struct {
	BinaryPath string `json:"binaryPath"`
	HomeDir    string `json:"homeDir"`
}

type deepSeekSettingsResponse struct {
	Settings           adminDeepSeekSettingsView `json:"settings"`
	ResolvedHomeDir    string                    `json:"resolvedHomeDir,omitempty"`
	ResolvedBinary     string                    `json:"resolvedBinary,omitempty"`
	BinaryAvailable    bool                      `json:"binaryAvailable"`
	BinaryError        string                    `json:"binaryError,omitempty"`
	NodeVersion        string                    `json:"nodeVersion,omitempty"`
	NodeSupported      bool                      `json:"nodeSupported"`
	MinimumNodeVersion string                    `json:"minimumNodeVersion"`
	NativeConfigured   bool                      `json:"nativeConfigured"`
}

type deepSeekSettingsUpdateRequest struct {
	BinaryPath *string `json:"binaryPath"`
	HomeDir    *string `json:"homeDir"`
}

type adminDeepSeekProfileView struct {
	ID               string   `json:"id"`
	Name             string   `json:"name,omitempty"`
	SourceKind       string   `json:"sourceKind,omitempty"`
	ProviderID       string   `json:"providerId,omitempty"`
	ProviderName     string   `json:"providerName,omitempty"`
	ProviderProtocol string   `json:"providerProtocol,omitempty"`
	ProviderType     string   `json:"providerType,omitempty"`
	BaseURL          string   `json:"baseURL,omitempty"`
	HasAPIKey        bool     `json:"hasAPIKey"`
	Model            string   `json:"model,omitempty"`
	ExtraModels      []string `json:"extraModels,omitempty"`
	ThinkingFormat   string   `json:"thinkingFormat,omitempty"`
	Instruction      string   `json:"instruction,omitempty"`
	ReasoningEffort  string   `json:"reasoningEffort,omitempty"`
	VisionSupported  bool     `json:"visionSupported,omitempty"`
	ContextWindow    int      `json:"contextWindow,omitempty"`
	MaxOutputTokens  int      `json:"maxOutputTokens,omitempty"`
	Available        bool     `json:"available"`
	StatusCode       string   `json:"statusCode,omitempty"`
	BuiltIn          bool     `json:"builtIn,omitempty"`
	Persisted        bool     `json:"persisted"`
	ReadOnly         bool     `json:"readOnly,omitempty"`
}

type deepSeekProfilesResponse struct {
	Profiles []adminDeepSeekProfileView `json:"profiles"`
}

type deepSeekProfileResponse struct {
	Profile adminDeepSeekProfileView `json:"profile"`
}

type deepSeekProfileWriteRequest struct {
	Name            *string   `json:"name"`
	SourceKind      *string   `json:"sourceKind"`
	ProviderID      *string   `json:"providerId"`
	ProviderType    *string   `json:"providerType"`
	BaseURL         *string   `json:"baseURL"`
	APIKey          *string   `json:"apiKey"`
	ClearAPIKey     *bool     `json:"clearAPIKey"`
	Model           *string   `json:"model"`
	ExtraModels     *[]string `json:"extraModels"`
	ThinkingFormat  *string   `json:"thinkingFormat"`
	Instruction     *string   `json:"instruction"`
	ReasoningEffort *string   `json:"reasoningEffort"`
	VisionSupported *bool     `json:"visionSupported"`
	ContextWindow   *int      `json:"contextWindow"`
	MaxOutputTokens *int      `json:"maxOutputTokens"`
}

func (a *App) handleDeepSeekSettingsGet(w http.ResponseWriter, _ *http.Request) {
	a.adminConfigMu.Lock()
	defer a.adminConfigMu.Unlock()
	loaded, err := a.loadAdminConfig()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	baseEnv := a.effectiveHeadlessBaseEnv()
	avail := resolveDeepSeekAvailability(baseEnv, loaded.Config.DeepSeek)
	writeJSON(w, http.StatusOK, buildDeepSeekSettingsResponse(loaded.Config.DeepSeek, baseEnv, avail))
}

func (a *App) handleDeepSeekSettingsPut(w http.ResponseWriter, r *http.Request) {
	var req deepSeekSettingsUpdateRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "failed to decode deepseek settings",
			Details: err.Error(),
		})
		return
	}

	baseEnv := a.effectiveHeadlessBaseEnv()
	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	if err != nil {
		a.adminConfigMu.Unlock()
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	prevHome := strings.TrimSpace(loaded.Config.DeepSeek.HomeDir)
	prevBinary := strings.TrimSpace(loaded.Config.DeepSeek.BinaryPath)
	nextHome := prevHome
	if req.HomeDir != nil {
		nextHome = strings.TrimSpace(*req.HomeDir)
	}
	nextBinary := prevBinary
	if req.BinaryPath != nil {
		nextBinary = sanitizeConfiguredBinaryPathInput(*req.BinaryPath)
		if apiErr := a.validateConfiguredBackendBinaryInput(agentproto.BackendDeepSeek, baseEnv, nextBinary); apiErr != nil {
			a.adminConfigMu.Unlock()
			writeAPIError(w, http.StatusBadRequest, *apiErr)
			return
		}
	}
	changingRuntime := nextHome != prevHome || nextBinary != prevBinary
	if changingRuntime {
		a.adminConfigMu.Unlock()
		if a.isBackendUpgradeActive(agentproto.BackendDeepSeek) {
			writeAPIError(w, http.StatusConflict, apiError{
				Code:    "backend_busy",
				Message: "正在升级 deepseek，暂时不能修改 CLI 路径或 DSH 主目录",
			})
			return
		}
		if busyReasons := a.collectBackendUpgradeBusyReasons(agentproto.BackendDeepSeek); len(busyReasons) > 0 {
			writeAPIError(w, http.StatusConflict, apiError{
				Code:    "backend_busy",
				Message: "deepseek 当前有活动会话或后台任务正在运行，请等待空闲后再修改 CLI 路径或 DSH 主目录",
				Details: strings.Join(busyReasons, "；"),
			})
			return
		}
		a.adminConfigMu.Lock()
		loaded, err = a.loadAdminConfig()
		if err != nil {
			a.adminConfigMu.Unlock()
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "config_unavailable",
				Message: "failed to load config",
				Details: err.Error(),
			})
			return
		}
		prevHome = strings.TrimSpace(loaded.Config.DeepSeek.HomeDir)
	}
	updated := loaded.Config.DeepSeek
	if req.BinaryPath != nil {
		updated.BinaryPath = nextBinary
	}
	if req.HomeDir != nil {
		updated.HomeDir = nextHome
	}
	loaded.Config.DeepSeek = updated
	if err := config.WriteAppConfig(loaded.Path, loaded.Config); err != nil {
		a.adminConfigMu.Unlock()
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_write_failed",
			Message: "failed to save deepseek settings",
			Details: err.Error(),
		})
		return
	}
	a.adminConfigMu.Unlock()

	if changingRuntime {
		a.evictIdleDeepSeekRuntimes()
	}
	if strings.TrimSpace(updated.HomeDir) != prevHome {
		a.refreshDeepSeekPersistedCatalog(updated.HomeDir, log.Printf)
	}
	avail := resolveDeepSeekAvailability(baseEnv, updated)
	a.mu.Lock()
	if a.service != nil {
		a.service.MaterializeDeepSeekAvailability(avail)
		a.service.MaterializeDeepSeekProfiles(buildDeepSeekProfileSummaries(loaded.Config, baseEnv))
	}
	a.mu.Unlock()

	writeJSON(w, http.StatusOK, buildDeepSeekSettingsResponse(updated, baseEnv, avail))
}

func (a *App) evictIdleDeepSeekRuntimes() {
	if a == nil {
		return
	}
	if tr := a.activeTeamRuntime(); tr != nil && tr.Carrier != nil {
		tr.Carrier.StopIdleSlotsForBackend(agentproto.BackendDeepSeek, 2*time.Second)
	}
	a.mu.Lock()
	var idleTargets []managedHeadlessStopTarget
	if len(a.backendUpgradeBusyReasonsLocked(agentproto.BackendDeepSeek, "")) == 0 {
		idleTargets = a.collectManagedHeadlessForBackendLocked(agentproto.BackendDeepSeek)
	}
	a.mu.Unlock()
	a.stopManagedHeadlessTargets(idleTargets, nil)
}

func buildDeepSeekSettingsResponse(settings config.DeepSeekSettings, baseEnv []string, avail state.DeepSeekAvailability) deepSeekSettingsResponse {
	stored := adminDeepSeekSettingsView{
		BinaryPath: strings.TrimSpace(settings.BinaryPath),
		HomeDir:    strings.TrimSpace(settings.HomeDir),
	}
	return deepSeekSettingsResponse{
		Settings:           stored,
		ResolvedHomeDir:    config.ResolveDeepSeekHomeDir(baseEnv, stored.HomeDir),
		ResolvedBinary:     strings.TrimSpace(avail.BinaryPath),
		BinaryAvailable:    avail.BinaryResolved,
		BinaryError:        strings.TrimSpace(avail.ErrorMessage),
		NodeVersion:        strings.TrimSpace(avail.NodeVersion),
		NodeSupported:      avail.NodeSupported,
		MinimumNodeVersion: config.DeepSeekMinimumNodeRequirement,
		NativeConfigured:   probeDeepSeekNativeConfigured(baseEnv, stored.HomeDir),
	}
}

func (a *App) handleDeepSeekProfilesList(w http.ResponseWriter, _ *http.Request) {
	baseEnv := a.effectiveHeadlessBaseEnv()
	a.adminConfigMu.Lock()
	defer a.adminConfigMu.Unlock()
	loaded, err := a.loadAdminConfig()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, deepSeekProfilesResponse{Profiles: adminDeepSeekProfileViews(loaded.Config, baseEnv)})
}

func (a *App) handleDeepSeekProfileCreate(w http.ResponseWriter, r *http.Request) {
	var req deepSeekProfileWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "failed to decode deepseek profile payload",
			Details: err.Error(),
		})
		return
	}
	baseEnv := a.effectiveHeadlessBaseEnv()
	a.adminConfigMu.Lock()
	profile, err := a.createDeepSeekProfileLocked(baseEnv, req)
	a.adminConfigMu.Unlock()
	if err != nil {
		writeDeepSeekProfileServiceError(w, err)
		return
	}
	a.syncDeepSeekProfilesCatalogFromConfig()
	writeJSON(w, http.StatusCreated, deepSeekProfileResponse{Profile: profile})
}

func (a *App) handleDeepSeekProfileUpdate(w http.ResponseWriter, r *http.Request) {
	var req deepSeekProfileWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "failed to decode deepseek profile payload",
			Details: err.Error(),
		})
		return
	}
	baseEnv := a.effectiveHeadlessBaseEnv()
	a.adminConfigMu.Lock()
	profile, err := a.updateDeepSeekProfileLocked(baseEnv, r.PathValue("id"), req)
	a.adminConfigMu.Unlock()
	if err != nil {
		writeDeepSeekProfileServiceError(w, err)
		return
	}
	a.syncDeepSeekProfilesCatalogFromConfig()
	a.evictIdleDeepSeekRuntimes()
	a.markNonCodexSurfacesRefreshPendingForProfiles(map[agentproto.Backend]map[string]bool{
		agentproto.BackendDeepSeek: {canonicalBackendProfileID(agentproto.BackendDeepSeek, profile.ID): true},
	})
	writeJSON(w, http.StatusOK, deepSeekProfileResponse{Profile: profile})
}

func (a *App) handleDeepSeekProfileDelete(w http.ResponseWriter, r *http.Request) {
	a.adminConfigMu.Lock()
	err := a.deleteDeepSeekProfileLocked(r.PathValue("id"))
	a.adminConfigMu.Unlock()
	if err != nil {
		writeDeepSeekProfileServiceError(w, err)
		return
	}
	a.syncDeepSeekProfilesCatalogFromConfig()
	a.evictIdleDeepSeekRuntimes()
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) handleDeepSeekProfileReferences(w http.ResponseWriter, r *http.Request) {
	profileID := config.CanonicalDeepSeekProfileID(r.PathValue("id"))
	baseEnv := a.effectiveHeadlessBaseEnv()
	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	_, found := findDeepSeekProfileView(adminDeepSeekProfileViews(loaded.Config, baseEnv), profileID)
	var references []profileReference
	if err == nil && !found {
		err = fmt.Errorf("profile_not_found")
	}
	if err == nil {
		references = a.deepSeekProfileReferencesLocked(profileID)
	}
	a.adminConfigMu.Unlock()
	if err != nil {
		writeDeepSeekProfileServiceError(w, err)
		return
	}
	if references == nil {
		references = []profileReference{}
	}
	writeJSON(w, http.StatusOK, profileReferencesResponse{ProfileID: profileID, References: references})
}

func (a *App) createDeepSeekProfileLocked(baseEnv []string, req deepSeekProfileWriteRequest) (adminDeepSeekProfileView, error) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return adminDeepSeekProfileView{}, fmt.Errorf("config_unavailable: %w", err)
	}
	name := optionalStringValue(req.Name)
	if name == "" {
		return adminDeepSeekProfileView{}, fmt.Errorf("deepseek profile name is required")
	}
	if config.IsBuiltInDeepSeekProfileID(name) || strings.EqualFold(name, config.DeepSeekDefaultProfileName) {
		return adminDeepSeekProfileView{}, fmt.Errorf("deepseek_profile_read_only")
	}
	sourceKind := config.DeepSeekSourceKindProvider
	if req.SourceKind != nil {
		sourceKind = config.NormalizeDeepSeekSourceKind(*req.SourceKind)
	}
	providerID := optionalStringValue(req.ProviderID)
	if req.SourceKind == nil && providerID != "" {
		sourceKind = config.DeepSeekSourceKindProvider
	}
	var providerType string
	if sourceKind != config.DeepSeekSourceKindNative {
		if providerID != "" {
			if err := validateDeepSeekProviderReference(loaded.Config, providerID); err != nil {
				return adminDeepSeekProfileView{}, err
			}
		} else {
			rawProviderType := optionalStringValue(req.ProviderType)
			providerType = config.NormalizeDeepSeekProviderType(rawProviderType)
			if rawProviderType == "" || providerType == "" || providerType == config.DeepSeekProviderDeepSeekOfficial {
				return adminDeepSeekProfileView{}, fmt.Errorf("unsupported deepseek providerType %q", rawProviderType)
			}
		}
	}
	var extras []string
	if req.ExtraModels != nil {
		extras = append([]string(nil), (*req.ExtraModels)...)
	}
	candidate := config.NormalizeDeepSeekProfileConfig(config.DeepSeekProfileConfig{
		ID:              config.DeepSeekProfileIDFromName(name),
		Name:            name,
		SourceKind:      sourceKind,
		ProviderID:      providerID,
		ProviderType:    providerType,
		BaseURL:         optionalStringValue(req.BaseURL),
		APIKey:          optionalStringValue(req.APIKey),
		Model:           optionalStringValue(req.Model),
		ExtraModels:     extras,
		ThinkingFormat:  optionalStringValue(req.ThinkingFormat),
		Instruction:     optionalStringValue(req.Instruction),
		ReasoningEffort: optionalStringValue(req.ReasoningEffort),
		VisionSupported: optionalBoolValue(req.VisionSupported),
		ContextWindow:   optionalIntValue(req.ContextWindow),
		MaxOutputTokens: optionalIntValue(req.MaxOutputTokens),
	})
	if err := config.ValidateProfileTokenLimits(candidate.ContextWindow, candidate.MaxOutputTokens); err != nil {
		return adminDeepSeekProfileView{}, err
	}

	used := map[string]struct{}{
		config.DeepSeekDefaultProfileID: {},
	}
	for _, existing := range loaded.Config.DeepSeek.Profiles {
		if id := config.CanonicalDeepSeekProfileID(existing.ID); id != "" {
			used[id] = struct{}{}
		}
	}
	baseID := candidate.ID
	if _, exists := used[baseID]; exists {
		suffix := 2
		for {
			nextID := fmt.Sprintf("%s-%d", baseID, suffix)
			if _, taken := used[nextID]; !taken {
				candidate.ID = nextID
				break
			}
			suffix++
		}
	}

	nextProfiles := append(append([]config.DeepSeekProfileConfig(nil), loaded.Config.DeepSeek.Profiles...), candidate)
	if err := config.ValidateDeepSeekProfiles(nextProfiles); err != nil {
		return adminDeepSeekProfileView{}, err
	}
	updated := loaded.Config
	updated.DeepSeek.Profiles = config.NormalizeDeepSeekProfiles(nextProfiles)
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return adminDeepSeekProfileView{}, fmt.Errorf("config_write_failed: %w", err)
	}
	created, ok := config.ResolveDeepSeekProfile(updated, candidate.ID)
	if !ok {
		created = config.DeepSeekProfile{DeepSeekProfileConfig: candidate}
	}
	return adminDeepSeekProfileViewFromProfile(baseEnv, updated, created), nil
}

func (a *App) updateDeepSeekProfileLocked(baseEnv []string, rawID string, req deepSeekProfileWriteRequest) (adminDeepSeekProfileView, error) {
	profileID := config.CanonicalDeepSeekProfileID(rawID)
	if config.IsBuiltInDeepSeekProfileID(profileID) {
		return adminDeepSeekProfileView{}, fmt.Errorf("deepseek_profile_read_only")
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return adminDeepSeekProfileView{}, fmt.Errorf("config_unavailable: %w", err)
	}
	index := config.IndexOfDeepSeekProfile(loaded.Config.DeepSeek.Profiles, profileID)
	if index < 0 {
		return adminDeepSeekProfileView{}, fmt.Errorf("profile_not_found")
	}
	current := config.NormalizeDeepSeekProfileConfig(loaded.Config.DeepSeek.Profiles[index])
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			return adminDeepSeekProfileView{}, fmt.Errorf("deepseek profile name is required")
		}
		if config.IsBuiltInDeepSeekProfileID(name) || strings.EqualFold(name, config.DeepSeekDefaultProfileName) {
			return adminDeepSeekProfileView{}, fmt.Errorf("deepseek_profile_read_only")
		}
		current.Name = name
	}
	if req.SourceKind != nil {
		current.SourceKind = config.NormalizeDeepSeekSourceKind(*req.SourceKind)
	}
	if req.ProviderID != nil {
		current.ProviderID = optionalStringValue(req.ProviderID)
		if req.SourceKind == nil && current.ProviderID != "" {
			current.SourceKind = config.DeepSeekSourceKindProvider
		}
	}
	if current.SourceKind != config.DeepSeekSourceKindNative && current.ProviderID != "" {
		if err := validateDeepSeekProviderReference(loaded.Config, current.ProviderID); err != nil {
			return adminDeepSeekProfileView{}, err
		}
		current.ProviderType = ""
		current.BaseURL = ""
		current.APIKey = ""
	}
	if current.SourceKind != config.DeepSeekSourceKindNative && current.ProviderID == "" && req.ProviderType != nil {
		rawPT := strings.TrimSpace(*req.ProviderType)
		pt := config.NormalizeDeepSeekProviderType(rawPT)
		if rawPT == "" || pt == "" || (pt == config.DeepSeekProviderDeepSeekOfficial && current.ProviderType != config.DeepSeekProviderDeepSeekOfficial) {
			return adminDeepSeekProfileView{}, fmt.Errorf("unsupported deepseek providerType %q", *req.ProviderType)
		}
		current.ProviderType = pt
	}
	if current.SourceKind != config.DeepSeekSourceKindNative && current.ProviderID == "" && strings.TrimSpace(current.ProviderType) == "" {
		return adminDeepSeekProfileView{}, fmt.Errorf("unsupported deepseek providerType %q", "")
	}
	if current.SourceKind == config.DeepSeekSourceKindNative || current.ProviderID != "" {
		current.ProviderType = ""
		current.BaseURL = ""
		current.APIKey = ""
	}
	if req.BaseURL != nil && current.SourceKind != config.DeepSeekSourceKindNative && current.ProviderID == "" {
		current.BaseURL = strings.TrimSpace(*req.BaseURL)
	}
	if current.SourceKind != config.DeepSeekSourceKindNative && current.ProviderID == "" {
		if req.ClearAPIKey != nil && *req.ClearAPIKey {
			current.APIKey = ""
		} else if req.APIKey != nil && strings.TrimSpace(*req.APIKey) != "" {
			current.APIKey = strings.TrimSpace(*req.APIKey)
		}
	}
	if req.Model != nil {
		current.Model = strings.TrimSpace(*req.Model)
	}
	if req.ExtraModels != nil {
		current.ExtraModels = append([]string(nil), (*req.ExtraModels)...)
	}
	if req.ThinkingFormat != nil {
		current.ThinkingFormat = strings.TrimSpace(*req.ThinkingFormat)
	}
	if req.Instruction != nil {
		current.Instruction = strings.TrimSpace(*req.Instruction)
	}
	if req.ReasoningEffort != nil {
		current.ReasoningEffort = strings.TrimSpace(*req.ReasoningEffort)
	}
	if req.VisionSupported != nil {
		current.VisionSupported = *req.VisionSupported
	}
	if req.ContextWindow != nil {
		current.ContextWindow = *req.ContextWindow
	}
	if req.MaxOutputTokens != nil {
		current.MaxOutputTokens = *req.MaxOutputTokens
	}
	current = config.NormalizeDeepSeekProfileConfig(current)
	if err := config.ValidateProfileTokenLimits(current.ContextWindow, current.MaxOutputTokens); err != nil {
		return adminDeepSeekProfileView{}, err
	}

	nextProfiles := append([]config.DeepSeekProfileConfig(nil), loaded.Config.DeepSeek.Profiles...)
	nextProfiles[index] = current
	if err := config.ValidateDeepSeekProfiles(nextProfiles); err != nil {
		return adminDeepSeekProfileView{}, err
	}
	updated := loaded.Config
	updated.DeepSeek.Profiles = config.NormalizeDeepSeekProfiles(nextProfiles)
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return adminDeepSeekProfileView{}, fmt.Errorf("config_write_failed: %w", err)
	}
	saved, ok := config.ResolveDeepSeekProfile(updated, current.ID)
	if !ok {
		saved = config.DeepSeekProfile{DeepSeekProfileConfig: current}
	}
	return adminDeepSeekProfileViewFromProfile(baseEnv, updated, saved), nil
}

func (a *App) deleteDeepSeekProfileLocked(rawID string) error {
	profileID := config.CanonicalDeepSeekProfileID(rawID)
	if config.IsBuiltInDeepSeekProfileID(profileID) {
		return fmt.Errorf("deepseek_profile_read_only")
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return fmt.Errorf("config_unavailable: %w", err)
	}
	index := config.IndexOfDeepSeekProfile(loaded.Config.DeepSeek.Profiles, profileID)
	if index < 0 {
		return fmt.Errorf("profile_not_found")
	}
	if references := a.deepSeekProfileReferencesLocked(profileID); len(references) > 0 {
		return &profileInUseError{
			Code:       "profile_in_use",
			Message:    "deepseek profile is still in use",
			ProfileID:  profileID,
			References: references,
		}
	}
	updated := loaded.Config
	updated.DeepSeek.Profiles = append(append([]config.DeepSeekProfileConfig{}, updated.DeepSeek.Profiles[:index]...), updated.DeepSeek.Profiles[index+1:]...)
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return fmt.Errorf("config_write_failed: %w", err)
	}
	return nil
}

func adminDeepSeekProfileViews(cfg config.AppConfig, baseEnv []string) []adminDeepSeekProfileView {
	profiles := config.ListDeepSeekProfiles(cfg)
	views := make([]adminDeepSeekProfileView, 0, len(profiles))
	for _, profile := range profiles {
		views = append(views, adminDeepSeekProfileViewFromProfile(baseEnv, cfg, profile))
	}
	return views
}

func adminDeepSeekProfileViewFromProfile(baseEnv []string, cfg config.AppConfig, profile config.DeepSeekProfile) adminDeepSeekProfileView {
	expanded := profile.DeepSeekProfileConfig
	var provider *config.ModelProviderConfig
	if !profile.BuiltIn {
		expanded, provider, _ = config.ExpandDeepSeekProfile(cfg, profile.DeepSeekProfileConfig)
	}
	available, statusCode := deepSeekProfileStatus(baseEnv, cfg, profile)
	var extraModels []string
	if len(expanded.ExtraModels) > 0 {
		extraModels = append([]string(nil), expanded.ExtraModels...)
	}
	var providerName, providerProtocol string
	if provider != nil {
		providerName = provider.Name
		providerProtocol = provider.Protocol
	}
	return adminDeepSeekProfileView{
		ID:               expanded.ID,
		Name:             expanded.Name,
		SourceKind:       expanded.SourceKind,
		ProviderID:       expanded.ProviderID,
		ProviderName:     providerName,
		ProviderProtocol: providerProtocol,
		ProviderType:     expanded.ProviderType,
		BaseURL:          expanded.BaseURL,
		HasAPIKey:        strings.TrimSpace(expanded.APIKey) != "",
		Model:            expanded.Model,
		ExtraModels:      extraModels,
		ThinkingFormat:   expanded.ThinkingFormat,
		Instruction:      expanded.Instruction,
		ReasoningEffort:  expanded.ReasoningEffort,
		VisionSupported:  expanded.VisionSupported,
		ContextWindow:    expanded.ContextWindow,
		MaxOutputTokens:  expanded.MaxOutputTokens,
		Available:        available,
		StatusCode:       statusCode,
		BuiltIn:          profile.BuiltIn,
		Persisted:        !profile.BuiltIn,
		ReadOnly:         profile.BuiltIn,
	}
}

func validateDeepSeekProviderReference(cfg config.AppConfig, providerID string) error {
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return nil
	}
	provider, ok := config.FindModelProvider(cfg.ModelProviders, providerID)
	if !ok {
		return fmt.Errorf("model_provider_not_found: %s", providerID)
	}
	if !config.ModelProviderSupportsBackend(provider.Protocol, "deepseek") {
		return fmt.Errorf("model_provider_protocol_incompatible: %s", provider.Protocol)
	}
	return nil
}

func findDeepSeekProfileView(profiles []adminDeepSeekProfileView, profileID string) (adminDeepSeekProfileView, bool) {
	profileID = state.NormalizeDeepSeekProfileID(profileID)
	for _, profile := range profiles {
		if state.NormalizeDeepSeekProfileID(profile.ID) == profileID {
			return profile, true
		}
	}
	return adminDeepSeekProfileView{}, false
}

func matchesDeepSeekProfileReference(profileID string, backend agentproto.Backend, storedProfileID string) bool {
	if canonicalBackendProfileID(agentproto.BackendDeepSeek, storedProfileID) != canonicalBackendProfileID(agentproto.BackendDeepSeek, profileID) {
		return false
	}
	if config.IsBuiltInDeepSeekProfileID(profileID) {
		return agentproto.NormalizeBackend(backend) == agentproto.BackendDeepSeek
	}
	return true
}

func (a *App) deepSeekProfileReferencesLocked(profileID string) []profileReference {
	profileID = canonicalBackendProfileID(agentproto.BackendDeepSeek, profileID)
	references := append([]profileReference(nil), a.teamRoleProfileReferences(agentproto.BackendDeepSeek, profileID)...)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.botCapabilitySettingsState.store != nil {
		for _, record := range a.botCapabilitySettingsState.store.Entries() {
			if matchesDeepSeekProfileReference(profileID, record.Backend, record.DeepSeekProfileID) {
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
			if matchesDeepSeekProfileReference(profileID, agentproto.Backend(entry.Backend), entry.DeepSeekProfileID) {
				addSurfaceDesired(entry.SurfaceSessionID)
			}
		}
	}
	for _, surface := range a.service.Surfaces() {
		if surface == nil {
			continue
		}
		if matchesDeepSeekProfileReference(profileID, surface.Backend, surface.DeepSeekProfileID) {
			addSurfaceDesired(surface.SurfaceSessionID)
		}
		if pending := surface.PendingHeadless; pending != nil &&
			agentproto.NormalizeBackend(pending.Backend) == agentproto.BackendDeepSeek &&
			canonicalBackendProfileID(agentproto.BackendDeepSeek, pending.DeepSeekProfileID) == profileID {
			references = append(references, profileReference{Kind: "pending_headless", Name: xutil.FirstNonEmpty(pending.InstanceID, surface.SurfaceSessionID), Reason: "pending headless launch"})
		}
	}
	for _, inst := range a.service.Instances() {
		if inst == nil {
			continue
		}
		if agentproto.NormalizeBackend(inst.Backend) == agentproto.BackendDeepSeek && canonicalBackendProfileID(agentproto.BackendDeepSeek, inst.DeepSeekProfileID) == profileID {
			references = append(references, profileReference{Kind: "active_instance", Name: inst.InstanceID, Reason: "observed instance profile"})
		}
	}
	return references
}

var deepSeekProfileErrorSpec = profileServiceErrorSpec{
	NotFoundCode:  "profile_not_found",
	NotFoundMsg:   "deepseek profile not found",
	DuplicateCode: "duplicate_deepseek_profile_name",
	DuplicateMsg:  "deepseek profile name already exists",
	LimitCode:     "deepseek_profile_limit_reached",
	LimitMsg:      "deepseek profile catalog limit reached",
	ReadOnlyCode:  "deepseek_profile_read_only",
	ReadOnlyMsg:   "this deepseek profile is read-only",
	InUseCode:     "profile_in_use",
	InUseMsg:      "deepseek profile is still in use",
	DegradedCode:  "profile_catalog_degraded",
	DegradedMsg:   "deepseek profile catalog is unavailable",
	WriteFailCode: "config_write_failed",
	WriteFailMsg:  "failed to save deepseek profile config",
	DefaultCode:   "invalid_deepseek_profile",
	DefaultMsg:    "invalid deepseek profile",
}

func writeDeepSeekProfileServiceError(w http.ResponseWriter, err error) {
	writeProfileServiceError(w, deepSeekProfileErrorSpec, err)
}
