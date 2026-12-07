package node

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

// Nodes specify instance inputs; the shared wrapper owns native protocol,
// bootstrap, target-profile restoration, permissions and child restarts.
func nodeNativeConfig(req team.RunDispatchRequest, mat *MaterializedBackendEnv) (wrapper.Config, error) {
	configPath := strings.TrimSpace(mat.ConfigPath)
	codexRealBinary := strings.TrimSpace(mat.CodexRealBinary)
	if configPath == "" {
		loaded, err := config.LoadAppConfig()
		if err != nil {
			return wrapper.Config{}, err
		}
		configPath = loaded.Path
		if codexRealBinary == "" {
			codexRealBinary = loaded.Config.Wrapper.CodexRealBinary
		}
	}
	base := os.Environ()
	if len(mat.RemoveEnv) > 0 {
		base = envutil.RemovePlatform(base, mat.RemoveEnv...)
	}
	env := append(base, mat.Env...)
	cfg := wrapper.Config{
		Backend:                  agentproto.Backend(mat.Backend),
		InstanceID:               "team-edge-" + req.RunID,
		WorkspaceRoot:            req.WorkDir,
		ConfigPath:               configPath,
		ChildEnv:                 env,
		ResumeThreadID:           req.SessionID,
		Source:                   string(state.InstanceSourceHeadless),
		RuntimePaths:             relayruntime.Paths{StateDir: req.RuntimeDir},
		CodexProfileID:           req.LocalProf,
		DisableMCPPublish:        true,
		DisablePromptSuggestions: true,
	}
	standing := ""
	if mat.StandingPromptPath != "" {
		raw, err := os.ReadFile(mat.StandingPromptPath)
		if err != nil {
			return cfg, err
		}
		standing = strings.TrimSpace(string(raw))
	}
	switch cfg.Backend {
	case agentproto.BackendCodex:
		cfg.Args = append([]string(nil), mat.Args...)
		cfg.CodexRealBinary = codexRealBinary
		cfg.CodexTargetPolicyFromConfig = true
		cfg.CodexTargetInstructions = standing
	case agentproto.BackendClaude:
		cfg.Args = []string{"claude-app-server"}
		cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, config.ClaudeAppendSystemPromptEnv, standing)
	case agentproto.BackendOpenCode:
		cfg.Args = []string{"opencode-acp"}
		cfg.OpenCodeRuntimeAccessMode = agentproto.AccessModeFullAccess
		if mat.ACPOptions != nil {
			cfg.OpenCodeEffort = mat.ACPOptions.InitialEffort
		}
	case agentproto.BackendAntigravity:
		cfg.Args = []string{"antigravity-acp"}
		cfg.AntigravityRuntimeAccessMode = agentproto.AccessModeFullAccess
		if mat.ACPOptions != nil {
			cfg.AntigravityModel = mat.ACPOptions.InitialModel
			cfg.AntigravityEffort = mat.ACPOptions.InitialEffort
		}
	case agentproto.BackendDeepSeek:
		cfg.Args = []string{"deepseek-acp"}
		cfg.DeepSeekRuntimeAccessMode = agentproto.AccessModeFullAccess
		cfg.DeepSeekTeamMode = true
		cfg.DeepSeekHomeDir = envutil.LookupPlatformOrEmpty(env, config.DeepSeekHomeDirEnv)
		if mat.ACPOptions != nil {
			cfg.DeepSeekModel = mat.ACPOptions.InitialModel
			cfg.DeepSeekEffort = mat.ACPOptions.InitialEffort
		}
		enabled := true
		spec := wrapper.DeepSeekLaunchSpec{Profile: mat.DeepSeekProfile, TeamMode: &enabled, DenyEscalation: true, SessionStorageRoot: mat.DeepSeekSessionStorageRoot}
		encoded, err := json.Marshal(spec)
		if err != nil {
			return cfg, err
		}
		cfg.DeepSeekLaunchJSON = string(encoded)
	}
	return cfg, nil
}
