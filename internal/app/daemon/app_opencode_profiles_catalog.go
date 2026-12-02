package daemon

import (
	"log"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func materializeOpenCodeProfileSummariesWithNativeAvailability(
	cfg config.AppConfig,
	nativeAvailable bool,
	nativeStatusCode string,
) []state.OpenCodeProfileSummary {
	profiles := config.ListOpenCodeProfiles(cfg)
	records := make([]state.OpenCodeProfileSummary, 0, len(profiles))
	for _, profile := range profiles {
		expanded := profile.OpenCodeAPIProfileSecretConfig
		var provider *config.ModelProviderConfig
		status := ""
		available := true
		if profile.BuiltIn {
			if !nativeAvailable {
				available = false
				status = strings.TrimSpace(nativeStatusCode)
				if status == "" {
					status = openCodeNativeUnconfiguredStatus
				}
			}
		} else {
			expanded, provider, status = config.ExpandOpenCodeProfile(cfg, profile.OpenCodeAPIProfileSecretConfig)
			if expanded.SourceKind == config.OpenCodeSourceKindNative && status == "" && !nativeAvailable {
				available = false
				status = strings.TrimSpace(nativeStatusCode)
				if status == "" {
					status = openCodeNativeUnconfiguredStatus
				}
			} else {
				available = status == ""
			}
		}
		var providerName, providerProtocol string
		if provider != nil {
			providerName = provider.Name
			providerProtocol = provider.Protocol
		}
		records = append(records, state.OpenCodeProfileSummary{
			ID:               strings.TrimSpace(expanded.ID),
			Revision:         expanded.Revision,
			ETag:             state.OpenCodeProfileDefinitionETag(expanded.ID, expanded.Revision),
			Name:             strings.TrimSpace(expanded.Name),
			SourceKind:       strings.TrimSpace(expanded.SourceKind),
			ProviderID:       strings.TrimSpace(expanded.ProviderID),
			ProviderName:     providerName,
			ProviderProtocol: providerProtocol,
			ProviderType:     strings.TrimSpace(expanded.ProviderType),
			BaseURL:          strings.TrimSpace(expanded.BaseURL),
			Model:            strings.TrimSpace(expanded.Model),
			StatusCode:       strings.TrimSpace(status),
			Available:        available,
			BuiltIn:          profile.BuiltIn,
			Editable:         !profile.BuiltIn,
			Deletable:        !profile.BuiltIn,
			HasAPIKey:        strings.TrimSpace(expanded.APIKey) != "",
		})
	}
	return records
}

func (a *App) probeOpenCodeNativeAvailabilityLocked() (bool, string) {
	if a == nil {
		return false, ""
	}
	var baseEnv []string
	if len(a.headlessRuntime.BaseEnv) > 0 {
		baseEnv = append([]string(nil), a.headlessRuntime.BaseEnv...)
	}
	if a.probeOpenCodeNative != nil {
		return a.probeOpenCodeNative(baseEnv)
	}
	return probeOpenCodeNativeAvailability(baseEnv)
}

func (a *App) syncOpenCodeProfilesCatalogLocked(cfg config.AppConfig) {
	if a == nil || a.service == nil {
		return
	}
	nativeAvailable, nativeStatusCode := a.probeOpenCodeNativeAvailabilityLocked()
	a.service.MaterializeOpenCodeProfiles(materializeOpenCodeProfileSummariesWithNativeAvailability(cfg, nativeAvailable, nativeStatusCode))
}

func (a *App) syncOpenCodeProfilesCatalogFromConfig() {
	if a == nil {
		return
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		log.Printf("load opencode profiles catalog failed: err=%v", err)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncOpenCodeProfilesCatalogLocked(loaded.Config)
}
