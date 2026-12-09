package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/buildinfo"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

func init() {
	if os.Getenv("NODE_DISCOVERY_VERSION_HELPER") == "1" {
		for _, arg := range os.Args[1:] {
			if arg == "--version" {
				if counterPath := os.Getenv("NODE_DISCOVERY_COUNTER_FILE"); counterPath != "" {
					data, _ := os.ReadFile(counterPath)
					_ = os.WriteFile(counterPath, append(data, 'x'), 0o600)
				}
				fmt.Println(os.Getenv("NODE_DISCOVERY_VERSION_TEXT"))
				os.Exit(0)
			}
		}
		os.Exit(0)
	}
}

func TestDiscoverCodexProfileNamesOnlyHonorsCodexHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	homeCodex := filepath.Join(home, ".codex")
	if err := os.MkdirAll(homeCodex, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeCodex, "config.toml"), []byte("[profiles.homeprof]\nmodel = \"gpt-5\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	customCodex := filepath.Join(t.TempDir(), "custom-codex")
	if err := os.MkdirAll(customCodex, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customCodex, "config.toml"), []byte("[profiles.custom_b]\n[profiles.custom_a]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CODEX_HOME", customCodex)
	if got, want := discoverCodexProfileNamesOnly(), []string{"custom_a", "custom_b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("discoverCodexProfileNamesOnly with CODEX_HOME = %v, want %v", got, want)
	}

	t.Setenv("CODEX_HOME", "")
	if got, want := discoverCodexProfileNamesOnly(), []string{"homeprof"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("discoverCodexProfileNamesOnly fallback = %v, want %v", got, want)
	}
}

func TestBootIDStableAcrossCalls(t *testing.T) {
	id1 := BootID()
	id2 := BootID()
	if id1 == "" || id1 != id2 {
		t.Fatalf("expected non-empty stable BootID, got %q and %q", id1, id2)
	}
	if _, err := uuid.Parse(id1); err != nil {
		t.Fatalf("expected BootID %q to be valid UUID: %v", id1, err)
	}
}

func TestDiscoverCapabilitiesTelemetryCacheAndForceProbe(t *testing.T) {
	InvalidateDiscoveryCache()
	defer InvalidateDiscoveryCache()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	codexHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}
	tomlBody := `
[profiles.work]
model = "gpt-5"
api_key = "sk-super-secret-must-not-leak"
`
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(tomlBody), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", codexHome)

	appCfg := config.DefaultAppConfig()
	appCfg.Claude.Profiles = []config.ClaudeProfileConfig{
		{
			ID:        "cp-local",
			Name:      "Claude Local",
			AuthMode:  config.ClaudeAuthModeAuthToken,
			BaseURL:   "https://anthropic.example",
			AuthToken: "sk-ant-secret-must-not-leak",
			Model:     "claude-sonnet-4",
		},
		{
			ID:         "cp-broken",
			Name:       "Claude Broken",
			AuthMode:   config.ClaudeAuthModeAuthToken,
			ProviderID: "missing-provider",
			Model:      "claude-sonnet-4",
		},
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(cfgPath, appCfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.UnifiedConfigEnvPath, cfgPath)

	fixtureBin := copyNodeBackendFixture(t)
	counterFile := filepath.Join(t.TempDir(), "probe.count")
	t.Setenv("NODE_DISCOVERY_VERSION_HELPER", "1")
	t.Setenv("NODE_DISCOVERY_VERSION_TEXT", "codex-cli 0.175.0")
	t.Setenv("NODE_DISCOVERY_COUNTER_FILE", counterFile)
	t.Setenv(config.CodexRealBinaryEnv, fixtureBin)
	t.Setenv(config.ClaudeBinaryEnv, filepath.Join(t.TempDir(), "missing-claude"))
	t.Setenv(config.OpenCodeBinaryEnv, filepath.Join(t.TempDir(), "missing-opencode"))
	t.Setenv(config.AntigravityBinaryEnv, filepath.Join(t.TempDir(), "missing-agy"))
	t.Setenv(config.DeepSeekBinaryEnv, filepath.Join(t.TempDir(), "missing-dsh"))
	t.Setenv("PATH", "")

	caps := DiscoverCapabilities(context.Background(), "node-disc-1", "")
	if caps.NodeID != "node-disc-1" {
		t.Fatalf("NodeID = %q", caps.NodeID)
	}
	if caps.BootID != BootID() {
		t.Fatalf("BootID = %q, want %q", caps.BootID, BootID())
	}
	if caps.ProtocolVersion != nodehub.ProtocolVersion {
		t.Fatalf("ProtocolVersion = %d, want %d", caps.ProtocolVersion, nodehub.ProtocolVersion)
	}
	if caps.AgentVersion != string(buildinfo.CurrentFlavor()) {
		t.Fatalf("AgentVersion = %q, want %q", caps.AgentVersion, buildinfo.CurrentFlavor())
	}
	if !strings.HasPrefix(caps.BuildFingerprint, "sha256:") {
		t.Fatalf("BuildFingerprint = %q, want sha256:...", caps.BuildFingerprint)
	}
	if caps.ExecutablePath == "" || caps.DefaultWorkspaceRoot == "" || caps.InstallMode == "" {
		t.Fatalf("missing runtime metadata: exe=%q ws=%q mode=%q", caps.ExecutablePath, caps.DefaultWorkspaceRoot, caps.InstallMode)
	}
	if len(caps.BackendsDetail) != 5 {
		t.Fatalf("BackendsDetail len = %d, want 5", len(caps.BackendsDetail))
	}

	var codexDetail, claudeDetail *teamBackendCheck
	_ = codexDetail
	_ = claudeDetail
	detailByBackend := map[string]int{}
	for i, d := range caps.BackendsDetail {
		detailByBackend[d.Backend] = i
	}
	codexEntry := caps.BackendsDetail[detailByBackend["codex"]]
	if !codexEntry.Installed || codexEntry.BinaryPath != fixtureBin || codexEntry.Version != "0.175.0" {
		t.Fatalf("unexpected codex BackendsDetail: %+v", codexEntry)
	}
	claudeEntry := caps.BackendsDetail[detailByBackend["claude"]]
	if claudeEntry.Installed || claudeEntry.Reason == "" {
		t.Fatalf("expected claude uninstalled with reason, got %+v", claudeEntry)
	}

	// Ensure secrets never appear in serialized capability summaries.
	encoded, _ := json.Marshal(caps)
	if strings.Contains(string(encoded), "sk-super-secret-must-not-leak") || strings.Contains(string(encoded), "sk-ant-secret-must-not-leak") {
		t.Fatalf("secret leaked in capability summary: %s", string(encoded))
	}

	// Verify broken Claude profile shows Available=false with reason.
	var sawBroken bool
	for _, p := range caps.LocalProfilesDetail["claude"] {
		if p.ID == "cp-broken" {
			sawBroken = true
			if p.Available || p.Reason == "" {
				t.Fatalf("expected cp-broken unavailable with reason, got %+v", p)
			}
		}
	}
	if !sawBroken {
		t.Fatalf("expected cp-broken in LocalProfilesDetail[claude]: %+v", caps.LocalProfilesDetail["claude"])
	}

	// Second call without ForceProbe must hit cache and NOT spawn --version again.
	_ = DiscoverCapabilities(context.Background(), "node-disc-1", "1.2.3")
	countBytes, _ := os.ReadFile(counterFile)
	if len(countBytes) != 1 {
		t.Fatalf("expected cached discovery (1 probe), got %d probes", len(countBytes))
	}

	// ForceProbe must bypass cache and re-probe.
	t.Setenv("NODE_DISCOVERY_VERSION_TEXT", "codex-cli 0.180.0")
	refreshed := DiscoverCapabilitiesWithOptions(context.Background(), "node-disc-1", "1.2.3", DiscoverOptions{ForceProbe: true})
	countBytes2, _ := os.ReadFile(counterFile)
	if len(countBytes2) != 2 {
		t.Fatalf("expected ForceProbe to re-run probe (2 probes), got %d", len(countBytes2))
	}
	if refreshed.AgentVersion != "1.2.3" {
		t.Fatalf("AgentVersion = %q, want 1.2.3", refreshed.AgentVersion)
	}
	if refreshed.BackendsDetail[detailByBackend["codex"]].Version != "0.180.0" {
		t.Fatalf("expected refreshed version 0.180.0, got %+v", refreshed.BackendsDetail[detailByBackend["codex"]])
	}
}

func TestResolveExistingDefaultWorkspaceRootFallsBackWhenMissing(t *testing.T) {
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "home")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)

	missingConfigured := filepath.Join(tmp, "missing-workspaces")
	if got := resolveExistingDefaultWorkspaceRoot(missingConfigured); got != filepath.Clean(homeDir) {
		t.Fatalf("resolveExistingDefaultWorkspaceRoot(missing) = %q, want %q", got, homeDir)
	}
	if got := resolveDefaultWorkspaceRoot(missingConfigured); got != filepath.Clean(missingConfigured) {
		t.Fatalf("resolveDefaultWorkspaceRoot(missing) = %q, want %q", got, missingConfigured)
	}

	existingConfigured := filepath.Join(tmp, "existing-workspaces")
	if err := os.MkdirAll(existingConfigured, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveExistingDefaultWorkspaceRoot(existingConfigured); got != filepath.Clean(existingConfigured) {
		t.Fatalf("resolveExistingDefaultWorkspaceRoot(existing) = %q, want %q", got, existingConfigured)
	}
}

type teamBackendCheck struct{}
