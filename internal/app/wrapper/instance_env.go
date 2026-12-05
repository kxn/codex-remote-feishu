package wrapper

import (
	"os"

	"github.com/kxn/codex-remote-feishu/internal/app/codexprofile"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

// Every native session owns an immutable environment snapshot. Concurrent Node
// roles must never publish credentials or settings via process-global Setenv.
func (a *App) childBaseEnv() []string {
	if a != nil && a.config.ChildEnv != nil {
		return append([]string(nil), a.config.ChildEnv...)
	}
	return os.Environ()
}
func (a *App) childEnvValue(key string) string {
	return envutil.LookupPlatformOrEmpty(a.childBaseEnv(), key)
}
func (a *App) codexChildEnv(args []string) []string {
	base := a.childBaseEnv()
	if a.childEnvValue(codexprofile.CodexRuntimeResolvedEnv) == "1" {
		return config.BuildCodexResolvedChildEnv(base, a.config.ChildProxyEnv, args)
	}
	return config.BuildCodexChildEnv(base, a.config.ChildProxyEnv, args)
}
