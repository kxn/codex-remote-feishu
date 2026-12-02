package config

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

const (
	ModelProviderProtocolOpenAIResponses        = "openai_responses"
	ModelProviderProtocolOpenAIChat             = "openai_chat"
	ModelProviderProtocolAnthropicMessages      = "anthropic_messages"
	ModelProviderProtocolGoogleGemini           = "google_gemini"
	ModelProviderProtocolLegacyDeepSeekOfficial = "deepseek_official"
	ModelProviderDefaultGeminiBaseURL           = "https://generativelanguage.googleapis.com/v1beta"
	ModelProviderLimit                          = 50
)

// ModelProviderConfig defines a reusable API model provider decoupled from harness profiles.
type ModelProviderConfig struct {
	ID                   string   `json:"id"`
	Revision             uint64   `json:"revision"`
	CredentialGeneration uint64   `json:"credentialGeneration"`
	ConnectionGeneration uint64   `json:"connectionGeneration"`
	Name                 string   `json:"name"`
	Protocol             string   `json:"protocol"`
	BaseURL              string   `json:"baseURL,omitempty"`
	APIKey               string   `json:"apiKey,omitempty"`
	ExtraModels          []string `json:"extraModels,omitempty"`
}

// ModelProviderInput holds user-supplied fields for creating or updating a ModelProviderConfig.
type ModelProviderInput struct {
	Name        string
	Protocol    string
	BaseURL     string
	APIKey      string
	ClearAPIKey bool
	ExtraModels []string
}

// NormalizeModelProviderProtocol maps protocol strings and legacy aliases to canonical protocol IDs.
func NormalizeModelProviderProtocol(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case ModelProviderProtocolOpenAIResponses, "openai-responses", "responses":
		return ModelProviderProtocolOpenAIResponses
	case ModelProviderProtocolOpenAIChat, "openai-chat", "openai_compatible_chat", "openai_compatible", "openai-compatible", "openai-completions", "openai":
		return ModelProviderProtocolOpenAIChat
	case ModelProviderProtocolAnthropicMessages, "anthropic-messages", "anthropic", "anthropic_compatible", "anthropic-compatible":
		return ModelProviderProtocolAnthropicMessages
	case ModelProviderProtocolGoogleGemini, "google-gemini", "gemini":
		return ModelProviderProtocolGoogleGemini
	case ModelProviderProtocolLegacyDeepSeekOfficial, "deepseek-official":
		return ModelProviderProtocolLegacyDeepSeekOfficial
	default:
		return ""
	}
}

// IsSelectableModelProviderProtocol reports whether protocol may be selected for new providers.
func IsSelectableModelProviderProtocol(protocol string) bool {
	switch NormalizeModelProviderProtocol(protocol) {
	case ModelProviderProtocolOpenAIResponses,
		ModelProviderProtocolOpenAIChat,
		ModelProviderProtocolAnthropicMessages,
		ModelProviderProtocolGoogleGemini:
		return true
	default:
		return false
	}
}

// IsLegacyModelProviderProtocol reports whether protocol is retained only for legacy compatibility.
func IsLegacyModelProviderProtocol(protocol string) bool {
	return NormalizeModelProviderProtocol(protocol) == ModelProviderProtocolLegacyDeepSeekOfficial
}

// ModelProviderRequiresBaseURL reports whether protocol requires an explicit non-empty BaseURL.
func ModelProviderRequiresBaseURL(protocol string) bool {
	switch NormalizeModelProviderProtocol(protocol) {
	case ModelProviderProtocolGoogleGemini, ModelProviderProtocolLegacyDeepSeekOfficial:
		return false
	default:
		return true
	}
}

// ModelProviderSupportsBackend reports whether a provider protocol can be consumed by backend (or "vision").
func ModelProviderSupportsBackend(protocol, backend string) bool {
	p := NormalizeModelProviderProtocol(protocol)
	if p == "" {
		return false
	}
	target := strings.ToLower(strings.TrimSpace(backend))
	if target == "vision" || target == "vision_assist" {
		switch p {
		case ModelProviderProtocolOpenAIResponses,
			ModelProviderProtocolOpenAIChat,
			ModelProviderProtocolAnthropicMessages,
			ModelProviderProtocolGoogleGemini:
			return true
		default:
			return false
		}
	}
	parsed, ok := agentproto.ParseBackend(agentproto.Backend(target))
	if !ok {
		return false
	}
	switch parsed {
	case agentproto.BackendCodex:
		return p == ModelProviderProtocolOpenAIResponses
	case agentproto.BackendClaude:
		return p == ModelProviderProtocolAnthropicMessages
	case agentproto.BackendOpenCode:
		return p == ModelProviderProtocolOpenAIChat || p == ModelProviderProtocolGoogleGemini
	case agentproto.BackendDeepSeek:
		return p == ModelProviderProtocolOpenAIChat || p == ModelProviderProtocolAnthropicMessages || p == ModelProviderProtocolLegacyDeepSeekOfficial
	default:
		return false
	}
}

// ModelProviderSupportedBackends lists all backend identifiers compatible with protocol.
func ModelProviderSupportedBackends(protocol string) []string {
	candidates := []string{"codex", "claude", "opencode", "deepseek", "vision"}
	out := make([]string, 0, len(candidates))
	for _, b := range candidates {
		if ModelProviderSupportsBackend(protocol, b) {
			out = append(out, b)
		}
	}
	return out
}

// ModelProviderETag computes the optimistic-concurrency ETag for a provider revision.
func ModelProviderETag(providerID string, revision uint64) string {
	payload := "model-provider\x00" + strings.TrimSpace(providerID) + "\x00" + strconv.FormatUint(revision, 10)
	sum := sha256.Sum256([]byte(payload))
	return `"` + base64.RawURLEncoding.EncodeToString(sum[:18]) + `"`
}

func normalizeProviderExtraModels(extras []string) []string {
	seen := map[string]struct{}{}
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

// NormalizeModelProviderConfig returns a trimmed, normalized copy of provider.
func NormalizeModelProviderConfig(provider ModelProviderConfig) ModelProviderConfig {
	out := ModelProviderConfig{
		ID:                   strings.TrimSpace(provider.ID),
		Revision:             provider.Revision,
		CredentialGeneration: provider.CredentialGeneration,
		ConnectionGeneration: provider.ConnectionGeneration,
		Name:                 strings.TrimSpace(provider.Name),
		Protocol:             NormalizeModelProviderProtocol(provider.Protocol),
		BaseURL:              strings.TrimRight(strings.TrimSpace(provider.BaseURL), "/"),
		APIKey:               strings.TrimSpace(provider.APIKey),
		ExtraModels:          normalizeProviderExtraModels(provider.ExtraModels),
	}
	if out.Revision == 0 {
		out.Revision = 1
	}
	if out.CredentialGeneration == 0 {
		out.CredentialGeneration = 1
	}
	if out.ConnectionGeneration == 0 {
		out.ConnectionGeneration = 1
	}
	return out
}

// NormalizeModelProviders normalizes a slice of ModelProviderConfig entries.
func NormalizeModelProviders(providers []ModelProviderConfig) []ModelProviderConfig {
	if len(providers) == 0 {
		return nil
	}
	out := make([]ModelProviderConfig, 0, len(providers))
	for _, item := range providers {
		norm := NormalizeModelProviderConfig(item)
		if norm.ID == "" {
			continue
		}
		out = append(out, norm)
	}
	return out
}

// ValidateModelProviders validates uniqueness and field invariants across providers.
func ValidateModelProviders(providers []ModelProviderConfig) error {
	if len(providers) > ModelProviderLimit {
		return fmt.Errorf("model provider catalog limit exceeded")
	}
	ids := make(map[string]struct{}, len(providers))
	names := make([]string, 0, len(providers))
	for _, raw := range providers {
		p := NormalizeModelProviderConfig(raw)
		if p.ID == "" || raw.Revision == 0 || raw.CredentialGeneration == 0 || raw.ConnectionGeneration == 0 {
			return fmt.Errorf("invalid model provider metadata")
		}
		if _, exists := ids[p.ID]; exists {
			return fmt.Errorf("duplicate model provider id %q", p.ID)
		}
		ids[p.ID] = struct{}{}
		if err := validateModelProviderFields(p, true); err != nil {
			return err
		}
		for _, existingName := range names {
			if profileNameKey(existingName) == profileNameKey(p.Name) {
				return fmt.Errorf("duplicate model provider name %q", p.Name)
			}
		}
		names = append(names, p.Name)
	}
	return nil
}

// FindModelProvider looks up a provider by ID in providers.
func FindModelProvider(providers []ModelProviderConfig, id string) (ModelProviderConfig, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ModelProviderConfig{}, false
	}
	for _, raw := range providers {
		if strings.TrimSpace(raw.ID) == id {
			return NormalizeModelProviderConfig(raw), true
		}
	}
	return ModelProviderConfig{}, false
}

// IndexOfModelProvider returns the slice index of provider id or -1.
func IndexOfModelProvider(providers []ModelProviderConfig, id string) int {
	id = strings.TrimSpace(id)
	if id == "" {
		return -1
	}
	for idx, item := range providers {
		if strings.TrimSpace(item.ID) == id {
			return idx
		}
	}
	return -1
}

// PrepareModelProviderCreate validates input and constructs a new ModelProviderConfig.
func PrepareModelProviderCreate(existing []ModelProviderConfig, input ModelProviderInput) (ModelProviderConfig, error) {
	if len(existing) >= ModelProviderLimit {
		return ModelProviderConfig{}, fmt.Errorf("model provider catalog limit reached")
	}
	normInput, err := validateModelProviderInput(input, false)
	if err != nil {
		return ModelProviderConfig{}, err
	}
	if err := validateModelProviderNameUnique(existing, "", normInput.Name); err != nil {
		return ModelProviderConfig{}, err
	}
	used := make(map[string]struct{}, len(existing))
	for _, item := range existing {
		used[strings.TrimSpace(item.ID)] = struct{}{}
	}
	id, err := newRandomProfileID("model provider", "mp_", used)
	if err != nil {
		return ModelProviderConfig{}, err
	}
	return ModelProviderConfig{
		ID:                   id,
		Revision:             1,
		CredentialGeneration: 1,
		ConnectionGeneration: 1,
		Name:                 normInput.Name,
		Protocol:             normInput.Protocol,
		BaseURL:              normInput.BaseURL,
		APIKey:               normInput.APIKey,
		ExtraModels:          normInput.ExtraModels,
	}, nil
}

// PrepareModelProviderUpdate validates input and updates an existing ModelProviderConfig.
func PrepareModelProviderUpdate(existing []ModelProviderConfig, id string, input ModelProviderInput) (ModelProviderConfig, bool, error) {
	idx := IndexOfModelProvider(existing, id)
	if idx < 0 {
		return ModelProviderConfig{}, false, fmt.Errorf("model_provider_not_found")
	}
	current := NormalizeModelProviderConfig(existing[idx])
	allowLegacy := IsLegacyModelProviderProtocol(current.Protocol) &&
		(strings.TrimSpace(input.Protocol) == "" || NormalizeModelProviderProtocol(input.Protocol) == current.Protocol)
	if strings.TrimSpace(input.Protocol) == "" {
		input.Protocol = current.Protocol
	}
	if !input.ClearAPIKey && strings.TrimSpace(input.APIKey) == "" {
		input.APIKey = current.APIKey
	}
	if input.ClearAPIKey {
		input.APIKey = ""
	}
	normInput, err := validateModelProviderInput(input, allowLegacy)
	if err != nil {
		return current, false, err
	}
	if err := validateModelProviderNameUnique(existing, current.ID, normInput.Name); err != nil {
		return current, false, err
	}
	if current.Name == normInput.Name &&
		current.Protocol == normInput.Protocol &&
		current.BaseURL == normInput.BaseURL &&
		current.APIKey == normInput.APIKey &&
		stringSlicesEqual(current.ExtraModels, normInput.ExtraModels) {
		return current, false, nil
	}
	next := current
	next.Revision++
	next.Name = normInput.Name
	next.Protocol = normInput.Protocol
	next.BaseURL = normInput.BaseURL
	next.ExtraModels = normInput.ExtraModels
	if current.APIKey != normInput.APIKey {
		next.APIKey = normInput.APIKey
		next.CredentialGeneration++
	}
	if current.Protocol != normInput.Protocol || current.BaseURL != normInput.BaseURL || current.APIKey != normInput.APIKey {
		next.ConnectionGeneration++
	}
	return next, true, nil
}

// ResolveVisionAssistSettings expands ProviderID (when set) into effective VisionAssistSettings.
func ResolveVisionAssistSettings(cfg AppConfig) (VisionAssistSettings, string) {
	settings := cfg.VisionAssist
	settings.ProviderID = strings.TrimSpace(settings.ProviderID)
	settings.Protocol = strings.TrimSpace(settings.Protocol)
	settings.BaseURL = strings.TrimRight(strings.TrimSpace(settings.BaseURL), "/")
	settings.APIKey = strings.TrimSpace(settings.APIKey)
	settings.Model = strings.TrimSpace(settings.Model)
	if settings.ProviderID == "" {
		settings.BaseURL = normalizeVisionAssistProtocolBaseURL(settings.Protocol, settings.BaseURL)
		return settings, ""
	}
	provider, ok := FindModelProvider(cfg.ModelProviders, settings.ProviderID)
	if !ok {
		return settings, "provider_not_found"
	}
	if !ModelProviderSupportsBackend(provider.Protocol, "vision") {
		return settings, "provider_protocol_incompatible"
	}
	switch provider.Protocol {
	case ModelProviderProtocolOpenAIChat:
		settings.Protocol = "openai_chat"
	case ModelProviderProtocolOpenAIResponses:
		settings.Protocol = "openai_responses"
	case ModelProviderProtocolAnthropicMessages:
		settings.Protocol = "anthropic"
	case ModelProviderProtocolGoogleGemini:
		settings.Protocol = "gemini"
	}
	settings.BaseURL = normalizeVisionAssistProtocolBaseURL(settings.Protocol, provider.BaseURL)
	settings.APIKey = provider.APIKey
	return settings, ""
}

func normalizeVisionAssistProtocolBaseURL(protocol, rawBaseURL string) string {
	baseURL := strings.TrimRight(strings.TrimSpace(rawBaseURL), "/")
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "anthropic":
		if baseURL != "" && !strings.HasSuffix(strings.ToLower(baseURL), "/v1") {
			baseURL += "/v1"
		}
	case "gemini":
		if baseURL == "" {
			return ModelProviderDefaultGeminiBaseURL
		}
		if parsed, err := url.Parse(baseURL); err == nil && (parsed.Path == "" || parsed.Path == "/") {
			baseURL += "/v1beta"
		}
	}
	return baseURL
}

func validateModelProviderInput(input ModelProviderInput, allowLegacy bool) (ModelProviderInput, error) {
	out := ModelProviderInput{
		Name:        strings.TrimSpace(input.Name),
		Protocol:    NormalizeModelProviderProtocol(input.Protocol),
		BaseURL:     strings.TrimRight(strings.TrimSpace(input.BaseURL), "/"),
		APIKey:      strings.TrimSpace(input.APIKey),
		ClearAPIKey: input.ClearAPIKey,
		ExtraModels: normalizeProviderExtraModels(input.ExtraModels),
	}
	cfg := ModelProviderConfig{
		Name:        out.Name,
		Protocol:    out.Protocol,
		BaseURL:     out.BaseURL,
		APIKey:      out.APIKey,
		ExtraModels: out.ExtraModels,
	}
	if err := validateModelProviderFields(cfg, allowLegacy); err != nil {
		return out, err
	}
	return out, nil
}

// SanitizePublicBaseURL redacts invalid or secret-bearing baseURLs before returning them in API views.
func SanitizePublicBaseURL(raw string) string {
	baseURL := strings.TrimSpace(raw)
	if baseURL == "" || validateProfileBaseURL(baseURL) != nil {
		return ""
	}
	return baseURL
}

func validateModelProviderFields(p ModelProviderConfig, allowLegacy bool) error {
	if p.Name == "" || utf8.RuneCountInString(p.Name) > 64 || hasUnsafeProfileText(p.Name) {
		return fmt.Errorf("model provider name is invalid")
	}
	if p.Protocol == "" || (!IsSelectableModelProviderProtocol(p.Protocol) && (!allowLegacy || !IsLegacyModelProviderProtocol(p.Protocol))) {
		return fmt.Errorf("model provider protocol %q is invalid", p.Protocol)
	}
	if ModelProviderRequiresBaseURL(p.Protocol) && p.BaseURL == "" {
		return fmt.Errorf("model provider baseURL is required")
	}
	if len(p.BaseURL) > 2048 || hasUnsafeProfileText(p.BaseURL) {
		return fmt.Errorf("model provider baseURL is invalid")
	}
	if p.BaseURL != "" {
		if err := validateProfileBaseURL(p.BaseURL); err != nil {
			return fmt.Errorf("model provider baseURL is invalid: %w", err)
		}
	}
	if len(p.APIKey) > 16*1024 || strings.ContainsAny(p.APIKey, "\x00\r\n") {
		return fmt.Errorf("model provider apiKey is invalid")
	}
	for _, m := range p.ExtraModels {
		if len(m) > 256 || hasUnsafeProfileText(m) {
			return fmt.Errorf("model provider extraModel is invalid")
		}
	}
	return nil
}

func validateModelProviderNameUnique(providers []ModelProviderConfig, exceptID, name string) error {
	key := profileNameKey(name)
	for _, item := range providers {
		if strings.TrimSpace(item.ID) == exceptID {
			continue
		}
		if profileNameKey(item.Name) == key {
			return fmt.Errorf("model provider name already exists")
		}
	}
	return nil
}

func stringSlicesEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
