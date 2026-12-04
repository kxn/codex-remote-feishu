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
	result := append(append([]string(nil), base...), nodeEnvOverrides(base, full)...)
	for key, want := range map[string]string{"PATH": "C:\\new-tools", "ANTHROPIC_AUTH_TOKEN": "new-test-token"} {
		if got := envutil.LookupFoldOrEmpty(result, key); got != want {
			t.Fatalf("profile value was erased by an inherited key's empty override: key=%s got=%q want=%q", key, got, want)
		}
	}
}
