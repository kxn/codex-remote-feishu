package config

func claudeBinaryResolveSpec(configuredBinary string) backendBinaryResolveSpec {
	return backendBinaryResolveSpec{
		EnvKeys:           []string{ClaudeBinaryEnv},
		ConfiguredBinary:  configuredBinary,
		ConfigFieldLabel:  "claude.binaryPath",
		DefaultBinaryName: "claude",
		NotFoundMessage:   "claude executable not found",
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
