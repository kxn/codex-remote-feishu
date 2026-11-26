package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestProbeClaudeNativeAvailability(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	env := []string{"HOME=" + home, "PATH=/usr/bin"}
	if ok, code := probeClaudeNativeAvailability(env); ok || code != claudeNativeUnconfiguredStatus {
		t.Fatalf("empty home probe = (%v, %q), want (false, %q)", ok, code, claudeNativeUnconfiguredStatus)
	}

	if ok, code := probeClaudeNativeAvailability([]string{"PATH=/usr/bin"}); !ok || code != "" {
		t.Fatalf("unprobed test env without HOME = (%v, %q), want (true, \"\")", ok, code)
	}

	if ok, code := probeClaudeNativeAvailability(append(append([]string(nil), env...), config.ClaudeAuthTokenEnv+"=sk-ant-test")); !ok || code != "" {
		t.Fatalf("auth token env probe = (%v, %q), want (true, \"\")", ok, code)
	}

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{"env":{"ANTHROPIC_AUTH_TOKEN":"from-settings"}}`), 0o600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
	if ok, code := probeClaudeNativeAvailability(env); !ok || code != "" {
		t.Fatalf("settings.json auth probe = (%v, %q), want (true, \"\")", ok, code)
	}
}

func TestProbeCodexNativeAvailability(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	env := []string{"HOME=" + home, "PATH=/usr/bin"}
	if ok, code := probeCodexNativeAvailability(env, state.CodexNativeConnectionEvidence{}, nil, state.CodexOAuthProfileState{}, false); ok || code != codexNativeUnconfiguredStatus {
		t.Fatalf("empty home codex probe = (%v, %q), want (false, %q)", ok, code, codexNativeUnconfiguredStatus)
	}

	if ok, code := probeCodexNativeAvailability(env, state.CodexNativeConnectionEvidence{ModelProviderID: "custom"}, nil, state.CodexOAuthProfileState{}, false); !ok || code != "" {
		t.Fatalf("evidence codex probe = (%v, %q), want (true, \"\")", ok, code)
	}

	if ok, code := probeCodexNativeAvailability(append(append([]string(nil), env...), "OPENAI_API_KEY=sk-test"), state.CodexNativeConnectionEvidence{}, nil, state.CodexOAuthProfileState{}, false); !ok || code != "" {
		t.Fatalf("OPENAI_API_KEY codex probe = (%v, %q), want (true, \"\")", ok, code)
	}

	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("model = \"gpt-5\"\n"), 0o600); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}
	if ok, code := probeCodexNativeAvailability(env, state.CodexNativeConnectionEvidence{}, nil, state.CodexOAuthProfileState{}, false); !ok || code != "" {
		t.Fatalf("config.toml codex probe = (%v, %q), want (true, \"\")", ok, code)
	}
}

func TestProbeOpenCodeNativeAvailability(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	env := []string{"HOME=" + home, "PATH=/usr/bin"}
	if ok, code := probeOpenCodeNativeAvailability(env); ok || code != openCodeNativeUnconfiguredStatus {
		t.Fatalf("empty home opencode probe = (%v, %q), want (false, %q)", ok, code, openCodeNativeUnconfiguredStatus)
	}

	cfgDir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir opencode config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "opencode.jsonc"), []byte(`{"provider":{}}`), 0o600); err != nil {
		t.Fatalf("write opencode.jsonc: %v", err)
	}
	if ok, code := probeOpenCodeNativeAvailability(env); !ok || code != "" {
		t.Fatalf("opencode.jsonc probe = (%v, %q), want (true, \"\")", ok, code)
	}
}

func TestAppCatalogSyncPropagatesNativeUnconfiguredStatus(t *testing.T) {
	t.Parallel()

	emptyHome := t.TempDir()
	app := New(":0", ":0", nil, agentproto.ServerIdentity{})
	app.headlessRuntime.BaseEnv = []string{"HOME=" + emptyHome, "PATH=/usr/bin"}
	cfg := config.DefaultAppConfig()

	app.mu.Lock()
	app.syncClaudeProfilesCatalogLocked(cfg)
	app.syncCodexProfilesCatalogLocked(cfg)
	app.syncOpenCodeProfilesCatalogLocked(cfg)
	claudeRecords := app.service.ClaudeProfiles()
	codexRecords := app.service.CodexProfiles()
	openCodeRecords := app.service.OpenCodeProfiles()
	app.mu.Unlock()

	if len(claudeRecords) != 1 || claudeRecords[0].Available || claudeRecords[0].StatusCode != claudeNativeUnconfiguredStatus {
		t.Fatalf("claude default availability = %#v, want unavailable (%s)", claudeRecords, claudeNativeUnconfiguredStatus)
	}
	if len(codexRecords) != 1 || codexRecords[0].Available || codexRecords[0].StatusCode != codexNativeUnconfiguredStatus {
		t.Fatalf("codex native availability = %#v, want unavailable (%s)", codexRecords, codexNativeUnconfiguredStatus)
	}
	if len(openCodeRecords) != 1 || openCodeRecords[0].Available || openCodeRecords[0].StatusCode != openCodeNativeUnconfiguredStatus {
		t.Fatalf("opencode native availability = %#v, want unavailable (%s)", openCodeRecords, openCodeNativeUnconfiguredStatus)
	}
}
