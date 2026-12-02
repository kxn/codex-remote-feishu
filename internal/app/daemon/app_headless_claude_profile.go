package daemon

import (
	"errors"
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

var errClaudeProfileNotFound = errors.New("claude profile not found")

type claudeProfileNotFoundError struct {
	profileID string
}

func (e claudeProfileNotFoundError) Error() string {
	return fmt.Sprintf("claude profile %q not found", strings.TrimSpace(e.profileID))
}

func (e claudeProfileNotFoundError) Is(target error) bool {
	return target == errClaudeProfileNotFound
}

func (a *App) applyClaudeHeadlessProfileEnv(baseEnv []string, backend agentproto.Backend, profileID string) ([]string, config.ClaudeRuntimeSettings, error) {
	env := append([]string{}, baseEnv...)
	if agentproto.NormalizeBackend(backend) != agentproto.BackendClaude {
		return env, config.ClaudeRuntimeSettings{}, nil
	}

	loaded, err := a.loadAdminConfig()
	if err != nil {
		return nil, config.ClaudeRuntimeSettings{}, err
	}
	profile, status, ok := config.ResolveClaudeProfileWithStatus(loaded.Config, profileID)
	if !ok {
		return nil, config.ClaudeRuntimeSettings{}, claudeProfileNotFoundError{profileID: profileID}
	}
	if status != "" {
		return nil, config.ClaudeRuntimeSettings{}, fmt.Errorf("claude profile %q unavailable: %s", profile.ID, status)
	}
	preferenceStore, err := a.profileContextPreferenceStore()
	if err != nil {
		return nil, config.ClaudeRuntimeSettings{}, err
	}
	preference, ok := preferenceStore.ClaudeCurrent(profile.ID)
	if !ok {
		return nil, config.ClaudeRuntimeSettings{}, fmt.Errorf("claude profile %q context preference not found", profile.ID)
	}
	if preference.Mode == state.ClaudeContextModeExtended || (!profile.BuiltIn && profile.ContextWindow >= 1000000) {
		model, _ := config.SplitClaudeExtendedContextSuffix(profile.Model)
		if profile.BuiltIn || (profile.AuthMode == config.ClaudeAuthModeInherit && model == "") {
			model = "sonnet"
		}
		if model != "" {
			profile.Model = model + "[1m]"
		}
	}
	env, err = config.ApplyClaudeProfileLaunchEnv(env, profile)
	if err != nil {
		return nil, config.ClaudeRuntimeSettings{}, err
	}
	return env, config.ClaudeProfileRuntimeSettings(profile), nil
}
