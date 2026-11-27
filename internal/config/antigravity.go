package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	AntigravityConfiguredBinaryEnv    = "CODEX_REMOTE_ANTIGRAVITY_BINARY"
	AntigravityBinaryEnv              = "AGY_BIN"
	AntigravityAltBinaryEnv           = "ANTIGRAVITY_BIN"
	AntigravityStateDBEnv             = "CODEX_REMOTE_ANTIGRAVITY_STATE_DB"
	AntigravityAppendSystemPromptEnv  = "CODEX_REMOTE_ANTIGRAVITY_APPEND_SYSTEM_PROMPT"
	AntigravityRuleDirEnv             = "CODEX_REMOTE_ANTIGRAVITY_RULE_DIR"
	AntigravityPromptInjectionModeEnv = "CODEX_REMOTE_ANTIGRAVITY_PROMPT_INJECTION_MODE"
	AntigravityModelEnv               = "CODEX_REMOTE_ANTIGRAVITY_MODEL"
	AntigravityEffortEnv              = "CODEX_REMOTE_ANTIGRAVITY_EFFORT"
	AntigravityRuntimeAccessModeEnv   = "CODEX_REMOTE_ANTIGRAVITY_RUNTIME_ACCESS_MODE"

	AntigravityPromptInjectionRuleFile = "rule_file"
	AntigravityPromptInjectionAppend   = "system_prompt_append"
)

type AntigravitySettings struct {
	BinaryPath          string `json:"binaryPath,omitempty"`
	StateDBPath         string `json:"stateDbPath,omitempty"`
	PromptInjectionMode string `json:"promptInjectionMode,omitempty"`
}

// NormalizeAntigravityPromptInjectionMode normalizes Antigravity role/system
// prompt injection modes, returning "" for unrecognized or empty inputs.
func NormalizeAntigravityPromptInjectionMode(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case AntigravityPromptInjectionRuleFile, "rule-file", "rulefile", "rules", "file":
		return AntigravityPromptInjectionRuleFile
	case AntigravityPromptInjectionAppend, "system-prompt-append", "append", "meta":
		return AntigravityPromptInjectionAppend
	default:
		return ""
	}
}

// EnvAntigravityPromptInjectionMode returns the normalized prompt injection
// mode configured in env, or "" if unset or invalid.
func EnvAntigravityPromptInjectionMode(env []string) string {
	val, ok := lookupEnvValue(env, AntigravityPromptInjectionModeEnv)
	if !ok {
		return ""
	}
	return NormalizeAntigravityPromptInjectionMode(val)
}

// EffectiveAntigravityPromptInjectionMode resolves the active Antigravity
// prompt injection mode with precedence: env > config > rule_file (default).
func EffectiveAntigravityPromptInjectionMode(env []string, configured string) string {
	if fromEnv := EnvAntigravityPromptInjectionMode(env); fromEnv != "" {
		return fromEnv
	}
	if fromCfg := NormalizeAntigravityPromptInjectionMode(configured); fromCfg != "" {
		return fromCfg
	}
	return AntigravityPromptInjectionRuleFile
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
