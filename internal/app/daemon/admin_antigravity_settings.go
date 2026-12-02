package daemon

import (
	"log"
	"net/http"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type antigravitySettingsResponse struct {
	Settings                       config.AntigravitySettings `json:"settings"`
	EffectivePromptInjectionMode   string                     `json:"effectivePromptInjectionMode"`
	EnvOverridePromptInjectionMode string                     `json:"envOverridePromptInjectionMode,omitempty"`
	ResolvedBinary                 string                     `json:"resolvedBinary,omitempty"`
	BinaryAvailable                bool                       `json:"binaryAvailable"`
	BinaryError                    string                     `json:"binaryError,omitempty"`
}

type antigravitySettingsUpdateRequest struct {
	PromptInjectionMode *string `json:"promptInjectionMode"`
	BinaryPath          *string `json:"binaryPath"`
	StateDBPath         *string `json:"stateDbPath"`
}

func (a *App) handleAntigravitySettingsGet(w http.ResponseWriter, _ *http.Request) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, a.buildAntigravitySettingsResponse(loaded.Config.Antigravity))
}

func (a *App) handleAntigravitySettingsPut(w http.ResponseWriter, r *http.Request) {
	var req antigravitySettingsUpdateRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "failed to decode antigravity settings",
			Details: err.Error(),
		})
		return
	}

	var nextMode *string
	if req.PromptInjectionMode != nil {
		raw := strings.TrimSpace(*req.PromptInjectionMode)
		if raw == "" {
			empty := ""
			nextMode = &empty
		} else {
			normalized := config.NormalizeAntigravityPromptInjectionMode(raw)
			if normalized == "" {
				writeAPIError(w, http.StatusBadRequest, apiError{
					Code:    "antigravity_prompt_injection_mode_invalid",
					Message: "unsupported antigravity prompt injection mode",
					Details: raw,
				})
				return
			}
			nextMode = &normalized
		}
	}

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
	prevBinary := strings.TrimSpace(loaded.Config.Antigravity.BinaryPath)
	prevStateDB := strings.TrimSpace(loaded.Config.Antigravity.StateDBPath)
	updated := loaded.Config.Antigravity
	if nextMode != nil {
		updated.PromptInjectionMode = *nextMode
	}
	baseEnv := a.effectiveHeadlessBaseEnv()
	if req.BinaryPath != nil {
		nextBinaryPath := sanitizeConfiguredBinaryPathInput(*req.BinaryPath)
		if apiErr := a.validateConfiguredBackendBinaryInput(agentproto.BackendAntigravity, baseEnv, nextBinaryPath); apiErr != nil {
			writeAPIError(w, http.StatusBadRequest, *apiErr)
			return
		}
		updated.BinaryPath = nextBinaryPath
	}
	if req.StateDBPath != nil {
		updated.StateDBPath = strings.TrimSpace(*req.StateDBPath)
	}
	loaded.Config.Antigravity = updated
	if err := config.WriteAppConfig(loaded.Path, loaded.Config); err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_write_failed",
			Message: "failed to save antigravity settings",
			Details: err.Error(),
		})
		return
	}

	if strings.TrimSpace(updated.BinaryPath) != prevBinary {
		a.admin.antigravityModelsMu.Lock()
		a.admin.antigravityModelsCache = nil
		a.admin.antigravityModelsMu.Unlock()
	}
	if strings.TrimSpace(updated.StateDBPath) != prevStateDB {
		a.refreshAntigravityPersistedCatalog(updated.StateDBPath, log.Printf)
	}
	avail := resolveAntigravityAvailability(baseEnv, updated.BinaryPath)
	a.mu.Lock()
	if a.service != nil {
		a.service.SetAntigravityAvailability(avail)
		a.service.MaterializeAntigravityProfiles(buildAntigravityProfileSummaries(loaded.Config, avail))
	}
	a.mu.Unlock()

	writeJSON(w, http.StatusOK, buildAntigravitySettingsResponseWithAvailability(updated, baseEnv, avail))
}

func (a *App) buildAntigravitySettingsResponse(settings config.AntigravitySettings) antigravitySettingsResponse {
	baseEnv := a.effectiveHeadlessBaseEnv()
	avail := resolveAntigravityAvailability(baseEnv, settings.BinaryPath)
	return buildAntigravitySettingsResponseWithAvailability(settings, baseEnv, avail)
}

func buildAntigravitySettingsResponseWithAvailability(settings config.AntigravitySettings, baseEnv []string, avail state.AntigravityAvailability) antigravitySettingsResponse {
	stored := config.AntigravitySettings{
		BinaryPath:          strings.TrimSpace(settings.BinaryPath),
		StateDBPath:         strings.TrimSpace(settings.StateDBPath),
		PromptInjectionMode: config.NormalizeAntigravityPromptInjectionMode(settings.PromptInjectionMode),
	}
	if stored.PromptInjectionMode == "" {
		stored.PromptInjectionMode = config.AntigravityPromptInjectionRuleFile
	}

	envOverride := config.EnvAntigravityPromptInjectionMode(baseEnv)
	effective := config.EffectiveAntigravityPromptInjectionMode(baseEnv, stored.PromptInjectionMode)
	resp := antigravitySettingsResponse{
		Settings:                       stored,
		EffectivePromptInjectionMode:   effective,
		EnvOverridePromptInjectionMode: envOverride,
		ResolvedBinary:                 strings.TrimSpace(avail.BinaryPath),
		BinaryAvailable:                avail.BinaryResolved,
		BinaryError:                    strings.TrimSpace(avail.ErrorMessage),
	}
	return resp
}
