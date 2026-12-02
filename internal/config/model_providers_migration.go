package config

import (
	"net/url"
	"strings"
	"unicode/utf8"
)

type modelProviderDedupKey struct {
	Protocol string
	BaseURL  string
	APIKey   string
}

// MigrateModelProvidersV2 extracts inline API provider credentials/endpoints from
// v1 Codex, Claude, OpenCode, DeepSeek, and VisionAssist settings into
// AppConfig.ModelProviders and links them via ProviderID.
// For Codex and OpenCode revisioned profiles, it appends a new revision rather
// than mutating historical revisions so monotonic generation validation holds.
func MigrateModelProvidersV2(cfg AppConfig) (AppConfig, bool) {
	changed := false
	providers := append([]ModelProviderConfig{}, cfg.ModelProviders...)
	usedIDs := make(map[string]struct{}, len(providers))
	byKey := make(map[modelProviderDedupKey]ModelProviderConfig, len(providers))
	for _, raw := range providers {
		norm := NormalizeModelProviderConfig(raw)
		if norm.ID == "" {
			continue
		}
		usedIDs[norm.ID] = struct{}{}
		byKey[providerDedupKeyFor(norm.Protocol, norm.BaseURL, norm.APIKey)] = norm
	}

	ensureProvider := func(preferredName, protocol, baseURL, apiKey string) (ModelProviderConfig, bool) {
		protocol = NormalizeModelProviderProtocol(protocol)
		if protocol == "" {
			return ModelProviderConfig{}, false
		}
		baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
		apiKey = strings.TrimSpace(apiKey)
		if ModelProviderRequiresBaseURL(protocol) && baseURL == "" {
			return ModelProviderConfig{}, false
		}
		key := providerDedupKeyFor(protocol, baseURL, apiKey)
		if existing, ok := byKey[key]; ok {
			return existing, true
		}
		if len(providers) >= ModelProviderLimit {
			return ModelProviderConfig{}, false
		}
		name := uniqueMigratedProviderName(providers, preferredName, baseURL, protocol)
		if err := validateModelProviderFields(ModelProviderConfig{
			Name:     name,
			Protocol: protocol,
			BaseURL:  baseURL,
			APIKey:   apiKey,
		}, true); err != nil {
			return ModelProviderConfig{}, false
		}
		id, err := newRandomProfileID("model provider", "mp_", usedIDs)
		if err != nil {
			return ModelProviderConfig{}, false
		}
		usedIDs[id] = struct{}{}
		created := ModelProviderConfig{
			ID:                   id,
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Name:                 name,
			Protocol:             protocol,
			BaseURL:              baseURL,
			APIKey:               apiKey,
		}
		providers = append(providers, created)
		byKey[key] = created
		changed = true
		return created, true
	}

	// 1. Codex API profiles
	for i := range cfg.Codex.Profiles {
		record := cfg.Codex.Profiles[i]
		current, ok := CurrentCodexAPIProfile(record)
		if !ok || normalizeCodexPersistedProfileKind(current.Kind) != CodexProfileKindAPI || strings.TrimSpace(current.ProviderID) != "" {
			continue
		}
		if strings.TrimSpace(current.BaseURL) == "" && current.APIKey == "" {
			continue
		}
		mp, ok := ensureProvider(current.Name, ModelProviderProtocolOpenAIResponses, current.BaseURL, current.APIKey)
		if !ok {
			continue
		}
		next := current
		next.Revision = current.Revision + 1
		next.ProviderID = mp.ID
		next.BaseURL = ""
		next.APIKey = ""
		if codexGenerationAccessors.APIKeyOf(next) != codexGenerationAccessors.APIKeyOf(current) {
			next.CredentialGeneration++
		}
		if codexGenerationAccessors.BaseURLOf(next) != codexGenerationAccessors.BaseURLOf(current) ||
			next.CredentialGeneration != current.CredentialGeneration {
			next.ConnectionGeneration++
		}
		record.CurrentRevision = next.Revision
		record.Revisions = append(append([]CodexAPIProfileSecretConfig{}, record.Revisions...), next)
		cfg.Codex.Profiles[i] = record
		changed = true
	}

	// 2. Claude profiles (api_key / auth_token -> anthropic_messages)
	for i := range cfg.Claude.Profiles {
		profile := cfg.Claude.Profiles[i]
		authMode := NormalizeClaudeAuthMode(profile.AuthMode)
		if authMode == ClaudeAuthModeInherit || strings.TrimSpace(profile.ProviderID) != "" {
			continue
		}
		if strings.TrimSpace(profile.BaseURL) == "" && strings.TrimSpace(profile.AuthToken) == "" {
			continue
		}
		baseURL := strings.TrimSpace(profile.BaseURL)
		if baseURL == "" {
			continue
		}
		mp, ok := ensureProvider(profile.Name, ModelProviderProtocolAnthropicMessages, baseURL, profile.AuthToken)
		if !ok {
			continue
		}
		profile.AuthMode = ClaudeAuthModeProvider
		profile.ProviderID = mp.ID
		profile.BaseURL = ""
		profile.AuthToken = ""
		cfg.Claude.Profiles[i] = profile
		changed = true
	}

	// 3. OpenCode custom profiles
	for i := range cfg.OpenCode.Profiles {
		record := cfg.OpenCode.Profiles[i]
		current, ok := CurrentOpenCodeAPIProfile(record)
		if !ok || normalizeOpenCodeSourceKind(current.SourceKind) == OpenCodeSourceKindNative || strings.TrimSpace(current.ProviderID) != "" {
			continue
		}
		if strings.TrimSpace(current.BaseURL) == "" && strings.TrimSpace(current.APIKey) == "" &&
			normalizeOpenCodeProviderType(current.ProviderType) != OpenCodeProviderTypeGoogleGemini {
			continue
		}
		protocol := ModelProviderProtocolOpenAIChat
		if normalizeOpenCodeProviderType(current.ProviderType) == OpenCodeProviderTypeGoogleGemini {
			protocol = ModelProviderProtocolGoogleGemini
		}
		mp, ok := ensureProvider(current.Name, protocol, current.BaseURL, current.APIKey)
		if !ok {
			continue
		}
		next := current
		next.Revision = current.Revision + 1
		next.SourceKind = OpenCodeSourceKindProvider
		next.ProviderID = mp.ID
		next.ProviderType = ""
		next.BaseURL = ""
		next.APIKey = ""
		if openCodeGenerationAccessors.APIKeyOf(next) != openCodeGenerationAccessors.APIKeyOf(current) {
			next.CredentialGeneration++
		}
		if openCodeGenerationAccessors.BaseURLOf(next) != openCodeGenerationAccessors.BaseURLOf(current) ||
			next.CredentialGeneration != current.CredentialGeneration {
			next.ConnectionGeneration++
		}
		record.CurrentRevision = next.Revision
		record.Revisions = append(append([]OpenCodeAPIProfileSecretConfig{}, record.Revisions...), next)
		cfg.OpenCode.Profiles[i] = record
		changed = true
	}

	// 4. DeepSeek profiles (non-native without ProviderID)
	for i := range cfg.DeepSeek.Profiles {
		profile := cfg.DeepSeek.Profiles[i]
		if strings.EqualFold(strings.TrimSpace(profile.SourceKind), DeepSeekSourceKindNative) || strings.TrimSpace(profile.ProviderID) != "" {
			continue
		}
		if strings.TrimSpace(profile.BaseURL) == "" && strings.TrimSpace(profile.APIKey) == "" && strings.TrimSpace(profile.ProviderType) == "" {
			continue
		}
		var protocol string
		switch NormalizeDeepSeekProviderType(profile.ProviderType) {
		case DeepSeekProviderOpenAICompatible:
			protocol = ModelProviderProtocolOpenAIChat
		case DeepSeekProviderAnthropicCompatible:
			protocol = ModelProviderProtocolAnthropicMessages
		default:
			protocol = ModelProviderProtocolLegacyDeepSeekOfficial
		}
		mp, ok := ensureProvider(profile.Name, protocol, profile.BaseURL, profile.APIKey)
		if !ok {
			continue
		}
		profile.SourceKind = DeepSeekSourceKindProvider
		profile.ProviderID = mp.ID
		profile.ProviderType = ""
		profile.BaseURL = ""
		profile.APIKey = ""
		cfg.DeepSeek.Profiles[i] = profile
		changed = true
	}

	// 5. VisionAssist inline settings
	if strings.TrimSpace(cfg.VisionAssist.ProviderID) == "" &&
		(strings.TrimSpace(cfg.VisionAssist.BaseURL) != "" || strings.TrimSpace(cfg.VisionAssist.APIKey) != "" ||
			(strings.EqualFold(strings.TrimSpace(cfg.VisionAssist.Protocol), "gemini") && strings.TrimSpace(cfg.VisionAssist.Model) != "")) {
		protocol := visionProtocolToModelProviderProtocol(cfg.VisionAssist.Protocol)
		baseURL := strings.TrimSpace(cfg.VisionAssist.BaseURL)
		if baseURL == "" && protocol == ModelProviderProtocolAnthropicMessages && strings.TrimSpace(cfg.VisionAssist.APIKey) != "" {
			baseURL = "https://api.anthropic.com"
		}
		if mp, ok := ensureProvider("Vision Assist", protocol, baseURL, cfg.VisionAssist.APIKey); ok {
			cfg.VisionAssist.ProviderID = mp.ID
			cfg.VisionAssist.Protocol = ""
			cfg.VisionAssist.BaseURL = ""
			cfg.VisionAssist.APIKey = ""
			changed = true
		}
	}

	if len(providers) > 0 {
		cfg.ModelProviders = providers
	}
	return cfg, changed
}

func providerDedupKeyFor(protocol, baseURL, apiKey string) modelProviderDedupKey {
	return modelProviderDedupKey{
		Protocol: NormalizeModelProviderProtocol(protocol),
		BaseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		APIKey:   strings.TrimSpace(apiKey),
	}
}

func visionProtocolToModelProviderProtocol(protocol string) string {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "", "openai_chat", "openai-chat":
		return ModelProviderProtocolOpenAIChat
	case "openai_responses", "openai-responses":
		return ModelProviderProtocolOpenAIResponses
	case "anthropic", "anthropic_messages", "anthropic-messages":
		return ModelProviderProtocolAnthropicMessages
	case "gemini", "google_gemini", "google-gemini":
		return ModelProviderProtocolGoogleGemini
	default:
		return ""
	}
}

func uniqueMigratedProviderName(existing []ModelProviderConfig, preferred, baseURL, protocol string) string {
	candidate := strings.TrimSpace(preferred)
	if candidate == "" {
		if parsed, err := url.Parse(strings.TrimSpace(baseURL)); err == nil && parsed.Host != "" {
			candidate = parsed.Host
		}
	}
	if candidate == "" {
		candidate = protocol
	}
	if utf8.RuneCountInString(candidate) > 56 {
		runes := []rune(candidate)
		candidate = string(runes[:56])
	}
	if err := validateModelProviderNameUnique(existing, "", candidate); err == nil {
		return candidate
	}
	for suffix := 2; suffix < 1000; suffix++ {
		next := candidate + "-" + itoaSimple(suffix)
		if err := validateModelProviderNameUnique(existing, "", next); err == nil {
			return next
		}
	}
	return candidate
}

func itoaSimple(v int) string {
	if v <= 0 {
		return "0"
	}
	var buf [16]byte
	pos := len(buf)
	for v > 0 {
		pos--
		buf[pos] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[pos:])
}
