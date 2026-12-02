package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	AntigravityConfiguredBinaryEnv    = "CODEX_REMOTE_ANTIGRAVITY_BINARY"
	AntigravityBinaryEnv              = "AGY_BIN"
	AntigravityAltBinaryEnv           = "ANTIGRAVITY_BIN"
	AntigravityStateDBEnv             = "CODEX_REMOTE_ANTIGRAVITY_STATE_DB"
	AntigravityAppendSystemPromptEnv  = "CODEX_REMOTE_ANTIGRAVITY_APPEND_SYSTEM_PROMPT"
	AntigravityRuleDirEnv             = "CODEX_REMOTE_ANTIGRAVITY_RULE_DIR"
	AntigravityAdditionalDirsEnv      = "CODEX_REMOTE_ANTIGRAVITY_ADD_DIRS"
	AntigravityPromptInjectionModeEnv = "CODEX_REMOTE_ANTIGRAVITY_PROMPT_INJECTION_MODE"
	AntigravityModelEnv               = "CODEX_REMOTE_ANTIGRAVITY_MODEL"
	AntigravityEffortEnv              = "CODEX_REMOTE_ANTIGRAVITY_EFFORT"
	AntigravityRuntimeProfileIDEnv    = "CODEX_REMOTE_ANTIGRAVITY_PROFILE_ID"
	AntigravityRuntimeAccessModeEnv   = "CODEX_REMOTE_ANTIGRAVITY_RUNTIME_ACCESS_MODE"

	AntigravityPromptInjectionRuleFile = "rule_file"
	AntigravityPromptInjectionAppend   = "system_prompt_append"
)

type AntigravitySettings struct {
	BinaryPath          string                     `json:"binaryPath,omitempty"`
	StateDBPath         string                     `json:"stateDbPath,omitempty"`
	PromptInjectionMode string                     `json:"promptInjectionMode,omitempty"`
	Profiles            []AntigravityProfileConfig `json:"profiles,omitempty"`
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
	val, ok := lookupPlatformEnv(env, AntigravityPromptInjectionModeEnv)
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

func antigravityBinaryResolveSpec(configuredBinary string) backendBinaryResolveSpec {
	return backendBinaryResolveSpec{
		EnvKeys:              []string{AntigravityConfiguredBinaryEnv, AntigravityBinaryEnv, AntigravityAltBinaryEnv},
		ConfiguredBinary:     configuredBinary,
		ConfigFieldLabel:     "antigravity.binaryPath",
		DefaultBinaryName:    "agy",
		SymbolicDefaultNames: []string{"agy", "agy.exe", "agy.cmd", "antigravity", "antigravity.exe", "antigravity.cmd"},
		ExtraFallbackDirs: func(env []string) string {
			home := homeDirFromEnv(env)
			var dirs []string
			if home != "" {
				dirs = append(dirs,
					filepath.Join(home, ".local", "bin"),
					filepath.Join(home, ".antigravity", "bin"),
					filepath.Join(home, ".antigravity", "antigravity", "bin"),
				)
			}
			if runtime.GOOS == "windows" {
				if localAppData := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "LOCALAPPDATA")); localAppData != "" {
					dirs = append(dirs, filepath.Join(localAppData, "Programs", "Antigravity", "bin"))
				}
			} else if runtime.GOOS == "darwin" && home != "" {
				dirs = append(dirs, filepath.Join(home, "Applications", "Antigravity.app", "Contents", "Resources", "app", "bin"))
				if !isTempTestHome(home) {
					dirs = append(dirs,
						"/Applications/Antigravity.app/Contents/Resources/app/bin",
						"/opt/homebrew/bin",
						"/usr/local/bin",
					)
				}
			}
			return strings.Join(dirs, string(os.PathListSeparator))
		},
		NotFoundMessage: "antigravity (agy) executable not found",
	}
}

// ResolveAntigravityBinary resolves the `agy` executable for daemon-owned
// launches. It checks CODEX_REMOTE_ANTIGRAVITY_BINARY, AGY_BIN,
// ANTIGRAVITY_BIN, antigravity.binaryPath, login-shell PATH, current process
// PATH, and common per-user install bins.
func ResolveAntigravityBinary(env []string, configuredBinary string) (string, error) {
	return resolveBackendBinary(env, antigravityBinaryResolveSpec(configuredBinary))
}

// ResolveAntigravityBinaryDetailed resolves `agy` together with resolution source
// and canonical real path.
func ResolveAntigravityBinaryDetailed(env []string, configuredBinary string) (ResolvedBackendBinary, error) {
	return resolveBackendBinaryDetailed(env, antigravityBinaryResolveSpec(configuredBinary))
}

// ResolveAntigravityBinaryWithStaleFallback resolves `agy` while gracefully falling
// back to shell/process PATH when an explicit configured path no longer exists on disk.
func ResolveAntigravityBinaryWithStaleFallback(env []string, configuredBinary string) (ResolvedBackendBinary, error) {
	return resolveBackendBinaryWithStaleFallback(env, antigravityBinaryResolveSpec(configuredBinary))
}
