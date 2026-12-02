package deepseekprofile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
)

func TestCompileLaunchMaterialNativeDerivedProfile(t *testing.T) {
	homeDir := t.TempDir()
	webDir := filepath.Join(homeDir, "profiles", "web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	patch := "- {\"id\":\"llm-deepseek-account\",\"config\":{}}\n- {\"id\":\"agent-default-model\",\"config\":{\"provider\":\"deepseek-account\",\"model\":\"deepseek-v4\"}}\n"
	if err := os.WriteFile(filepath.Join(webDir, "cordis.patch.yml"), []byte(patch), 0o600); err != nil {
		t.Fatalf("write web patch: %v", err)
	}

	mat, err := CompileLaunchMaterial(CompileOptions{
		HomeDir: homeDir,
		Profile: config.DeepSeekProfile{
			DeepSeekProfileConfig: config.DeepSeekProfileConfig{
				ID:              "ds-native-pro",
				Name:            "DS Native Pro",
				SourceKind:      config.DeepSeekSourceKindNative,
				Model:           "deepseek-v4-pro",
				ReasoningEffort: "high",
				Instruction:     "Always verify.",
				VisionSupported: true,
			},
		},
	})
	if err != nil {
		t.Fatalf("CompileLaunchMaterial(native): %v", err)
	}
	if !mat.InheritedWebModels || mat.InitialProvider != "deepseek-account" {
		t.Fatalf("expected inherited web models and provider, got %#v", mat)
	}
	if mat.InitialModel != "deepseek-v4-pro" || mat.InitialReasoningEffort != "high" || !mat.VisionSupported {
		t.Fatalf("unexpected native overrides: %#v", mat)
	}
	if !strings.Contains(mat.PatchYAML, "Always verify.") || !strings.Contains(mat.PatchYAML, "llm-deepseek-account") {
		t.Fatalf("unexpected patch yaml: %s", mat.PatchYAML)
	}
}
