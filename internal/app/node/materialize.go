package node

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

type MaterializedBackendEnv struct {
	Backend                    string                        `json:"backend"`
	Binary                     string                        `json:"binary"`
	Args                       []string                      `json:"args,omitempty"`
	Env                        []string                      `json:"env"`
	RemoveEnv                  []string                      `json:"removeEnv,omitempty"`
	ConfigPath                 string                        `json:"configPath,omitempty"`
	CodexRealBinary            string                        `json:"codexRealBinary,omitempty"`
	ConfigFiles                []string                      `json:"configFiles,omitempty"`
	StandingPromptPath         string                        `json:"standingPromptPath,omitempty"`
	ACPOptions                 *acpadapter.TranslatorOptions `json:"-"`
	DeepSeekProfile            *config.DeepSeekProfileConfig `json:"-"`
	DeepSeekSessionStorageRoot string                        `json:"deepSeekSessionStorageRoot,omitempty"`
}

// MaterializeBackendConfig isolates per-role runtime configuration strictly under roleHome
// across all 5 supported harnesses (codex, claude, opencode, deepseek, antigravity).
func MaterializeBackendConfig(roleHome, workDir, standingPromptPath string, req team.RunDispatchRequest) (*MaterializedBackendEnv, error) {
	backend := strings.ToLower(strings.TrimSpace(req.Backend))
	if backend == "" {
		backend = "codex"
	}
	if err := validateModelDispatchPolicy(backend, req.ModelSource, req.HubProvider); err != nil {
		return nil, err
	}
	if team.NormalizeModelSource(req.ModelSource) == team.ModelSourceHubDispatch && req.HubProvider != nil && req.HubProvider.Protocol != "" && !config.ModelProviderSupportsBackend(req.HubProvider.Protocol, backend) {
		return nil, fmt.Errorf("provider_protocol_incompatible: %s cannot consume %s", backend, req.HubProvider.Protocol)
	}
	if roleHome == "" {
		return nil, fmt.Errorf("roleHome is required for backend materialization")
	}
	if strings.TrimSpace(req.StandingPromptPath) != "" {
		standingPromptPath = req.StandingPromptPath
	}
	if standingPromptPath == "" && strings.TrimSpace(req.RuntimeDir) == "" {
		candidate := filepath.Join(roleHome, "standing-prompt.md")
		if _, err := os.Stat(candidate); err == nil {
			standingPromptPath = candidate
		}
	}

	env := make([]string, 0, 14)
	env = append(env, "CODEX_REMOTE_ROLE_HOME="+roleHome)
	if workDir != "" {
		env = append(env, "CODEX_REMOTE_WORK_DIR="+workDir)
	}
	if runtime.GOOS == "windows" {
		env = append(env, "PYTHONIOENCODING=utf-8", "PYTHONUTF8=1")
	}
	pathEntries := team.RoleKitPathEntries(roleHome)
	if req.RuntimeDir != "" {
		pathEntries = append([]string{filepath.Join(req.RuntimeDir, "bin")}, pathEntries...)
	}
	env = append(env, config.PrependPATHOverrideEnv+"="+strings.Join(pathEntries, string(os.PathListSeparator)))
	if current := os.Getenv("PATH"); current != "" {
		pathEntries = append(pathEntries, current)
	}
	env = append(env, "PATH="+strings.Join(pathEntries, string(os.PathListSeparator)))

	loadedCfg, err := config.LoadAppConfig()
	if err != nil {
		return nil, fmt.Errorf("load node local backend configuration: %w", err)
	}

	mat := &MaterializedBackendEnv{
		Backend:            backend,
		Env:                env,
		ConfigPath:         loadedCfg.Path,
		CodexRealBinary:    loadedCfg.Config.Wrapper.CodexRealBinary,
		StandingPromptPath: standingPromptPath,
	}

	isHubDispatch := team.NormalizeModelSource(req.ModelSource) == team.ModelSourceHubDispatch

	switch backend {
	case "codex":
		mat.Binary = "codex"
		if runtime.GOOS != "windows" {
			mat.Args = append(mat.Args, "-c", "allow_login_shell=false")
		}
		if isHubDispatch && req.HubProvider != nil {
			codexHome := filepath.Join(roleHome, "codex-home")
			if err := os.MkdirAll(codexHome, 0o755); err != nil {
				return nil, err
			}
			apiKey := strings.TrimSpace(req.HubProvider.APIKey)
			mat.Env = append(mat.Env,
				"CODEX_HOME="+codexHome,
				"CODEX_REMOTE_HUB_API_KEY="+apiKey,
			)
			// Keep session storage stable, but apply credentials and configuration
			// per process so concurrent projects never overwrite each other's model.
			for _, override := range []string{
				`model_provider="hub_dispatch"`, fmt.Sprintf("model=%q", req.HubProvider.Model),
				`cli_auth_credentials_store="ephemeral"`,
				fmt.Sprintf("model_providers.hub_dispatch.name=%q", req.HubProvider.ProviderID),
				fmt.Sprintf("model_providers.hub_dispatch.base_url=%q", req.HubProvider.BaseURL),
				`model_providers.hub_dispatch.wire_api="responses"`,
				`model_providers.hub_dispatch.env_key="CODEX_REMOTE_HUB_API_KEY"`,
				`model_providers.hub_dispatch.requires_openai_auth=false`,
				`model_providers.hub_dispatch.supports_websockets=false`,
			} {
				mat.Args = append(mat.Args, "-c", override)
			}

		} else {
			if prof := strings.TrimSpace(req.LocalProf); prof != "" && prof != "default" {
				mat.Args = append(mat.Args, "--profile", prof)
			}
			codexHome, isolated, err := prepareIsolatedLocalCodexHome(roleHome, os.Environ())
			if err != nil {
				return nil, err
			}
			if isolated {
				mat.Env = append(mat.Env, "CODEX_HOME="+codexHome)
			}
		}
		mat.Args = append(mat.Args, "app-server")

	case "claude":
		mat.Binary = "claude"
		mat.Args = []string{"claude-app-server"}
		if isHubDispatch && req.HubProvider != nil {
			claudeDir := filepath.Join(roleHome, "claude-home")
			if err := os.MkdirAll(claudeDir, 0o755); err != nil {
				return nil, err
			}
			claudeStatePath := filepath.Join(claudeDir, ".claude.json")
			if _, statErr := os.Stat(claudeStatePath); os.IsNotExist(statErr) {
				if err := atomicfile.Write(claudeStatePath, []byte("{\"hasCompletedOnboarding\":true}\n"), 0o600); err != nil {
					return nil, err
				}
			}
			mat.Env = append(mat.Env, "CLAUDE_CONFIG_DIR="+claudeDir)
			mat.Env = append(mat.Env,
				"ANTHROPIC_BASE_URL="+strings.TrimSpace(req.HubProvider.BaseURL),
				"ANTHROPIC_AUTH_TOKEN="+strings.TrimSpace(req.HubProvider.APIKey),
			)
			if model := strings.TrimSpace(req.HubProvider.Model); model != "" {
				mat.Env = append(mat.Env, "ANTHROPIC_MODEL="+model)
			}
		}
		if err := materializeClaudeProfile(mat, loadedCfg, req); err != nil {
			return nil, err
		}

	case "opencode", "deepseek", "antigravity":
		if err := materializeACPBackend(mat, loadedCfg, roleHome, workDir, req); err != nil {
			return nil, err
		}

	default:
		return nil, fmt.Errorf("unsupported backend %q", backend)
	}

	if strings.TrimSpace(req.TeamHome) != "" {
		mat.Env = append(mat.Env, "CODEX_REMOTE_TEAM_HOME="+req.TeamHome)
	}
	return mat, nil
}

// MaterializeRunBackendConfig uses run-scoped files while keeping native session
// stores stable across turns. RoleHome is the shared role kit, not a config scratchpad.
func MaterializeRunBackendConfig(req team.RunDispatchRequest) (*MaterializedBackendEnv, error) {
	return MaterializeBackendConfig(req.RoleHome, req.WorkDir, req.StandingPromptPath, req)
}
