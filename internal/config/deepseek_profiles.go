package config

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	DeepSeekDefaultProfileID   = state.DefaultDeepSeekProfileID
	DeepSeekDefaultProfileName = "本机默认"
	DeepSeekProfileLimit       = 50

	DeepSeekProviderDeepSeekOfficial    = "deepseek_official"
	DeepSeekProviderOpenAICompatible    = "openai_compatible"
	DeepSeekProviderAnthropicCompatible = "anthropic_compatible"

	DeepSeekSourceKindNative   = "native"
	DeepSeekSourceKindProvider = "provider"

	DeepSeekConfiguredBinaryEnv    = "CODEX_REMOTE_DEEPSEEK_BINARY"
	DeepSeekBinaryEnv              = "DSH_BIN"
	DeepSeekAltBinaryEnv           = "DEEPSEEK_BIN"
	DeepSeekHomeDirEnv             = "DSH_HOME"
	DeepSeekConfiguredHomeDirEnv   = "CODEX_REMOTE_DEEPSEEK_HOME_DIR"
	DeepSeekRuntimeProfileIDEnv    = "CODEX_REMOTE_DEEPSEEK_PROFILE_ID"
	DeepSeekRuntimeAccessModeEnv   = "CODEX_REMOTE_DEEPSEEK_RUNTIME_ACCESS_MODE"
	DeepSeekLaunchJSONEnv          = "CODEX_REMOTE_DEEPSEEK_LAUNCH_JSON"
	DeepSeekProfileAPIKeyEnv       = "CODEX_REMOTE_DSH_PROFILE_API_KEY"
	DeepSeekAppendSystemPromptEnv  = "CODEX_REMOTE_DEEPSEEK_APPEND_SYSTEM_PROMPT"
	DeepSeekModelEnv               = "CODEX_REMOTE_DEEPSEEK_MODEL"
	DeepSeekEffortEnv              = "CODEX_REMOTE_DEEPSEEK_EFFORT"
	DeepSeekTeamModeEnv            = "CODEX_REMOTE_DEEPSEEK_TEAM_MODE"
	DeepSeekDefaultOfficialModel   = "deepseek-v4-flash"
	DeepSeekMinimumNodeRequirement = "24.9.0"
)

type DeepSeekSettings struct {
	BinaryPath string                  `json:"binaryPath,omitempty"`
	HomeDir    string                  `json:"homeDir,omitempty"`
	Profiles   []DeepSeekProfileConfig `json:"profiles,omitempty"`
}

type DeepSeekProfileConfig struct {
	ID              string   `json:"id,omitempty"`
	Name            string   `json:"name,omitempty"`
	SourceKind      string   `json:"sourceKind,omitempty"`
	ProviderID      string   `json:"providerId,omitempty"`
	ProviderType    string   `json:"providerType,omitempty"`
	BaseURL         string   `json:"baseURL,omitempty"`
	APIKey          string   `json:"apiKey,omitempty"`
	Model           string   `json:"model,omitempty"`
	ExtraModels     []string `json:"extraModels,omitempty"`
	ThinkingFormat  string   `json:"thinkingFormat,omitempty"`
	Instruction     string   `json:"instruction,omitempty"`
	ReasoningEffort string   `json:"reasoningEffort,omitempty"`
	VisionSupported bool     `json:"visionSupported,omitempty"`
	ContextWindow   int      `json:"contextWindow,omitempty"`
	MaxOutputTokens int      `json:"maxOutputTokens,omitempty"`
}

type DeepSeekProfile struct {
	DeepSeekProfileConfig
	BuiltIn bool
}

func BuiltInDeepSeekProfile() DeepSeekProfile {
	return DeepSeekProfile{
		BuiltIn: true,
		DeepSeekProfileConfig: DeepSeekProfileConfig{
			ID:   DeepSeekDefaultProfileID,
			Name: DeepSeekDefaultProfileName,
		},
	}
}

func NormalizeDeepSeekProviderType(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", DeepSeekProviderDeepSeekOfficial, "official", "deepseek", "deepseek-official":
		return DeepSeekProviderDeepSeekOfficial
	case DeepSeekProviderOpenAICompatible, "openai", "openai-compatible", "openai-completions":
		return DeepSeekProviderOpenAICompatible
	case DeepSeekProviderAnthropicCompatible, "anthropic", "anthropic-compatible", "anthropic-messages":
		return DeepSeekProviderAnthropicCompatible
	default:
		return ""
	}
}

func NormalizeDeepSeekReasoningEffort(value string) string {
	return state.NormalizeDeepSeekReasoningEffort(value)
}

func CanonicalDeepSeekProfileID(value string) string {
	return canonicalProfileID(value, '-')
}

func IsBuiltInDeepSeekProfileID(value string) bool {
	return CanonicalDeepSeekProfileID(value) == DeepSeekDefaultProfileID
}

func DeepSeekProfileIDFromName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if id := CanonicalDeepSeekProfileID(name); id != "" {
		return id
	}
	sum := sha1.Sum([]byte(name))
	return "profile-" + hex.EncodeToString(sum[:])[:12]
}

func normalizeDeepSeekExtraModels(primary string, extras []string) []string {
	primary = strings.TrimSpace(primary)
	seen := map[string]struct{}{}
	if primary != "" {
		seen[primary] = struct{}{}
	}
	var out []string
	for _, raw := range extras {
		m := strings.TrimSpace(raw)
		if m == "" {
			continue
		}
		if _, dup := seen[m]; dup {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	return out
}

// NormalizeDeepSeekSourceKind normalizes DeepSeek profile source kind to native or provider.
func NormalizeDeepSeekSourceKind(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case DeepSeekSourceKindNative:
		return DeepSeekSourceKindNative
	default:
		return DeepSeekSourceKindProvider
	}
}

func NormalizeDeepSeekProfileConfig(profile DeepSeekProfileConfig) DeepSeekProfileConfig {
	sourceKind := NormalizeDeepSeekSourceKind(profile.SourceKind)
	providerID := strings.TrimSpace(profile.ProviderID)
	providerType := NormalizeDeepSeekProviderType(profile.ProviderType)
	baseURL := strings.TrimRight(strings.TrimSpace(profile.BaseURL), "/")
	apiKey := strings.TrimSpace(profile.APIKey)
	contextWindow := profile.ContextWindow
	if contextWindow < 0 {
		contextWindow = 0
	}
	maxOutputTokens := profile.MaxOutputTokens
	if maxOutputTokens < 0 {
		maxOutputTokens = 0
	}
	model := strings.TrimSpace(profile.Model)
	thinkingFormat := strings.ToLower(strings.TrimSpace(profile.ThinkingFormat))
	if thinkingFormat != "deepseek" && thinkingFormat != "openai" && thinkingFormat != "qwen" {
		thinkingFormat = ""
	}
	if sourceKind == DeepSeekSourceKindNative {
		providerID = ""
		providerType = ""
		baseURL = ""
		apiKey = ""
		thinkingFormat = ""
	} else if providerID != "" {
		providerType = ""
		baseURL = ""
		apiKey = ""
	} else if providerType == "" {
		providerType = DeepSeekProviderDeepSeekOfficial
	}
	return DeepSeekProfileConfig{
		ID:              strings.TrimSpace(profile.ID),
		Name:            strings.TrimSpace(profile.Name),
		SourceKind:      sourceKind,
		ProviderID:      providerID,
		ProviderType:    providerType,
		BaseURL:         baseURL,
		APIKey:          apiKey,
		Model:           model,
		ExtraModels:     normalizeDeepSeekExtraModels(model, profile.ExtraModels),
		ThinkingFormat:  thinkingFormat,
		Instruction:     strings.TrimSpace(profile.Instruction),
		ReasoningEffort: NormalizeDeepSeekReasoningEffort(profile.ReasoningEffort),
		VisionSupported: profile.VisionSupported,
		ContextWindow:   contextWindow,
		MaxOutputTokens: maxOutputTokens,
	}
}

func NormalizeDeepSeekProfiles(profiles []DeepSeekProfileConfig) []DeepSeekProfileConfig {
	if len(profiles) == 0 {
		return nil
	}
	normalized := make([]DeepSeekProfileConfig, 0, len(profiles))
	used := map[string]struct{}{
		DeepSeekDefaultProfileID: {},
	}
	for _, profile := range profiles {
		current := NormalizeDeepSeekProfileConfig(profile)
		if current.SourceKind != DeepSeekSourceKindNative && current.ProviderID != "" {
			current.ProviderType = ""
			current.BaseURL = ""
			current.APIKey = ""
		}
		current.ID = nextDeepSeekProfileID(current.ID, current.Name, used)
		if current.Name == "" {
			current.Name = current.ID
		}
		normalized = append(normalized, current)
	}
	return normalized
}

func ValidateDeepSeekProfiles(profiles []DeepSeekProfileConfig) error {
	if len(profiles) > DeepSeekProfileLimit {
		return fmt.Errorf("deepseek profile catalog limit (%d) exceeded", DeepSeekProfileLimit)
	}
	seenNames := map[string]struct{}{
		strings.ToLower(DeepSeekDefaultProfileName): {},
		DeepSeekDefaultProfileID:                    {},
	}
	for _, p := range NormalizeDeepSeekProfiles(profiles) {
		if utf8.RuneCountInString(p.Name) > 80 {
			return fmt.Errorf("deepseek profile %q name exceeds 80 characters", p.Name)
		}
		key := strings.ToLower(strings.TrimSpace(p.Name))
		if _, exists := seenNames[key]; exists {
			return fmt.Errorf("deepseek profile name %q already exists", p.Name)
		}
		seenNames[key] = struct{}{}
		if p.SourceKind == DeepSeekSourceKindNative {
			continue
		}
		if p.ProviderID != "" {
			if len(p.ProviderID) > 128 || hasUnsafeProfileText(p.ProviderID) {
				return fmt.Errorf("deepseek profile %q has invalid providerId", p.Name)
			}
			continue
		}
		if p.BaseURL != "" {
			parsed, err := url.Parse(p.BaseURL)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || strings.TrimSpace(parsed.Host) == "" {
				return fmt.Errorf("deepseek profile %q has invalid baseURL %q", p.Name, p.BaseURL)
			}
		}
		if (p.ProviderType == DeepSeekProviderOpenAICompatible || p.ProviderType == DeepSeekProviderAnthropicCompatible) && p.BaseURL == "" {
			return fmt.Errorf("deepseek profile %q requires baseURL for %s", p.Name, p.ProviderType)
		}
		if (p.ProviderType == DeepSeekProviderOpenAICompatible || p.ProviderType == DeepSeekProviderAnthropicCompatible) && p.Model == "" {
			return fmt.Errorf("deepseek profile %q requires model for %s", p.Name, p.ProviderType)
		}
	}
	return nil
}

// ExpandDeepSeekProfile resolves a stored DeepSeek profile against cfg.ModelProviders.
func ExpandDeepSeekProfile(cfg AppConfig, profile DeepSeekProfileConfig) (DeepSeekProfileConfig, *ModelProviderConfig, string) {
	profile = NormalizeDeepSeekProfileConfig(profile)
	if profile.SourceKind == DeepSeekSourceKindNative {
		return profile, nil, ""
	}
	if profile.ProviderID == "" {
		if (profile.ProviderType == DeepSeekProviderOpenAICompatible || profile.ProviderType == DeepSeekProviderAnthropicCompatible) &&
			(profile.BaseURL == "" || profile.Model == "") {
			return profile, nil, "profile_definition_incomplete"
		}
		return profile, nil, ""
	}
	// 始终先清除内联残余字段，避免 provider 缺失或不兼容时误用旧凭据。
	profile.ProviderType = ""
	profile.BaseURL = ""
	profile.APIKey = ""
	provider, ok := FindModelProvider(cfg.ModelProviders, profile.ProviderID)
	if !ok {
		return profile, nil, "provider_not_found"
	}
	if !ModelProviderSupportsBackend(provider.Protocol, "deepseek") {
		return profile, &provider, "provider_protocol_incompatible"
	}
	switch provider.Protocol {
	case ModelProviderProtocolOpenAIChat:
		profile.ProviderType = DeepSeekProviderOpenAICompatible
	case ModelProviderProtocolAnthropicMessages:
		profile.ProviderType = DeepSeekProviderAnthropicCompatible
	case ModelProviderProtocolLegacyDeepSeekOfficial:
		profile.ProviderType = DeepSeekProviderDeepSeekOfficial
	}
	profile.BaseURL = provider.BaseURL
	profile.APIKey = provider.APIKey
	mergedExtras := append(append([]string(nil), profile.ExtraModels...), provider.ExtraModels...)
	profile.ExtraModels = normalizeDeepSeekExtraModels(profile.Model, mergedExtras)
	if (profile.ProviderType == DeepSeekProviderOpenAICompatible || profile.ProviderType == DeepSeekProviderAnthropicCompatible) &&
		(profile.BaseURL == "" || profile.Model == "") {
		return profile, &provider, "profile_definition_incomplete"
	}
	return profile, &provider, ""
}

func ListDeepSeekProfiles(cfg AppConfig) []DeepSeekProfile {
	profiles := []DeepSeekProfile{BuiltInDeepSeekProfile()}
	for _, profile := range NormalizeDeepSeekProfiles(cfg.DeepSeek.Profiles) {
		expanded, _, _ := ExpandDeepSeekProfile(cfg, profile)
		profiles = append(profiles, DeepSeekProfile{DeepSeekProfileConfig: expanded})
	}
	return profiles
}

func IndexOfDeepSeekProfile(profiles []DeepSeekProfileConfig, profileID string) int {
	profileID = CanonicalDeepSeekProfileID(profileID)
	if profileID == "" || profileID == DeepSeekDefaultProfileID {
		return -1
	}
	for index, profile := range profiles {
		if CanonicalDeepSeekProfileID(profile.ID) == profileID {
			return index
		}
	}
	return -1
}

func ResolveDeepSeekProfile(cfg AppConfig, profileID string) (DeepSeekProfile, bool) {
	profile, _, ok := ResolveDeepSeekProfileWithStatus(cfg, profileID)
	return profile, ok
}

func ResolveDeepSeekProfileWithStatus(cfg AppConfig, profileID string) (DeepSeekProfile, string, bool) {
	profileID = CanonicalDeepSeekProfileID(profileID)
	if profileID == "" || profileID == DeepSeekDefaultProfileID {
		return BuiltInDeepSeekProfile(), "", true
	}
	for _, profile := range NormalizeDeepSeekProfiles(cfg.DeepSeek.Profiles) {
		if CanonicalDeepSeekProfileID(profile.ID) == profileID {
			expanded, _, status := ExpandDeepSeekProfile(cfg, profile)
			return DeepSeekProfile{DeepSeekProfileConfig: expanded}, status, true
		}
	}
	return DeepSeekProfile{}, "", false
}

func nextDeepSeekProfileID(id, name string, used map[string]struct{}) string {
	return nextCatalogID(CanonicalDeepSeekProfileID, "profile", id, name, used)
}

// ResolveDeepSeekHomeDir resolves the DSH_HOME directory with precedence:
// CODEX_REMOTE_DEEPSEEK_HOME_DIR > DSH_HOME > config.deepSeek.homeDir > ~/.dsh.
func ResolveDeepSeekHomeDir(env []string, configured string) string {
	raw := xutil.FirstNonEmpty(
		strings.TrimSpace(lookupPlatformEnvOrEmpty(env, DeepSeekConfiguredHomeDirEnv)),
		strings.TrimSpace(lookupPlatformEnvOrEmpty(env, DeepSeekHomeDirEnv)),
		strings.TrimSpace(configured),
	)
	home := homeDirFromEnv(env)
	if raw == "" {
		if home == "" {
			return ""
		}
		return filepath.Join(home, ".dsh")
	}
	if (strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`)) && home != "" {
		raw = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(raw, "~/"), `~\`))
	}
	return filepath.Clean(raw)
}

func deepSeekBinaryResolveSpec(configuredBinary string) backendBinaryResolveSpec {
	return backendBinaryResolveSpec{
		EnvKeys:              []string{DeepSeekConfiguredBinaryEnv, DeepSeekBinaryEnv, DeepSeekAltBinaryEnv},
		ConfiguredBinary:     configuredBinary,
		ConfigFieldLabel:     "deepSeek.binaryPath",
		DefaultBinaryName:    "dsh",
		SymbolicDefaultNames: []string{"dsh", "dsh.exe", "dsh.cmd"},
		ExtraFallbackDirs: func(env []string) string {
			home := homeDirFromEnv(env)
			var dirs []string
			if home != "" {
				dirs = append(dirs,
					filepath.Join(home, ".local", "bin"),
					filepath.Join(home, ".npm-global", "bin"),
				)
			}
			if runtime.GOOS == "windows" {
				if appData := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "APPDATA")); appData != "" {
					dirs = append(dirs, filepath.Join(appData, "npm"))
				}
				if home != "" {
					dirs = append(dirs, filepath.Join(home, "scoop", "shims"))
				}
			} else if runtime.GOOS == "darwin" && home != "" && !isTempTestHome(home) {
				dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
			}
			return strings.Join(dirs, string(os.PathListSeparator))
		},
		NotFoundMessage: "deepseek harness (dsh) executable not found",
	}
}

func ResolveDeepSeekBinary(env []string, configuredBinary string) (string, error) {
	return resolveBackendBinary(env, deepSeekBinaryResolveSpec(configuredBinary))
}

func ResolveDeepSeekBinaryDetailed(env []string, configuredBinary string) (ResolvedBackendBinary, error) {
	return resolveBackendBinaryDetailed(env, deepSeekBinaryResolveSpec(configuredBinary))
}

func ResolveDeepSeekBinaryWithStaleFallback(env []string, configuredBinary string) (ResolvedBackendBinary, error) {
	return resolveBackendBinaryWithStaleFallback(env, deepSeekBinaryResolveSpec(configuredBinary))
}
