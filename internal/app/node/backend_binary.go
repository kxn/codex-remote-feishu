package node

import (
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

func resolveNodeCodexBinary(env []string, loaded config.LoadedAppConfig) (string, error) {
	resolved, err := wrapper.ResolveNormalCodexBinaryDetailedWithEnv(loaded.Path, loaded.Config.Wrapper.CodexRealBinary, env, false)
	return resolved.Path, err
}
