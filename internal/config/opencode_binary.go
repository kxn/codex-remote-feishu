package config

// ResolveOpenCodeBinary resolves the OpenCode executable for daemon-owned
// launches. It prefers OPENCODE_BIN, then config openCode.binaryPath, then
// login-shell PATH, then the current process PATH.
func ResolveOpenCodeBinary(env []string, configuredBinary string) (string, error) {
	return resolveBackendBinary(env, backendBinaryResolveSpec{
		EnvKeys:           []string{OpenCodeBinaryEnv},
		ConfiguredBinary:  configuredBinary,
		ConfigFieldLabel:  "openCode.binaryPath",
		DefaultBinaryName: "opencode",
		NotFoundMessage:   "opencode executable not found",
	})
}
