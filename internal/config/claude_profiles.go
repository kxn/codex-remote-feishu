package config

import (
	"crypto/sha1"
	"encoding/hex"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

const (
	ClaudeDefaultProfileID   = "default"
	ClaudeDefaultProfileName = "默认"

	ClaudeAuthModeInherit   = "inherit"
	ClaudeAuthModeAuthToken = "auth_token"
	ClaudeAuthModeProvider  = "provider"

	ClaudeBinaryEnv              = "CLAUDE_BIN"
	ClaudeConfigDirEnv           = "CLAUDE_CONFIG_DIR"
	ClaudeBaseURLEnv             = "ANTHROPIC_BASE_URL"
	ClaudeAuthTokenEnv           = "ANTHROPIC_AUTH_TOKEN"
	ClaudeModelEnv               = "ANTHROPIC_MODEL"
	ClaudeDefaultHaikuModelEnv   = "ANTHROPIC_DEFAULT_HAIKU_MODEL"
	ClaudeSubagentModelEnv       = "CLAUDE_CODE_SUBAGENT_MODEL"
	ClaudeEffortLevelEnv         = "CLAUDE_CODE_EFFORT_LEVEL"
	ClaudeMaxOutputTokensEnv     = "CLAUDE_CODE_MAX_OUTPUT_TOKENS"
	ClaudeDisableAdaptiveEnv     = "CLAUDE_CODE_DISABLE_ADAPTIVE_THINKING"
	ClaudeDisableThinkingEnv     = "CLAUDE_CODE_DISABLE_THINKING"
	ClaudeRuntimeProfileIDEnv    = "CODEX_REMOTE_CLAUDE_PROFILE_ID"
	ClaudeRuntimeSettingsJSONEnv = "CODEX_REMOTE_CLAUDE_SETTINGS_JSON"
	ClaudeAppendSystemPromptEnv  = "CODEX_REMOTE_CLAUDE_APPEND_SYSTEM_PROMPT"
	ClaudeAdditionalDirsEnv      = "CODEX_REMOTE_CLAUDE_ADD_DIRS"
)

var claudeProfileNonAuthLaunchEnvKeys = []string{
	ClaudeModelEnv,
	ClaudeDefaultHaikuModelEnv,
	ClaudeSubagentModelEnv,
	ClaudeMaxOutputTokensEnv,
	ClaudeAppendSystemPromptEnv,
}

var claudeProfileLaunchEnvKeys = append([]string{
	ClaudeBaseURLEnv,
	ClaudeAuthTokenEnv,
}, claudeProfileNonAuthLaunchEnvKeys...)

type ClaudeSettings struct {
	BinaryPath string                `json:"binaryPath,omitempty"`
	Profiles   []ClaudeProfileConfig `json:"profiles,omitempty"`
}

type ClaudeProfileConfig struct {
	ID              string `json:"id,omitempty"`
	Name            string `json:"name,omitempty"`
	AuthMode        string `json:"authMode,omitempty"`
	ProviderID      string `json:"providerId,omitempty"`
	BaseURL         string `json:"baseURL,omitempty"`
	AuthToken       string `json:"authToken,omitempty"`
	Model           string `json:"model,omitempty"`
	SmallModel      string `json:"smallModel,omitempty"`
	SubagentModel   string `json:"subagentModel,omitempty"`
	Instruction     string `json:"instruction,omitempty"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	VisionSupported bool   `json:"visionSupported,omitempty"`
	ContextWindow   int    `json:"contextWindow,omitempty"`
	MaxOutputTokens int    `json:"maxOutputTokens,omitempty"`
}

type ClaudeProfile struct {
	ClaudeProfileConfig
	BuiltIn bool
}

func BuiltInClaudeProfile() ClaudeProfile {
	return ClaudeProfile{
		BuiltIn: true,
		ClaudeProfileConfig: ClaudeProfileConfig{
			ID:       ClaudeDefaultProfileID,
			Name:     ClaudeDefaultProfileName,
			AuthMode: ClaudeAuthModeInherit,
		},
	}
}

func NormalizeClaudeAuthMode(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", ClaudeAuthModeInherit:
		return ClaudeAuthModeInherit
	case ClaudeAuthModeProvider:
		return ClaudeAuthModeProvider
	case "auth-token", "auth token", ClaudeAuthModeAuthToken, "token":
		return ClaudeAuthModeAuthToken
	default:
		return ClaudeAuthModeInherit
	}
}

func NormalizeClaudeReasoningEffort(value string) string {
	return state.NormalizeClaudeReasoningEffort(value)
}

func SplitClaudeExtendedContextSuffix(model string) (string, bool) {
	model = strings.TrimSpace(model)
	extended := false
	for strings.HasSuffix(strings.ToLower(model), "[1m]") {
		model = strings.TrimSpace(model[:len(model)-len("[1m]")])
		extended = true
	}
	return model, extended
}

func CanonicalClaudeProfileID(value string) string {
	return canonicalProfileID(value, '-')
}

func IsBuiltInClaudeProfileID(value string) bool {
	return CanonicalClaudeProfileID(value) == ClaudeDefaultProfileID
}

func ClaudeProfileIDFromName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if id := CanonicalClaudeProfileID(name); id != "" {
		return id
	}
	sum := sha1.Sum([]byte(name))
	return "profile-" + hex.EncodeToString(sum[:])[:12]
}

func NormalizeClaudeProfiles(profiles []ClaudeProfileConfig) []ClaudeProfileConfig {
	if len(profiles) == 0 {
		return nil
	}
	normalized := make([]ClaudeProfileConfig, 0, len(profiles))
	used := map[string]struct{}{
		ClaudeDefaultProfileID: {},
	}
	for _, profile := range profiles {
		authMode := NormalizeClaudeAuthMode(profile.AuthMode)
		providerID := strings.TrimSpace(profile.ProviderID)
		if strings.TrimSpace(profile.AuthMode) == "" && providerID != "" {
			authMode = ClaudeAuthModeProvider
		}
		baseURL := strings.TrimSpace(profile.BaseURL)
		authToken := strings.TrimSpace(profile.AuthToken)
		if authMode == ClaudeAuthModeInherit {
			providerID = ""
			baseURL = ""
			authToken = ""
		} else if providerID != "" {
			baseURL = ""
			authToken = ""
		}
		current := ClaudeProfileConfig{
			ID:              strings.TrimSpace(profile.ID),
			Name:            strings.TrimSpace(profile.Name),
			AuthMode:        authMode,
			ProviderID:      providerID,
			BaseURL:         baseURL,
			AuthToken:       authToken,
			Model:           strings.TrimSpace(profile.Model),
			SmallModel:      strings.TrimSpace(profile.SmallModel),
			SubagentModel:   strings.TrimSpace(profile.SubagentModel),
			Instruction:     strings.TrimSpace(profile.Instruction),
			ReasoningEffort: NormalizeClaudeReasoningEffort(profile.ReasoningEffort),
			VisionSupported: profile.VisionSupported,
			ContextWindow:   profile.ContextWindow,
			MaxOutputTokens: profile.MaxOutputTokens,
		}
		current.ID = nextClaudeProfileID(current.ID, current.Name, used)
		if strings.TrimSpace(current.Name) == "" {
			current.Name = current.ID
		}
		normalized = append(normalized, current)
	}
	return normalized
}

// ExpandClaudeProfile expands a stored Claude profile against cfg.ModelProviders.
func ExpandClaudeProfile(cfg AppConfig, profile ClaudeProfileConfig) (ClaudeProfileConfig, *ModelProviderConfig, string) {
	profile.AuthMode = NormalizeClaudeAuthMode(profile.AuthMode)
	profile.ProviderID = strings.TrimSpace(profile.ProviderID)
	if profile.AuthMode == ClaudeAuthModeInherit {
		profile.ProviderID = ""
		profile.BaseURL = ""
		profile.AuthToken = ""
		return profile, nil, ""
	}
	if profile.ProviderID == "" {
		return profile, nil, ""
	}
	profile.BaseURL = ""
	profile.AuthToken = ""
	provider, ok := FindModelProvider(cfg.ModelProviders, profile.ProviderID)
	if !ok {
		return profile, nil, "provider_not_found"
	}
	if !ModelProviderSupportsBackend(provider.Protocol, "claude") {
		return profile, &provider, "provider_protocol_incompatible"
	}
	profile.BaseURL = provider.BaseURL
	profile.AuthToken = provider.APIKey
	return profile, &provider, ""
}

func ListClaudeProfiles(cfg AppConfig) []ClaudeProfile {
	profiles := []ClaudeProfile{BuiltInClaudeProfile()}
	for _, profile := range NormalizeClaudeProfiles(cfg.Claude.Profiles) {
		expanded, _, _ := ExpandClaudeProfile(cfg, profile)
		profiles = append(profiles, ClaudeProfile{ClaudeProfileConfig: expanded})
	}
	return profiles
}

func IndexOfClaudeProfile(profiles []ClaudeProfileConfig, profileID string) int {
	profileID = CanonicalClaudeProfileID(profileID)
	if profileID == "" || profileID == ClaudeDefaultProfileID {
		return -1
	}
	for index, profile := range profiles {
		if CanonicalClaudeProfileID(profile.ID) == profileID {
			return index
		}
	}
	return -1
}

func ResolveClaudeProfile(cfg AppConfig, profileID string) (ClaudeProfile, bool) {
	profile, _, ok := ResolveClaudeProfileWithStatus(cfg, profileID)
	return profile, ok
}

func ResolveClaudeProfileWithStatus(cfg AppConfig, profileID string) (ClaudeProfile, string, bool) {
	profileID = CanonicalClaudeProfileID(profileID)
	if profileID == "" || profileID == ClaudeDefaultProfileID {
		return BuiltInClaudeProfile(), "", true
	}
	for _, profile := range NormalizeClaudeProfiles(cfg.Claude.Profiles) {
		if profile.ID == profileID {
			expanded, _, status := ExpandClaudeProfile(cfg, profile)
			return ClaudeProfile{ClaudeProfileConfig: expanded}, status, true
		}
	}
	return ClaudeProfile{}, "", false
}

func ApplyClaudeProfileLaunchEnv(baseEnv []string, profile ClaudeProfile) ([]string, error) {
	env := append([]string{}, baseEnv...)
	if profile.BuiltIn {
		return env, nil
	}
	if NormalizeClaudeAuthMode(profile.AuthMode) == ClaudeAuthModeInherit {
		env = envutil.RemovePlatform(env, claudeProfileNonAuthLaunchEnvKeys...)
	} else {
		env = envutil.RemovePlatform(env, claudeProfileLaunchEnvKeys...)
	}
	env = ApplyClaudeRuntimeSettingsEnv(env, ClaudeProfileRuntimeSettings(profile))
	return env, nil
}

func ApplyClaudeReasoningLaunchEnv(baseEnv []string, effort string) []string {
	return ApplyClaudeRuntimeSettingsEnv(baseEnv, ClaudeReasoningRuntimeSettings(effort))
}

func nextClaudeProfileID(id, name string, used map[string]struct{}) string {
	return nextCatalogID(CanonicalClaudeProfileID, "profile", id, name, used)
}
