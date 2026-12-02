package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestAntigravityProfilesLifecycle(t *testing.T) {
	created, err := PrepareAntigravityProfileCreate(nil, AntigravityProfileInput{
		Name:            "Gemini High",
		Model:           "gemini-4-neon",
		ReasoningEffort: "HIGH",
		Instruction:     "Be concise",
	})
	if err != nil {
		t.Fatalf("PrepareAntigravityProfileCreate: %v", err)
	}
	if !strings.HasPrefix(created.ID, "agp_") || created.ReasoningEffort != "high" {
		t.Fatalf("unexpected created profile: %#v", created)
	}

	// Rename preserves opaque ID.
	updated, changed, err := PrepareAntigravityProfileUpdate([]AntigravityProfileConfig{created}, created.ID, AntigravityProfileInput{
		Name:            "Gemini Medium",
		Model:           "gemini-4-neon",
		ReasoningEffort: "medium",
	})
	if err != nil || !changed || updated.ID != created.ID || updated.ReasoningEffort != "medium" {
		t.Fatalf("PrepareAntigravityProfileUpdate: updated=%#v changed=%v err=%v", updated, changed, err)
	}

	// Reserved name rejected.
	if _, err := PrepareAntigravityProfileCreate([]AntigravityProfileConfig{updated}, AntigravityProfileInput{
		Name:  "默认",
		Model: "gemini-4-neon",
	}); err == nil {
		t.Fatal("expected reserved name 默认 to be rejected")
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := DefaultAppConfig()
	cfg.Antigravity.Profiles = []AntigravityProfileConfig{updated}
	if err := WriteAppConfig(cfgPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	loaded, err := LoadAppConfigAtPath(cfgPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	listed := ListAntigravityProfiles(loaded.Config)
	if len(listed) != 2 || !listed[0].BuiltIn || listed[0].ID != AntigravityDefaultProfileID || listed[1].ID != updated.ID {
		t.Fatalf("unexpected listed antigravity profiles: %#v", listed)
	}
	resolved, ok := ResolveAntigravityProfile(loaded.Config, updated.ID)
	if !ok || resolved.Model != "gemini-4-neon" || resolved.ReasoningEffort != "medium" {
		t.Fatalf("ResolveAntigravityProfile failed: %#v ok=%v", resolved, ok)
	}
	if _, ok := ResolveAntigravityProfile(loaded.Config, "missing"); ok {
		t.Fatal("expected missing antigravity profile to return false")
	}
}
