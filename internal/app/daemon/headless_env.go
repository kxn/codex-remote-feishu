package daemon

import (
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func (a *App) effectiveHeadlessBaseEnvLocked() []string {
	if a != nil && len(a.headlessRuntime.BaseEnv) > 0 {
		return append([]string(nil), a.headlessRuntime.BaseEnv...)
	}
	return os.Environ()
}

func (a *App) dynamicShellEnvEnabled() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	enabled := a.headlessRuntime.DynamicShellEnv
	a.mu.Unlock()
	return enabled
}

// effectiveHeadlessBaseEnv returns the base environment for daemon-owned child
// launches and probes, refreshing PATH from the cached user-shell sampler when
// DynamicShellEnv is enabled (never while holding a.mu).
func (a *App) effectiveHeadlessBaseEnv() []string {
	if a == nil {
		return os.Environ()
	}
	a.mu.Lock()
	base := a.effectiveHeadlessBaseEnvLocked()
	dynamic := a.headlessRuntime.DynamicShellEnv
	a.mu.Unlock()
	if !dynamic {
		return base
	}
	refreshed := config.SupplementDetachedPATH(base)
	if pathVal := envutil.LookupOrEmpty(refreshed, "PATH"); pathVal != "" {
		a.mu.Lock()
		if a.headlessRuntime.DynamicShellEnv {
			if len(a.headlessRuntime.BaseEnv) == 0 {
				a.headlessRuntime.BaseEnv = refreshed
			} else {
				a.headlessRuntime.BaseEnv = config.UpsertEnvValue(a.headlessRuntime.BaseEnv, "PATH", pathVal)
			}
		}
		a.mu.Unlock()
	}
	return refreshed
}

func (a *App) resolveDaemonCodexBinary(baseEnv []string, configured string) string {
	configured = strings.TrimSpace(configured)
	if configured == "" {
		return ""
	}
	if !a.dynamicShellEnvEnabled() {
		return configured
	}
	if resolved, err := wrapper.ResolveNormalCodexBinaryPreviewWithEnv(baseEnv, configured); err == nil && strings.TrimSpace(resolved.Path) != "" {
		return resolved.Path
	}
	return configured
}
