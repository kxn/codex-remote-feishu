package config

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultNodeHubSettingsDisabledByDefault(t *testing.T) {
	cfg := DefaultAppConfig()
	if cfg.NodeHub.Enabled {
		t.Fatal("expected NodeHub.Enabled to default to false")
	}
	if cfg.NodeHub.Port != 9580 {
		t.Fatalf("expected default NodeHub.Port 9580, got %d", cfg.NodeHub.Port)
	}
	if cfg.NodeHub.Exchange.Driver != "local" {
		t.Fatalf("expected default exchange driver 'local', got %q", cfg.NodeHub.Exchange.Driver)
	}
	if cfg.NodeHub.Exchange.UploadGraceSeconds != 300 {
		t.Fatalf("expected default uploadGraceSeconds 300, got %d", cfg.NodeHub.Exchange.UploadGraceSeconds)
	}
	if !cfg.NodeHub.GitRelayEnabled() {
		t.Fatal("expected default GitRelayEnabled to be true")
	}
	if err := ValidateNodeHubSettings(cfg.NodeHub); err != nil {
		t.Fatalf("default NodeHubSettings should validate: %v", err)
	}
}

func TestNodeHubConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	cfg := DefaultAppConfig()
	cfg.NodeHub.Enabled = true
	cfg.NodeHub.BindHost = "100.64.0.10"
	cfg.NodeHub.Port = 9680
	cfg.NodeHub.AllowedCIDRs = []string{"100.64.0.0/10"}
	if err := WriteAppConfig(path, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	loaded, err := LoadAppConfigAtPath(path)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if !loaded.Config.NodeHub.Enabled || loaded.Config.NodeHub.BindHost != "100.64.0.10" || loaded.Config.NodeHub.Port != 9680 {
		t.Fatalf("unexpected loaded NodeHub config: %+v", loaded.Config.NodeHub)
	}
	if len(loaded.Config.NodeHub.AllowedCIDRs) != 1 || loaded.Config.NodeHub.AllowedCIDRs[0] != "100.64.0.0/10" {
		t.Fatalf("unexpected allowedCIDRs: %v", loaded.Config.NodeHub.AllowedCIDRs)
	}

	raw, _ := json.Marshal(loaded.Config)
	if !strings.Contains(string(raw), `"nodeHub"`) {
		t.Fatalf("expected nodeHub key in marshaled config: %s", raw)
	}
}

func TestValidateNodeHubSettingsRejectsInvalidInputs(t *testing.T) {
	cases := []struct {
		name string
		edit func(*NodeHubSettings)
	}{
		{
			name: "invalid_port",
			edit: func(s *NodeHubSettings) { s.Port = 70000 },
		},
		{
			name: "invalid_cidr",
			edit: func(s *NodeHubSettings) { s.AllowedCIDRs = []string{"not-a-cidr"} },
		},
		{
			name: "tls_missing_cert",
			edit: func(s *NodeHubSettings) { s.TLS.Enabled = true },
		},
		{
			name: "unsupported_exchange_driver",
			edit: func(s *NodeHubSettings) { s.Exchange.Driver = "s3" },
		},
		{
			name: "warn_percent_out_of_range",
			edit: func(s *NodeHubSettings) { s.Exchange.WarnPercent = 101 },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := DefaultNodeHubSettings()
			tc.edit(&s)
			if err := ValidateNodeHubSettings(s); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}
