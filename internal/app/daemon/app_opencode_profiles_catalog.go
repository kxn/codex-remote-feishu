package daemon

import (
	"log"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func materializeOpenCodeProfileSummaries(cfg config.AppConfig) []state.OpenCodeProfileSummary {
	return materializeOpenCodeProfileSummariesWithNativeAvailability(cfg, true, "")
}

func materializeOpenCodeProfileSummariesWithNativeAvailability(
	cfg config.AppConfig,
	nativeAvailable bool,
	nativeStatusCode string,
) []state.OpenCodeProfileSummary {
	profiles := config.ListOpenCodeProfiles(cfg)
	records := make([]state.OpenCodeProfileSummary, 0, len(profiles))
	for _, profile := range profiles {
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
			status = config.OpenCodeAPIProfileStatus(profile.OpenCodeAPIProfileSecretConfig)
			available = status == ""
		}
		records = append(records, state.OpenCodeProfileSummary{
			ID:           strings.TrimSpace(profile.ID),
			Revision:     profile.Revision,
			ETag:         state.OpenCodeProfileDefinitionETag(profile.ID, profile.Revision),
			Name:         strings.TrimSpace(profile.Name),
			ProviderType: strings.TrimSpace(profile.ProviderType),
			BaseURL:      strings.TrimSpace(profile.BaseURL),
			Model:        strings.TrimSpace(profile.Model),
			StatusCode:   strings.TrimSpace(status),
			Available:    available,
			BuiltIn:      profile.BuiltIn,
			Editable:     !profile.BuiltIn,
			Deletable:    !profile.BuiltIn,
			HasAPIKey:    strings.TrimSpace(profile.APIKey) != "",
		})
	}
	return records
}

func (a *App) probeOpenCodeNativeAvailabilityLocked() (bool, string) {
	if a != nil && a.probeOpenCodeNative != nil {
		return a.probeOpenCodeNative(a.headlessRuntime.BaseEnv)
	}
	return probeOpenCodeNativeAvailability(a.headlessRuntime.BaseEnv)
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
