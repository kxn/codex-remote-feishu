package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestModelProviderProtocolsAndBackendCompatibility(t *testing.T) {
	if !IsSelectableModelProviderProtocol(ModelProviderProtocolOpenAIResponses) ||
		!IsSelectableModelProviderProtocol(ModelProviderProtocolOpenAIChat) ||
		!IsSelectableModelProviderProtocol(ModelProviderProtocolAnthropicMessages) ||
		!IsSelectableModelProviderProtocol(ModelProviderProtocolGoogleGemini) {
		t.Fatal("expected all 4 standard protocols to be selectable")
	}
	if IsSelectableModelProviderProtocol(ModelProviderProtocolLegacyDeepSeekOfficial) {
		t.Fatal("legacy deepseek_official must NOT be selectable")
	}
	if !IsLegacyModelProviderProtocol(ModelProviderProtocolLegacyDeepSeekOfficial) {
		t.Fatal("expected deepseek_official to be marked legacy")
	}

	if !ModelProviderSupportsBackend(ModelProviderProtocolOpenAIResponses, "codex") ||
		ModelProviderSupportsBackend(ModelProviderProtocolOpenAIChat, "codex") {
		t.Fatal("codex must only support openai_responses")
	}
	if !ModelProviderSupportsBackend(ModelProviderProtocolAnthropicMessages, "claude") ||
		ModelProviderSupportsBackend(ModelProviderProtocolOpenAIChat, "claude") {
		t.Fatal("claude must only support anthropic_messages")
	}
	if !ModelProviderSupportsBackend(ModelProviderProtocolOpenAIChat, "opencode") ||
		!ModelProviderSupportsBackend(ModelProviderProtocolGoogleGemini, "opencode") ||
		ModelProviderSupportsBackend(ModelProviderProtocolOpenAIResponses, "opencode") {
		t.Fatal("opencode must support openai_chat and google_gemini only")
	}
	if !ModelProviderSupportsBackend(ModelProviderProtocolOpenAIChat, "deepseek") ||
		!ModelProviderSupportsBackend(ModelProviderProtocolAnthropicMessages, "deepseek") ||
		!ModelProviderSupportsBackend(ModelProviderProtocolLegacyDeepSeekOfficial, "deepseek") ||
		ModelProviderSupportsBackend(ModelProviderProtocolGoogleGemini, "deepseek") {
		t.Fatal("deepseek must support openai_chat, anthropic_messages, and legacy deepseek_official")
	}
	for _, proto := range []string{
		ModelProviderProtocolOpenAIResponses,
		ModelProviderProtocolOpenAIChat,
		ModelProviderProtocolAnthropicMessages,
		ModelProviderProtocolGoogleGemini,
	} {
		if !ModelProviderSupportsBackend(proto, "vision") {
			t.Fatalf("vision should support %s", proto)
		}
		if ModelProviderSupportsBackend(proto, "antigravity") {
			t.Fatalf("antigravity must never support external provider %s", proto)
		}
	}
}

func TestModelProviderCreateUpdateAndGenerations(t *testing.T) {
	if _, err := PrepareModelProviderCreate(nil, ModelProviderInput{
		Name:     "Legacy",
		Protocol: ModelProviderProtocolLegacyDeepSeekOfficial,
		APIKey:   "sk-1",
	}); err == nil {
		t.Fatal("expected creating legacy deepseek_official provider to fail")
	}

	// Gemini allows empty baseURL; local OpenAI chat allows empty apiKey.
	gemini, err := PrepareModelProviderCreate(nil, ModelProviderInput{
		Name:     "Gemini Official",
		Protocol: ModelProviderProtocolGoogleGemini,
		APIKey:   "gem-key",
	})
	if err != nil {
		t.Fatalf("PrepareModelProviderCreate(gemini): %v", err)
	}
	if !strings.HasPrefix(gemini.ID, "mp_") || gemini.Revision != 1 || gemini.CredentialGeneration != 1 || gemini.ConnectionGeneration != 1 {
		t.Fatalf("unexpected created gemini provider: %#v", gemini)
	}

	localOllama, err := PrepareModelProviderCreate([]ModelProviderConfig{gemini}, ModelProviderInput{
		Name:     "Local Ollama",
		Protocol: ModelProviderProtocolOpenAIChat,
		BaseURL:  "http://127.0.0.1:11434/v1/",
	})
	if err != nil {
		t.Fatalf("PrepareModelProviderCreate(local ollama): %v", err)
	}
	if localOllama.BaseURL != "http://127.0.0.1:11434/v1" || localOllama.APIKey != "" {
		t.Fatalf("unexpected local ollama normalization: %#v", localOllama)
	}

	// Rename preserves ID and keeps CredentialGeneration/ConnectionGeneration unchanged.
	list := []ModelProviderConfig{gemini, localOllama}
	renamed, changed, err := PrepareModelProviderUpdate(list, gemini.ID, ModelProviderInput{
		Name:     "Gemini Renamed",
		Protocol: ModelProviderProtocolGoogleGemini,
	})
	if err != nil || !changed {
		t.Fatalf("PrepareModelProviderUpdate(rename) changed=%v err=%v", changed, err)
	}
	if renamed.ID != gemini.ID || renamed.Revision != 2 || renamed.CredentialGeneration != 1 || renamed.ConnectionGeneration != 1 || renamed.APIKey != "gem-key" {
		t.Fatalf("unexpected renamed provider: %#v", renamed)
	}

	// Changing BaseURL bumps ConnectionGeneration only.
	list[1] = localOllama
	updatedURL, changed, err := PrepareModelProviderUpdate(list, localOllama.ID, ModelProviderInput{
		Name:     "Local Ollama",
		Protocol: ModelProviderProtocolOpenAIChat,
		BaseURL:  "http://127.0.0.1:11435/v1",
	})
	if err != nil || !changed {
		t.Fatalf("PrepareModelProviderUpdate(baseURL) changed=%v err=%v", changed, err)
	}
	if updatedURL.ConnectionGeneration != 2 || updatedURL.CredentialGeneration != 1 {
		t.Fatalf("expected ConnectionGeneration=2 CredentialGeneration=1, got %#v", updatedURL)
	}

	// Changing APIKey bumps both CredentialGeneration and ConnectionGeneration.
	updatedKey, changed, err := PrepareModelProviderUpdate([]ModelProviderConfig{renamed}, renamed.ID, ModelProviderInput{
		Name:     "Gemini Renamed",
		Protocol: ModelProviderProtocolGoogleGemini,
		APIKey:   "gem-key-2",
	})
	if err != nil || !changed {
		t.Fatalf("PrepareModelProviderUpdate(apiKey) changed=%v err=%v", changed, err)
	}
	if updatedKey.CredentialGeneration != 2 || updatedKey.ConnectionGeneration != 2 {
		t.Fatalf("expected both generations=2, got %#v", updatedKey)
	}
}

func TestConfigExpansionAcrossHarnessesAndVisionAssist(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := DefaultAppConfig()
	cfg.ModelProviders = []ModelProviderConfig{
		{
			ID: "mp_resp", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 2,
			Name: "OpenAI Proxy", Protocol: ModelProviderProtocolOpenAIResponses,
			BaseURL: "https://resp.example/v1", APIKey: "resp-key",
		},
		{
			ID: "mp_ant", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1,
			Name: "Anthropic Proxy", Protocol: ModelProviderProtocolAnthropicMessages,
			BaseURL: "https://ant.example", APIKey: "ant-key",
		},
		{
			ID: "mp_chat", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1,
			Name: "Chat Proxy", Protocol: ModelProviderProtocolOpenAIChat,
			BaseURL: "https://chat.example/v1", APIKey: "chat-key", ExtraModels: []string{"qwen-coder"},
		},
	}

	codexDerived, err := PrepareCodexAPIProfileCreate(nil, CodexAPIProfileInput{
		Kind:            CodexProfileKindOAuth,
		Name:            "ChatGPT High",
		Model:           "gpt-5.4",
		ReasoningEffort: "high",
	})
	if err != nil {
		t.Fatalf("PrepareCodexAPIProfileCreate(oauth): %v", err)
	}
	codexProviderBacked, err := PrepareCodexAPIProfileCreate([]CodexAPIProfileRecord{codexDerived}, CodexAPIProfileInput{
		Kind:       CodexProfileKindAPI,
		ProviderID: "mp_resp",
		Name:       "Proxy GPT",
		Model:      "gpt-5.4",
	})
	if err != nil {
		t.Fatalf("PrepareCodexAPIProfileCreate(provider): %v", err)
	}
	cfg.Codex.Profiles = []CodexAPIProfileRecord{codexDerived, codexProviderBacked}

	cfg.Claude.Profiles = []ClaudeProfileConfig{
		{ID: "claude-native-opus", Name: "Claude Native", AuthMode: ClaudeAuthModeInherit, Model: "claude-opus-4-6", ReasoningEffort: "high"},
		{ID: "claude-proxy", Name: "Claude Proxy", AuthMode: ClaudeAuthModeProvider, ProviderID: "mp_ant", Model: "claude-sonnet-4-6"},
	}

	ocNative, err := PrepareOpenCodeAPIProfileCreate(nil, OpenCodeAPIProfileInput{
		SourceKind:        OpenCodeSourceKindNative,
		Name:              "OC Host GPT",
		Model:             "openai/gpt-5.4",
		DataIsolationMode: OpenCodeDataIsolationProcess, // must be forced to inherit
	})
	if err != nil {
		t.Fatalf("PrepareOpenCodeAPIProfileCreate(native): %v", err)
	}
	ocProvider, err := PrepareOpenCodeAPIProfileCreate([]OpenCodeAPIProfileRecord{ocNative}, OpenCodeAPIProfileInput{
		SourceKind: OpenCodeSourceKindProvider,
		ProviderID: "mp_chat",
		Name:       "OC Proxy",
		Model:      "qwen-coder",
	})
	if err != nil {
		t.Fatalf("PrepareOpenCodeAPIProfileCreate(provider): %v", err)
	}
	cfg.OpenCode.Profiles = []OpenCodeAPIProfileRecord{ocNative, ocProvider}

	cfg.DeepSeek.Profiles = []DeepSeekProfileConfig{
		{ID: "ds-native", Name: "DS Native", SourceKind: DeepSeekSourceKindNative, Model: "deepseek-v4", ReasoningEffort: "high"},
		{ID: "ds-chat", Name: "DS Chat", SourceKind: DeepSeekSourceKindProvider, ProviderID: "mp_chat", Model: "deepseek-chat"},
	}
	cfg.VisionAssist = VisionAssistSettings{ProviderID: "mp_ant", Model: "claude-sonnet-4-6"}

	if err := WriteAppConfig(cfgPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	loaded, err := LoadAppConfigAtPath(cfgPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}

	// Verify Codex expansion & derived kind preservation.
	curCodex, ok := CurrentCodexAPIProfile(loaded.Config.Codex.Profiles[1])
	if !ok {
		t.Fatal("expected current codex profile")
	}
	expCodex, _, status := ResolveCodexProfileSecret(loaded.Config, curCodex)
	if status != "" || expCodex.BaseURL != "https://resp.example/v1" || expCodex.APIKey != "resp-key" {
		t.Fatalf("unexpected expanded codex profile: %#v status=%q", expCodex, status)
	}
	if loaded.Config.Codex.Profiles[0].Revisions[0].Kind != CodexProfileKindOAuth {
		t.Fatalf("derived oauth kind dropped during normalization")
	}

	// Verify Claude expansion & inherit env preservation.
	clNative, ok := ResolveClaudeProfile(loaded.Config, "claude-native-opus")
	if !ok || clNative.AuthMode != ClaudeAuthModeInherit || clNative.BaseURL != "" {
		t.Fatalf("unexpected native claude profile: %#v", clNative)
	}
	clEnv, err := ApplyClaudeProfileLaunchEnv([]string{"ANTHROPIC_BASE_URL=https://host.env", "ANTHROPIC_AUTH_TOKEN=host-tok", "ANTHROPIC_MODEL=old"}, clNative)
	if err != nil {
		t.Fatalf("ApplyClaudeProfileLaunchEnv(inherit): %v", err)
	}
	if !containsString(clEnv, "ANTHROPIC_BASE_URL=https://host.env") || !containsString(clEnv, "ANTHROPIC_AUTH_TOKEN=host-tok") || !containsString(clEnv, "ANTHROPIC_MODEL=claude-opus-4-6") {
		t.Fatalf("inherit claude profile wiped host auth env: %#v", clEnv)
	}
	clProxy, ok := ResolveClaudeProfile(loaded.Config, "claude-proxy")
	if !ok || clProxy.BaseURL != "https://ant.example" || clProxy.AuthToken != "ant-key" {
		t.Fatalf("unexpected proxy claude profile: %#v", clProxy)
	}

	// Verify OpenCode expansion.
	ocNatResolved, ok := ResolveOpenCodeProfile(loaded.Config, ocNative.ID)
	if !ok || ocNatResolved.DataIsolationMode != OpenCodeDataIsolationInherit || ocNatResolved.Model != "openai/gpt-5.4" {
		t.Fatalf("unexpected native opencode profile: %#v", ocNatResolved)
	}
	ocProvResolved, ok := ResolveOpenCodeProfile(loaded.Config, ocProvider.ID)
	if !ok || ocProvResolved.BaseURL != "https://chat.example/v1" || ocProvResolved.APIKey != "chat-key" {
		t.Fatalf("unexpected provider opencode profile: %#v", ocProvResolved)
	}

	// Verify DeepSeek expansion + ExtraModels merge.
	dsResolved, ok := ResolveDeepSeekProfile(loaded.Config, "ds-chat")
	if !ok || dsResolved.BaseURL != "https://chat.example/v1" || dsResolved.APIKey != "chat-key" || dsResolved.ProviderType != DeepSeekProviderOpenAICompatible {
		t.Fatalf("unexpected deepseek profile: %#v", dsResolved)
	}
	if !containsString(dsResolved.ExtraModels, "qwen-coder") {
		t.Fatalf("expected provider extraModels to merge into deepseek profile: %#v", dsResolved.ExtraModels)
	}

	// Verify VisionAssist expansion (including /v1 for Anthropic & /v1beta for Gemini).
	va, vaErr := ResolveVisionAssistSettings(loaded.Config)
	if vaErr != "" || va.Protocol != "anthropic" || va.BaseURL != "https://ant.example/v1" || va.APIKey != "ant-key" {
		t.Fatalf("unexpected vision assist resolution: %#v err=%q", va, vaErr)
	}
	cfgGemDefault := loaded.Config
	cfgGemDefault.ModelProviders = append(cfgGemDefault.ModelProviders,
		ModelProviderConfig{ID: "mp-gem-default", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1, Name: "GemDefault", Protocol: ModelProviderProtocolGoogleGemini, APIKey: "gk1"},
		ModelProviderConfig{ID: "mp-gem-root", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1, Name: "GemRoot", Protocol: ModelProviderProtocolGoogleGemini, BaseURL: "https://gem-proxy.example", APIKey: "gk2"},
	)
	cfgGemDefault.VisionAssist.ProviderID = "mp-gem-default"
	if resolved, status := ResolveVisionAssistSettings(cfgGemDefault); status != "" || resolved.Protocol != "gemini" || resolved.BaseURL != "https://generativelanguage.googleapis.com/v1beta" {
		t.Fatalf("expected gemini default /v1beta baseURL, got %#v status=%q", resolved, status)
	}
	cfgGemDefault.VisionAssist.ProviderID = "mp-gem-root"
	if resolved, status := ResolveVisionAssistSettings(cfgGemDefault); status != "" || resolved.Protocol != "gemini" || resolved.BaseURL != "https://gem-proxy.example/v1beta" {
		t.Fatalf("expected gemini root URL /v1beta suffix, got %#v status=%q", resolved, status)
	}

	// Inline VisionAssist (no providerId) also normalizes /v1 (Anthropic) and /v1beta (Gemini).
	cfgInlineVA := DefaultAppConfig()
	cfgInlineVA.VisionAssist = VisionAssistSettings{
		Protocol: "anthropic",
		BaseURL:  "https://inline-ant.example",
		APIKey:   "sk-inline-ant",
	}
	if resolved, status := ResolveVisionAssistSettings(cfgInlineVA); status != "" || resolved.BaseURL != "https://inline-ant.example/v1" {
		t.Fatalf("expected inline anthropic /v1 suffix, got %#v status=%q", resolved, status)
	}
	cfgInlineVA.VisionAssist.Protocol = "gemini"
	cfgInlineVA.VisionAssist.BaseURL = "https://inline-gem.example"
	if resolved, status := ResolveVisionAssistSettings(cfgInlineVA); status != "" || resolved.BaseURL != "https://inline-gem.example/v1beta" {
		t.Fatalf("expected inline gemini /v1beta suffix, got %#v status=%q", resolved, status)
	}

	// Missing provider clears stale inline Codex BaseURL/APIKey on ResolveCodexProfileSecret.
	resolvedMissing, _, statusMissing := ResolveCodexProfileSecret(DefaultAppConfig(), CodexAPIProfileSecretConfig{
		ID:         "cp_missing_prov",
		Name:       "Missing Provider Codex",
		Kind:       CodexProfileKindAPI,
		ProviderID: "mp_does_not_exist",
		BaseURL:    "https://stale-inline.example/v1",
		APIKey:     "sk-stale-inline",
		Model:      "gpt-5.4",
	})
	if statusMissing != "provider_not_found" || resolvedMissing.BaseURL != "" || resolvedMissing.APIKey != "" {
		t.Fatalf("expected provider_not_found with cleared secret fields, got resolved=%#v status=%q", resolvedMissing, statusMissing)
	}

	// WriteAppConfig validates DeepSeek profiles too.
	cfgBadDS := DefaultAppConfig()
	cfgBadDS.DeepSeek.Profiles = []DeepSeekProfileConfig{{
		ID:           "ds-invalid",
		Name:         "Invalid DeepSeek",
		ProviderType: DeepSeekProviderOpenAICompatible,
		Model:        "deepseek-chat",
	}}
	if err := WriteAppConfig(filepath.Join(t.TempDir(), "bad-ds-cfg.json"), cfgBadDS); err == nil {
		t.Fatal("expected WriteAppConfig to reject invalid DeepSeek profile missing baseURL")
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
