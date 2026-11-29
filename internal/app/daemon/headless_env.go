package daemon

import (
	"os"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func lookupEnvPATH(env []string) string {
	if runtime.GOOS == "windows" {
		return envutil.LookupFoldOrEmpty(env, "PATH")
	}
	return envutil.LookupOrEmpty(env, "PATH")
}

func upsertEnvPATH(env []string, value string) []string {
	if runtime.GOOS == "windows" {
		return envutil.UpsertFold(env, "PATH", value)
	}
	return envutil.Upsert(env, "PATH", value)
}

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
// launches and probes, refreshing PATH from the cached user-shell sampler onto
// the non-accumulating InitialBasePATH baseline when DynamicShellEnv is enabled
// (never while holding a.mu).
func (a *App) effectiveHeadlessBaseEnv() []string {
	if a == nil {
		return os.Environ()
	}
	a.mu.Lock()
	base := a.effectiveHeadlessBaseEnvLocked()
	dynamic := a.headlessRuntime.DynamicShellEnv
	initialPATH := strings.TrimSpace(a.headlessRuntime.InitialBasePATH)
	if !a.headlessRuntime.InitialBasePATHSet && initialPATH == "" {
		initialPATH = strings.TrimSpace(lookupEnvPATH(base))
		if len(a.headlessRuntime.BaseEnv) > 0 {
			a.headlessRuntime.InitialBasePATH = initialPATH
			a.headlessRuntime.InitialBasePATHSet = true
		}
	}
	a.mu.Unlock()
	if !dynamic {
		return base
	}
	probeBase := upsertEnvPATH(base, initialPATH)
	refreshed := config.SupplementDetachedPATH(probeBase)
	if pathVal := lookupEnvPATH(refreshed); pathVal != "" {
		a.mu.Lock()
		if a.headlessRuntime.DynamicShellEnv && strings.TrimSpace(a.headlessRuntime.InitialBasePATH) == initialPATH {
			if len(a.headlessRuntime.BaseEnv) == 0 {
				a.headlessRuntime.BaseEnv = refreshed
			} else {
				a.headlessRuntime.BaseEnv = upsertEnvPATH(a.headlessRuntime.BaseEnv, pathVal)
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
