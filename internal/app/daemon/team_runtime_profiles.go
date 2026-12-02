package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func teamProfileFingerprint(app *App, backend agentproto.Backend, modelProfile string) string {
	if app == nil {
		return ""
	}
	loaded, err := app.loadAdminConfig()
	if err != nil {
		return ""
	}
	cfg := loaded.Config
	backend = agentproto.NormalizeBackend(backend)
	h := sha256.New()
	writePart := func(parts ...any) {
		for _, p := range parts {
			_, _ = fmt.Fprintf(h, "%v\x00", p)
		}
	}
	writeProvider := func(providerID string) {
		providerID = strings.TrimSpace(providerID)
		writePart("provider_id", providerID)
		if providerID == "" {
			return
		}
		if mp, ok := config.FindModelProvider(cfg.ModelProviders, providerID); ok {
			writePart("mp", mp.ID, mp.Revision, mp.CredentialGeneration, mp.ConnectionGeneration, mp.Protocol, mp.BaseURL, mp.APIKey, mp.ExtraModels)
		} else {
			writePart("mp_missing")
		}
	}

	prefStore, prefErr := app.profileContextPreferenceStore()

	writePart("backend", backend, "raw_profile", strings.TrimSpace(modelProfile))
	switch backend {
	case agentproto.BackendCodex:
		profileID := state.NormalizeBackendProfileID(backend, modelProfile)
		writePart("codex_id", profileID)
		if prefErr == nil && prefStore != nil {
			if pref, ok := prefStore.CodexCurrent(profileID); ok {
				writePart("codex_pref", pref.Revision, pref.Mode)
			}
		}
		if oauth, hasOAuth := app.currentCodexOAuthProfile(); hasOAuth {
			isOAuth := profileID == config.CodexOAuthProfileID
			if !isOAuth {
				if idx := config.IndexOfCodexAPIProfile(cfg.Codex.Profiles, profileID); idx >= 0 {
					if cur, ok := config.CurrentCodexAPIProfile(cfg.Codex.Profiles[idx]); ok && cur.Kind == state.CodexProfileKindOAuth {
						isOAuth = true
					}
				}
			}
			if isOAuth {
				writePart("codex_oauth", oauth.Revision, oauth.AuthGeneration, oauth.Status, oauth.AccountHint, oauth.PlanType, oauth.AvailabilityCode, oauth.CapabilitySet)
			}
		}
		if idx := config.IndexOfCodexAPIProfile(cfg.Codex.Profiles, profileID); idx >= 0 {
			if cur, ok := config.CurrentCodexAPIProfile(cfg.Codex.Profiles[idx]); ok {
				writePart("codex_rev", cur.Revision, cur.CredentialGeneration, cur.ConnectionGeneration, cur.Kind, cur.BaseURL, cur.APIKey, cur.Model, cur.ReviewModel, cur.SubagentModel, cur.Instruction, cur.ReasoningEffort, cur.ContextWindow, cur.MaxOutputTokens)
				writeProvider(cur.ProviderID)
			}
		}
	case agentproto.BackendClaude:
		profileID := state.NormalizeBackendProfileID(backend, modelProfile)
		writePart("claude_id", profileID)
		if prefErr == nil && prefStore != nil {
			if pref, ok := prefStore.ClaudeCurrent(profileID); ok {
				writePart("claude_pref", pref.Revision, pref.Mode)
			}
		}
		if profile, ok := config.ResolveClaudeProfile(cfg, profileID); ok {
			writePart("claude", profile.AuthMode, profile.BaseURL, profile.AuthToken, profile.Model, profile.SmallModel, profile.SubagentModel, profile.Instruction, profile.ReasoningEffort, profile.ContextWindow, profile.MaxOutputTokens)
			writeProvider(profile.ProviderID)
		}
	case agentproto.BackendOpenCode:
		profileID := state.NormalizeBackendProfileID(backend, modelProfile)
		writePart("oc_id", profileID)
		if idx := config.IndexOfOpenCodeAPIProfile(cfg.OpenCode.Profiles, profileID); idx >= 0 {
			if cur, ok := config.CurrentOpenCodeAPIProfile(cfg.OpenCode.Profiles[idx]); ok {
				writePart("oc_rev", cur.Revision, cur.CredentialGeneration, cur.ConnectionGeneration, cur.SourceKind, cur.ProviderType, cur.BaseURL, cur.APIKey, cur.Model, cur.SmallModel, cur.ReviewModel, cur.SubagentModel, cur.Instruction, cur.ReasoningEffort, cur.ProjectConfigMode, cur.DataIsolationMode, cur.PermissionMode, cur.ContextWindow, cur.MaxOutputTokens)
				writeProvider(cur.ProviderID)
			}
		}
	case agentproto.BackendAntigravity:
		if profile, ok := resolveAntigravityTeamProfile(cfg, modelProfile); ok {
			writePart("agy_profile", profile.ID, profile.Model, profile.ReasoningEffort, profile.Instruction)
		} else {
			writePart("agy_legacy_model", strings.TrimSpace(modelProfile))
		}
	case agentproto.BackendDeepSeek:
		profileID := state.NormalizeBackendProfileID(backend, modelProfile)
		writePart("ds_id", profileID)
		if profile, ok := config.ResolveDeepSeekProfile(cfg, profileID); ok {
			writePart("ds", profile.SourceKind, profile.ProviderType, profile.BaseURL, profile.APIKey, profile.Model, profile.ExtraModels, profile.ThinkingFormat, profile.Instruction, profile.ReasoningEffort, profile.ContextWindow, profile.MaxOutputTokens)
			writeProvider(profile.ProviderID)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func resolveAntigravityTeamProfile(cfg config.AppConfig, modelProfile string) (config.AntigravityProfile, bool) {
	trimmed := strings.TrimSpace(modelProfile)
	if trimmed == "" || strings.EqualFold(trimmed, config.AntigravityDefaultProfileID) {
		return config.BuiltInAntigravityProfile(), true
	}
	return config.ResolveAntigravityProfile(cfg, trimmed)
}

func prepareAntigravityTeamLaunch(app *App, baseEnv []string, stateDir string, req team.CarrierLaunchRequest) ([]string, string, error) {
	env := envutil.Remove(
		append([]string(nil), baseEnv...),
		config.AntigravityModelEnv,
		config.AntigravityEffortEnv,
	)
	promptMode := app.effectiveAntigravityPromptInjectionMode(env)
	env = config.UpsertEnvValue(env, config.AntigravityRuntimeAccessModeEnv, agentproto.AccessModeFullAccess)
	env = config.UpsertEnvValue(env, config.AntigravityPromptInjectionModeEnv, promptMode)

	standingPrompt := req.StandingPrompt
	var profileModel, profileEffort string

	trimmedProfile := strings.TrimSpace(req.ModelProfile)
	var (
		resolvedProfile config.AntigravityProfile
		foundProfile    bool
	)
	if app != nil {
		if loaded, err := app.loadAdminConfig(); err == nil {
			resolvedProfile, foundProfile = resolveAntigravityTeamProfile(loaded.Config, trimmedProfile)
		} else if trimmedProfile == "" || strings.EqualFold(trimmedProfile, config.AntigravityDefaultProfileID) {
			resolvedProfile = config.BuiltInAntigravityProfile()
			foundProfile = true
		}
	} else if trimmedProfile == "" || strings.EqualFold(trimmedProfile, config.AntigravityDefaultProfileID) {
		resolvedProfile = config.BuiltInAntigravityProfile()
		foundProfile = true
	}

	if foundProfile {
		env = config.UpsertEnvValue(env, config.AntigravityRuntimeProfileIDEnv, resolvedProfile.ID)
		profileModel = strings.TrimSpace(resolvedProfile.Model)
		profileEffort = state.NormalizeAntigravityReasoningEffort(resolvedProfile.ReasoningEffort)
		if instr := strings.TrimSpace(resolvedProfile.Instruction); instr != "" {
			if strings.TrimSpace(standingPrompt) != "" {
				standingPrompt = instr + "\n\n" + standingPrompt
			} else {
				standingPrompt = instr
			}
		}
	} else if strings.HasPrefix(trimmedProfile, "agp_") {
		return nil, promptMode, fmt.Errorf("prepare antigravity team profile %q: %w", trimmedProfile, errAntigravityProfileNotFound)
	} else if trimmedProfile != "" && !strings.EqualFold(trimmedProfile, config.AntigravityDefaultProfileID) {
		// Backward-compatible fallback for legacy teams storing raw Antigravity model IDs (Pitfall #6).
		profileModel = trimmedProfile
	}

	if promptMode == config.AntigravityPromptInjectionAppend {
		env = envutil.Remove(env, config.AntigravityRuleDirEnv)
		env = mergeTeamAppendSystemPrompt(env, config.AntigravityAppendSystemPromptEnv, standingPrompt)
	} else {
		env = envutil.Remove(env, config.AntigravityAppendSystemPromptEnv)
		ruleDir, err := syncAntigravityTeamRuleFile(antigravityTeamRuleDir(stateDir, req), standingPrompt)
		if err != nil {
			return nil, promptMode, fmt.Errorf("prepare antigravity team rule file: %w", err)
		}
		if ruleDir != "" {
			env = config.UpsertEnvValue(env, config.AntigravityRuleDirEnv, ruleDir)
		} else {
			env = envutil.Remove(env, config.AntigravityRuleDirEnv)
		}
	}

	if profileModel != "" {
		env = config.UpsertEnvValue(env, config.AntigravityModelEnv, profileModel)
	}
	if profileEffort != "" {
		env = config.UpsertEnvValue(env, config.AntigravityEffortEnv, profileEffort)
	}
	return env, promptMode, nil
}
