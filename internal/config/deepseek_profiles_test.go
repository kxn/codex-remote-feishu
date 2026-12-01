package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDeepSeekProfileNormalizationAndLookup(t *testing.T) {
	cfg := AppConfig{
		DeepSeek: DeepSeekSettings{
			Profiles: []DeepSeekProfileConfig{
				{
					Name:           "Volcano Ark",
					ProviderType:   "openai-compatible",
					BaseURL:        "https://ark.cn-beijing.volces.com/api/v3/",
					APIKey:         "sk-test",
					Model:          "deepseek-v3.2",
					ExtraModels:    []string{"deepseek-v3.2", "deepseek-r1"},
					ThinkingFormat: "DeepSeek",
				},
			},
		},
	}.normalized()

	if len(cfg.DeepSeek.Profiles) != 1 {
		t.Fatalf("expected 1 normalized profile, got %#v", cfg.DeepSeek.Profiles)
	}
	p := cfg.DeepSeek.Profiles[0]
	if p.ID != "volcano-ark" || p.ProviderType != DeepSeekProviderOpenAICompatible {
		t.Fatalf("unexpected normalized profile: %#v", p)
	}
	if p.BaseURL != "https://ark.cn-beijing.volces.com/api/v3" {
		t.Fatalf("expected trailing slash trimmed, got %q", p.BaseURL)
	}
	if len(p.ExtraModels) != 1 || p.ExtraModels[0] != "deepseek-r1" {
		t.Fatalf("expected primary model deduplicated from ExtraModels, got %#v", p.ExtraModels)
	}
	if p.ThinkingFormat != "deepseek" {
		t.Fatalf("expected thinkingFormat=deepseek, got %q", p.ThinkingFormat)
	}

	builtIn, ok := ResolveDeepSeekProfile(cfg, "")
	if !ok || !builtIn.BuiltIn || builtIn.ID != DeepSeekDefaultProfileID {
		t.Fatalf("expected built-in default profile, got %#v ok=%v", builtIn, ok)
	}
	found, ok := ResolveDeepSeekProfile(cfg, "VOLCANO_ARK")
	if !ok || found.BuiltIn || found.ID != "volcano-ark" {
		t.Fatalf("expected volcano-ark lookup, got %#v ok=%v", found, ok)
	}
	if err := ValidateDeepSeekProfiles(cfg.DeepSeek.Profiles); err != nil {
		t.Fatalf("ValidateDeepSeekProfiles unexpected error: %v", err)
	}
}

func TestValidateDeepSeekProfilesRejectsMissingEndpointOrDuplicates(t *testing.T) {
	if err := ValidateDeepSeekProfiles([]DeepSeekProfileConfig{{
		Name:         "bad-openai",
		ProviderType: DeepSeekProviderOpenAICompatible,
		Model:        "m1",
	}}); err == nil {
		t.Fatal("expected missing baseURL error for openai_compatible")
	}
	if err := ValidateDeepSeekProfiles([]DeepSeekProfileConfig{
		{Name: "dup", ProviderType: DeepSeekProviderDeepSeekOfficial},
		{Name: "DUP", ProviderType: DeepSeekProviderDeepSeekOfficial},
	}); err == nil {
		t.Fatal("expected duplicate name error")
	}
}

func TestResolveDeepSeekHomeDirAndBinary(t *testing.T) {
	home := t.TempDir()
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "PATH="}
	if got := ResolveDeepSeekHomeDir(env, ""); got != filepath.Join(home, ".dsh") {
		t.Fatalf("ResolveDeepSeekHomeDir default = %q", got)
	}
	customHome := filepath.Join(home, "custom-dsh")
	if got := ResolveDeepSeekHomeDir(append(env, "DSH_HOME="+customHome), ""); got != customHome {
		t.Fatalf("ResolveDeepSeekHomeDir env = %q", got)
	}

	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "dsh"
	if runtime.GOOS == "windows" {
		name = "dsh.cmd"
	}
	binPath := filepath.Join(binDir, name)
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolved, err := ResolveDeepSeekBinary(env, "")
	if err != nil {
		t.Fatalf("ResolveDeepSeekBinary: %v", err)
	}
	if resolved != binPath {
		t.Fatalf("ResolveDeepSeekBinary = %q, want %q", resolved, binPath)
	}
}
