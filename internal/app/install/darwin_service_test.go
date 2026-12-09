package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func withDarwinGOOS(t *testing.T) func() {
	originalGOOS := serviceRuntimeGOOS
	serviceRuntimeGOOS = "darwin"
	return func() { serviceRuntimeGOOS = originalGOOS }
}

func withMockLaunchctl(t *testing.T, fn func(ctx context.Context, args ...string) (string, error)) func() {
	originalRunner := launchctlUserRunner
	launchctlUserRunner = fn
	return func() { launchctlUserRunner = originalRunner }
}

func TestParseServiceManagerRejectsLaunchdUserOutsideDarwin(t *testing.T) {
	tests := []string{"linux", "windows"}
	for _, goos := range tests {
		t.Run(goos, func(t *testing.T) {
			_, err := ParseServiceManager("launchd_user", goos)
			if err == nil {
				t.Fatalf("expected error for GOOS=%s", goos)
			}
			if !strings.Contains(err.Error(), "only supported on darwin") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestParseServiceManagerAcceptsLaunchdUserOnDarwin(t *testing.T) {
	mgr, err := ParseServiceManager("launchd_user", "darwin")
	if err != nil {
		t.Fatalf("ParseServiceManager: %v", err)
	}
	if mgr != ServiceManagerLaunchdUser {
		t.Fatalf("got %q, want %q", mgr, ServiceManagerLaunchdUser)
	}
}

func TestLaunchdLabelForInstance(t *testing.T) {
	tests := []struct {
		instanceID string
		want       string
	}{
		{"", "com.codex-remote.service"},
		{"stable", "com.codex-remote.service"},
		{"debug", "com.codex-remote-debug.service"},
	}
	for _, tc := range tests {
		got := launchdLabelForInstance(tc.instanceID)
		if got != tc.want {
			t.Fatalf("launchdLabelForInstance(%q) = %q, want %q", tc.instanceID, got, tc.want)
		}
	}
}

func TestApplyStateMetadataInfersDarwinLaunchdPaths(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)

	state := InstallState{
		InstanceID:     "stable",
		BaseDir:        baseDir,
		StatePath:      defaultInstallStatePathForInstance(baseDir, defaultInstanceID),
		ServiceManager: ServiceManagerLaunchdUser,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	if state.ServiceUnitPath != filepath.Join(baseDir, "Library", "LaunchAgents", "com.codex-remote.service.plist") {
		t.Fatalf("ServiceUnitPath = %q, want LaunchAgents plist path", state.ServiceUnitPath)
	}
}

func TestApplyStateMetadataInfersDebugInstanceLaunchdPaths(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)

	state := InstallState{
		InstanceID:     "debug",
		BaseDir:        baseDir,
		StatePath:      defaultInstallStatePathForInstance(baseDir, "debug"),
		ServiceManager: ServiceManagerLaunchdUser,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	want := filepath.Join(baseDir, "Library", "LaunchAgents", "com.codex-remote-debug.service.plist")
	if state.ServiceUnitPath != want {
		t.Fatalf("ServiceUnitPath = %q, want %q", state.ServiceUnitPath, want)
	}
}

func TestRenderLaunchdUserPlistContainsKeyElements(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	binaryPath := seedBinary(t, filepath.Join(baseDir, "bin", "codex-remote"), "binary")
	t.Setenv("PATH", "/usr/bin:/bin")

	state := InstallState{
		InstanceID:        "stable",
		BaseDir:           baseDir,
		StatePath:         defaultInstallStatePathForInstance(baseDir, defaultInstanceID),
		CurrentBinaryPath: binaryPath,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	plist, err := renderLaunchdUserPlist(state)
	if err != nil {
		t.Fatalf("renderLaunchdUserPlist: %v", err)
	}

	mustContain := []string{
		"<key>Label</key>",
		"<string>com.codex-remote.service</string>",
		"<key>ProgramArguments</key>",
		"<string>daemon</string>",
		"<key>KeepAlive</key>",
		"<key>SuccessfulExit</key>",
		"<false/>",
		"<key>RunAtLoad</key>",
		"<true/>",
		"<key>EnvironmentVariables</key>",
		"<key>XDG_CONFIG_HOME</key>",
		"<key>XDG_DATA_HOME</key>",
		"<key>XDG_STATE_HOME</key>",
		"<key>PATH</key>",
		"<key>StandardOutPath</key>",
		"<key>StandardErrorPath</key>",
	}
	for _, s := range mustContain {
		if !strings.Contains(plist, s) {
			t.Fatalf("plist missing expected key/text: %q\nplist:\n%s", s, plist)
		}
	}
}

func TestRenderLaunchdUserPlistEscapesXMLSpecialChars(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	t.Setenv("PATH", "/usr/bin")

	state := InstallState{
		InstanceID:        "stable",
		BaseDir:           filepath.Join(baseDir, "xml & <tag>"),
		StatePath:         defaultInstallStatePathForInstance(baseDir, defaultInstanceID),
		CurrentBinaryPath: filepath.Join(baseDir, "xml-escape-test", "codex-remote"),
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	plist, err := renderLaunchdUserPlist(state)
	if err != nil {
		t.Fatalf("renderLaunchdUserPlist: %v", err)
	}

	if strings.Contains(plist, "xml & <tag>") {
		t.Fatalf("expected raw special chars to be escaped in plist: %s", plist)
	}
	if !strings.Contains(plist, "xml &amp; &lt;tag&gt;") {
		t.Fatalf("expected xml special chars to be escaped in plist: %s", plist)
	}
}

func TestRenderLaunchdUserPlistPreservesCodexHome(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	t.Setenv("PATH", "/usr/bin")

	state := InstallState{
		InstanceID:        "stable",
		BaseDir:           baseDir,
		StatePath:         defaultInstallStatePathForInstance(baseDir, defaultInstanceID),
		CurrentBinaryPath: filepath.Join(baseDir, "codex-remote"),
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	t.Setenv("CODEX_HOME", filepath.Join(baseDir, "codex & <home>"))
	withCodexHome, err := renderLaunchdUserPlist(state)
	if err != nil {
		t.Fatalf("renderLaunchdUserPlist with CODEX_HOME: %v", err)
	}
	if !strings.Contains(withCodexHome, "<key>CODEX_HOME</key>") || !strings.Contains(withCodexHome, "codex &amp; &lt;home&gt;") {
		t.Fatalf("expected escaped CODEX_HOME in plist:\n%s", withCodexHome)
	}

	t.Setenv("CODEX_HOME", "")
	withoutCodexHome, err := renderLaunchdUserPlist(state)
	if err != nil {
		t.Fatalf("renderLaunchdUserPlist without CODEX_HOME: %v", err)
	}
	if strings.Contains(withoutCodexHome, "<key>CODEX_HOME</key>") {
		t.Fatalf("did not expect CODEX_HOME in plist when unset:\n%s", withoutCodexHome)
	}
}

func TestRenderLaunchdUserPlistRejectsMissingBinary(t *testing.T) {
	defer withDarwinGOOS(t)()
	state := InstallState{
		InstanceID: "stable",
		BaseDir:    t.TempDir(),
	}
	_, err := renderLaunchdUserPlist(state)
	if err == nil {
		t.Fatal("expected error for missing binary path")
	}
	if !strings.Contains(err.Error(), "binary path") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestInstallLaunchdUserPlistWritesPlistOnly(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	binaryPath := seedBinary(t, filepath.Join(baseDir, "bin", "codex-remote"), "binary")
	t.Setenv("PATH", "/usr/bin")

	state := InstallState{
		InstanceID:        "stable",
		BaseDir:           baseDir,
		StatePath:         defaultInstallStatePathForInstance(baseDir, defaultInstanceID),
		CurrentBinaryPath: binaryPath,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	var calls []string
	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "", nil
	})()

	result, err := installLaunchdUserPlist(context.Background(), state)
	if err != nil {
		t.Fatalf("installLaunchdUserPlist: %v", err)
	}

	if result.ServiceUnitPath == "" {
		t.Fatal("expected ServiceUnitPath to be set")
	}

	// Verify plist file was written
	if _, err := os.Stat(result.ServiceUnitPath); err != nil {
		t.Fatalf("plist file not written: %v", err)
	}
	plistContent, err := os.ReadFile(result.ServiceUnitPath)
	if err != nil {
		t.Fatalf("read plist: %v", err)
	}
	if !strings.Contains(string(plistContent), "<key>Label</key>") {
		t.Fatalf("plist content missing Label key: %s", string(plistContent))
	}
	if len(calls) != 0 {
		t.Fatalf("expected plist install to avoid launchctl side effects, got calls: %v", calls)
	}
}

func TestUninstallLaunchdUserPlistBootsOutAndRemovesPlist(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	binaryPath := seedBinary(t, filepath.Join(baseDir, "bin", "codex-remote"), "binary")
	t.Setenv("PATH", "/usr/bin")

	state := InstallState{
		InstanceID:        "stable",
		BaseDir:           baseDir,
		StatePath:         defaultInstallStatePathForInstance(baseDir, defaultInstanceID),
		CurrentBinaryPath: binaryPath,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	// Manually create plist file (no bootstrap via mock)
	plistPath := state.ServiceUnitPath
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		t.Fatalf("mkdir plist dir: %v", err)
	}
	if err := os.WriteFile(plistPath, []byte("<plist/>"), 0o644); err != nil {
		t.Fatalf("write plist: %v", err)
	}

	var uninstallCalls []string
	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		uninstallCalls = append(uninstallCalls, strings.Join(args, " "))
		return "", nil
	})()

	if err := uninstallLaunchdUserPlist(context.Background(), state); err != nil {
		t.Fatalf("uninstallLaunchdUserPlist: %v", err)
	}

	joined := strings.Join(uninstallCalls, "; ")
	if !strings.Contains(joined, "bootout") {
		t.Fatalf("expected bootout call, got: %v", uninstallCalls)
	}

	// Verify plist was removed
	if _, err := os.Stat(state.ServiceUnitPath); !os.IsNotExist(err) {
		t.Fatalf("plist should be removed, got stat error: %v", err)
	}
}

func TestRunServiceInstallUserDarwinWritesLaunchdPlist(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	binaryPath := seedBinary(t, filepath.Join(baseDir, "bin", "codex-remote"), "binary")
	t.Setenv("PATH", "/usr/bin")

	statePath := defaultInstallStatePathForInstance(baseDir, defaultInstanceID)
	state := InstallState{
		BaseDir:           baseDir,
		ConfigPath:        filepath.Join(baseDir, ".config", "codex-remote", "config.json"),
		StatePath:         statePath,
		CurrentBinaryPath: binaryPath,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{StatePath: statePath})
	if err := WriteState(statePath, state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	var calls []string
	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "", nil
	})()

	var stdout bytes.Buffer
	if err := RunService([]string{"install-user", "-state-path", statePath}, strings.NewReader(""), &stdout, &bytes.Buffer{}, "vtest"); err != nil {
		t.Fatalf("RunService install-user: %v", err)
	}

	updated, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if updated.ServiceManager != ServiceManagerLaunchdUser {
		t.Fatalf("ServiceManager = %q, want %q", updated.ServiceManager, ServiceManagerLaunchdUser)
	}
	wantPath := filepath.Join(baseDir, "Library", "LaunchAgents", "com.codex-remote.service.plist")
	if updated.ServiceUnitPath != wantPath {
		t.Fatalf("ServiceUnitPath = %q, want %q", updated.ServiceUnitPath, wantPath)
	}

	// Verify plist exists and contains label
	plistRaw, err := os.ReadFile(updated.ServiceUnitPath)
	if err != nil {
		t.Fatalf("read plist: %v", err)
	}
	if !strings.Contains(string(plistRaw), "<key>Label</key>") {
		t.Fatalf("plist missing Label key: %s", string(plistRaw))
	}
}

func TestLaunchdUserStartCallsKickstart(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	t.Setenv("PATH", "/usr/bin")

	state := InstallState{
		InstanceID: "stable",
		BaseDir:    baseDir,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	var calls []string
	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "", nil
	})()

	if err := launchdUserStart(context.Background(), state); err != nil {
		t.Fatalf("launchdUserStart: %v", err)
	}

	joined := strings.Join(calls, "; ")
	if !strings.Contains(joined, "bootstrap") || !strings.Contains(joined, "kickstart") {
		t.Fatalf("expected bootstrap + kickstart call, got: %v", calls)
	}
}

func TestLaunchdUserRestartCallsKickstartWithK(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	t.Setenv("PATH", "/usr/bin")

	state := InstallState{
		InstanceID: "stable",
		BaseDir:    baseDir,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	var calls []string
	printAfterBootout := false
	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) > 0 && args[0] == "bootout" {
			printAfterBootout = true
		}
		if len(args) > 0 && args[0] == "print" && printAfterBootout {
			return "", errors.New(`Could not find service "com.codex-remote.service" in domain for user gui: 501`)
		}
		return "", nil
	})()

	if err := launchdUserRestart(context.Background(), state); err != nil {
		t.Fatalf("launchdUserRestart: %v", err)
	}

	joined := strings.Join(calls, "; ")
	if !strings.Contains(joined, "bootout") || !strings.Contains(joined, "print") || !strings.Contains(joined, "bootstrap") {
		t.Fatalf("expected bootout + unload wait (print) + bootstrap restart call, got: %v", calls)
	}

	// Verify darwin plist PATH includes /opt/homebrew/bin and preserves ZDOTDIR.
	state.CurrentBinaryPath = seedBinary(t, filepath.Join(baseDir, "bin", "codex-remote"), "binary")
	t.Setenv("ZDOTDIR", "/Users/demo/.config/zsh")
	t.Setenv("SHELL", "/opt/homebrew/bin/fish")
	plist, err := renderLaunchdUserPlist(state)
	if err != nil {
		t.Fatalf("renderLaunchdUserPlist: %v", err)
	}
	for _, want := range []string{"/opt/homebrew/bin", "<key>SHELL</key>", "<string>/opt/homebrew/bin/fish</string>", "<key>ZDOTDIR</key>", "<string>/Users/demo/.config/zsh</string>"} {
		if !strings.Contains(plist, want) {
			t.Fatalf("darwin plist missing %q:\n%s", want, plist)
		}
	}
}

func TestLaunchdUserEnableBootstrapsAfterWriteOnlyInstall(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	binaryPath := seedBinary(t, filepath.Join(baseDir, "bin", "codex-remote"), "binary")
	t.Setenv("PATH", "/usr/bin")

	state := InstallState{
		InstanceID:        "stable",
		BaseDir:           baseDir,
		StatePath:         defaultInstallStatePathForInstance(baseDir, defaultInstanceID),
		CurrentBinaryPath: binaryPath,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})
	if _, err := installLaunchdUserPlist(context.Background(), state); err != nil {
		t.Fatalf("installLaunchdUserPlist: %v", err)
	}

	var calls []string
	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "", nil
	})()

	if err := launchdUserEnable(context.Background(), state); err != nil {
		t.Fatalf("launchdUserEnable: %v", err)
	}

	if got, want := calls, []string{
		"enable gui/" + strconv.Itoa(os.Getuid()) + "/com.codex-remote.service",
		"bootstrap gui/" + strconv.Itoa(os.Getuid()) + " " + state.ServiceUnitPath,
	}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("launchctl calls = %#v, want %#v", got, want)
	}
}

func TestLaunchdUserDisablePersistsDisabledState(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	t.Setenv("PATH", "/usr/bin")

	state := InstallState{
		InstanceID: "stable",
		BaseDir:    baseDir,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	var calls []string
	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "", nil
	})()

	if err := launchdUserDisable(context.Background(), state); err != nil {
		t.Fatalf("launchdUserDisable: %v", err)
	}

	if got, want := calls, []string{
		"disable gui/" + strconv.Itoa(os.Getuid()) + "/com.codex-remote.service",
		"bootout gui/" + strconv.Itoa(os.Getuid()) + "/com.codex-remote.service",
	}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("launchctl calls = %#v, want %#v", got, want)
	}
}

func TestDetectAutostartDarwinReportsSupported(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)

	var calls []string
	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		// "print" returns not-found for empty state
		return "", fmt.Errorf("Could not find domain for label")
	})()

	status, err := DetectAutostart("")
	if err != nil {
		t.Fatalf("DetectAutostart: %v", err)
	}
	if status.Platform != "darwin" {
		t.Fatalf("Platform = %q, want darwin", status.Platform)
	}
	if !status.Supported {
		t.Fatalf("expected supported status on darwin, got %#v", status)
	}
	if status.Manager != ServiceManagerLaunchdUser {
		t.Fatalf("Manager = %q, want %q", status.Manager, ServiceManagerLaunchdUser)
	}
}

func TestDetectAutostartDarwinShowsEnabledWhenPlistConfigured(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	binaryPath := seedBinary(t, filepath.Join(baseDir, "bin", "codex-remote"), "binary")
	t.Setenv("PATH", "/usr/bin")

	// Create a configured state
	statePath := defaultInstallStatePathForInstance(baseDir, defaultInstanceID)
	state := InstallState{
		InstanceID:        "stable",
		BaseDir:           baseDir,
		StatePath:         statePath,
		ConfigPath:        filepath.Join(baseDir, ".config", "codex-remote", "config.json"),
		CurrentBinaryPath: binaryPath,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})
	state.ServiceManager = ServiceManagerLaunchdUser
	state.ServiceUnitPath = filepath.Join(baseDir, "Library", "LaunchAgents", "com.codex-remote.service.plist")

	// Write the plist file
	if err := os.MkdirAll(filepath.Dir(state.ServiceUnitPath), 0o755); err != nil {
		t.Fatalf("mkdir plist dir: %v", err)
	}
	if err := os.WriteFile(state.ServiceUnitPath, []byte("<plist/>"), 0o644); err != nil {
		t.Fatalf("write plist: %v", err)
	}
	if err := WriteState(statePath, state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		output := "state = running\npid = 12345\n"
		return output, nil
	})()

	status, err := DetectAutostart(statePath)
	if err != nil {
		t.Fatalf("DetectAutostart: %v", err)
	}
	if !status.Configured {
		t.Fatal("expected Configured=true")
	}
	if !status.Enabled {
		t.Fatal("expected Enabled=true when plist exists and launchd disabled override is false")
	}
	if status.Status != "enabled" {
		t.Fatalf("Status = %q, want enabled", status.Status)
	}
}

func TestDetectAutostartDarwinShowsConfiguredDisabledWhenLaunchdDisabled(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)

	statePath := defaultInstallStatePathForInstance(baseDir, defaultInstanceID)
	state := InstallState{
		InstanceID:     "stable",
		BaseDir:        baseDir,
		StatePath:      statePath,
		ConfigPath:     filepath.Join(baseDir, ".config", "codex-remote", "config.json"),
		ServiceManager: ServiceManagerLaunchdUser,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})
	if err := os.MkdirAll(filepath.Dir(state.ServiceUnitPath), 0o755); err != nil {
		t.Fatalf("mkdir plist dir: %v", err)
	}
	if err := os.WriteFile(state.ServiceUnitPath, []byte("<plist/>"), 0o644); err != nil {
		t.Fatalf("write plist: %v", err)
	}
	if err := WriteState(statePath, state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		return `disabled services = {
	"com.codex-remote.service" => true
}`, nil
	})()

	status, err := DetectAutostart(statePath)
	if err != nil {
		t.Fatalf("DetectAutostart: %v", err)
	}
	if !status.Configured {
		t.Fatal("expected Configured=true")
	}
	if status.Enabled {
		t.Fatalf("Enabled = true, want false: %#v", status)
	}
	if status.Status != "disabled" {
		t.Fatalf("Status = %q, want disabled", status.Status)
	}
}

func TestParseLaunchdPrintDisabled(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		label   string
		enabled bool
		ok      bool
	}{
		{
			name: "explicit disabled",
			output: `disabled services = {
	"com.codex-remote.service" => true
}`,
			label:   "com.codex-remote.service",
			enabled: false,
			ok:      true,
		},
		{
			name: "explicit enabled",
			output: `disabled services = {
	"com.codex-remote.service" => false
}`,
			label:   "com.codex-remote.service",
			enabled: true,
			ok:      true,
		},
		{
			name: "absent means enabled",
			output: `disabled services = {
}`,
			label:   "com.codex-remote.service",
			enabled: true,
			ok:      true,
		},
		{
			name:    "empty label",
			output:  `disabled services = {}`,
			label:   "",
			enabled: false,
			ok:      false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enabled, ok := parseLaunchdPrintDisabled(tt.output, tt.label)
			if enabled != tt.enabled || ok != tt.ok {
				t.Fatalf("parseLaunchdPrintDisabled() = %v/%v, want %v/%v", enabled, ok, tt.enabled, tt.ok)
			}
		})
	}
}

func TestXmlEscape(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"hello", "hello"},
		{"&", "&amp;"},
		{"<", "&lt;"},
		{">", "&gt;"},
		{`"`, "&quot;"},
		{"'", "&apos;"},
		{"<foo>&</foo>", "&lt;foo&gt;&amp;&lt;/foo&gt;"},
	}
	for _, tc := range tests {
		got := xmlEscape(tc.input)
		if got != tc.want {
			t.Fatalf("xmlEscape(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestLaunchdUserStopAndWaitWaitsForFullUnload(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	binaryPath := seedBinary(t, filepath.Join(baseDir, "bin", "codex-remote"), "binary")
	t.Setenv("PATH", "/usr/bin")

	state := InstallState{
		InstanceID:        "stable",
		BaseDir:           baseDir,
		StatePath:         defaultInstallStatePathForInstance(baseDir, defaultInstanceID),
		CurrentBinaryPath: binaryPath,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})

	// bootout 之后服务不会立刻消失，而是先停在 state = SIGTERMed
	// （daemon 仍在优雅关闭 headless 实例）。此时对同一 label 执行 bootstrap 会返回
	// "Bootstrap failed: 5: Input/output error"，因此 StopAndWait 必须等到 print 报
	// missing 才能返回，不能把 state != running 当作已停止。
	printCalls := 0
	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		if len(args) == 0 {
			return "", nil
		}
		switch args[0] {
		case "bootout":
			return "", nil
		case "print":
			printCalls++
			if printCalls < 3 {
				return "state = SIGTERMed\n", nil
			}
			return "", errors.New(`Could not find service "com.codex-remote.service" in domain for user gui: 501`)
		}
		return "", nil
	})()

	if err := launchdUserStopAndWait(context.Background(), state, 5*time.Second, 5*time.Millisecond); err != nil {
		t.Fatalf("launchdUserStopAndWait: %v", err)
	}
	if printCalls < 3 {
		t.Fatalf("StopAndWait returned while the service was still SIGTERMed; print calls=%d", printCalls)
	}
}

func TestLaunchdPlistAbandonProcessGroupAndNonGUIWarning(t *testing.T) {
	defer withDarwinGOOS(t)()
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	binaryPath := seedBinary(t, filepath.Join(baseDir, "bin", "codex-remote"), "binary")
	state := InstallState{
		InstanceID:        "stable",
		BaseDir:           baseDir,
		StatePath:         defaultInstallStatePathForInstance(baseDir, defaultInstanceID),
		ConfigPath:        defaultConfigPathForInstance(baseDir, defaultInstanceID),
		CurrentBinaryPath: binaryPath,
		ServiceManager:    ServiceManagerLaunchdUser,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:     state.InstanceID,
		StatePath:      state.StatePath,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})
	plist, err := renderLaunchdUserPlist(state)
	if err != nil {
		t.Fatalf("renderLaunchdUserPlist: %v", err)
	}
	if !strings.Contains(plist, "<key>AbandonProcessGroup</key>") || !strings.Contains(plist, "<true/>") {
		t.Fatalf("plist missing AbandonProcessGroup:\n%s", plist)
	}
	driver, ok := managedServiceDriverForManager(ServiceManagerLaunchdUser)
	if !ok || !driver.EnableBeforeEnsureReady {
		t.Fatalf("expected launchd_user driver EnableBeforeEnsureReady=true, got %+v", driver)
	}

	defer withMockLaunchctl(t, func(_ context.Context, args ...string) (string, error) {
		return "Could not find domain for", errors.New("exit status 113: Could not find domain for")
	})()
	enabled, warning, detectErr := detectLaunchdUserEnabled(context.Background(), state)
	if detectErr != nil {
		t.Fatalf("expected non-GUI domain error to degrade cleanly, got err=%v", detectErr)
	}
	if enabled || warning == "" {
		t.Fatalf("expected disabled + warning on non-GUI SSH session, got enabled=%v warning=%q", enabled, warning)
	}
}
