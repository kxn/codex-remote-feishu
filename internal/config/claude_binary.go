package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func claudeBinaryResolveSpec(configuredBinary string) backendBinaryResolveSpec {
	return backendBinaryResolveSpec{
		EnvKeys:              []string{ClaudeBinaryEnv},
		ConfiguredBinary:     configuredBinary,
		ConfigFieldLabel:     "claude.binaryPath",
		DefaultBinaryName:    "claude",
		SymbolicDefaultNames: []string{"claude", "claude.exe", "claude.cmd"},
		ExtraFallbackDirs: func(env []string) string {
			home := homeDirFromEnv(env)
			var dirs []string
			if home != "" {
				dirs = append(dirs, filepath.Join(home, ".local", "bin"))
			}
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
					filepath.Join(home, ".claude", "local"),
					filepath.Join(home, ".volta", "bin"),
					filepath.Join(home, ".bun", "bin"),
				)
				if runtime.GOOS == "darwin" && !isTempTestHome(home) {
					dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
				}
			}
			return strings.Join(dirs, string(os.PathListSeparator))
		},
		NotFoundMessage: "claude executable not found",
	}
}

// ResolveClaudeBinary resolves the Claude executable path for daemon-owned
// launch paths. It prefers an explicit CLAUDE_BIN, then login-shell PATH, then
// the current process PATH.
func ResolveClaudeBinary(env []string) (string, error) {
	return ResolveClaudeBinaryWithConfig(env, "")
}

// ResolveClaudeBinaryWithConfig resolves the Claude executable path with optional
// configured binary path from claude.binaryPath.
func ResolveClaudeBinaryWithConfig(env []string, configuredBinary string) (string, error) {
	return resolveBackendBinary(env, claudeBinaryResolveSpec(configuredBinary))
}

// ResolveClaudeBinaryDetailed resolves the Claude executable together with its
// resolution source and canonical symlink target.
func ResolveClaudeBinaryDetailed(env []string, configuredBinary string) (ResolvedBackendBinary, error) {
	return resolveBackendBinaryDetailed(env, claudeBinaryResolveSpec(configuredBinary))
}

// ResolveClaudeBinaryWithStaleFallback resolves Claude while gracefully falling
// back to shell/process PATH when an explicit configured path no longer exists on disk.
func ResolveClaudeBinaryWithStaleFallback(env []string, configuredBinary string) (ResolvedBackendBinary, error) {
	return resolveBackendBinaryWithStaleFallback(env, claudeBinaryResolveSpec(configuredBinary))
}
