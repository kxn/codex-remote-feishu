package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	claudeNativeUnconfiguredStatus   = "claude_native_unconfigured"
	codexNativeUnconfiguredStatus    = "codex_native_unconfigured"
	openCodeNativeUnconfiguredStatus = "opencode_native_unconfigured"
)

var claudeAuthEnvKeys = []string{
	"ANTHROPIC_API_KEY",
	config.ClaudeAuthTokenEnv,
	"CLAUDE_CODE_USE_BEDROCK",
	"CLAUDE_CODE_USE_VERTEX",
	"CLAUDE_CODE_USE_FOUNDRY",
}

var openCodeAuthEnvKeys = []string{
	"OPENCODE_CONFIG",
	config.OpenCodeConfigContentEnv,
	config.OpenCodeAuthContentEnv,
	"OPENAI_API_KEY",
	"ANTHROPIC_API_KEY",
	"GEMINI_API_KEY",
	"GOOGLE_GENERATIVE_AI_API_KEY",
	"DEEPSEEK_API_KEY",
	"OPENROUTER_API_KEY",
}

func anyEnvKeyNonEmpty(env []string, keys ...string) bool {
	for _, key := range keys {
		if strings.TrimSpace(envutil.LookupOrEmpty(env, key)) != "" {
			return true
		}
	}
	return false
}

func nonEmptyTrimmedFile(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return len(bytes.TrimSpace(raw)) > 0
}

func probeClaudeNativeAvailability(baseEnv []string) (bool, string) {
	if anyEnvKeyNonEmpty(baseEnv, claudeAuthEnvKeys...) {
		return true, ""
	}
	configDir := strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, config.ClaudeConfigDirEnv))
	homeDir := xutil.FirstNonEmpty(strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, "HOME")), strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, "USERPROFILE")))
	if configDir == "" && homeDir == "" {
		// Preserve unprobed compatibility when callers construct test environments
		// without HOME or CLAUDE_CONFIG_DIR.
		return true, ""
	}
	if configDir == "" {
		configDir = filepath.Join(homeDir, ".claude")
	}
	if claudeSettingsHasAuth(filepath.Join(configDir, "settings.json")) {
		return true, ""
	}
	if nonEmptyTrimmedFile(filepath.Join(configDir, ".credentials.json")) {
		return true, ""
	}
	for _, candidate := range []string{
		filepath.Join(homeDir, ".claude.json"),
		filepath.Join(configDir, ".claude.json"),
	} {
		if homeDir == "" && candidate == filepath.Join(homeDir, ".claude.json") {
			continue
		}
		if claudeUserConfigHasOAuthAccount(candidate) {
			return true, ""
		}
	}
	if runtime.GOOS == "darwin" {
		// Claude Code stores OAuth tokens in the macOS Keychain when logged in
		// without writing plaintext .credentials.json or settings auth env vars.
		return true, ""
	}
	return false, claudeNativeUnconfiguredStatus
}

func claudeSettingsHasAuth(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	if helper, ok := doc["apiKeyHelper"].(string); ok && strings.TrimSpace(helper) != "" {
		return true
	}
	envMap, _ := doc["env"].(map[string]any)
	for _, key := range claudeAuthEnvKeys {
		if value, ok := envMap[key].(string); ok && strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

func claudeUserConfigHasOAuthAccount(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	account, ok := doc["oauthAccount"]
	if !ok || account == nil {
		return false
	}
	if m, ok := account.(map[string]any); ok {
		return len(m) > 0
	}
	return true
}

func probeCodexNativeAvailability(
	baseEnv []string,
	evidence state.CodexNativeConnectionEvidence,
	reservedEnvKeys []string,
	oauth state.CodexOAuthProfileState,
	oauthPresent bool,
) (bool, string) {
	if strings.TrimSpace(evidence.ModelProviderID) != "" {
		return true, ""
	}
	if oauthPresent && strings.TrimSpace(oauth.Status) == "detected" && strings.TrimSpace(oauth.AvailabilityCode) == "" {
		return true, ""
	}
	if strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, "OPENAI_API_KEY")) != "" || anyEnvKeyNonEmpty(baseEnv, reservedEnvKeys...) {
		return true, ""
	}
	codexHome := strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, "CODEX_HOME"))
	homeDir := xutil.FirstNonEmpty(strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, "HOME")), strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, "USERPROFILE")))
	if codexHome == "" && homeDir == "" {
		return true, ""
	}
	if codexHome == "" {
		codexHome = filepath.Join(homeDir, ".codex")
	}
	if nonEmptyTrimmedFile(filepath.Join(codexHome, "auth.json")) || nonEmptyTrimmedFile(filepath.Join(codexHome, "config.toml")) {
		return true, ""
	}
	return false, codexNativeUnconfiguredStatus
}

func probeOpenCodeNativeAvailability(baseEnv []string) (bool, string) {
	if anyEnvKeyNonEmpty(baseEnv, openCodeAuthEnvKeys...) {
		return true, ""
	}
	xdgConfig := strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, "XDG_CONFIG_HOME"))
	xdgData := strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, "XDG_DATA_HOME"))
	homeDir := xutil.FirstNonEmpty(strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, "HOME")), strings.TrimSpace(envutil.LookupOrEmpty(baseEnv, "USERPROFILE")))
	if xdgConfig == "" && xdgData == "" && homeDir == "" {
		return true, ""
	}
	configDir := xdgConfig
	if configDir == "" && homeDir != "" {
		configDir = filepath.Join(homeDir, ".config")
	}
	dataDir := xdgData
	if dataDir == "" && homeDir != "" {
		dataDir = filepath.Join(homeDir, ".local", "share")
	}
	if configDir != "" {
		if nonEmptyTrimmedFile(filepath.Join(configDir, "opencode", "opencode.json")) ||
			nonEmptyTrimmedFile(filepath.Join(configDir, "opencode", "opencode.jsonc")) {
			return true, ""
		}
	}
	if dataDir != "" && nonEmptyTrimmedFile(filepath.Join(dataDir, "opencode", "auth.json")) {
		return true, ""
	}
	return false, openCodeNativeUnconfiguredStatus
}
