package node

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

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
