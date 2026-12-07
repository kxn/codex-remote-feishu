package node

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

// Claude profiles are runtime settings, not a --profile CLI option. Use the same
// resolver and settings contract as the local wrapper, including native auth.
func materializeClaudeProfile(mat *MaterializedBackendEnv, loaded config.LoadedAppConfig, req team.RunDispatchRequest) error {
	profile := config.BuiltInClaudeProfile()
	if team.NormalizeModelSource(req.ModelSource) == team.ModelSourceHubDispatch {
		profile = config.ClaudeProfile{ClaudeProfileConfig: config.ClaudeProfileConfig{ID: "node-hub", AuthMode: config.ClaudeAuthModeAuthToken, BaseURL: req.HubProvider.BaseURL, AuthToken: req.HubProvider.APIKey, Model: req.HubProvider.Model}}
	} else if name := strings.TrimSpace(req.LocalProf); name != "" && name != "default" {
		id := name
		for _, candidate := range config.ListClaudeProfiles(loaded.Config) {
			if candidate.Name == name {
				id = candidate.ID
				break
			}
		}
		var status string
		var ok bool
		profile, status, ok = config.ResolveClaudeProfileWithStatus(loaded.Config, id)
		if !ok || status != "" {
			return fmt.Errorf("node Claude profile %q unavailable: %s", name, status)
		}
	}
	base := append(os.Environ(), mat.Env...)
	env, err := config.ApplyClaudeProfileLaunchEnv(base, profile)
	if err != nil {
		return err
	}
	if team.NormalizeModelSource(req.ModelSource) != team.ModelSourceHubDispatch {
		claudeDir, isolated, isoErr := prepareIsolatedLocalClaudeHome(req.RoleHome, env, profile)
		if isoErr != nil {
			return isoErr
		}
		if isolated {
			env = config.UpsertEnvValue(env, "CLAUDE_CONFIG_DIR", claudeDir)
		}
	}
	mat.Env, mat.RemoveEnv = nodeEnvOverrides(os.Environ(), env)
	if instruction := strings.TrimSpace(profile.Instruction); instruction != "" {
		var standing []byte
		if mat.StandingPromptPath != "" {
			standing, err = os.ReadFile(mat.StandingPromptPath)
			if err != nil {
				return err
			}
		}
		dir := req.RuntimeDir
		if dir == "" {
			dir = filepath.Join(req.RoleHome, "runs", sanitizeNodeToken(req.RunID, "default"))
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		path := filepath.Join(dir, "claude-system-prompt.md")
		if err := atomicfile.Write(path, []byte(strings.TrimSpace(string(standing))+"\n\n"+instruction+"\n"), 0600); err != nil {
			return err
		}
		mat.ConfigFiles = append(mat.ConfigFiles, path)
		mat.StandingPromptPath = path
	}
	return nil
}
