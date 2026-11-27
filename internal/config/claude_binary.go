package config

// ResolveClaudeBinary resolves the Claude executable path for daemon-owned
// launch paths. It prefers an explicit CLAUDE_BIN, then login-shell PATH, then
// the current process PATH.
func ResolveClaudeBinary(env []string) (string, error) {
	return resolveBackendBinary(env, backendBinaryResolveSpec{
		EnvKeys:           []string{ClaudeBinaryEnv},
		DefaultBinaryName: "claude",
		NotFoundMessage:   "claude executable not found",
	})
}
