package daemon

import (
	"log"
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (a *App) syncCodexNativeDefaultsLocked() {
	if a == nil || a.service == nil {
		return
	}
	env := a.headlessRuntime.BaseEnv
	if len(env) == 0 {
		env = os.Environ()
	}
	defaults := config.ResolveCodexNativeDefaults(env)
	a.service.SetCodexNativeDefaults(defaults.Model, defaults.ReasoningEffort)
}

func (a *App) syncCodexProfilesCatalogLocked(cfg config.AppConfig) {
	if a == nil || a.service == nil {
		return
	}
	a.syncCodexNativeDefaultsLocked()
	a.service.MaterializeCodexProfiles(a.materializeCodexProfileSummariesLocked(cfg))
}

func (a *App) syncCodexProfilesCatalogFromConfig() {
	if a == nil {
		return
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		log.Printf("load codex profiles catalog failed: err=%v", err)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncCodexProfilesCatalogLocked(loaded.Config)
}

func (a *App) probeCodexNativeAvailabilityLocked() (bool, string) {
	if a == nil {
		return false, ""
	}
	evidence, _, reservedEnvKeys, _ := a.effectiveCodexNativeConnectionLocked()
	oauth, oauthPresent := a.codexOAuthProfileState.current()
	var baseEnv []string
	if len(a.headlessRuntime.BaseEnv) > 0 {
		baseEnv = append([]string(nil), a.headlessRuntime.BaseEnv...)
	}
	if a.probeCodexNative != nil {
		return a.probeCodexNative(baseEnv, evidence, reservedEnvKeys, oauth, oauthPresent)
	}
	return probeCodexNativeAvailability(baseEnv, evidence, reservedEnvKeys, oauth, oauthPresent)
}

func (a *App) materializeCodexProfileSummariesLocked(cfg config.AppConfig) []state.CodexProfileSummary {
	nativeAvailable, nativeStatusCode := a.probeCodexNativeAvailabilityLocked()
	profiles := []state.CodexProfileSummary{{
		ID:              state.NativeCodexProfileID,
		Kind:            state.CodexProfileKindNative,
		Name:            "本机默认",
		BuiltIn:         true,
		StatusCode:      strings.TrimSpace(nativeStatusCode),
		Available:       nativeAvailable,
		ContextEditable: true,
	}}
	oauth, oauthOK := a.codexOAuthProfileState.current()
	if oauthOK {
		profiles = append(profiles, codexOAuthProfileSummary(oauth, state.ProfileContextPreference{}))
	}
	for _, record := range config.NormalizeCodexAPIProfileRecords(cfg.Codex.Profiles) {
		current, ok := config.CurrentCodexAPIProfile(record)
		if !ok {
			continue
		}
		profiles = append(profiles, codexAPIProfileSummaryWithRuntime(cfg, current, state.ProfileContextPreference{}, nativeAvailable, nativeStatusCode, oauth, oauthOK))
	}
	return profiles
}

func codexOAuthProfileSummary(oauth state.CodexOAuthProfileState, preference state.ProfileContextPreference) state.CodexProfileSummary {
	return state.CodexProfileSummary{
		ID:                state.OAuthCodexProfileID,
		Revision:          oauth.Revision,
		Kind:              state.CodexProfileKindOAuth,
		Name:              "ChatGPT 登录",
		BuiltIn:           true,
		StatusCode:        strings.TrimSpace(xutil.FirstNonEmpty(oauth.AvailabilityCode, oauth.LastProbeErrorCode, oauth.Status)),
		Available:         strings.TrimSpace(oauth.Status) == "detected" && strings.TrimSpace(oauth.AvailabilityCode) == "",
		ContextEditable:   true,
		ContextPreference: preference,
	}
}
