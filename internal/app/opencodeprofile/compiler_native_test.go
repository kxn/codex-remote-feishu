package opencodeprofile

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func TestCompileLaunchMaterialNativeDerivedProfile(t *testing.T) {
	mat, err := CompileLaunchMaterial(CompileInput{
		Profile: config.OpenCodeProfile{
			OpenCodeAPIProfileSecretConfig: config.OpenCodeAPIProfileSecretConfig{
				ID:                "op_native_gpt",
				Revision:          1,
				Name:              "Native GPT",
				SourceKind:        config.OpenCodeSourceKindNative,
				Model:             "openai/gpt-5.4",
				SmallModel:        "openai/gpt-5.4-mini",
				ReviewModel:       "openai/gpt-5.4",
				SubagentModel:     "openai/gpt-5.4-mini",
				ReasoningEffort:   "high",
				DataIsolationMode: config.OpenCodeDataIsolationProcess, // must be ignored for native
			},
		},
		RuntimeDir: t.TempDir(),
		BaseEnv:    []string{"PATH=/usr/bin", "HOME=/tmp/host"},
	})
	if err != nil {
		t.Fatalf("CompileLaunchMaterial(native): %v", err)
	}
	if _, ok := envutil.Lookup(mat.Env, config.OpenCodeAuthContentEnv); ok {
		t.Fatalf("native derived profile must not emit OPENCODE_AUTH_CONTENT")
	}
	if _, ok := envutil.Lookup(mat.Env, "XDG_DATA_HOME"); ok {
		t.Fatalf("native derived profile must not override XDG_DATA_HOME")
	}
	effort, ok := envutil.Lookup(mat.Env, config.OpenCodeEffortEnv)
	if !ok || effort != "high" {
		t.Fatalf("expected %s=high, got %q ok=%v", config.OpenCodeEffortEnv, effort, ok)
	}
	rawCfg, ok := envutil.Lookup(mat.Env, config.OpenCodeConfigContentEnv)
	if !ok || strings.TrimSpace(rawCfg) == "" {
		t.Fatalf("expected OPENCODE_CONFIG_CONTENT")
	}
	var parsed configOverlay
	if err := json.Unmarshal([]byte(rawCfg), &parsed); err != nil {
		t.Fatalf("unmarshal OPENCODE_CONFIG_CONTENT: %v", err)
	}
	if parsed.Model != "openai/gpt-5.4" || parsed.Agent["review"].Model != "openai/gpt-5.4" {
		t.Fatalf("unexpected native config overlay: %#v", parsed)
	}
}
