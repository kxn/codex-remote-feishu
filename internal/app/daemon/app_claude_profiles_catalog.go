package daemon

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func materializeClaudeProfileRecords(cfg config.AppConfig, systemDefaultReasoningEffort string) []state.ClaudeProfileRecord {
	return materializeClaudeProfileRecordsWithNativeAvailability(cfg, systemDefaultReasoningEffort, true, "")
}

func materializeClaudeProfileRecordsWithNativeAvailability(
	cfg config.AppConfig,
	systemDefaultReasoningEffort string,
	nativeAvailable bool,
	nativeStatusCode string,
) []state.ClaudeProfileRecord {
	profiles := config.ListClaudeProfiles(cfg)
	records := make([]state.ClaudeProfileRecord, 0, len(profiles))
	systemDefaultReasoningEffort = state.NormalizeClaudeReasoningEffort(systemDefaultReasoningEffort)
	for _, profile := range profiles {
		reasoningEffort := strings.TrimSpace(profile.ReasoningEffort)
		if reasoningEffort == "" {
			reasoningEffort = systemDefaultReasoningEffort
		}
		statusCode := ""
		available := true
		if profile.BuiltIn && !nativeAvailable {
			available = false
			statusCode = strings.TrimSpace(nativeStatusCode)
			if statusCode == "" {
				statusCode = claudeNativeUnconfiguredStatus
			}
		}
		records = append(records, state.NormalizeClaudeProfileRecord(state.ClaudeProfileRecord{
			ID:              strings.TrimSpace(profile.ID),
			Name:            strings.TrimSpace(profile.Name),
			ReasoningEffort: reasoningEffort,
			StatusCode:      statusCode,
			Available:       available,
			BuiltIn:         profile.BuiltIn,
		}))
	}
	return records
}

func (a *App) probeClaudeNativeAvailabilityLocked() (bool, string) {
	if a == nil {
		return false, ""
	}
	var baseEnv []string
	if len(a.headlessRuntime.BaseEnv) > 0 {
		baseEnv = append([]string(nil), a.headlessRuntime.BaseEnv...)
	}
	if a.probeClaudeNative != nil {
		return a.probeClaudeNative(baseEnv)
	}
	return probeClaudeNativeAvailability(baseEnv)
}

func (a *App) syncClaudeProfilesCatalogLocked(cfg config.AppConfig) {
	if a == nil || a.service == nil {
		return
	}
	nativeAvailable, nativeStatusCode := a.probeClaudeNativeAvailabilityLocked()
	var baseEnv []string
	if len(a.headlessRuntime.BaseEnv) > 0 {
		baseEnv = append([]string(nil), a.headlessRuntime.BaseEnv...)
	}
	a.service.MaterializeClaudeProfiles(materializeClaudeProfileRecordsWithNativeAvailability(
		cfg,
		claudeSystemReasoningEffortFromEnv(baseEnv),
		nativeAvailable,
		nativeStatusCode,
	))
}

func claudeSystemReasoningEffortFromEnv(env []string) string {
	effort := ""
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key != config.ClaudeEffortLevelEnv {
			continue
		}
		effort = state.NormalizeClaudeReasoningEffort(value)
	}
	return effort
}
