package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/kxn/codex-remote-feishu/internal/config"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRunPackagedInstallFirstInstallWritesStateAndJSONResult(t *testing.T) {
	t.Setenv(repoRootEnvVar, t.TempDir())
	baseDir := t.TempDir()
	sourceBinary := seedBinary(t, filepath.Join(baseDir, "pkg", xutil.ExecutableName(runtime.GOOS)), "package-binary")
	resultFile := filepath.Join(baseDir, "result", "packaged-install.ini")

	originalValidator := sourceBinaryValidator
	sourceBinaryValidator = func(string) error { return nil }
	defer func() { sourceBinaryValidator = originalValidator }()

	originalSystemctl := systemctlUserRunner
	systemctlUserRunner = func(_ context.Context, _ ...string) (string, error) { return "", nil }
	defer func() { systemctlUserRunner = originalSystemctl }()

	originalEnsureReady := packagedInstallEnsureReadyFunc
	packagedInstallEnsureReadyFunc = func(_ context.Context, _ string, _ string) (DaemonReadyStatus, error) {
		return DaemonReadyStatus{
			AdminURL:      "http://localhost:9501/admin/",
			SetupURL:      "http://localhost:9501/setup",
			SetupRequired: true,
			LogPath:       filepath.Join(baseDir, "logs", "daemon.log"),
		}, nil
	}
	defer func() { packagedInstallEnsureReadyFunc = originalEnsureReady }()

	var stdout bytes.Buffer
	if err := RunPackagedInstall([]string{
		"-base-dir", baseDir,
		"-binary", sourceBinary,
		"-current-version", "v1.2.3",
		"-format", "json",
		"-result-file", resultFile,
	}, bytes.NewBuffer(nil), &stdout, &bytes.Buffer{}, "vtest"); err != nil {
		t.Fatalf("RunPackagedInstall first install: %v", err)
	}

	var result PackagedInstallResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode result json: %v", err)
	}
	if !result.OK {
		t.Fatalf("result.OK = false, want true: %#v", result)
	}
	if result.Mode != string(packagedInstallModeFirstInstall) {
		t.Fatalf("result.Mode = %q, want %q", result.Mode, packagedInstallModeFirstInstall)
	}
	if result.CurrentSlot != "v1.2.3" {
		t.Fatalf("result.CurrentSlot = %q, want v1.2.3", result.CurrentSlot)
	}
	wantManager := packagedInstallFirstInstallServiceManager(runtime.GOOS)
	if result.ServiceManager != string(wantManager) {
		t.Fatalf("result.ServiceManager = %q, want %q", result.ServiceManager, wantManager)
	}
	if result.StartupMode != string(PackagedInstallStartupModeLoginAutostart) {
		t.Fatalf("result.StartupMode = %q, want login_autostart", result.StartupMode)
	}
	if result.SetupURL != "http://localhost:9501/setup" {
		t.Fatalf("result.SetupURL = %q, want setup url", result.SetupURL)
	}
	assertPackagedInstallResultFileContains(t, resultFile,
		"ok=true",
		"mode=first_install",
		"serviceManager="+string(wantManager),
		"startupMode=login_autostart",
		"currentVersion=v1.2.3",
		"setupRequired=true",
		"setupURL=http://localhost:9501/setup",
	)

	statePath := defaultInstallStatePathForInstance(baseDir, defaultInstanceID)
	state, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if state.CurrentVersion != "v1.2.3" {
		t.Fatalf("CurrentVersion = %q, want v1.2.3", state.CurrentVersion)
	}
	if state.CurrentSlot != "v1.2.3" {
		t.Fatalf("CurrentSlot = %q, want v1.2.3", state.CurrentSlot)
	}
	if state.InstallSource != InstallSourceRelease {
		t.Fatalf("InstallSource = %q, want release", state.InstallSource)
	}
	if state.ServiceManager != wantManager {
		t.Fatalf("ServiceManager = %q, want %q", state.ServiceManager, wantManager)
	}
}

func TestRunPackagedFirstInstallWritesManagedServiceUnitBeforeEnsureReady(t *testing.T) {
	tests := []struct {
		name        string
		goos        string
		binaryName  string
		unitExists  func(baseDir, instanceID string) bool
		stubRunner  func(t *testing.T)
		wantManager ServiceManager
	}{
		{
			name:       "windows task scheduler",
			goos:       "windows",
			binaryName: "codex-remote.exe",
			unitExists: func(baseDir, instanceID string) bool {
				_, err := os.Stat(taskSchedulerXMLPathForInstance(baseDir, instanceID))
				return err == nil
			},
			stubRunner: func(t *testing.T) {
				originalPSRunner := taskSchedulerPowerShellRunner
				taskSchedulerPowerShellRunner = func(_ context.Context, _ string) (string, error) { return "", nil }
				t.Cleanup(func() { taskSchedulerPowerShellRunner = originalPSRunner })
			},
			wantManager: ServiceManagerTaskSchedulerLogon,
		},
		{
			name:       "darwin launchd",
			goos:       "darwin",
			binaryName: "codex-remote",
			unitExists: func(baseDir, instanceID string) bool {
				_, err := os.Stat(launchdUserPlistPathForInstance(baseDir, instanceID))
				return err == nil
			},
			stubRunner:  func(t *testing.T) {},
			wantManager: ServiceManagerLaunchdUser,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			baseDir := t.TempDir()
			repoRoot := filepath.Join(baseDir, "repo")
			if err := os.MkdirAll(repoRoot, 0o755); err != nil {
				t.Fatalf("mkdir repo root: %v", err)
			}
			t.Setenv(repoRootEnvVar, repoRoot)
			sourceBinary := seedBinary(t, filepath.Join(baseDir, "pkg", tc.binaryName), "package-binary")
			selection, err := resolveInstallInstanceSelection("", baseDir, "", tc.goos)
			if err != nil {
				t.Fatalf("resolve selection: %v", err)
			}

			originalGOOS := serviceRuntimeGOOS
			serviceRuntimeGOOS = tc.goos
			t.Cleanup(func() { serviceRuntimeGOOS = originalGOOS })
			tc.stubRunner(t)

			originalEnsureReady := packagedInstallEnsureReadyFunc
			unitPresentAtReady := false
			packagedInstallEnsureReadyFunc = func(_ context.Context, statePath, _ string) (DaemonReadyStatus, error) {
				state, loadErr := LoadState(statePath)
				if loadErr != nil {
					t.Fatalf("LoadState at ensure-ready: %v", loadErr)
				}
				unitPresentAtReady = tc.unitExists(state.BaseDir, state.InstanceID)
				if !unitPresentAtReady {
					t.Fatalf("managed service unit missing when EnsureReady invoked (goos=%s)", tc.goos)
				}
				return DaemonReadyStatus{
					AdminURL:      "http://localhost:9501/admin/",
					SetupURL:      "http://localhost:9501/setup",
					SetupRequired: true,
				}, nil
			}
			t.Cleanup(func() { packagedInstallEnsureReadyFunc = originalEnsureReady })

			result, err := runPackagedFirstInstall(context.Background(), packagedInstallOptions{
				Selection:      &selection,
				StatePath:      selection.StatePath,
				InstallBinDir:  selection.InstallBinDir,
				SourceBinary:   sourceBinary,
				CurrentVersion: "v1.0.0",
				InstallSource:  InstallSourceRelease,
				CurrentTrack:   ReleaseTrackProduction,
				GOOS:           tc.goos,
			})
			if err != nil {
				t.Fatalf("runPackagedFirstInstall: %v", err)
			}
			if !result.OK {
				t.Fatalf("result.OK = false, want true: %#v", result)
			}
			if !unitPresentAtReady {
				t.Fatal("EnsureReady was not invoked")
			}
			if result.ServiceManager != string(tc.wantManager) {
				t.Fatalf("result.ServiceManager = %q, want %q", result.ServiceManager, tc.wantManager)
			}
			if !tc.unitExists(baseDir, selection.InstanceID) {
				t.Fatalf("managed service unit missing after first install (goos=%s)", tc.goos)
			}
		})
	}
}

func TestRunPackagedInstallRepairOverwritesLiveBinaryAndClearsUpgradeState(t *testing.T) {
	t.Setenv(repoRootEnvVar, t.TempDir())
	baseDir := t.TempDir()
	statePath := defaultInstallStatePathForInstance(baseDir, defaultInstanceID)
	resultFile := filepath.Join(baseDir, "result", "packaged-install.ini")
	liveBinary := seedBinary(t, filepath.Join(baseDir, "installed-bin", xutil.ExecutableName(runtime.GOOS)), "old-binary")
	sourceBinary := seedBinary(t, filepath.Join(baseDir, "pkg", xutil.ExecutableName(runtime.GOOS)), "new-binary")
	versionsRoot := filepath.Join(baseDir, "releases")
	if err := WriteState(statePath, InstallState{
		InstanceID:        defaultInstanceID,
		BaseDir:           baseDir,
		ConfigPath:        defaultConfigPathForInstance(baseDir, defaultInstanceID),
		StatePath:         statePath,
		ServiceManager:    ServiceManagerDetached,
		InstallSource:     InstallSourceRelease,
		CurrentTrack:      ReleaseTrackProduction,
		CurrentVersion:    "v1.0.0",
		CurrentBinaryPath: liveBinary,
		VersionsRoot:      versionsRoot,
		CurrentSlot:       "v1.0.0",
		PendingUpgrade: &PendingUpgrade{
			Phase: PendingUpgradePhasePrepared,
		},
		RollbackCandidate: &RollbackCandidate{BinaryPath: liveBinary},
	}); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	originalValidator := sourceBinaryValidator
	sourceBinaryValidator = func(string) error { return nil }
	defer func() { sourceBinaryValidator = originalValidator }()

	originalEnsureReady := packagedInstallEnsureReadyFunc
	packagedInstallEnsureReadyFunc = func(_ context.Context, _ string, _ string) (DaemonReadyStatus, error) {
		return DaemonReadyStatus{
			AdminURL:      "http://localhost:9501/admin/",
			SetupRequired: false,
			LogPath:       filepath.Join(baseDir, "logs", "daemon.log"),
		}, nil
	}
	defer func() { packagedInstallEnsureReadyFunc = originalEnsureReady }()

	var stdout bytes.Buffer
	if err := RunPackagedInstall([]string{
		"-state-path", statePath,
		// #808-C: versionsRoot is no longer persisted in install-state.json,
		// so the caller must supply it when it differs from the derived
		// default (the test uses a custom releases root).
		"-versions-root", versionsRoot,
		"-binary", sourceBinary,
		"-current-version", "v1.2.0-beta.1",
		"-format", "json",
		"-result-file", resultFile,
	}, bytes.NewBuffer(nil), &stdout, &bytes.Buffer{}, "vtest"); err != nil {
		t.Fatalf("RunPackagedInstall repair: %v", err)
	}

	var result PackagedInstallResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode result json: %v", err)
	}
	if !result.OK {
		t.Fatalf("result.OK = false, want true: %#v", result)
	}
	if result.Mode != string(packagedInstallModeRepair) {
		t.Fatalf("result.Mode = %q, want repair", result.Mode)
	}
	if result.CurrentSlot != "v1.2.0-beta.1" {
		t.Fatalf("result.CurrentSlot = %q, want new slot", result.CurrentSlot)
	}
	if result.CurrentTrack != string(ReleaseTrackBeta) {
		t.Fatalf("result.CurrentTrack = %q, want beta", result.CurrentTrack)
	}
	if result.ServiceManager != string(ServiceManagerDetached) {
		t.Fatalf("result.ServiceManager = %q, want detached", result.ServiceManager)
	}
	if result.StartupMode != string(PackagedInstallStartupModeManual) {
		t.Fatalf("result.StartupMode = %q, want manual", result.StartupMode)
	}
	assertPackagedInstallResultFileContains(t, resultFile,
		"ok=true",
		"mode=repair",
		"serviceManager=detached",
		"startupMode=manual",
		"currentTrack=beta",
		"currentVersion=v1.2.0-beta.1",
	)

	updated, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState updated: %v", err)
	}
	if updated.PendingUpgrade != nil {
		t.Fatalf("PendingUpgrade = %#v, want nil", updated.PendingUpgrade)
	}
	if updated.RollbackCandidate != nil {
		t.Fatalf("RollbackCandidate = %#v, want nil", updated.RollbackCandidate)
	}
	if updated.CurrentTrack != ReleaseTrackBeta {
		t.Fatalf("CurrentTrack = %q, want beta", updated.CurrentTrack)
	}
	if updated.CurrentVersion != "v1.2.0-beta.1" {
		t.Fatalf("CurrentVersion = %q, want new version", updated.CurrentVersion)
	}

	raw, err := os.ReadFile(liveBinary)
	if err != nil {
		t.Fatalf("read live binary: %v", err)
	}
	if string(raw) != "new-binary" {
		t.Fatalf("live binary content = %q, want new-binary", string(raw))
	}
	if _, err := os.Stat(filepath.Join(versionsRoot, "v1.2.0-beta.1", xutil.ExecutableName(runtime.GOOS))); err != nil {
		t.Fatalf("expected staged binary: %v", err)
	}
}

func TestRunPackagedInstallWritesResultFileOnRepairFailure(t *testing.T) {
	t.Setenv(repoRootEnvVar, t.TempDir())
	baseDir := t.TempDir()
	statePath := defaultInstallStatePathForInstance(baseDir, defaultInstanceID)
	resultFile := filepath.Join(baseDir, "result", "packaged-install.ini")
	liveBinary := seedBinary(t, filepath.Join(baseDir, "installed-bin", xutil.ExecutableName(runtime.GOOS)), "old-binary")
	sourceBinary := seedBinary(t, filepath.Join(baseDir, "pkg", xutil.ExecutableName(runtime.GOOS)), "new-binary")

	if err := WriteState(statePath, InstallState{
		InstanceID:        defaultInstanceID,
		BaseDir:           baseDir,
		ConfigPath:        defaultConfigPathForInstance(baseDir, defaultInstanceID),
		StatePath:         statePath,
		ServiceManager:    ServiceManagerDetached,
		InstallSource:     InstallSourceRelease,
		CurrentTrack:      ReleaseTrackProduction,
		CurrentVersion:    "v1.0.0",
		CurrentBinaryPath: liveBinary,
		VersionsRoot:      filepath.Join(baseDir, "releases"),
		CurrentSlot:       "v1.0.0",
	}); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	originalValidator := sourceBinaryValidator
	sourceBinaryValidator = func(string) error { return nil }
	defer func() { sourceBinaryValidator = originalValidator }()

	var stdout bytes.Buffer
	err := RunPackagedInstall([]string{
		"-state-path", statePath,
		"-binary", sourceBinary,
		"-install-bin-dir", filepath.Join(baseDir, "ignored"),
		"-result-file", resultFile,
	}, bytes.NewBuffer(nil), &stdout, &bytes.Buffer{}, "vtest")
	if err == nil {
		t.Fatal("RunPackagedInstall error = nil, want failure")
	}
	if !strings.Contains(err.Error(), "-install-bin-dir cannot be used for existing installs") {
		t.Fatalf("RunPackagedInstall error = %v, want existing-install install-bin-dir rejection", err)
	}
	assertPackagedInstallResultFileContains(t, resultFile,
		"ok=false",
		"mode=repair",
		"serviceManager=detached",
		"startupMode=manual",
		"error=-install-bin-dir cannot be used for existing installs",
	)
}

func TestCopyPackagedRepairLiveBinaryRetriesWindowsFileLock(t *testing.T) {
	attempts := 0
	err := copyPackagedRepairLiveBinary(
		context.Background(),
		"windows",
		"source",
		"target",
		50*time.Millisecond,
		time.Millisecond,
		func(sourcePath, targetPath string) error {
			attempts++
			if attempts == 1 {
				return errors.New("rename target: Access is denied.")
			}
			if sourcePath != "source" || targetPath != "target" {
				t.Fatalf("copy args = %q %q", sourcePath, targetPath)
			}
			return nil
		},
	)
	if err != nil {
		t.Fatalf("copyPackagedRepairLiveBinary: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
}

func TestRunPackagedRepairMigratesVersionScopedLiveBinaryToCanonicalDir(t *testing.T) {
	t.Setenv(repoRootEnvVar, t.TempDir())
	baseDir := t.TempDir()
	versionsRoot := filepath.Join(baseDir, "releases")
	statePath := defaultInstallStatePathForInstance(baseDir, defaultInstanceID)
	// Live binary is in a version-scoped legacy slot.
	liveBinary := seedBinary(t, filepath.Join(versionsRoot, "v1.8.4", xutil.ExecutableName(runtime.GOOS)), "old-binary")
	sourceBinary := seedBinary(t, filepath.Join(baseDir, "pkg", xutil.ExecutableName(runtime.GOOS)), "new-binary")
	if err := WriteState(statePath, InstallState{
		InstanceID:        defaultInstanceID,
		BaseDir:           baseDir,
		ConfigPath:        defaultConfigPathForInstance(baseDir, defaultInstanceID),
		StatePath:         statePath,
		ServiceManager:    ServiceManagerDetached,
		InstallSource:     InstallSourceRelease,
		CurrentTrack:      ReleaseTrackProduction,
		CurrentVersion:    "v1.8.4",
		CurrentBinaryPath: liveBinary,
		VersionsRoot:      versionsRoot,
		CurrentSlot:       "v1.8.4",
	}); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	originalValidator := sourceBinaryValidator
	sourceBinaryValidator = func(string) error { return nil }
	defer func() { sourceBinaryValidator = originalValidator }()

	originalEnsureReady := packagedInstallEnsureReadyFunc
	packagedInstallEnsureReadyFunc = func(_ context.Context, _ string, _ string) (DaemonReadyStatus, error) {
		return DaemonReadyStatus{AdminURL: "http://localhost:9501/admin/"}, nil
	}
	defer func() { packagedInstallEnsureReadyFunc = originalEnsureReady }()

	var stdout bytes.Buffer
	if err := RunPackagedInstall([]string{
		"-state-path", statePath,
		"-versions-root", versionsRoot,
		"-binary", sourceBinary,
		"-current-version", "v1.9.0",
		"-format", "json",
	}, bytes.NewBuffer(nil), &stdout, &bytes.Buffer{}, "v1.9.0"); err != nil {
		t.Fatalf("RunPackagedInstall repair: %v", err)
	}

	var result PackagedInstallResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode result json: %v", err)
	}
	if !result.OK {
		t.Fatalf("result.OK = false, want true: %#v", result)
	}

	// After repair, the installed binary should be in the canonical bin dir,
	// not the version-scoped slot.
	wantBinDir := defaultInstallBinDirForInstance(runtime.GOOS, baseDir, defaultInstanceID)
	wantBinaryPath := filepath.Join(wantBinDir, xutil.ExecutableName(runtime.GOOS))
	if result.InstalledBinary != wantBinaryPath {
		t.Fatalf("result.InstalledBinary = %q, want %q", result.InstalledBinary, wantBinaryPath)
	}

	updated, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState updated: %v", err)
	}
	if updated.CurrentBinaryPath != wantBinaryPath {
		t.Fatalf("CurrentBinaryPath = %q, want %q", updated.CurrentBinaryPath, wantBinaryPath)
	}
	// The new binary content should be at the canonical path.
	raw, err := os.ReadFile(wantBinaryPath)
	if err != nil {
		t.Fatalf("ReadFile(canonical binary): %v", err)
	}
	if string(raw) != "new-binary" {
		t.Fatalf("canonical binary content = %q, want new-binary", string(raw))
	}
}

func TestRunPackagedRepairPreservesCustomInstallDir(t *testing.T) {
	t.Setenv(repoRootEnvVar, t.TempDir())
	baseDir := t.TempDir()
	customBinDir := filepath.Join(baseDir, "custom-bin")
	statePath := defaultInstallStatePathForInstance(baseDir, defaultInstanceID)
	liveBinary := seedBinary(t, filepath.Join(customBinDir, xutil.ExecutableName(runtime.GOOS)), "old-binary")
	sourceBinary := seedBinary(t, filepath.Join(baseDir, "pkg", xutil.ExecutableName(runtime.GOOS)), "new-binary")
	versionsRoot := filepath.Join(baseDir, "releases")
	if err := WriteState(statePath, InstallState{
		InstanceID:        defaultInstanceID,
		BaseDir:           baseDir,
		ConfigPath:        defaultConfigPathForInstance(baseDir, defaultInstanceID),
		StatePath:         statePath,
		ServiceManager:    ServiceManagerDetached,
		InstallSource:     InstallSourceRelease,
		CurrentVersion:    "v1.0.0",
		CurrentBinaryPath: liveBinary,
		VersionsRoot:      versionsRoot,
		CurrentSlot:       "v1.0.0",
	}); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	originalValidator := sourceBinaryValidator
	sourceBinaryValidator = func(string) error { return nil }
	defer func() { sourceBinaryValidator = originalValidator }()

	originalEnsureReady := packagedInstallEnsureReadyFunc
	packagedInstallEnsureReadyFunc = func(_ context.Context, _ string, _ string) (DaemonReadyStatus, error) {
		return DaemonReadyStatus{AdminURL: "http://localhost:9501/admin/"}, nil
	}
	defer func() { packagedInstallEnsureReadyFunc = originalEnsureReady }()

	var stdout bytes.Buffer
	if err := RunPackagedInstall([]string{
		"-state-path", statePath,
		"-versions-root", versionsRoot,
		"-binary", sourceBinary,
		"-current-version", "v1.1.0",
		"-format", "json",
	}, bytes.NewBuffer(nil), &stdout, &bytes.Buffer{}, "v1.1.0"); err != nil {
		t.Fatalf("RunPackagedInstall repair: %v", err)
	}

	var result PackagedInstallResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode result json: %v", err)
	}
	if !result.OK {
		t.Fatalf("result.OK = false, want true: %#v", result)
	}

	// Custom dir should be preserved — no migration.
	wantBinaryPath := filepath.Join(customBinDir, xutil.ExecutableName(runtime.GOOS))
	if result.InstalledBinary != wantBinaryPath {
		t.Fatalf("result.InstalledBinary = %q, want %q (custom dir preserved)", result.InstalledBinary, wantBinaryPath)
	}

	updated, err := LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if updated.CurrentBinaryPath != wantBinaryPath {
		t.Fatalf("CurrentBinaryPath = %q, want %q (custom dir preserved)", updated.CurrentBinaryPath, wantBinaryPath)
	}
	// New binary content should be at the custom path.
	raw, err := os.ReadFile(wantBinaryPath)
	if err != nil {
		t.Fatalf("ReadFile(custom binary): %v", err)
	}
	if string(raw) != "new-binary" {
		t.Fatalf("custom binary content = %q, want new-binary", string(raw))
	}
}

func assertPackagedInstallResultFileContains(t *testing.T, path string, wantFragments ...string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", path, err)
	}
	got := string(raw)
	for _, fragment := range wantFragments {
		if !strings.Contains(got, fragment) {
			t.Fatalf("result file %q missing %q in:\n%s", path, fragment, got)
		}
	}
}

func TestPackagedInstallRescueCorruptStateRecentPendingUpgradeAndManagedUnit(t *testing.T) {
	t.Setenv(repoRootEnvVar, t.TempDir())
	baseDir := t.TempDir()
	stubServiceUserHome(t, baseDir)
	statePath := defaultInstallStatePathForInstance(baseDir, defaultInstanceID)
	sourceBinary := seedBinary(t, filepath.Join(baseDir, "pkg", xutil.ExecutableName(runtime.GOOS)), "rescued-binary")

	originalGOOS := serviceRuntimeGOOS
	originalHome := serviceUserHomeDir
	originalRunner := systemctlUserRunner
	serviceRuntimeGOOS = "linux"
	serviceUserHomeDir = func() (string, error) { return baseDir, nil }
	var systemctlCalls []string
	unitEnabledOutput := "enabled\n"
	systemctlUserRunner = func(_ context.Context, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		systemctlCalls = append(systemctlCalls, joined)
		if len(args) > 0 {
			switch args[0] {
			case "show":
				return "ActiveState=inactive\n", nil
			case "is-enabled":
				return unitEnabledOutput, nil
			}
		}
		return "", nil
	}
	defer func() {
		serviceRuntimeGOOS = originalGOOS
		serviceUserHomeDir = originalHome
		systemctlUserRunner = originalRunner
	}()

	originalValidator := sourceBinaryValidator
	sourceBinaryValidator = func(string) error { return nil }
	defer func() { sourceBinaryValidator = originalValidator }()

	originalEnsureReady := packagedInstallEnsureReadyFunc
	packagedInstallEnsureReadyFunc = func(_ context.Context, _ string, _ string) (DaemonReadyStatus, error) {
		return DaemonReadyStatus{AdminURL: "http://localhost:9501/admin/", LogPath: filepath.Join(baseDir, "logs", "daemon.log")}, nil
	}
	defer func() { packagedInstallEnsureReadyFunc = originalEnsureReady }()

	// 1. Corrupt install-state.json still probes as repairable and succeeds via RunPackagedInstall.
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, []byte("{corrupt json"), 0o644); err != nil {
		t.Fatal(err)
	}
	var probeOut bytes.Buffer
	if err := RunPackagedInstallProbe([]string{"-base-dir", baseDir, "-state-path", statePath, "-format", "json"}, bytes.NewBuffer(nil), &probeOut, &bytes.Buffer{}, "v2.0.0"); err != nil {
		t.Fatalf("RunPackagedInstallProbe(corrupt): %v", err)
	}
	var probeRes PackagedInstallProbeResult
	if err := json.Unmarshal(probeOut.Bytes(), &probeRes); err != nil || !probeRes.OK || probeRes.Mode != string(packagedInstallModeRepair) {
		t.Fatalf("expected OK repair probe on corrupt state, got %+v err=%v", probeRes, err)
	}

	var repairOut bytes.Buffer
	if err := RunPackagedInstall([]string{
		"-base-dir", baseDir,
		"-state-path", statePath,
		"-binary", sourceBinary,
		"-current-version", "v2.0.0",
		"-format", "json",
	}, bytes.NewBuffer(nil), &repairOut, &bytes.Buffer{}, "v2.0.0"); err != nil {
		t.Fatalf("RunPackagedInstall(corrupt): %v", err)
	}
	var repairRes PackagedInstallResult
	if err := json.Unmarshal(repairOut.Bytes(), &repairRes); err != nil || !repairRes.OK {
		t.Fatalf("expected repair success from corrupt state, got %+v err=%v", repairRes, err)
	}
	unitPath := systemdUserUnitPathForInstance(baseDir, defaultInstanceID)
	if _, err := os.Stat(unitPath); err != nil {
		t.Fatalf("expected managed systemd unit rebuilt during repair: %v", err)
	}

	// 2. Delete unit on disk and set a <5m active PendingUpgrade; default repair rejects, while -force rescues & rebuilds unit immediately.
	if err := os.Remove(unitPath); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	recent := time.Now().UTC().Add(-30 * time.Second)
	loaded.PendingUpgrade = &PendingUpgrade{
		Phase:       PendingUpgradePhaseSwitching,
		RequestedAt: &recent,
	}
	loaded.CurrentBinaryPath = ""
	if err := WriteState(statePath, loaded); err != nil {
		t.Fatal(err)
	}

	repairOut.Reset()
	err = RunPackagedInstall([]string{
		"-base-dir", baseDir,
		"-state-path", statePath,
		"-binary", sourceBinary,
		"-current-version", "v2.0.1",
		"-format", "json",
	}, bytes.NewBuffer(nil), &repairOut, &bytes.Buffer{}, "v2.0.1")
	if err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("expected recent PendingUpgrade without -force to reject, got %v", err)
	}

	repairOut.Reset()
	if err := RunPackagedInstall([]string{
		"-force",
		"-base-dir", baseDir,
		"-state-path", statePath,
		"-binary", sourceBinary,
		"-current-version", "v2.0.1",
		"-format", "json",
	}, bytes.NewBuffer(nil), &repairOut, &bytes.Buffer{}, "v2.0.1"); err != nil {
		t.Fatalf("RunPackagedInstall(-force recent pending + missing binary/unit): %v", err)
	}
	if _, err := os.Stat(unitPath); err != nil {
		t.Fatalf("expected deleted managed unit recreated: %v", err)
	}

	// 3. fallbackDaemonStatus preserves LogPath.
	st := fallbackDaemonStatus(relayruntime.Paths{DaemonLogFile: "/tmp/daemon.log"}, config.AppConfig{})
	if st.LogPath != "/tmp/daemon.log" {
		t.Fatalf("fallbackDaemonStatus LogPath = %q, want /tmp/daemon.log", st.LogPath)
	}

	// 4. Preserve disabled autostart (#808-D) when unit exists on disk and was explicitly disabled.
	unitEnabledOutput = "disabled\n"
	systemctlCalls = nil
	repairOut.Reset()
	if err := RunPackagedInstall([]string{
		"-base-dir", baseDir,
		"-state-path", statePath,
		"-binary", sourceBinary,
		"-current-version", "v2.0.2",
		"-format", "json",
	}, bytes.NewBuffer(nil), &repairOut, &bytes.Buffer{}, "v2.0.2"); err != nil {
		t.Fatalf("RunPackagedInstall(disabled unit): %v", err)
	}
	for _, call := range systemctlCalls {
		if strings.HasPrefix(call, "enable ") {
			t.Fatalf("expected disabled autostart not to be re-enabled during repair, calls=%v", systemctlCalls)
		}
	}

	// 5. importLocalBinaryForUpgrade self-copy (sourceBinary == targetBinary) is a safe no-op.
	reloaded, err := LoadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	targetSelfBinary := filepath.Join(reloaded.VersionsRoot, "v2.0.2", xutil.ExecutableName(runtime.GOOS))
	if _, err := os.Stat(targetSelfBinary); err != nil {
		t.Fatalf("expected staged binary at %q: %v", targetSelfBinary, err)
	}
	gotSlot, err := importLocalBinaryForUpgrade(reloaded, targetSelfBinary, "v2.0.2")
	if err != nil {
		t.Fatalf("importLocalBinaryForUpgrade(self-copy): %v", err)
	}
	if gotSlot != "v2.0.2" {
		t.Fatalf("gotSlot = %q, want v2.0.2", gotSlot)
	}
	if _, err := os.Stat(targetSelfBinary); err != nil {
		t.Fatalf("expected staged self-copy binary preserved at %q: %v", targetSelfBinary, err)
	}
}
