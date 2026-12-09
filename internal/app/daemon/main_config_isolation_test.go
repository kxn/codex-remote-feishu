package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

const daemonConfigIsolationChildEnv = "CODEX_REMOTE_DAEMON_CONFIG_ISOLATION_CHILD"

func TestDaemonTestEnvironmentIsolatesInheritedConfig(t *testing.T) {
	if os.Getenv(daemonConfigIsolationChildEnv) == "1" {
		checkDaemonConfigIsolationChild(t)
		return
	}

	for _, existing := range []bool{true, false} {
		name := "missing"
		if existing {
			name = "existing"
		}
		t.Run(name, func(t *testing.T) {
			externalPath := filepath.Join(t.TempDir(), "external-config.json")
			externalCodexHome := filepath.Join(t.TempDir(), "external-codex-home")
			cfg := config.DefaultAppConfig()
			cfg.Codex.ProfileCatalogMigrationVersion = profileCatalogMigrationVersion - 1
			before, err := json.MarshalIndent(cfg, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if existing {
				if err := os.WriteFile(externalPath, before, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv(config.UnifiedConfigEnvPath, externalPath)
			t.Setenv("CODEX_HOME", externalCodexHome)
			child := execlaunch.CommandContext(t.Context(), os.Args[0],
				"-test.run=^TestDaemonTestEnvironmentIsolatesInheritedConfig$",
				"-test.count=1", "-test.timeout=30s")
			child.Env = append(os.Environ(), daemonConfigIsolationChildEnv+"=1")
			output, childErr := child.CombinedOutput()

			after, readErr := os.ReadFile(externalPath)
			if existing {
				if readErr != nil {
					t.Errorf("read external config: %v", readErr)
				} else if !bytes.Equal(before, after) {
					t.Error("inherited external config was modified by the child migration")
				}
			} else if !errors.Is(readErr, os.ErrNotExist) {
				t.Errorf("inherited external config must remain absent, got read error: %v", readErr)
			}
			if childErr != nil {
				t.Errorf("child TestMain migration check failed: %v\n%s", childErr, output)
			}
		})
	}
}

func checkDaemonConfigIsolationChild(t *testing.T) {
	t.Helper()

	if got := os.Getenv("CODEX_HOME"); got != "" {
		t.Fatalf("child TestMain must clear inherited CODEX_HOME, got %q", got)
	}

	app, _ := newUpgradeTestApp(t, newLifecycleGateway())
	defer app.Shutdown(context.Background())
	app.ConfigureAdmin(AdminRuntimeOptions{})
	if err := app.profileCatalogMutationError(); err != nil {
		t.Fatalf("profile catalog migration failed: %v", err)
	}

	childConfigPath := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "codex-remote", "config.json")
	if _, err := os.Stat(childConfigPath); err != nil {
		t.Fatalf("migration must create the child TestMain XDG config: %v", err)
	}
	loaded, err := config.LoadAppConfigAtPath(childConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Config.Codex.ProfileCatalogMigrationVersion != profileCatalogMigrationVersion {
		t.Fatalf("child XDG migration version = %d, want %d", loaded.Config.Codex.ProfileCatalogMigrationVersion, profileCatalogMigrationVersion)
	}
	if got := config.DefaultConfigPath(); got != childConfigPath {
		t.Fatalf("default config path = %q, want child XDG path %q", got, childConfigPath)
	}

	overridePath := filepath.Join(t.TempDir(), "explicit-config.json")
	t.Setenv(config.UnifiedConfigEnvPath, overridePath)
	if got := config.DefaultConfigPath(); got != overridePath {
		t.Fatalf("test-local config override = %q, want %q", got, overridePath)
	}
}
