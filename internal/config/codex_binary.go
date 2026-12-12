package config

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

// CodexFallbackResolver optionally resolves a fallback Codex executable when
// primary PATH lookup fails (for example, a VS Code bundled Codex binary).
type CodexFallbackResolver func(env []string, configured string) (ResolvedBackendBinary, bool)

func codexBinaryResolveSpec(configuredBinary string, fallback CodexFallbackResolver) backendBinaryResolveSpec {
	return backendBinaryResolveSpec{
		EnvKeys:              []string{CodexRealBinaryEnv},
		ConfiguredBinary:     configuredBinary,
		ConfigFieldLabel:     "wrapper.codexRealBinary",
		DefaultBinaryName:    "codex",
		SymbolicDefaultNames: []string{"codex", "codex.exe", "codex.cmd"},
		ExtraFallbackDirs: func(env []string) string {
			home := homeDirFromEnv(env)
			var dirs []string
			if runtime.GOOS == "windows" {
				if appData := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "APPDATA")); appData != "" {
					dirs = append(dirs, filepath.Join(appData, "npm"))
				}
				if localAppData := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "LOCALAPPDATA")); localAppData != "" {
					dirs = append(dirs, filepath.Join(localAppData, "Volta", "bin"))
				}
				if home != "" {
					dirs = append(dirs, filepath.Join(home, "scoop", "shims"))
				}
			} else if home != "" {
				dirs = append(dirs,
					filepath.Join(home, ".volta", "bin"),
					filepath.Join(home, ".bun", "bin"),
				)
				if runtime.GOOS == "darwin" {
					dirs = append(dirs, filepath.Join(home, "Library", "pnpm"))
					if !isTempTestHome(home) {
						dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
					}
				}
			}
			return strings.Join(dirs, string(os.PathListSeparator))
		},
		FallbackResolver: fallback,
		NotFoundMessage:  "codex executable not found",
	}
}

// ResolveCodexBinary resolves the Codex CLI executable using unified precedence:
// CODEX_REAL_BINARY > explicit wrapper.codexRealBinary > newest of (Codex managed
// app-server-daemon package, fresh user-shell/process PATH) > optional fallback.
func ResolveCodexBinary(env []string, configuredBinary string, fallback CodexFallbackResolver) (string, error) {
	resolved, err := ResolveCodexBinaryDetailed(env, configuredBinary, fallback)
	if err != nil {
		return "", err
	}
	return resolved.Path, nil
}

// ResolveCodexBinaryDetailed resolves the Codex executable together with its
// resolution source and canonical symlink target.
func ResolveCodexBinaryDetailed(env []string, configuredBinary string, fallback CodexFallbackResolver) (ResolvedBackendBinary, error) {
	return resolveCodexBinaryDetailed(env, configuredBinary, fallback)
}

// ResolveCodexBinaryWithStaleFallback resolves Codex while gracefully falling
// back to shell/process PATH (and managed daemon package) when an explicit configured
// path no longer exists on disk.
func ResolveCodexBinaryWithStaleFallback(env []string, configuredBinary string, fallback CodexFallbackResolver) (ResolvedBackendBinary, error) {
	resolved, err := resolveCodexBinaryDetailed(env, configuredBinary, fallback)
	if err == nil {
		return resolved, nil
	}
	spec := codexBinaryResolveSpec(configuredBinary, fallback)
	for _, envName := range spec.EnvKeys {
		if configured, ok := lookupPlatformEnv(env, envName); ok && strings.TrimSpace(configured) != "" {
			return ResolvedBackendBinary{}, err
		}
	}
	configured := strings.TrimSpace(configuredBinary)
	if configured == "" || matchesSymbolicDefaultName(configured, spec.SymbolicDefaultNames) || !looksLikeExecutablePath(configured) {
		return ResolvedBackendBinary{}, err
	}
	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, exec.ErrNotFound) {
		return ResolvedBackendBinary{}, err
	}
	fallbackResolved, fallbackErr := resolveCodexBinaryDetailed(env, "", fallback)
	if fallbackErr != nil {
		return ResolvedBackendBinary{}, err
	}
	fallbackResolved.Configured = configured
	fallbackResolved.StaleConfiguredPath = configured
	fallbackResolved.FallbackWarning = "Configured " + spec.ConfigFieldLabel + " (" + configured + ") does not exist; using " + fallbackResolved.Path + " (" + string(fallbackResolved.Source) + ") instead."
	return fallbackResolved, nil
}

func resolveCodexBinaryDetailed(env []string, configuredBinary string, fallback CodexFallbackResolver) (ResolvedBackendBinary, error) {
	env = ensureHomeEnv(append([]string{}, env...))
	spec := codexBinaryResolveSpec(configuredBinary, fallback)
	if envOverride := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, CodexRealBinaryEnv)); envOverride != "" {
		return resolveBackendBinaryDetailed(env, spec)
	}
	configured := strings.TrimSpace(configuredBinary)
	if configured != "" && !matchesSymbolicDefaultName(configured, spec.SymbolicDefaultNames) {
		return resolveBackendBinaryDetailed(env, spec)
	}

	pathSpec := codexBinaryResolveSpec(configuredBinary, nil)
	pathResolved, pathErr := resolveBackendBinaryDetailed(env, pathSpec)
	daemonResolved, daemonVer, hasDaemon := resolveCodexManagedDaemonCandidate(env)
	if pathErr == nil {
		if hasDaemon {
			pathVer := readCodexBinaryVersionFast(env, pathResolved)
			if pathVer != "" && xutil.IsNewerSemver(daemonVer, pathVer) {
				daemonResolved.Configured = configured
				return daemonResolved, nil
			}
		}
		return pathResolved, nil
	}
	if hasDaemon {
		daemonResolved.Configured = configured
		return daemonResolved, nil
	}
	if fallback != nil {
		if fb, ok := fallback(env, configured); ok && strings.TrimSpace(fb.Path) != "" && !isCurrentExecutablePath(fb.Path) {
			if fb.Configured == "" {
				fb.Configured = configured
			}
			return withRealExecutablePath(fb), nil
		}
	}
	return ResolvedBackendBinary{}, pathErr
}
