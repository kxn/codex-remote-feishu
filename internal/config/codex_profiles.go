package config

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type CodexProfileKind = state.CodexProfileKind

const (
	CodexProfileKindNative = state.CodexProfileKindNative
	CodexProfileKindOAuth  = state.CodexProfileKindOAuth
	CodexProfileKindAPI    = state.CodexProfileKindAPI

	CodexNativeProfileID = "cp_native"
	CodexOAuthProfileID  = "cp_oauth"
	CodexProfileLimit    = 50
)

type CodexAPIProfileSecretConfig struct {
	ID                   string           `json:"id"`
	Revision             uint64           `json:"revision"`
	CredentialGeneration uint64           `json:"credentialGeneration"`
	ConnectionGeneration uint64           `json:"connectionGeneration"`
	Kind                 CodexProfileKind `json:"kind"`
	ProviderID           string           `json:"providerId,omitempty"`
	Name                 string           `json:"name"`
	BaseURL              string           `json:"baseURL,omitempty"`
	APIKey               string           `json:"apiKey,omitempty"`
	Model                string           `json:"model,omitempty"`
	ReviewModel          string           `json:"reviewModel,omitempty"`
	SubagentModel        string           `json:"subagentModel,omitempty"`
	Instruction          string           `json:"instruction,omitempty"`
	ReasoningEffort      string           `json:"reasoningEffort,omitempty"`
	VisionSupported      bool             `json:"visionSupported,omitempty"`
	ContextWindow        int              `json:"contextWindow,omitempty"`
	MaxOutputTokens      int              `json:"maxOutputTokens,omitempty"`
}

type CodexAPIProfileRecord struct {
	ID              string                        `json:"id"`
	CurrentRevision uint64                        `json:"currentRevision"`
	Revisions       []CodexAPIProfileSecretConfig `json:"revisions"`
}

type CodexAPIProfileInput struct {
	Kind            CodexProfileKind
	ProviderID      string
	Name            string
	BaseURL         string
	APIKey          string
	Model           string
	ReviewModel     string
	SubagentModel   string
	Instruction     string
	ReasoningEffort string
	VisionSupported bool
	ContextWindow   int
	MaxOutputTokens int
}

type CodexProfileMigrationDiagnostic struct {
	ProfileID string `json:"profileID"`
	Code      string `json:"code"`
}

func CurrentCodexAPIProfile(record CodexAPIProfileRecord) (CodexAPIProfileSecretConfig, bool) {
	for _, revision := range record.Revisions {
		if revision.Revision == record.CurrentRevision && revision.ID == record.ID {
			return revision, true
		}
	}
	return CodexAPIProfileSecretConfig{}, false
}

func CodexAPIProfileStatus(profile CodexAPIProfileSecretConfig) string {
	if profile.Kind == CodexProfileKindNative || profile.Kind == CodexProfileKindOAuth {
		return ""
	}
	if strings.TrimSpace(profile.ProviderID) != "" {
		if strings.TrimSpace(profile.Model) == "" {
			return "profile_definition_incomplete"
		}
		return ""
	}
	if strings.TrimSpace(profile.BaseURL) == "" || validateProfileBaseURL(strings.TrimSpace(profile.BaseURL)) != nil ||
		strings.TrimSpace(profile.Model) == "" {
		return "profile_definition_incomplete"
	}
	if profile.APIKey == "" {
		return "profile_secret_missing"
	}
	return ""
}

// ResolveCodexProfileSecret expands a persisted Codex profile against cfg.ModelProviders.
func ResolveCodexProfileSecret(cfg AppConfig, profile CodexAPIProfileSecretConfig) (CodexAPIProfileSecretConfig, *ModelProviderConfig, string) {
	profile.Kind = normalizeCodexPersistedProfileKind(profile.Kind)
	profile.ProviderID = strings.TrimSpace(profile.ProviderID)
	if profile.Kind != CodexProfileKindAPI {
		profile.ProviderID = ""
		profile.BaseURL = ""
		profile.APIKey = ""
		return profile, nil, ""
	}
	if profile.ProviderID == "" {
		return profile, nil, CodexAPIProfileStatus(profile)
	}
	provider, ok := FindModelProvider(cfg.ModelProviders, profile.ProviderID)
	if !ok {
		profile.BaseURL = ""
		profile.APIKey = ""
		return profile, nil, "provider_not_found"
	}
	if !ModelProviderSupportsBackend(provider.Protocol, "codex") {
		profile.BaseURL = ""
		profile.APIKey = ""
		return profile, &provider, "provider_protocol_incompatible"
	}
	profile.BaseURL = provider.BaseURL
	profile.APIKey = provider.APIKey
	if strings.TrimSpace(profile.BaseURL) == "" || validateProfileBaseURL(strings.TrimSpace(profile.BaseURL)) != nil ||
		strings.TrimSpace(profile.Model) == "" {
		return profile, &provider, "profile_definition_incomplete"
	}
	if profile.APIKey == "" {
		return profile, &provider, "profile_secret_missing"
	}
	return profile, &provider, ""
}

// CodexProfileStatusWithConfig returns the availability status code for profile resolved against cfg.
func CodexProfileStatusWithConfig(cfg AppConfig, profile CodexAPIProfileSecretConfig) string {
	_, _, status := ResolveCodexProfileSecret(cfg, profile)
	return status
}

func PublicCodexAPIProfileBaseURL(profile CodexAPIProfileSecretConfig) string {
	baseURL := strings.TrimSpace(profile.BaseURL)
	if validateProfileBaseURL(baseURL) != nil {
		return ""
	}
	return baseURL
}

func MigrateLegacyCodexProviders(cfg AppConfig) (AppConfig, bool, []CodexProfileMigrationDiagnostic) {
	if len(cfg.Codex.Providers) == 0 || len(cfg.Codex.Profiles) != 0 {
		return cfg, false, nil
	}
	profiles := make([]CodexAPIProfileRecord, 0, len(cfg.Codex.Providers))
	diagnostics := make([]CodexProfileMigrationDiagnostic, 0)
	used := map[string]struct{}{legacyCodexDefaultProviderID: {}}
	for _, provider := range cfg.Codex.Providers {
		id := nextLegacyCodexProviderID(provider.ID, provider.Name, used)
		name := strings.TrimSpace(provider.Name)
		if name == "" {
			name = id
		}
		profile := CodexAPIProfileSecretConfig{
			ID:                   id,
			Revision:             1,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Kind:                 CodexProfileKindAPI,
			Name:                 name,
			BaseURL:              strings.TrimSpace(provider.BaseURL),
			APIKey:               provider.APIKey,
			Model:                strings.TrimSpace(provider.Model),
			ReviewModel:          "",
			ReasoningEffort:      strings.TrimSpace(provider.ReasoningEffort),
		}
		profiles = append(profiles, CodexAPIProfileRecord{
			ID:              id,
			CurrentRevision: 1,
			Revisions:       []CodexAPIProfileSecretConfig{profile},
		})
		if code := CodexAPIProfileStatus(profile); code != "" {
			diagnostics = append(diagnostics, CodexProfileMigrationDiagnostic{ProfileID: id, Code: code})
		}
	}
	cfg.Codex.Profiles = profiles
	cfg.Codex.Providers = nil
	return cfg, true, diagnostics
}

func PrepareCodexAPIProfileCreate(existing []CodexAPIProfileRecord, input CodexAPIProfileInput) (CodexAPIProfileRecord, error) {
	if len(existing) >= CodexProfileLimit {
		return CodexAPIProfileRecord{}, fmt.Errorf("codex profile catalog limit reached")
	}
	input, err := validateCodexAPIProfileInput(input, true)
	if err != nil {
		return CodexAPIProfileRecord{}, err
	}
	if err := validateCodexProfileNameUnique(existing, "", input.Name); err != nil {
		return CodexAPIProfileRecord{}, err
	}
	id, err := newCodexProfileID(existing)
	if err != nil {
		return CodexAPIProfileRecord{}, err
	}
	profile := CodexAPIProfileSecretConfig{
		ID:                   id,
		Revision:             1,
		CredentialGeneration: 1,
		ConnectionGeneration: 1,
		Kind:                 input.Kind,
		ProviderID:           input.ProviderID,
		Name:                 input.Name,
		BaseURL:              input.BaseURL,
		APIKey:               input.APIKey,
		Model:                input.Model,
		ReviewModel:          input.ReviewModel,
		SubagentModel:        input.SubagentModel,
		Instruction:          input.Instruction,
		ReasoningEffort:      input.ReasoningEffort,
		VisionSupported:      input.VisionSupported,
		ContextWindow:        input.ContextWindow,
		MaxOutputTokens:      input.MaxOutputTokens,
	}
	return CodexAPIProfileRecord{ID: id, CurrentRevision: 1, Revisions: []CodexAPIProfileSecretConfig{profile}}, nil
}

func PrepareCodexAPIProfileUpdate(record CodexAPIProfileRecord, input CodexAPIProfileInput) (CodexAPIProfileRecord, bool, error) {
	current, ok := CurrentCodexAPIProfile(record)
	if !ok {
		return record, false, fmt.Errorf("codex profile current revision is missing")
	}
	if input.Kind == "" {
		input.Kind = current.Kind
	}
	if input.Kind == CodexProfileKindAPI && strings.TrimSpace(input.ProviderID) == "" && input.APIKey == "" && current.ProviderID == "" {
		input.APIKey = current.APIKey
	}
	input, err := validateCodexAPIProfileInput(input, true)
	if err != nil {
		return record, false, err
	}
	if current.Kind == input.Kind && current.ProviderID == input.ProviderID &&
		current.Name == input.Name && current.BaseURL == input.BaseURL && current.APIKey == input.APIKey &&
		current.Model == input.Model && current.ReviewModel == input.ReviewModel && current.SubagentModel == input.SubagentModel &&
		current.Instruction == input.Instruction && current.ReasoningEffort == input.ReasoningEffort &&
		current.VisionSupported == input.VisionSupported &&
		current.ContextWindow == input.ContextWindow && current.MaxOutputTokens == input.MaxOutputTokens {
		return record, false, nil
	}
	next := current
	next.Revision = current.Revision + 1
	next.Kind = input.Kind
	next.ProviderID = input.ProviderID
	next.Name = input.Name
	next.BaseURL = input.BaseURL
	next.APIKey = input.APIKey
	next.Model = input.Model
	next.ReviewModel = input.ReviewModel
	next.SubagentModel = input.SubagentModel
	next.Instruction = input.Instruction
	next.ReasoningEffort = input.ReasoningEffort
	next.VisionSupported = input.VisionSupported
	next.ContextWindow = input.ContextWindow
	next.MaxOutputTokens = input.MaxOutputTokens
	credChanged := codexGenerationAccessors.APIKeyOf(next) != codexGenerationAccessors.APIKeyOf(current)
	connChanged := codexGenerationAccessors.BaseURLOf(next) != codexGenerationAccessors.BaseURLOf(current)
	if credChanged {
		next.CredentialGeneration++
	}
	if credChanged || connChanged {
		next.ConnectionGeneration++
	}
	record.CurrentRevision = next.Revision
	record.Revisions = append(append([]CodexAPIProfileSecretConfig{}, record.Revisions...), next)
	return record, true, nil
}

func IndexOfCodexAPIProfile(records []CodexAPIProfileRecord, profileID string) int {
	profileID = strings.TrimSpace(profileID)
	for index, record := range records {
		if strings.TrimSpace(record.ID) == profileID {
			return index
		}
	}
	return -1
}

func ValidateCodexAPIProfileNameUnique(records []CodexAPIProfileRecord, exceptID, name string) error {
	return validateCodexProfileNameUnique(records, strings.TrimSpace(exceptID), name)
}

func normalizeCodexPersistedProfileKind(kind CodexProfileKind) CodexProfileKind {
	switch strings.ToLower(strings.TrimSpace(string(kind))) {
	case string(CodexProfileKindNative):
		return CodexProfileKindNative
	case string(CodexProfileKindOAuth):
		return CodexProfileKindOAuth
	case "", string(CodexProfileKindAPI):
		return CodexProfileKindAPI
	default:
		return ""
	}
}

func NormalizeCodexAPIProfileRecords(records []CodexAPIProfileRecord) []CodexAPIProfileRecord {
	if len(records) == 0 {
		return nil
	}
	result := make([]CodexAPIProfileRecord, 0, len(records))
	for _, record := range records {
		record.ID = strings.TrimSpace(record.ID)
		if record.ID == "" || record.CurrentRevision == 0 {
			continue
		}
		revisions := make([]CodexAPIProfileSecretConfig, 0, len(record.Revisions))
		for _, revision := range record.Revisions {
			kind := normalizeCodexPersistedProfileKind(revision.Kind)
			if strings.TrimSpace(revision.ID) != record.ID || revision.Revision == 0 || kind == "" {
				continue
			}
			revision.ID = record.ID
			revision.Kind = kind
			revision.ProviderID = strings.TrimSpace(revision.ProviderID)
			revision.Name = strings.TrimSpace(revision.Name)
			revision.BaseURL = strings.TrimSpace(revision.BaseURL)
			revision.Model = strings.TrimSpace(revision.Model)
			revision.ReviewModel = strings.TrimSpace(revision.ReviewModel)
			revision.SubagentModel = strings.TrimSpace(revision.SubagentModel)
			revision.Instruction = strings.TrimSpace(revision.Instruction)
			revision.ReasoningEffort = strings.TrimSpace(revision.ReasoningEffort)
			revisions = append(revisions, revision)
		}
		record.Revisions = revisions
		if _, ok := CurrentCodexAPIProfile(record); ok {
			result = append(result, record)
		}
	}
	return result
}

func ValidateCodexAPIProfileRecords(records []CodexAPIProfileRecord) error {
	if len(records) > CodexProfileLimit {
		return fmt.Errorf("codex profile catalog limit exceeded")
	}
	ids := make(map[string]struct{}, len(records))
	names := make([]string, 0, len(records))
	for _, record := range records {
		record.ID = strings.TrimSpace(record.ID)
		if record.ID == "" || record.CurrentRevision == 0 || len(record.Revisions) == 0 {
			return fmt.Errorf("invalid codex profile record")
		}
		if _, exists := ids[record.ID]; exists {
			return fmt.Errorf("duplicate codex profile id %q", record.ID)
		}
		ids[record.ID] = struct{}{}
		revisions := make(map[uint64]struct{}, len(record.Revisions))
		var current CodexAPIProfileSecretConfig
		maxRevision := uint64(0)
		for _, revision := range record.Revisions {
			kind := normalizeCodexPersistedProfileKind(revision.Kind)
			if strings.TrimSpace(revision.ID) != record.ID || revision.Revision == 0 || kind == "" ||
				revision.CredentialGeneration == 0 || revision.ConnectionGeneration == 0 {
				return fmt.Errorf("invalid codex profile revision for %q", record.ID)
			}
			revision.Kind = kind
			if err := validateStoredCodexAPIProfileRevision(revision); err != nil {
				return fmt.Errorf("invalid codex profile revision for %q: %w", record.ID, err)
			}
			if _, exists := revisions[revision.Revision]; exists {
				return fmt.Errorf("duplicate codex profile revision for %q", record.ID)
			}
			revisions[revision.Revision] = struct{}{}
			if revision.Revision > maxRevision {
				maxRevision = revision.Revision
			}
			if revision.Revision == record.CurrentRevision {
				current = revision
			}
		}
		if err := validateProfileGenerations(record.Revisions, codexGenerationAccessors); err != nil {
			return fmt.Errorf("invalid codex profile generations for %q: %w", record.ID, err)
		}
		if current.Revision == 0 || maxRevision != record.CurrentRevision {
			return fmt.Errorf("missing or stale current codex profile revision for %q", record.ID)
		}
		for _, name := range names {
			if profileNameKey(name) == profileNameKey(current.Name) {
				return fmt.Errorf("duplicate codex profile name")
			}
		}
		names = append(names, current.Name)
	}
	return nil
}

func PruneCodexAPIProfileHistory(record CodexAPIProfileRecord, retained map[uint64]struct{}) CodexAPIProfileRecord {
	revisions := make([]CodexAPIProfileSecretConfig, 0, len(record.Revisions))
	for _, revision := range record.Revisions {
		_, keep := retained[revision.Revision]
		if revision.Revision == record.CurrentRevision || keep {
			revisions = append(revisions, revision)
		}
	}
	record.Revisions = revisions
	return record
}

func validateCodexProfileNameUnique(records []CodexAPIProfileRecord, exceptID, name string) error {
	nameKey := profileNameKey(name)
	for _, record := range records {
		if record.ID == exceptID {
			continue
		}
		current, ok := CurrentCodexAPIProfile(record)
		if ok && profileNameKey(current.Name) == nameKey {
			return fmt.Errorf("codex profile name already exists")
		}
	}
	return nil
}

func validateCodexAPIProfileInput(input CodexAPIProfileInput, requireKey bool) (CodexAPIProfileInput, error) {
	input.Kind = normalizeCodexPersistedProfileKind(input.Kind)
	if input.Kind == "" {
		return input, fmt.Errorf("codex profile kind is invalid")
	}
	input.ProviderID = strings.TrimSpace(input.ProviderID)
	input.Name = strings.TrimSpace(input.Name)
	input.BaseURL = strings.TrimSpace(input.BaseURL)
	input.Model = strings.TrimSpace(input.Model)
	input.ReviewModel = strings.TrimSpace(input.ReviewModel)
	input.SubagentModel = strings.TrimSpace(input.SubagentModel)
	input.Instruction = strings.TrimSpace(input.Instruction)
	input.ReasoningEffort = strings.TrimSpace(input.ReasoningEffort)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 64 || hasUnsafeProfileText(input.Name) {
		return input, fmt.Errorf("codex profile name is invalid")
	}
	switch input.Kind {
	case CodexProfileKindNative, CodexProfileKindOAuth:
		input.ProviderID = ""
		input.BaseURL = ""
		input.APIKey = ""
	case CodexProfileKindAPI:
		if input.ProviderID != "" {
			if len(input.ProviderID) > 128 || hasUnsafeProfileText(input.ProviderID) {
				return input, fmt.Errorf("codex profile providerId is invalid")
			}
			input.BaseURL = ""
			input.APIKey = ""
		} else {
			if input.BaseURL == "" || len(input.BaseURL) > 2048 {
				return input, fmt.Errorf("codex profile baseURL is invalid")
			}
			if err := validateProfileBaseURL(input.BaseURL); err != nil {
				return input, fmt.Errorf("codex profile baseURL is invalid: %w", err)
			}
			if requireKey && input.APIKey == "" {
				return input, fmt.Errorf("codex profile apiKey is required")
			}
			if len(input.APIKey) > 16*1024 || strings.ContainsAny(input.APIKey, "\x00\r\n") {
				return input, fmt.Errorf("codex profile apiKey is invalid")
			}
		}
		if input.Model == "" {
			return input, fmt.Errorf("codex profile model is invalid")
		}
	}
	if len(input.Model) > 256 || hasUnsafeProfileText(input.Model) {
		return input, fmt.Errorf("codex profile model is invalid")
	}
	if len(input.ReviewModel) > 256 || hasUnsafeProfileText(input.ReviewModel) {
		return input, fmt.Errorf("codex profile reviewModel is invalid")
	}
	if len(input.SubagentModel) > 256 || hasUnsafeProfileText(input.SubagentModel) {
		return input, fmt.Errorf("codex profile subagentModel is invalid")
	}
	if err := ValidateInstruction(input.Instruction); err != nil {
		return input, fmt.Errorf("codex profile instruction is invalid: %w", err)
	}
	if len(input.ReasoningEffort) > 64 || hasUnsafeProfileText(input.ReasoningEffort) {
		return input, fmt.Errorf("codex profile reasoningEffort is invalid")
	}
	if err := ValidateProfileTokenLimits(input.ContextWindow, input.MaxOutputTokens); err != nil {
		return input, fmt.Errorf("codex profile token limit is invalid: %w", err)
	}
	return input, nil
}

func validateStoredCodexAPIProfileRevision(revision CodexAPIProfileSecretConfig) error {
	name := strings.TrimSpace(revision.Name)
	if name == "" || utf8.RuneCountInString(name) > 64 || hasUnsafeProfileText(revision.Name) {
		return fmt.Errorf("invalid name")
	}
	kind := normalizeCodexPersistedProfileKind(revision.Kind)
	if kind == "" {
		return fmt.Errorf("invalid kind")
	}
	if (kind == CodexProfileKindNative || kind == CodexProfileKindOAuth) &&
		(strings.TrimSpace(revision.ProviderID) != "" || strings.TrimSpace(revision.BaseURL) != "" || revision.APIKey != "") {
		return fmt.Errorf("derived native/oauth profile cannot carry provider or inline credentials")
	}
	if len(revision.ProviderID) > 128 || hasUnsafeProfileText(revision.ProviderID) ||
		len(revision.BaseURL) > 2048 || hasUnsafeProfileText(revision.BaseURL) ||
		len(revision.Model) > 256 || hasUnsafeProfileText(revision.Model) ||
		len(revision.ReviewModel) > 256 || hasUnsafeProfileText(revision.ReviewModel) ||
		len(revision.SubagentModel) > 256 || hasUnsafeProfileText(revision.SubagentModel) ||
		ValidateInstruction(revision.Instruction) != nil ||
		len(revision.ReasoningEffort) > 64 || hasUnsafeProfileText(revision.ReasoningEffort) ||
		len(revision.APIKey) > 16*1024 || strings.ContainsAny(revision.APIKey, "\x00\r\n") {
		return fmt.Errorf("invalid field")
	}
	if revision.CredentialGeneration > revision.Revision || revision.ConnectionGeneration > revision.Revision ||
		revision.ConnectionGeneration < revision.CredentialGeneration {
		return fmt.Errorf("invalid generation")
	}
	return nil
}

func hasUnsafeProfileText(value string) bool {
	for _, current := range value {
		if current == '\n' || current == '\r' || unicode.IsControl(current) {
			return true
		}
	}
	return false
}

func newCodexProfileID(existing []CodexAPIProfileRecord) (string, error) {
	used := map[string]struct{}{CodexNativeProfileID: {}, CodexOAuthProfileID: {}}
	for _, record := range existing {
		used[record.ID] = struct{}{}
	}
	return newRandomProfileID("codex", "cp_", used)
}
