package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
)

type MaterializedBackendEnv struct {
	Backend            string   `json:"backend"`
	Binary             string   `json:"binary"`
	Args               []string `json:"args,omitempty"`
	Env                []string `json:"env"`
	ConfigFiles        []string `json:"configFiles,omitempty"`
	StandingPromptPath string   `json:"standingPromptPath,omitempty"`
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
	if roleHome == "" {
		return nil, fmt.Errorf("roleHome is required for backend materialization")
	}
	if standingPromptPath == "" {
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
	binDir := filepath.Join(roleHome, "bin")
	if curPath := os.Getenv("PATH"); curPath != "" {
		env = append(env, "PATH="+binDir+string(os.PathListSeparator)+curPath)
	} else {
		env = append(env, "PATH="+binDir)
	}

	mat := &MaterializedBackendEnv{
		Backend:            backend,
		Env:                env,
		StandingPromptPath: standingPromptPath,
	}

	isHubDispatch := team.NormalizeModelSource(req.ModelSource) == team.ModelSourceHubDispatch
	sessionID := strings.TrimSpace(req.SessionID)

	switch backend {
	case "codex":
		mat.Binary = "codex"
		extraLoginCfg := ""
		if runtime.GOOS != "windows" {
			extraLoginCfg = "allow_login_shell = false\n"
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
			cfgPath := filepath.Join(codexHome, "config.toml")
			authPath := filepath.Join(codexHome, "auth.json")
			tomlBody := fmt.Sprintf(
				"model_provider = %q\nmodel = %q\ncli_auth_credentials_store = \"ephemeral\"\n%s\n[model_providers.%s]\nname = %q\nbase_url = %q\nwire_api = \"responses\"\nenv_key = \"CODEX_REMOTE_HUB_API_KEY\"\nrequires_openai_auth = false\nsupports_websockets = false\n",
				"hub_dispatch", req.HubProvider.Model, extraLoginCfg, "hub_dispatch", req.HubProvider.ProviderID, req.HubProvider.BaseURL,
			)
			if err := atomicfile.Write(cfgPath, []byte(tomlBody), 0o600); err != nil {
				return nil, err
			}
			authBytes, _ := json.MarshalIndent(map[string]any{"OPENAI_API_KEY": apiKey}, "", "  ")
			if err := atomicfile.Write(authPath, append(authBytes, '\n'), 0o600); err != nil {
				return nil, err
			}
			mat.ConfigFiles = append(mat.ConfigFiles, cfgPath, authPath)
		} else if prof := strings.TrimSpace(req.LocalProf); prof != "" && prof != "default" {
			mat.Args = append(mat.Args, "--profile", prof)
		}
		mat.Args = append(mat.Args, "exec")
		if sessionID != "" {
			mat.Args = append(mat.Args, "resume", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "--json", sessionID)
		} else {
			mat.Args = append(mat.Args, "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "--json")
		}

	case "claude":
		mat.Binary = "claude"
		mat.Args = append(mat.Args, "-p", "--dangerously-skip-permissions", "--output-format", "stream-json", "--verbose")
		if standingPromptPath != "" {
			mat.Args = append(mat.Args, "--append-system-prompt-file", standingPromptPath)
		}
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
				mat.Args = append(mat.Args, "--model", model)
			}
		} else if prof := strings.TrimSpace(req.LocalProf); prof != "" && prof != "default" {
			mat.Args = append(mat.Args, "--profile", prof)
		}
		if sessionID != "" {
			mat.Args = append(mat.Args, "--resume", sessionID)
		}

	case "opencode":
		mat.Binary = "opencode"
		mat.Args = append(mat.Args, "run")
		if isHubDispatch && req.HubProvider != nil {
			cfgHome := filepath.Join(roleHome, "opencode", "config")
			dataHome := filepath.Join(roleHome, "opencode", "data")
			if err := os.MkdirAll(filepath.Join(cfgHome, "opencode"), 0o755); err != nil {
				return nil, err
			}
			if err := os.MkdirAll(dataHome, 0o755); err != nil {
				return nil, err
			}
			mat.Env = append(mat.Env, "XDG_CONFIG_HOME="+cfgHome, "XDG_DATA_HOME="+dataHome)
			ocPath := filepath.Join(cfgHome, "opencode", "opencode.jsonc")
			doc := map[string]any{
				"$schema": "https://opencode.ai/config.json",
				"provider": map[string]any{
					"hub_dispatch": map[string]any{
						"npm":  "@ai-sdk/openai-compatible",
						"name": req.HubProvider.ProviderID,
						"options": map[string]any{
							"baseURL": req.HubProvider.BaseURL,
							"apiKey":  req.HubProvider.APIKey,
						},
					},
				},
			}
			if strings.TrimSpace(req.HubProvider.Model) != "" {
				doc["model"] = "hub_dispatch/" + strings.TrimSpace(req.HubProvider.Model)
			}
			raw, _ := json.MarshalIndent(doc, "", "  ")
			if err := atomicfile.Write(ocPath, append(raw, '\n'), 0o600); err != nil {
				return nil, err
			}
			mat.ConfigFiles = append(mat.ConfigFiles, ocPath)
		}
		if sessionID != "" {
			mat.Args = append(mat.Args, "--session", sessionID)
		}

	case "deepseek":
		mat.Binary = "deepseek"
		if isHubDispatch && req.HubProvider != nil {
			dsHome := filepath.Join(roleHome, "deepseek")
			if err := os.MkdirAll(dsHome, 0o755); err != nil {
				return nil, err
			}
			mat.Env = append(mat.Env, "DEEPSEEK_HOME="+dsHome)
			mat.Env = append(mat.Env,
				"DEEPSEEK_API_KEY="+strings.TrimSpace(req.HubProvider.APIKey),
				"DEEPSEEK_BASE_URL="+strings.TrimSpace(req.HubProvider.BaseURL),
			)
			if strings.TrimSpace(req.HubProvider.Model) != "" {
				mat.Env = append(mat.Env, "DEEPSEEK_MODEL="+strings.TrimSpace(req.HubProvider.Model))
			}
		}
		if sessionID != "" {
			mat.Args = append(mat.Args, "--session", sessionID)
		}

	case "antigravity":
		agyHome := filepath.Join(roleHome, "antigravity")
		if err := os.MkdirAll(agyHome, 0o755); err != nil {
			return nil, err
		}
		mat.Binary = "agy"
		mat.Env = append(mat.Env, "ANTIGRAVITY_ROLE_HOME="+agyHome)

	default:
		return nil, fmt.Errorf("unsupported backend %q", backend)
	}

	return mat, nil
}
