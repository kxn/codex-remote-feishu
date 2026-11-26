package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	AntigravityConfiguredBinaryEnv   = "CODEX_REMOTE_ANTIGRAVITY_BINARY"
	AntigravityBinaryEnv             = "AGY_BIN"
	AntigravityAltBinaryEnv          = "ANTIGRAVITY_BIN"
	AntigravityStateDBEnv            = "CODEX_REMOTE_ANTIGRAVITY_STATE_DB"
	AntigravityAppendSystemPromptEnv = "CODEX_REMOTE_ANTIGRAVITY_APPEND_SYSTEM_PROMPT"
	AntigravityModelEnv              = "CODEX_REMOTE_ANTIGRAVITY_MODEL"
	AntigravityEffortEnv             = "CODEX_REMOTE_ANTIGRAVITY_EFFORT"
	AntigravityRuntimeAccessModeEnv  = "CODEX_REMOTE_ANTIGRAVITY_RUNTIME_ACCESS_MODE"
)

type AntigravitySettings struct {
	BinaryPath  string `json:"binaryPath,omitempty"`
	StateDBPath string `json:"stateDbPath,omitempty"`
}

// ResolveAntigravityBinary resolves the `agy` executable for daemon-owned
// launches. It checks CODEX_REMOTE_ANTIGRAVITY_BINARY, AGY_BIN,
// ANTIGRAVITY_BIN, antigravity.binaryPath, login-shell PATH, current process
// PATH, and common per-user install bins.
func ResolveAntigravityBinary(env []string, configuredBinary string) (string, error) {
	env = ensureHomeEnv(append([]string{}, env...))
	for _, envName := range []string{AntigravityConfiguredBinaryEnv, AntigravityBinaryEnv, AntigravityAltBinaryEnv} {
		if configured, ok := lookupEnvValue(env, envName); ok && strings.TrimSpace(configured) != "" {
			resolved, err := resolveNamedBinaryCandidate(env, configured)
			if err != nil {
				return "", fmt.Errorf("resolve %s %q: %w", envName, strings.TrimSpace(configured), err)
			}
			return resolved, nil
		}
	}
	if configured := strings.TrimSpace(configuredBinary); configured != "" {
		resolved, err := resolveNamedBinaryCandidate(env, configured)
		if err != nil {
			return "", fmt.Errorf("resolve antigravity.binaryPath %q: %w", configured, err)
		}
		return resolved, nil
	}
	if resolved, err := resolveExecutableFromShellPATH(env, "agy"); err == nil && strings.TrimSpace(resolved) != "" {
		return resolved, nil
	}
	if resolved, err := resolveExecutableFromEnvPATH(env, "agy"); err == nil && strings.TrimSpace(resolved) != "" {
		return resolved, nil
	}
	if home := strings.TrimSpace(lookupEnvValueOrEmpty(env, "HOME")); home != "" {
		fallbackDirs := strings.Join([]string{
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".antigravity", "bin"),
		}, string(os.PathListSeparator))
		if resolved, err := resolveExecutableFromPATHValue("agy", fallbackDirs, lookupEnvValueOrEmpty(env, "PATHEXT")); err == nil && strings.TrimSpace(resolved) != "" {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("antigravity (agy) executable not found")
}
