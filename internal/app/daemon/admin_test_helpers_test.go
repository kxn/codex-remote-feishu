package daemon

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func setTestHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func newVSCodeAdminTestApp(t *testing.T, home, binaryPath string, sshSession bool) (*App, string, string) {
	t.Helper()
	return newVSCodeAdminTestAppWithGateway(t, &recordingGateway{}, home, binaryPath, sshSession)
}

func newVSCodeAdminTestAppWithGateway(t *testing.T, gateway feishu.Gateway, home, binaryPath string, sshSession bool) (*App, string, string) {
	t.Helper()

	cfg := config.DefaultAppConfig()
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	dataDir := filepath.Join(home, ".local", "share", "codex-remote")
	installStatePath := filepath.Join(dataDir, "install-state.json")

	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		BinaryIdentity: agentproto.BinaryIdentity{Version: "dev"},
	})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: binaryPath,
		Paths: relayruntime.Paths{
			DataDir:  dataDir,
			StateDir: filepath.Join(home, ".local", "state", "codex-remote"),
		},
	})
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath:      configPath,
		Services:        defaultFeishuServices(),
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://localhost:9501/admin/",
		SetupURL:        "http://localhost:9501/setup",
		SSHSession:      sshSession,
	})
	return app, configPath, installStatePath
}

func testVSCodeBundleEntrypoint(home, extensionRoot, version string) string {
	return filepath.Join(home, extensionRoot, "extensions", "openai.chatgpt-"+version, "bin", testCurrentPlatformBundleDir(), executableName("codex"))
}

func testCurrentPlatformBundleDir() string {
	switch runtime.GOOS {
	case "windows":
		return "windows-" + testBundleArchSuffix()
	case "darwin":
		return "darwin-" + testBundleArchSuffix()
	default:
		return "linux-" + testBundleArchSuffix()
	}
}

func testBundleArchSuffix() string {
	if runtime.GOARCH == "arm64" {
		return "arm64"
	}
	return "x86_64"
}

func writeExecutableFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return string(raw)
}
