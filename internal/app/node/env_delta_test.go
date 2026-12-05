package node

import (
	"runtime"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func TestNodeEnvOverridesKeepNewValuesWhenWindowsKeyCaseChanges(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows environment keys are case insensitive")
	}
	base := []string{"Path=C:\\old-tools", "Anthropic_Auth_Token=old-test-token"}
	full := []string{"PATH=C:\\new-tools", "ANTHROPIC_AUTH_TOKEN=new-test-token"}
	overrides, removed := nodeEnvOverrides(base, full)
	result := envutil.RemovePlatform(append(append([]string(nil), base...), overrides...), removed...)
	for key, want := range map[string]string{"PATH": "C:\\new-tools", "ANTHROPIC_AUTH_TOKEN": "new-test-token"} {
		if got := envutil.LookupFoldOrEmpty(result, key); got != want {
			t.Fatalf("profile value was erased by an inherited key's empty override: key=%s got=%q want=%q", key, got, want)
		}
	}
}

func TestNodeEnvOverridesUnsetsRemovedSecretsInsteadOfEmptyValue(t *testing.T) {
	base := []string{"ANTHROPIC_API_KEY=host-secret", "KEEP=1"}
	full := []string{"KEEP=1"}
	overrides, removed := nodeEnvOverrides(base, full)
	if len(overrides) != 0 {
		t.Fatalf("unexpected overrides: %v", overrides)
	}
	if len(removed) != 1 || removed[0] != "ANTHROPIC_API_KEY" {
		t.Fatalf("removed = %v, want [ANTHROPIC_API_KEY]", removed)
	}
}
