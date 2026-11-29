package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func openCodeBinaryResolveSpec(configuredBinary string) backendBinaryResolveSpec {
	return backendBinaryResolveSpec{
		EnvKeys:              []string{OpenCodeBinaryEnv},
		ConfiguredBinary:     configuredBinary,
		ConfigFieldLabel:     "openCode.binaryPath",
		DefaultBinaryName:    "opencode",
		SymbolicDefaultNames: []string{"opencode", "opencode.exe", "opencode.cmd"},
		ExtraFallbackDirs: func(env []string) string {
			home := homeDirFromEnv(env)
			var dirs []string
			if home != "" {
				dirs = append(dirs,
					filepath.Join(home, ".opencode", "bin"),
					filepath.Join(home, ".local", "bin"),
				)
			}
			if runtime.GOOS == "windows" {
				if appData := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "APPDATA")); appData != "" {
					dirs = append(dirs, filepath.Join(appData, "npm"))
				}
				if home != "" {
					dirs = append(dirs, filepath.Join(home, "scoop", "shims"))
				}
			} else if home != "" {
				dirs = append(dirs, filepath.Join(home, ".bun", "bin"))
				if runtime.GOOS == "darwin" && !isTempTestHome(home) {
					dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
				}
			}
			return strings.Join(dirs, string(os.PathListSeparator))
		},
		NotFoundMessage: "opencode executable not found",
	}
}

// ResolveOpenCodeBinary resolves the OpenCode executable for daemon-owned
// launches. It prefers OPENCODE_BIN, then config openCode.binaryPath, then
// login-shell PATH, then the current process PATH.
func ResolveOpenCodeBinary(env []string, configuredBinary string) (string, error) {
	return resolveBackendBinary(env, openCodeBinaryResolveSpec(configuredBinary))
}

// ResolveOpenCodeBinaryDetailed resolves OpenCode together with resolution source
// and canonical real path.
func ResolveOpenCodeBinaryDetailed(env []string, configuredBinary string) (ResolvedBackendBinary, error) {
	return resolveBackendBinaryDetailed(env, openCodeBinaryResolveSpec(configuredBinary))
}

// ResolveOpenCodeBinaryWithStaleFallback resolves OpenCode while gracefully falling
// back to shell/process PATH when an explicit configured path no longer exists on disk.
func ResolveOpenCodeBinaryWithStaleFallback(env []string, configuredBinary string) (ResolvedBackendBinary, error) {
	return resolveBackendBinaryWithStaleFallback(env, openCodeBinaryResolveSpec(configuredBinary))
}
