package daemon

import (
	"net/http"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/singleturn"
)

type visionAssistResponse struct {
	Configured       bool                        `json:"configured"`
	HasAPIKey        bool                        `json:"hasAPIKey"`
	HasInlineAPIKey  bool                        `json:"hasInlineAPIKey"`
	ProviderName     string                      `json:"providerName,omitempty"`
	ProviderProtocol string                      `json:"providerProtocol,omitempty"`
	StatusCode       string                      `json:"statusCode,omitempty"`
	Settings         config.VisionAssistSettings `json:"settings"`
}

func (a *App) handleVisionAssistGet(w http.ResponseWriter, _ *http.Request) {
	loaded, err := a.loadAdminConfig()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	writeVisionAssistResponse(w, loaded.Config)
}

func (a *App) handleVisionAssistPut(w http.ResponseWriter, r *http.Request) {
	var settings config.VisionAssistSettings
	if err := decodeJSONBody(r, &settings); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "failed to decode vision assist settings",
			Details: err.Error(),
		})
		return
	}
	settings.ProviderID = strings.TrimSpace(settings.ProviderID)
	settings.Protocol = strings.TrimSpace(settings.Protocol)
	settings.BaseURL = strings.TrimRight(strings.TrimSpace(settings.BaseURL), "/")
	settings.APIKey = strings.TrimSpace(settings.APIKey)
	settings.Model = strings.TrimSpace(settings.Model)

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
	if settings.ProviderID != "" {
		provider, ok := config.FindModelProvider(loaded.Config.ModelProviders, settings.ProviderID)
		if !ok {
			a.adminConfigMu.Unlock()
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "model_provider_not_found",
				Message: "selected model provider was not found",
				Details: settings.ProviderID,
			})
			return
		}
		if !config.ModelProviderSupportsBackend(provider.Protocol, "vision") {
			a.adminConfigMu.Unlock()
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "model_provider_protocol_incompatible",
				Message: "selected model provider protocol is not supported by vision assist",
				Details: provider.Protocol,
			})
			return
		}
		settings.Protocol = ""
		settings.BaseURL = ""
		settings.APIKey = ""
	} else {
		if settings.Protocol == "" {
			// 协议必须有值才能工作；OpenAI Chat 是最通用的默认。
			settings.Protocol = string(singleturn.ProtocolOpenAIChat)
		}
		switch singleturn.Protocol(settings.Protocol) {
		case singleturn.ProtocolOpenAIChat,
			singleturn.ProtocolOpenAIResponses,
			singleturn.ProtocolAnthropic,
			singleturn.ProtocolGemini:
		default:
			a.adminConfigMu.Unlock()
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "vision_assist_protocol_invalid",
				Message: "unsupported vision assist protocol",
				Details: settings.Protocol,
			})
			return
		}
		if settings.BaseURL == "" && settings.Protocol != string(singleturn.ProtocolGemini) {
			a.adminConfigMu.Unlock()
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "vision_assist_base_url_required",
				Message: "base url is required",
			})
			return
		}
		// 与其他 profile 一致：PUT 未提供 APIKey 时保留现有明文 key。
		if settings.APIKey == "" {
			settings.APIKey = strings.TrimSpace(loaded.Config.VisionAssist.APIKey)
		}
	}
	loaded.Config.VisionAssist = settings
	if err := config.WriteAppConfig(loaded.Path, loaded.Config); err != nil {
		a.adminConfigMu.Unlock()
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_write_failed",
			Message: "failed to save vision assist settings",
			Details: err.Error(),
		})
		return
	}
	a.adminConfigMu.Unlock()
	writeVisionAssistResponse(w, loaded.Config)
}

func visionAssistConfigured(cfg config.AppConfig) bool {
	resolved, status := config.ResolveVisionAssistSettings(cfg)
	if status != "" {
		return false
	}
	return strings.TrimSpace(resolved.Protocol) != "" &&
		strings.TrimSpace(resolved.BaseURL) != ""
}

// writeVisionAssistResponse 不回显明文 API key，只以 hasAPIKey 表示是否已配置。
func writeVisionAssistResponse(w http.ResponseWriter, cfg config.AppConfig) {
	resolved, status := config.ResolveVisionAssistSettings(cfg)
	var providerName, providerProtocol string
	if providerID := strings.TrimSpace(cfg.VisionAssist.ProviderID); providerID != "" {
		if provider, ok := config.FindModelProvider(cfg.ModelProviders, providerID); ok {
			providerName = provider.Name
			providerProtocol = provider.Protocol
		}
	}
	writeJSON(w, http.StatusOK, visionAssistResponse{
		Configured:       status == "" && strings.TrimSpace(resolved.Protocol) != "" && strings.TrimSpace(resolved.BaseURL) != "",
		HasAPIKey:        strings.TrimSpace(resolved.APIKey) != "",
		HasInlineAPIKey:  strings.TrimSpace(cfg.VisionAssist.APIKey) != "",
		ProviderName:     providerName,
		ProviderProtocol: providerProtocol,
		StatusCode:       status,
		Settings: config.VisionAssistSettings{
			ProviderID: strings.TrimSpace(cfg.VisionAssist.ProviderID),
			Protocol:   resolved.Protocol,
			BaseURL:    resolved.BaseURL,
			Model:      resolved.Model,
		},
	})
}
