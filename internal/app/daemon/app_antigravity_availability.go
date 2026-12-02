package daemon

import (
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

var errAntigravityProfileNotFound = errors.New("antigravity profile not found")

func resolveAntigravityAvailability(baseEnv []string, configuredBinaryPath string) state.AntigravityAvailability {
	resolved, err := resolveAntigravityForRequirements(baseEnv, strings.TrimSpace(configuredBinaryPath))
	avail := state.AntigravityAvailability{
		Checked:        true,
		BinaryResolved: err == nil && strings.TrimSpace(resolved.Path) != "",
		BinaryPath:     strings.TrimSpace(resolved.Path),
	}
	if err != nil {
		avail.ErrorMessage = err.Error()
	}
	return avail
}

func buildAntigravityProfileSummaries(cfg config.AppConfig, avail state.AntigravityAvailability) []state.AntigravityProfileSummary {
	profiles := config.ListAntigravityProfiles(cfg)
	out := make([]state.AntigravityProfileSummary, 0, len(profiles))
	statusCode := ""
	available := true
	if avail.Checked && !avail.BinaryResolved {
		statusCode = "antigravity_binary_not_found"
		available = false
	}
	for _, profile := range profiles {
		out = append(out, state.AntigravityProfileSummary{
			ID:              profile.ID,
			Name:            profile.Name,
			Model:           profile.Model,
			ReasoningEffort: profile.ReasoningEffort,
			Instruction:     profile.Instruction,
			BuiltIn:         profile.BuiltIn,
			Editable:        !profile.BuiltIn,
			Deletable:       !profile.BuiltIn,
			StatusCode:      statusCode,
			Available:       available,
		})
	}
	return out
}

func (a *App) syncAntigravityAvailabilityLocked(cfg config.AppConfig) {
	if a == nil || a.service == nil {
		return
	}
	avail := resolveAntigravityAvailability(a.effectiveHeadlessBaseEnvLocked(), cfg.Antigravity.BinaryPath)
	a.service.SetAntigravityAvailability(avail)
	a.service.MaterializeAntigravityProfiles(buildAntigravityProfileSummaries(cfg, avail))
}

func (a *App) syncAntigravityProfilesLocked(cfg config.AppConfig) {
	if a == nil || a.service == nil {
		return
	}
	avail := resolveAntigravityAvailability(a.effectiveHeadlessBaseEnvLocked(), cfg.Antigravity.BinaryPath)
	a.service.SetAntigravityAvailability(avail)
	a.service.MaterializeAntigravityProfiles(buildAntigravityProfileSummaries(cfg, avail))
}

func (a *App) syncAntigravityProfilesFromConfig() {
	if a == nil {
		return
	}
	loaded, err := a.loadAdminConfig()
	if err != nil {
		log.Printf("load antigravity profiles catalog failed: err=%v", err)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncAntigravityProfilesLocked(loaded.Config)
}

func (a *App) applyAntigravityHeadlessLaunchEnvLocked(baseEnv []string, stateDir string, command control.DaemonCommand) ([]string, error) {
	env := envutil.Remove(
		append([]string{}, baseEnv...),
		config.AntigravityModelEnv,
		config.AntigravityEffortEnv,
		config.AntigravityRuleDirEnv,
	)
	profileID := state.NormalizeAntigravityProfileID(command.AntigravityProfileID)
	env = config.UpsertEnvValue(env, config.AntigravityRuntimeProfileIDEnv, profileID)
	if accessMode := state.NormalizeAntigravityRuntimeAccessMode(command.AntigravityRuntimeAccessMode); accessMode != "" {
		env = config.UpsertEnvValue(env, config.AntigravityRuntimeAccessModeEnv, accessMode)
	}
	promptMode := a.effectiveAntigravityPromptInjectionModeLocked(env)
	env = config.UpsertEnvValue(env, config.AntigravityPromptInjectionModeEnv, promptMode)

	var resolvedProfile config.AntigravityProfile
	hasProfile := false
	if a != nil {
		if loaded, err := a.loadAdminConfig(); err == nil {
			profile, ok := config.ResolveAntigravityProfile(loaded.Config, profileID)
			if !ok && !config.IsBuiltInAntigravityProfileID(profileID) {
				return nil, fmt.Errorf("%w: %s", errAntigravityProfileNotFound, profileID)
			}
			if ok {
				resolvedProfile = profile
				hasProfile = true
			}
		} else if !config.IsBuiltInAntigravityProfileID(profileID) && agentproto.NormalizeBackend(command.Backend) == agentproto.BackendAntigravity {
			return nil, fmt.Errorf("load config for antigravity profile %s: %w", profileID, err)
		}
	}

	if hasProfile {
		if model := strings.TrimSpace(resolvedProfile.Model); model != "" {
			env = config.UpsertEnvValue(env, config.AntigravityModelEnv, model)
		}
		if effort := state.NormalizeAntigravityReasoningEffort(resolvedProfile.ReasoningEffort); effort != "" {
			env = config.UpsertEnvValue(env, config.AntigravityEffortEnv, effort)
		}
	}

	instruction := strings.TrimSpace(resolvedProfile.Instruction)
	if promptMode != config.AntigravityPromptInjectionAppend {
		env = envutil.Remove(env, config.AntigravityAppendSystemPromptEnv)
		if instruction != "" {
			ruleDir := filepath.Join(strings.TrimSpace(stateDir), "antigravity-profile-rules", sanitizeAntigravityRuleSegment(command.InstanceID, "default"))
			preparedDir, err := syncAntigravityTeamRuleFile(ruleDir, instruction)
			if err != nil {
				return nil, fmt.Errorf("prepare antigravity profile rule file: %w", err)
			}
			if preparedDir != "" {
				env = config.UpsertEnvValue(env, config.AntigravityRuleDirEnv, preparedDir)
			}
		}
	} else {
		env = envutil.Remove(env, config.AntigravityRuleDirEnv)
		if instruction != "" {
			env = mergeTeamAppendSystemPrompt(env, config.AntigravityAppendSystemPromptEnv, instruction)
		}
	}
	return env, nil
}
