package daemon

import (
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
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
	prevBinary := strings.TrimSpace(loaded.Config.Antigravity.BinaryPath)
	prevStateDB := strings.TrimSpace(loaded.Config.Antigravity.StateDBPath)
	updated := loaded.Config.Antigravity
	if nextMode != nil {
		updated.PromptInjectionMode = *nextMode
	}
	if req.BinaryPath != nil {
		updated.BinaryPath = strings.TrimSpace(*req.BinaryPath)
	}
	if req.StateDBPath != nil {
		updated.StateDBPath = strings.TrimSpace(*req.StateDBPath)
	}
	loaded.Config.Antigravity = updated
	if err := config.WriteAppConfig(loaded.Path, loaded.Config); err != nil {
		a.adminConfigMu.Unlock()
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_write_failed",
			Message: "failed to save antigravity settings",
			Details: err.Error(),
		})
		return
	}
	a.adminConfigMu.Unlock()

	if strings.TrimSpace(updated.BinaryPath) != prevBinary {
		a.admin.antigravityModelsMu.Lock()
		a.admin.antigravityModelsCache = nil
		a.admin.antigravityModelsMu.Unlock()
	}
	if strings.TrimSpace(updated.StateDBPath) != prevStateDB {
		a.refreshAntigravityPersistedCatalog(updated.StateDBPath, log.Printf)
	}
	a.mu.Lock()
	a.syncAntigravityAvailabilityLocked(loaded.Config)
	a.mu.Unlock()

	writeJSON(w, http.StatusOK, a.buildAntigravitySettingsResponse(updated))
}

func (a *App) buildAntigravitySettingsResponse(settings config.AntigravitySettings) antigravitySettingsResponse {
	stored := config.AntigravitySettings{
		BinaryPath:          strings.TrimSpace(settings.BinaryPath),
		StateDBPath:         strings.TrimSpace(settings.StateDBPath),
		PromptInjectionMode: config.NormalizeAntigravityPromptInjectionMode(settings.PromptInjectionMode),
	}
	if stored.PromptInjectionMode == "" {
		stored.PromptInjectionMode = config.AntigravityPromptInjectionRuleFile
	}

	a.mu.Lock()
	baseEnv := append([]string(nil), a.headlessRuntime.BaseEnv...)
	a.mu.Unlock()
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}

	envOverride := config.EnvAntigravityPromptInjectionMode(baseEnv)
	effective := config.EffectiveAntigravityPromptInjectionMode(baseEnv, stored.PromptInjectionMode)
	resolvedBinary, resolveErr := resolveAntigravityBinaryForRuntimeRequirements(baseEnv, stored.BinaryPath)
	resp := antigravitySettingsResponse{
		Settings:                       stored,
		EffectivePromptInjectionMode:   effective,
		EnvOverridePromptInjectionMode: envOverride,
		ResolvedBinary:                 strings.TrimSpace(resolvedBinary),
		BinaryAvailable:                resolveErr == nil && strings.TrimSpace(resolvedBinary) != "",
	}
	if resolveErr != nil {
		resp.BinaryError = resolveErr.Error()
	}
	return resp
}
