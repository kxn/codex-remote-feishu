package node

import (
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

// Resolve CLI executables through the same configured/env/PATH contract used by
// the local wrapper. Materialization remains usable without installed harnesses.
func resolveNodeCLIBinary(backend, binary string, env []string) (string, error) {
	if binary != "codex" && binary != "claude" {
		return binary, nil
	}
	loaded, err := config.LoadAppConfig()
	if err != nil {
		return "", err
	}
	if backend == "codex" {
		return resolveNodeCodexBinary(env, loaded)
	}
	return resolveNodeBackendBinary(backend, env, loaded.Config)
}

func resolveNodeCodexBinary(env []string, loaded config.LoadedAppConfig) (string, error) {
	resolved, err := wrapper.ResolveNormalCodexBinaryDetailedWithEnv(loaded.Path, loaded.Config.Wrapper.CodexRealBinary, env, false)
	return resolved.Path, err
}
