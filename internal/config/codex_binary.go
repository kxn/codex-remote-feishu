package config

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
		FallbackResolver:     fallback,
		NotFoundMessage:      "codex executable not found",
	}
}

// ResolveCodexBinary resolves the Codex CLI executable using unified precedence:
// CODEX_REAL_BINARY > explicit wrapper.codexRealBinary > fresh user-shell PATH >
// process PATH > optional fallback (e.g. VS Code bundle).
func ResolveCodexBinary(env []string, configuredBinary string, fallback CodexFallbackResolver) (string, error) {
	return resolveBackendBinary(env, codexBinaryResolveSpec(configuredBinary, fallback))
}

// ResolveCodexBinaryDetailed resolves the Codex executable together with its
// resolution source and canonical symlink target.
func ResolveCodexBinaryDetailed(env []string, configuredBinary string, fallback CodexFallbackResolver) (ResolvedBackendBinary, error) {
	return resolveBackendBinaryDetailed(env, codexBinaryResolveSpec(configuredBinary, fallback))
}

// ResolveCodexBinaryWithStaleFallback resolves Codex while gracefully falling
// back to shell/process PATH when an explicit configured path no longer exists on disk.
func ResolveCodexBinaryWithStaleFallback(env []string, configuredBinary string, fallback CodexFallbackResolver) (ResolvedBackendBinary, error) {
	return resolveBackendBinaryWithStaleFallback(env, codexBinaryResolveSpec(configuredBinary, fallback))
}
