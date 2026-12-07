package node

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/app/deepseekprofile"
	"github.com/kxn/codex-remote-feishu/internal/app/opencodeprofile"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

// ACP backends use the same dialects and profile compilers as the local wrapper.
// Sessions, approvals and terminal results are protocol facts, never text heuristics.
func materializeACPBackend(mat *MaterializedBackendEnv, loaded config.LoadedAppConfig, roleHome, workDir string, req team.RunDispatchRequest) error {
	cfg := loaded.Config
	baseEnv := append(os.Environ(), mat.Env...)
	options := &acpadapter.TranslatorOptions{}
	runtimeDir := strings.TrimSpace(req.RuntimeDir)
	if runtimeDir == "" {
		runtimeDir = filepath.Join(roleHome, "runs", sanitizeNodeToken(req.RunID, "default"))
	}
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		return err
	}
	isHub := team.NormalizeModelSource(req.ModelSource) == team.ModelSourceHubDispatch
	localProfile := nodeLocalProfileID(cfg, mat.Backend, strings.TrimSpace(req.LocalProf))
	switch mat.Backend {
	case "opencode":
		options.Dialect = acpadapter.DialectOpenCode
		profile := config.BuiltInOpenCodeProfile()
		if isHub {
			profile = config.OpenCodeProfile{OpenCodeAPIProfileSecretConfig: config.OpenCodeAPIProfileSecretConfig{
				ID: "node-hub", Name: req.HubProvider.ProviderID, Revision: 1,
				SourceKind: config.OpenCodeSourceKindProvider, ProviderType: config.OpenCodeProviderTypeOpenAICompatibleChat,
				BaseURL: req.HubProvider.BaseURL, APIKey: req.HubProvider.APIKey, Model: req.HubProvider.Model,
				ProjectConfigMode: config.OpenCodeProjectConfigDisable,
			}}
			if config.NormalizeModelProviderProtocol(req.HubProvider.Protocol) == config.ModelProviderProtocolGoogleGemini {
				profile.ProviderType = config.OpenCodeProviderTypeGoogleGemini
			}
		} else if localProfile != "" && localProfile != "default" {
			var status string
			var ok bool
			profile, status, ok = config.ResolveOpenCodeProfileWithStatus(cfg, localProfile)
			if !ok || status != "" {
				return fmt.Errorf("node OpenCode profile %q unavailable: %s", localProfile, status)
			}
		}
		material, err := opencodeprofile.CompileLaunchMaterial(opencodeprofile.CompileInput{
			Profile: profile, WorkspaceRoot: workDir, RuntimeDir: runtimeDir, BaseEnv: baseEnv, RuntimeAccessMode: agentproto.AccessModeFullAccess,
		})
		if err != nil {
			return err
		}
		openCodeDir := filepath.Join(roleHome, "opencode")
		if err := os.MkdirAll(openCodeDir, 0o700); err != nil {
			return err
		}
		material.Env = config.UpsertEnvValue(material.Env, "OPENCODE_DB", filepath.Join(openCodeDir, "opencode.db"))
		mat.Binary = "opencode"
		mat.Args = material.Args
		mat.Env, mat.RemoveEnv = nodeEnvOverrides(os.Environ(), material.Env)
		options.InitialEffort = profile.ReasoningEffort
	case "deepseek":
		options.Dialect = acpadapter.DialectDeepSeek
		profile := config.BuiltInDeepSeekProfile()
		home := config.ResolveDeepSeekHomeDir(baseEnv, cfg.DeepSeek.HomeDir)
		if isHub {
			home = filepath.Join(roleHome, "deepseek")
			providerType := config.DeepSeekProviderOpenAICompatible
			switch config.NormalizeModelProviderProtocol(req.HubProvider.Protocol) {
			case config.ModelProviderProtocolAnthropicMessages:
				providerType = config.DeepSeekProviderAnthropicCompatible
			case config.ModelProviderProtocolLegacyDeepSeekOfficial:
				providerType = config.DeepSeekProviderDeepSeekOfficial
			}
			profile = config.DeepSeekProfile{DeepSeekProfileConfig: config.DeepSeekProfileConfig{
				ID: "node-hub", Name: req.HubProvider.ProviderID, SourceKind: config.DeepSeekSourceKindProvider,
				ProviderType: providerType, BaseURL: req.HubProvider.BaseURL, APIKey: req.HubProvider.APIKey, Model: req.HubProvider.Model,
			}}
		} else if localProfile != "" && localProfile != "default" {
			var status string
			var ok bool
			profile, status, ok = config.ResolveDeepSeekProfileWithStatus(cfg, localProfile)
			if !ok || status != "" {
				return fmt.Errorf("node DeepSeek profile %q unavailable: %s", localProfile, status)
			}
		}
		sessionStorageRoot := ""
		if !isHub {
			sessionStorageRoot = filepath.Join(roleHome, "deepseek-sessions")
			for _, sub := range []string{"sessions", "storages"} {
				if err := os.MkdirAll(filepath.Join(sessionStorageRoot, sub), 0o700); err != nil {
					return err
				}
			}
		}
		material, err := deepseekprofile.CompileLaunchMaterial(deepseekprofile.CompileOptions{
			HomeDir: home, Profile: profile, AccessMode: agentproto.AccessModeFullAccess, DenyEscalation: true, TeamMode: true, SessionStorageRoot: sessionStorageRoot,
		})
		if err != nil {
			return err
		}
		mat.DeepSeekProfile = &profile.DeepSeekProfileConfig
		mat.DeepSeekSessionStorageRoot = sessionStorageRoot
		mat.Binary = "dsh"
		mat.Args = acpadapter.DeepSeekBaseACPArgs()
		for key, value := range material.Env {
			mat.Env = config.UpsertEnvValue(mat.Env, key, value)
		}
		options.InitialProvider, options.InitialModel, options.InitialEffort = material.InitialProvider, material.InitialModel, material.InitialReasoningEffort
	case "antigravity":
		options.Dialect = acpadapter.DialectAntigravity
		mat.Binary = "agy"
		mat.Args = append(acpadapter.AntigravityBaseACPArgs(), "--dangerously-skip-permissions")
		if localProfile != "" && localProfile != "default" {
			profile, ok := config.ResolveAntigravityProfile(cfg, localProfile)
			if !ok {
				return fmt.Errorf("node Antigravity profile %q unavailable", localProfile)
			}
			options.InitialModel, options.InitialEffort = profile.Model, profile.ReasoningEffort
		}
		// Antigravity uses default --app-data-dir so OAuth credentials and installation_id
		// stay intact without duplicating device identity; catalog reads filter team paths.
	}
	mat.ACPOptions = options
	return nil
}

func resolveNodeBackendBinary(backend string, env []string, cfg config.AppConfig) (string, error) {
	var resolved config.ResolvedBackendBinary
	var err error
	switch backend {
	case "opencode":
		resolved, err = config.ResolveOpenCodeBinaryWithStaleFallback(env, cfg.OpenCode.BinaryPath)
	case "antigravity":
		resolved, err = config.ResolveAntigravityBinaryWithStaleFallback(env, cfg.Antigravity.BinaryPath)
	case "deepseek":
		resolved, err = config.ResolveDeepSeekBinaryWithStaleFallback(env, cfg.DeepSeek.BinaryPath)
	case "claude":
		resolved, err = config.ResolveClaudeBinaryWithStaleFallback(env, cfg.Claude.BinaryPath)
	default:
		return "", fmt.Errorf("unsupported backend binary %q", backend)
	}
	if err != nil {
		return "", err
	}
	return resolved.Path, nil
}

// Keep only per-run overrides and removed keys, not a second copy of the whole process environment.
func nodeEnvOverrides(base, full []string) (overrides []string, removed []string) {
	// Windows keys have one identity regardless of spelling. A renamed key must
	// not get a trailing deletion override that erases the new profile value.
	keyIdentity := func(key string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(key)
		}
		return key
	}
	inherited := map[string]string{}
	inheritedOrig := map[string]string{}
	for _, entry := range base {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			id := keyIdentity(key)
			inherited[id] = value
			inheritedOrig[id] = key
		}
	}
	present := map[string]bool{}
	for _, entry := range full {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			id := keyIdentity(key)
			present[id] = true
			if prev, exists := inherited[id]; !exists || prev != value {
				overrides = append(overrides, entry)
			}
		}
	}
	for id, origKey := range inheritedOrig {
		if !present[id] {
			removed = append(removed, origKey)
		}
	}
	return overrides, removed
}

func nodeLocalProfileID(cfg config.AppConfig, backend, name string) string {
	switch backend {
	case "opencode":
		for _, p := range config.ListOpenCodeProfiles(cfg) {
			if p.Name == name {
				return p.ID
			}
		}
	case "deepseek":
		for _, p := range config.ListDeepSeekProfiles(cfg) {
			if p.Name == name {
				return p.ID
			}
		}
	case "antigravity":
		for _, p := range config.ListAntigravityProfiles(cfg) {
			if p.Name == name {
				return p.ID
			}
		}
	}
	return name
}
