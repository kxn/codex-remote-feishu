package install

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallAndUninstallNodeServiceLinuxIsolated(t *testing.T) {
	origGOOS := serviceRuntimeGOOS
	origRunner := systemctlUserRunner
	t.Cleanup(func() {
		serviceRuntimeGOOS = origGOOS
		systemctlUserRunner = origRunner
	})
	serviceRuntimeGOOS = "linux"

	var calls []string
	systemctlUserRunner = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "", nil
	}

	baseDir := t.TempDir()
	res, err := InstallNodeService(NodeServiceOptions{
		BaseDir:    baseDir,
		BinaryPath: "/opt/bin/codex-remote",
		ConfigPath: filepath.Join(baseDir, "node-config.json"),
	})
	if err != nil {
		t.Fatalf("InstallNodeService: %v", err)
	}
	if res.TaskName != NodeLinuxSystemdUnitName {
		t.Fatalf("expected isolated task name %q, got %q", NodeLinuxSystemdUnitName, res.TaskName)
	}
	if strings.Contains(filepath.Base(res.UnitPath), "codex-remote.service") {
		t.Fatalf("node unit path %q collides with hub daemon service", res.UnitPath)
	}
	raw, err := os.ReadFile(res.UnitPath)
	if err != nil {
		t.Fatalf("read written unit: %v", err)
	}
	if !strings.Contains(string(raw), `"node" "run"`) || !strings.Contains(string(raw), `"--config"`) {
		t.Fatalf("unexpected unit content:\n%s", raw)
	}
	if len(calls) != 2 || calls[1] != "enable --now codex-remote-node.service" {
		t.Fatalf("unexpected systemctl calls: %v", calls)
	}

	if err := UninstallNodeService(NodeServiceOptions{BaseDir: baseDir}); err != nil {
		t.Fatalf("UninstallNodeService: %v", err)
	}
	if _, err := os.Stat(res.UnitPath); !os.IsNotExist(err) {
		t.Fatalf("expected unit file removed, stat err=%v", err)
	}
}

func TestInstallNodeServiceDarwinUsesIsolatedLabel(t *testing.T) {
	origGOOS := serviceRuntimeGOOS
	origRunner := launchctlUserRunner
	t.Cleanup(func() {
		serviceRuntimeGOOS = origGOOS
		launchctlUserRunner = origRunner
	})
	serviceRuntimeGOOS = "darwin"
	launchctlUserRunner = func(_ context.Context, _ ...string) (string, error) { return "", nil }

	baseDir := t.TempDir()
	res, err := InstallNodeService(NodeServiceOptions{
		BaseDir:    baseDir,
		BinaryPath: "/opt/bin/codex-remote",
	})
	if err != nil {
		t.Fatalf("InstallNodeService darwin: %v", err)
	}
	if res.TaskName != NodeDarwinLaunchdLabel {
		t.Fatalf("expected %q, got %q", NodeDarwinLaunchdLabel, res.TaskName)
	}
	if _, err := os.Stat(res.UnitPath); err != nil {
		t.Fatalf("expected plist written: %v", err)
	}
}
