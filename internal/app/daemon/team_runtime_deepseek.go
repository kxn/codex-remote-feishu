package daemon

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func prepareDeepSeekTeamLaunchEnv(app *App, baseEnv []string, req team.CarrierLaunchRequest) ([]string, error) {
	env := append([]string{}, baseEnv...)
	profileID := state.NormalizeBackendProfileID(agentproto.BackendDeepSeek, req.ModelProfile)
	env = config.UpsertEnvValue(env, config.DeepSeekRuntimeProfileIDEnv, profileID)
	env = config.UpsertEnvValue(env, config.DeepSeekRuntimeAccessModeEnv, agentproto.AccessModeFullAccess)
	env = config.UpsertEnvValue(env, config.DeepSeekTeamModeEnv, "1")

	teamMode := true
	spec := wrapper.DeepSeekLaunchSpec{
		TeamMode:           &teamMode,
		AppendSystemPrompt: strings.TrimSpace(req.StandingPrompt),
	}

	if app != nil {
		loaded, err := app.loadAdminConfig()
		if err != nil {
			if !state.IsDefaultBackendProfileID(agentproto.BackendDeepSeek, req.ModelProfile) {
				return nil, fmt.Errorf("prepare deepseek team profile %q: %w", profileID, err)
			}
		} else {
			if homeDir := strings.TrimSpace(loaded.Config.DeepSeek.HomeDir); homeDir != "" {
				env = config.UpsertEnvValue(env, config.DeepSeekConfiguredHomeDirEnv, homeDir)
			}
			profile, status, ok := config.ResolveDeepSeekProfileWithStatus(loaded.Config, profileID)
			if !ok {
				if !state.IsDefaultBackendProfileID(agentproto.BackendDeepSeek, req.ModelProfile) {
					return nil, fmt.Errorf("prepare deepseek team profile %q: profile not found", profileID)
				}
			} else if status != "" {
				return nil, fmt.Errorf("prepare deepseek team profile %q unavailable: %s", profileID, status)
			} else if !profile.BuiltIn {
				profCopy := profile.DeepSeekProfileConfig
				spec.Profile = &profCopy
			}
		}
	}

	rawSpec, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("marshal deepseek team launch spec: %w", err)
	}
	env = config.UpsertEnvValue(env, config.DeepSeekLaunchJSONEnv, string(rawSpec))
	return env, nil
}
