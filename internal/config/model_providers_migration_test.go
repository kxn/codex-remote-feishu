package config

import (
	"path/filepath"
	"testing"
)

func TestMigrateModelProvidersV2DeduplicatesPreservesHistoryAndIsIdempotent(t *testing.T) {
	codexRec, err := PrepareCodexAPIProfileCreate(nil, CodexAPIProfileInput{
		Kind:            CodexProfileKindAPI,
		Name:            "Codex Proxy",
		BaseURL:         "https://openai.example/v1/",
		APIKey:          "sk-codex",
		Model:           "gpt-5.5",
		ReasoningEffort: "high",
	})
	if err != nil {
		t.Fatalf("PrepareCodexAPIProfileCreate: %v", err)
	}
	ocRec, err := PrepareOpenCodeAPIProfileCreate(nil, OpenCodeAPIProfileInput{
		Name:         "OC Shared",
		SourceKind:   OpenCodeSourceKindProvider,
		ProviderType: OpenCodeProviderTypeOpenAICompatibleChat,
		BaseURL:      "https://chat.example/v1",
		APIKey:       "sk-shared",
		Model:        "qwen3-coder",
	})
	if err != nil {
		t.Fatalf("PrepareOpenCodeAPIProfileCreate: %v", err)
	}
	geminiRec, err := PrepareOpenCodeAPIProfileCreate(nil, OpenCodeAPIProfileInput{
		Name:         "OC Gemini",
		SourceKind:   OpenCodeSourceKindProvider,
		ProviderType: OpenCodeProviderTypeGoogleGemini,
		APIKey:       "AIza-secret",
		Model:        "gemini-2.5-pro",
	})
	if err != nil {
		t.Fatalf("PrepareOpenCodeAPIProfileCreate gemini: %v", err)
	}

	cfg := DefaultAppConfig()
	cfg.Codex.Profiles = []CodexAPIProfileRecord{codexRec}
	cfg.Claude.Profiles = []ClaudeProfileConfig{
		{ID: "inherit-team", Name: "Inherit", AuthMode: ClaudeAuthModeInherit, Model: "sonnet"},
		{ID: "claude-api", Name: "Claude API", AuthMode: ClaudeAuthModeAuthToken, BaseURL: "https://anthropic.example", AuthToken: "sk-ant", Model: "claude-sonnet-4-5"},
	}
	cfg.OpenCode.Profiles = []OpenCodeAPIProfileRecord{ocRec, geminiRec}
	cfg.DeepSeek.Profiles = []DeepSeekProfileConfig{
		{ID: "dsh-shared", Name: "DS Shared", ProviderType: DeepSeekProviderOpenAICompatible, BaseURL: "https://chat.example/v1/", APIKey: "sk-shared", Model: "deepseek-chat"},
		{ID: "dsh-official", Name: "DS Legacy", ProviderType: DeepSeekProviderDeepSeekOfficial, APIKey: "sk-ds-off", Model: "deepseek-chat"},
	}
	cfg.VisionAssist = VisionAssistSettings{
		Protocol: "openai_chat",
		BaseURL:  "https://chat.example/v1",
		APIKey:   "sk-shared",
		Model:    "gpt-4o-vision",
	}

	migrated, changed := MigrateModelProvidersV2(cfg)
	if !changed {
		t.Fatalf("expected v2 migration to report changed=true")
	}
	// Shared https://chat.example/v1 + sk-shared (openai_chat) must deduplicate across OpenCode, DeepSeek, and VisionAssist.
	// Expected providers: codex (openai_responses), claude (anthropic_messages), chat (openai_chat), gemini (google_gemini), legacy ds (deepseek_official).
	if len(migrated.ModelProviders) != 5 {
		t.Fatalf("len(ModelProviders) = %d, want 5: %#v", len(migrated.ModelProviders), migrated.ModelProviders)
	}

	// Codex profile appended revision 2 while preserving revision 1 verbatim (Pitfall #7).
	codexCur, ok := CurrentCodexAPIProfile(migrated.Codex.Profiles[0])
	if !ok || codexCur.Revision != 2 || len(migrated.Codex.Profiles[0].Revisions) != 2 {
		t.Fatalf("expected appended codex revision 2, got %#v", migrated.Codex.Profiles[0])
	}
	if migrated.Codex.Profiles[0].Revisions[0].APIKey != "sk-codex" || migrated.Codex.Profiles[0].Revisions[0].ProviderID != "" {
		t.Fatalf("historical codex revision 1 was mutated: %#v", migrated.Codex.Profiles[0].Revisions[0])
	}
	if codexCur.ProviderID == "" || codexCur.APIKey != "" || codexCur.BaseURL != "" {
		t.Fatalf("migrated codex current revision invalid: %#v", codexCur)
	}

	// OpenCode profiles appended revision 2; shared chat provider matches DeepSeek & VisionAssist.
	ocSharedCur, _ := CurrentOpenCodeAPIProfile(migrated.OpenCode.Profiles[0])
	if ocSharedCur.Revision != 2 || len(migrated.OpenCode.Profiles[0].Revisions) != 2 || ocSharedCur.SourceKind != OpenCodeSourceKindProvider {
		t.Fatalf("unexpected migrated opencode profile: %#v", migrated.OpenCode.Profiles[0])
	}
	if migrated.DeepSeek.Profiles[0].ProviderID != ocSharedCur.ProviderID || migrated.VisionAssist.ProviderID != ocSharedCur.ProviderID {
		t.Fatalf("expected deduplicated provider ID across OpenCode=%q DeepSeek=%q Vision=%q",
			ocSharedCur.ProviderID, migrated.DeepSeek.Profiles[0].ProviderID, migrated.VisionAssist.ProviderID)
	}
	if migrated.DeepSeek.Profiles[1].ProviderID == "" {
		t.Fatalf("expected legacy deepseek official profile linked to internal provider")
	}
	if mp, ok := FindModelProvider(migrated.ModelProviders, migrated.DeepSeek.Profiles[1].ProviderID); !ok || mp.Protocol != ModelProviderProtocolLegacyDeepSeekOfficial {
		t.Fatalf("expected legacy deepseek provider protocol, got %#v ok=%v", mp, ok)
	}
	if migrated.Claude.Profiles[0].AuthMode != ClaudeAuthModeInherit || migrated.Claude.Profiles[0].ProviderID != "" {
		t.Fatalf("inherit claude profile unexpectedly altered: %#v", migrated.Claude.Profiles[0])
	}
	if migrated.Claude.Profiles[1].AuthMode != ClaudeAuthModeProvider || migrated.Claude.Profiles[1].ProviderID == "" || migrated.Claude.Profiles[1].AuthToken != "" {
		t.Fatalf("claude api_key profile not linked to provider: %#v", migrated.Claude.Profiles[1])
	}

	// Must pass WriteAppConfig + LoadAppConfigAtPath validation!
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := WriteAppConfig(configPath, migrated); err != nil {
		t.Fatalf("WriteAppConfig failed after v2 migration: %v", err)
	}
	if _, err := LoadAppConfigAtPath(configPath); err != nil {
		t.Fatalf("LoadAppConfigAtPath failed after v2 migration: %v", err)
	}

	// Idempotent second run.
	second, secondChanged := MigrateModelProvidersV2(migrated)
	if secondChanged {
		t.Fatalf("expected second MigrateModelProvidersV2 call to be idempotent, got changed=true")
	}
	if len(second.Codex.Profiles[0].Revisions) != 2 || len(second.ModelProviders) != 5 {
		t.Fatalf("second run altered counts: providers=%d codexRevs=%d", len(second.ModelProviders), len(second.Codex.Profiles[0].Revisions))
	}
}

func TestMigrateModelProvidersV2PreservesClaudeAuthTokenWithoutBaseURL(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Claude.Profiles = []ClaudeProfileConfig{
		{
			ID:        "claude-token-no-url",
			Name:      "Claude Token Only",
			AuthMode:  ClaudeAuthModeAuthToken,
			AuthToken: "sk-ant-proxy-token",
			Model:     "claude-sonnet-4-5",
		},
	}
	migrated, changed := MigrateModelProvidersV2(cfg)
	if changed {
		t.Fatalf("expected auth_token without BaseURL to remain inline (not synthesize https://api.anthropic.com), got providers=%#v profiles=%#v", migrated.ModelProviders, migrated.Claude.Profiles)
	}
	if len(migrated.ModelProviders) != 0 {
		t.Fatalf("expected 0 providers synthesized, got %#v", migrated.ModelProviders)
	}
	if migrated.Claude.Profiles[0].AuthMode != ClaudeAuthModeAuthToken || migrated.Claude.Profiles[0].BaseURL != "" || migrated.Claude.Profiles[0].ProviderID != "" {
		t.Fatalf("expected inline auth_token preserved intact, got %#v", migrated.Claude.Profiles[0])
	}
}
