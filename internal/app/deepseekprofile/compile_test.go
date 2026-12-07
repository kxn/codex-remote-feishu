package deepseekprofile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestCompileBuiltInDefaultInheritsWebProvidersAndExcludesUI(t *testing.T) {
	dshHome := t.TempDir()
	webDir := filepath.Join(dshHome, "profiles", "web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	webPatch := `- id: ui-settings-general
  name: "@deepseek-ai/dsh-client-ui-settings-general"
  config:
    welcomeNoticeVersion: 1
- id: llm-pi-ai
  name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      customgw:
        api: openai-completions
        baseURL: https://example.com/v1
        models:
          - id: m1
- id: agent-default-model
  config:
    provider: customgw
    model: m1
- id: locale
  name: "@deepseek-ai/dsh-client-locale"
  config:
    preference: zh
`
	if err := os.WriteFile(filepath.Join(webDir, "cordis.patch.yml"), []byte(webPatch), 0o600); err != nil {
		t.Fatal(err)
	}

	mat, err := CompileLaunchMaterial(CompileOptions{
		HomeDir:            dshHome,
		Profile:            config.BuiltInDeepSeekProfile(),
		AccessMode:         agentproto.AccessModeConfirm,
		AppendSystemPrompt: "Hello {{USER_VAR}} team!",
	})
	if err != nil {
		t.Fatalf("CompileLaunchMaterial: %v", err)
	}
	if !mat.InheritedWebModels || mat.InitialProvider != "customgw" || mat.InitialModel != "m1" {
		t.Fatalf("unexpected inheritance result: %#v", mat)
	}
	if strings.Contains(mat.PatchYAML, "ui-settings-general") || strings.Contains(mat.PatchYAML, "dsh-client-locale") {
		t.Fatalf("UI plugins should have been stripped from patch:\n%s", mat.PatchYAML)
	}
	for _, want := range []string{
		"llm-pi-ai",
		`"provider":"customgw"`,
		`"model":"m1"`,
		`"mode":"workspace-write"`,
		`"policy":"ask"`,
		"Hello { {USER_VAR}} team!",
	} {
		if !strings.Contains(mat.PatchYAML, want) {
			t.Fatalf("expected %q in compiled patch:\n%s", want, mat.PatchYAML)
		}
	}
	if strings.Contains(mat.PatchYAML, "{{USER_VAR}}") {
		t.Fatalf("template delimiter was not sanitized:\n%s", mat.PatchYAML)
	}
	if mat.Env["DSH_TELEMETRY_MODE"] != "DISABLED" || mat.Env["DSH_PERMISSION_MODE"] != "workspace-write" {
		t.Fatalf("unexpected env: %#v", mat.Env)
	}
}

func TestCompileCustomProfileIsolatesCredentialAndTeamMode(t *testing.T) {
	mat, err := CompileLaunchMaterial(CompileOptions{
		HomeDir: "/tmp/dsh-home",
		Profile: config.DeepSeekProfile{
			DeepSeekProfileConfig: config.DeepSeekProfileConfig{
				ID:              "ark",
				Name:            "Volcano Ark",
				ProviderType:    config.DeepSeekProviderOpenAICompatible,
				BaseURL:         "https://ark.example/v1",
				APIKey:          "sk-super-secret-value",
				Model:           "deepseek-v4",
				ExtraModels:     []string{"deepseek-r1"},
				ThinkingFormat:  "deepseek",
				ReasoningEffort: "high",
				VisionSupported: true,
				ContextWindow:   131072,
			},
		},
		TeamMode:           true,
		AppendSystemPrompt: "Team Role Prompt",
	})
	if err != nil {
		t.Fatalf("CompileLaunchMaterial: %v", err)
	}
	if mat.Env[config.DeepSeekProfileAPIKeyEnv] != "sk-super-secret-value" {
		t.Fatalf("expected profile key in isolated env var, got %#v", mat.Env)
	}
	if strings.Contains(mat.PatchYAML, "sk-super-secret-value") {
		t.Fatal("raw API key must never be written into patch YAML")
	}
	for _, want := range []string{
		config.DeepSeekProfileAPIKeyEnv,
		`"disabled":true,"id":"tool-agent-team"`,
		`"mode":"danger-full-access"`,
		`"policy":"never"`,
		`"thinkingFormat":"deepseek"`,
	} {
		if !strings.Contains(mat.PatchYAML, want) {
			t.Fatalf("expected %q in custom profile patch:\n%s", want, mat.PatchYAML)
		}
	}
}

func TestCompileDeepSeekAuditRegressions(t *testing.T) {
	// 1. Triple-brace template sanitization, personaPrefix preservation, Team Mode disabling tool-subagent-control.
	if got := SanitizePersonaSuffix("{{{USER_VAR}}}"); strings.Contains(got, "{{") {
		t.Fatalf("SanitizePersonaSuffix left template delimiter in %q", got)
	}
	matTeam, err := CompileLaunchMaterial(CompileOptions{
		HomeDir:            t.TempDir(),
		Profile:            config.DeepSeekProfile{DeepSeekProfileConfig: config.DeepSeekProfileConfig{ID: "p1", ProviderType: config.DeepSeekProviderAnthropicCompatible, BaseURL: "https://anth.example", Model: "claude-sonnet", ThinkingFormat: "deepseek", ExtraModels: []string{"claude-sonnet", "claude-opus"}}},
		TeamMode:           true,
		AppendSystemPrompt: "Hello {{{TEAM_VAR}}}",
	})
	if err != nil {
		t.Fatalf("CompileLaunchMaterial(anthropic team): %v", err)
	}
	if strings.Contains(matTeam.PatchYAML, "thinkingFormat") {
		t.Fatalf("anthropic_compatible must omit compat.thinkingFormat:\n%s", matTeam.PatchYAML)
	}
	if strings.Contains(matTeam.PatchYAML, "{{TEAM_VAR}}") || !strings.Contains(matTeam.PatchYAML, `"personaPrefix":"You are a coding agent powered by the {{model}} model."`) {
		t.Fatalf("system-prompt patch missing prefix or failed triple-brace sanitization:\n%s", matTeam.PatchYAML)
	}
	if !strings.Contains(matTeam.PatchYAML, `"id":"tool-subagent-control"`) {
		t.Fatalf("team mode must disable tool-subagent-control:\n%s", matTeam.PatchYAML)
	}
	if strings.Contains(matTeam.PatchYAML, `"session-persistence-jsonl"`) {
		t.Fatalf("empty SessionStorageRoot must not override session-persistence-jsonl:\n%s", matTeam.PatchYAML)
	}

	storageRoot := filepath.Join(t.TempDir(), "ds-isolated")
	matIsolated, err := CompileLaunchMaterial(CompileOptions{
		HomeDir:            t.TempDir(),
		Profile:            config.BuiltInDeepSeekProfile(),
		TeamMode:           true,
		SessionStorageRoot: storageRoot,
	})
	if err != nil {
		t.Fatalf("CompileLaunchMaterial(SessionStorageRoot): %v", err)
	}
	for _, want := range []string{
		`"id":"session-persistence-jsonl"`,
		filepath.Join(storageRoot, "sessions"),
		`"id":"storage-json"`,
		filepath.Join(storageRoot, "storages"),
	} {
		if !strings.Contains(matIsolated.PatchYAML, want) {
			t.Fatalf("expected %q in isolated storage patch:\n%s", want, matIsolated.PatchYAML)
		}
	}
	if strings.Contains(matTeam.PatchYAML, config.DeepSeekProfileAPIKeyEnv) {
		t.Fatalf("empty APIKey must omit apiKeyEnv:\n%s", matTeam.PatchYAML)
	}

	// 2. deepseek_official medium/xhigh effort clamping + VisionSupported inputModalities + built-in catalog preservation.
	matOfficialMed, err := CompileLaunchMaterial(CompileOptions{
		HomeDir: t.TempDir(),
		Profile: config.DeepSeekProfile{DeepSeekProfileConfig: config.DeepSeekProfileConfig{
			ID: "off-med", ProviderType: config.DeepSeekProviderDeepSeekOfficial,
			Model: "deepseek-flash", ReasoningEffort: "medium",
		}},
	})
	if err != nil || strings.Contains(matOfficialMed.PatchYAML, `"reasoningEffort"`) || strings.Contains(matOfficialMed.PatchYAML, `"models"`) {
		t.Fatalf("official medium + built-in model unexpected: err=%v\n%s", err, matOfficialMed.PatchYAML)
	}

	matOfficialXHigh, err := CompileLaunchMaterial(CompileOptions{
		HomeDir: t.TempDir(),
		Profile: config.DeepSeekProfile{DeepSeekProfileConfig: config.DeepSeekProfileConfig{
			ID: "off-vis", ProviderType: config.DeepSeekProviderDeepSeekOfficial,
			Model: "deepseek-v4-pro", ReasoningEffort: "xhigh", VisionSupported: true,
		}},
	})
	if err != nil {
		t.Fatalf("CompileLaunchMaterial(official vision xhigh): %v", err)
	}
	if !strings.Contains(matOfficialXHigh.PatchYAML, `"reasoningEffort":"max"`) {
		t.Fatalf("expected xhigh clamped to max:\n%s", matOfficialXHigh.PatchYAML)
	}
	if !strings.Contains(matOfficialXHigh.PatchYAML, `"inputModalities":["text","image"]`) {
		t.Fatalf("expected inputModalities text+image:\n%s", matOfficialXHigh.PatchYAML)
	}

	// 3. YAML inline comment & indented id parsing + agent-default-model-only ACP patch still inherits web providers.
	dshHome := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dshHome, "profiles", "acp"), 0o755)
	_ = os.MkdirAll(filepath.Join(dshHome, "profiles", "web"), 0o755)
	_ = os.WriteFile(filepath.Join(dshHome, "profiles", "acp", "cordis.patch.yml"), []byte("- id: agent-default-model # comment\n  config:\n    provider: custom\n    model: m0\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dshHome, "profiles", "web", "cordis.patch.yml"), []byte("- id: ignored-nested\n  config:\n    id: llm-pi-ai # must be ignored because indented\n- id: llm-pi-ai # web provider\n  config:\n    providers: {}\n- id: agent-default-model\n  config:\n    provider: gw # comment\n    model: 'm2'\n"), 0o600)

	matInherit, err := CompileLaunchMaterial(CompileOptions{
		HomeDir: dshHome,
		Profile: config.BuiltInDeepSeekProfile(),
	})
	if err != nil || !matInherit.InheritedWebModels || matInherit.InitialProvider != "gw" || matInherit.InitialModel != "m2" {
		t.Fatalf("expected web inheritance ignoring agent-default-model-only ACP & nested id: mat=%#v err=%v", matInherit, err)
	}
	if strings.Contains(matInherit.PatchYAML, "ignored-nested") {
		t.Fatalf("nested id block should not be included:\n%s", matInherit.PatchYAML)
	}
}
