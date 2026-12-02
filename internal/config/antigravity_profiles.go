package config

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

const (
	AntigravityDefaultProfileID   = "default"
	AntigravityDefaultProfileName = "默认"
	AntigravityProfileLimit       = 50
)

// AntigravityProfileConfig stores a named host-login Antigravity model/effort preset.
type AntigravityProfileConfig struct {
	ID              string `json:"id,omitempty"`
	Name            string `json:"name,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	Instruction     string `json:"instruction,omitempty"`
}

// AntigravityProfile represents a resolved Antigravity profile (built-in or user-created).
type AntigravityProfile struct {
	AntigravityProfileConfig
	BuiltIn bool
}

// AntigravityProfileInput captures user-supplied fields for creating or updating an Antigravity profile.
type AntigravityProfileInput struct {
	Name            string
	Model           string
	ReasoningEffort string
	Instruction     string
}

// BuiltInAntigravityProfile returns the read-only host default Antigravity profile.
func BuiltInAntigravityProfile() AntigravityProfile {
	return AntigravityProfile{
		BuiltIn: true,
		AntigravityProfileConfig: AntigravityProfileConfig{
			ID:   AntigravityDefaultProfileID,
			Name: AntigravityDefaultProfileName,
		},
	}
}

// CanonicalAntigravityProfileID trims and lowercases an Antigravity profile ID for lookup.
func CanonicalAntigravityProfileID(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || strings.EqualFold(trimmed, AntigravityDefaultProfileID) {
		return AntigravityDefaultProfileID
	}
	return trimmed
}

// IsBuiltInAntigravityProfileID reports whether value refers to the built-in default profile.
func IsBuiltInAntigravityProfileID(value string) bool {
	return CanonicalAntigravityProfileID(value) == AntigravityDefaultProfileID
}

// NormalizeAntigravityProfileConfig normalizes a single AntigravityProfileConfig.
func NormalizeAntigravityProfileConfig(profile AntigravityProfileConfig) AntigravityProfileConfig {
	return AntigravityProfileConfig{
		ID:              strings.TrimSpace(profile.ID),
		Name:            strings.TrimSpace(profile.Name),
		Model:           strings.TrimSpace(profile.Model),
		ReasoningEffort: state.NormalizeAntigravityReasoningEffort(profile.ReasoningEffort),
		Instruction:     strings.TrimSpace(profile.Instruction),
	}
}

// NormalizeAntigravityProfiles normalizes and deduplicates Antigravity profile IDs.
func NormalizeAntigravityProfiles(profiles []AntigravityProfileConfig) []AntigravityProfileConfig {
	if len(profiles) == 0 {
		return nil
	}
	out := make([]AntigravityProfileConfig, 0, len(profiles))
	used := map[string]struct{}{
		AntigravityDefaultProfileID: {},
	}
	for _, raw := range profiles {
		current := NormalizeAntigravityProfileConfig(raw)
		if current.ID == "" || strings.EqualFold(current.ID, AntigravityDefaultProfileID) {
			current.ID = nextCatalogID(func(v string) string { return canonicalProfileID(v, '-') }, "agp-profile", current.ID, current.Name, used)
		} else {
			if _, exists := used[current.ID]; exists {
				current.ID = nextCatalogID(func(v string) string { return canonicalProfileID(v, '-') }, "agp-profile", current.ID, current.Name, used)
			} else {
				used[current.ID] = struct{}{}
			}
		}
		if current.Name == "" {
			current.Name = current.ID
		}
		out = append(out, current)
	}
	return out
}

// ValidateAntigravityProfiles validates persisted Antigravity profile definitions.
func ValidateAntigravityProfiles(profiles []AntigravityProfileConfig) error {
	if len(profiles) > AntigravityProfileLimit {
		return fmt.Errorf("antigravity profile catalog limit exceeded")
	}
	ids := map[string]struct{}{AntigravityDefaultProfileID: {}}
	names := []string{AntigravityDefaultProfileName}
	for _, raw := range profiles {
		p := NormalizeAntigravityProfileConfig(raw)
		if p.ID == "" || strings.EqualFold(p.ID, AntigravityDefaultProfileID) {
			return fmt.Errorf("invalid antigravity profile id %q", raw.ID)
		}
		if _, dup := ids[p.ID]; dup {
			return fmt.Errorf("duplicate antigravity profile id %q", p.ID)
		}
		ids[p.ID] = struct{}{}
		if err := validateAntigravityProfileFields(p); err != nil {
			return err
		}
		for _, existingName := range names {
			if profileNameKey(existingName) == profileNameKey(p.Name) {
				return fmt.Errorf("duplicate antigravity profile name %q", p.Name)
			}
		}
		names = append(names, p.Name)
	}
	return nil
}

// ListAntigravityProfiles returns the built-in default followed by user profiles.
func ListAntigravityProfiles(cfg AppConfig) []AntigravityProfile {
	profiles := []AntigravityProfile{BuiltInAntigravityProfile()}
	for _, item := range NormalizeAntigravityProfiles(cfg.Antigravity.Profiles) {
		profiles = append(profiles, AntigravityProfile{AntigravityProfileConfig: item})
	}
	return profiles
}

// IndexOfAntigravityProfile returns the index of a user Antigravity profile or -1.
func IndexOfAntigravityProfile(profiles []AntigravityProfileConfig, profileID string) int {
	canonical := CanonicalAntigravityProfileID(profileID)
	if canonical == AntigravityDefaultProfileID {
		return -1
	}
	for idx, item := range profiles {
		if strings.EqualFold(strings.TrimSpace(item.ID), canonical) {
			return idx
		}
	}
	return -1
}

// ResolveAntigravityProfile resolves an Antigravity profile by ID (falling back to built-in for default/empty).
func ResolveAntigravityProfile(cfg AppConfig, profileID string) (AntigravityProfile, bool) {
	canonical := CanonicalAntigravityProfileID(profileID)
	if canonical == AntigravityDefaultProfileID {
		return BuiltInAntigravityProfile(), true
	}
	for _, item := range NormalizeAntigravityProfiles(cfg.Antigravity.Profiles) {
		if strings.EqualFold(strings.TrimSpace(item.ID), canonical) {
			return AntigravityProfile{AntigravityProfileConfig: item}, true
		}
	}
	return AntigravityProfile{}, false
}

// PrepareAntigravityProfileCreate creates a new AntigravityProfileConfig with a stable opaque ID.
func PrepareAntigravityProfileCreate(existing []AntigravityProfileConfig, input AntigravityProfileInput) (AntigravityProfileConfig, error) {
	if len(existing) >= AntigravityProfileLimit {
		return AntigravityProfileConfig{}, fmt.Errorf("antigravity profile catalog limit reached")
	}
	norm, err := validateAntigravityProfileInput(input)
	if err != nil {
		return AntigravityProfileConfig{}, err
	}
	if err := validateAntigravityProfileNameUnique(existing, "", norm.Name); err != nil {
		return AntigravityProfileConfig{}, err
	}
	used := map[string]struct{}{AntigravityDefaultProfileID: {}}
	for _, item := range existing {
		used[strings.TrimSpace(item.ID)] = struct{}{}
	}
	id, err := newRandomProfileID("antigravity", "agp_", used)
	if err != nil {
		return AntigravityProfileConfig{}, err
	}
	return AntigravityProfileConfig{
		ID:              id,
		Name:            norm.Name,
		Model:           norm.Model,
		ReasoningEffort: norm.ReasoningEffort,
		Instruction:     norm.Instruction,
	}, nil
}

// PrepareAntigravityProfileUpdate validates and updates an existing AntigravityProfileConfig while preserving ID.
func PrepareAntigravityProfileUpdate(existing []AntigravityProfileConfig, profileID string, input AntigravityProfileInput) (AntigravityProfileConfig, bool, error) {
	idx := IndexOfAntigravityProfile(existing, profileID)
	if idx < 0 {
		return AntigravityProfileConfig{}, false, fmt.Errorf("profile_not_found")
	}
	current := NormalizeAntigravityProfileConfig(existing[idx])
	norm, err := validateAntigravityProfileInput(input)
	if err != nil {
		return current, false, err
	}
	if err := validateAntigravityProfileNameUnique(existing, current.ID, norm.Name); err != nil {
		return current, false, err
	}
	if current.Name == norm.Name &&
		current.Model == norm.Model &&
		current.ReasoningEffort == norm.ReasoningEffort &&
		current.Instruction == norm.Instruction {
		return current, false, nil
	}
	current.Name = norm.Name
	current.Model = norm.Model
	current.ReasoningEffort = norm.ReasoningEffort
	current.Instruction = norm.Instruction
	return current, true, nil
}

func validateAntigravityProfileInput(input AntigravityProfileInput) (AntigravityProfileInput, error) {
	out := AntigravityProfileInput{
		Name:            strings.TrimSpace(input.Name),
		Model:           strings.TrimSpace(input.Model),
		ReasoningEffort: state.NormalizeAntigravityReasoningEffort(input.ReasoningEffort),
		Instruction:     strings.TrimSpace(input.Instruction),
	}
	if strings.TrimSpace(input.ReasoningEffort) != "" && out.ReasoningEffort == "" {
		return out, fmt.Errorf("antigravity profile reasoningEffort %q is invalid", input.ReasoningEffort)
	}
	cfg := AntigravityProfileConfig{
		Name:            out.Name,
		Model:           out.Model,
		ReasoningEffort: out.ReasoningEffort,
		Instruction:     out.Instruction,
	}
	if err := validateAntigravityProfileFields(cfg); err != nil {
		return out, err
	}
	return out, nil
}

func validateAntigravityProfileFields(p AntigravityProfileConfig) error {
	if p.Name == "" || utf8.RuneCountInString(p.Name) > 64 || hasUnsafeProfileText(p.Name) {
		return fmt.Errorf("antigravity profile name is invalid")
	}
	if profileNameKey(p.Name) == profileNameKey(AntigravityDefaultProfileName) || strings.EqualFold(p.Name, AntigravityDefaultProfileID) {
		return fmt.Errorf("antigravity profile name %q is reserved", p.Name)
	}
	if len(p.Model) > 256 || hasUnsafeProfileText(p.Model) {
		return fmt.Errorf("antigravity profile model is invalid")
	}
	if len(p.ReasoningEffort) > 64 || hasUnsafeProfileText(p.ReasoningEffort) {
		return fmt.Errorf("antigravity profile reasoningEffort is invalid")
	}
	if err := ValidateInstruction(p.Instruction); err != nil {
		return fmt.Errorf("antigravity profile instruction is invalid: %w", err)
	}
	return nil
}

func validateAntigravityProfileNameUnique(existing []AntigravityProfileConfig, exceptID, name string) error {
	key := profileNameKey(name)
	if key == profileNameKey(AntigravityDefaultProfileName) || strings.EqualFold(strings.TrimSpace(name), AntigravityDefaultProfileID) {
		return fmt.Errorf("antigravity profile name already exists")
	}
	for _, item := range existing {
		if strings.EqualFold(strings.TrimSpace(item.ID), exceptID) {
			continue
		}
		if profileNameKey(item.Name) == key {
			return fmt.Errorf("antigravity profile name already exists")
		}
	}
	return nil
}
