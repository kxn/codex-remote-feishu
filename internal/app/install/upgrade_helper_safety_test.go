package install

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func TestNextUpgradeHelperUnitNameAndWindowsTaskLauncherAndCleanup(t *testing.T) {
	originalGOOS := serviceRuntimeGOOS
	originalRunner := taskSchedulerRunner
	defer func() {
		serviceRuntimeGOOS = originalGOOS
		taskSchedulerRunner = originalRunner
	}()
	serviceRuntimeGOOS = "windows"
	t.Setenv("USERNAME", "alice")

	stateValue := InstallState{
		InstanceID:     defaultInstanceID,
		ServiceManager: ServiceManagerTaskSchedulerLogon,
	}
	unitName := NextUpgradeHelperUnitName(stateValue)
	if !strings.HasPrefix(unitName, `\CodexRemoteFeishu\upgrade-helper-`) {
		t.Fatalf("NextUpgradeHelperUnitName = %q, want windows task prefix", unitName)
	}

	var calls [][]string
	var createdXML string
	taskSchedulerRunner = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(args) >= 5 && args[0] == "/Create" && args[3] == "/XML" {
			raw, err := os.ReadFile(args[4])
			if err != nil {
				t.Fatalf("ReadFile xml: %v", err)
			}
			createdXML = decodeTaskSchedulerOutput(raw)
		}
		return "", nil
	}

	dir := t.TempDir()
	helperBin := filepath.Join(dir, "upgrade-helper.exe")
	statePath := filepath.Join(dir, "install-state.json")
	res, err := StartUpgradeHelperProcess(context.Background(), UpgradeHelperLaunchOptions{
		State:        stateValue,
		HelperBinary: helperBin,
		StatePath:    statePath,
		UnitName:     unitName,
		DirectExec:   true,
	})
	if err != nil {
		t.Fatalf("StartUpgradeHelperProcess: %v", err)
	}
	if res.UnitName != unitName {
		t.Fatalf("UnitName = %q, want %q", res.UnitName, unitName)
	}
	if len(calls) != 2 || calls[0][0] != "/Create" || calls[1][0] != "/Run" {
		t.Fatalf("schtasks calls = %#v, want /Create then /Run", calls)
	}
	if !strings.Contains(createdXML, "upgrade-helper.exe") || !strings.Contains(createdXML, "PT10M") {
		t.Fatalf("unexpected task XML: %s", createdXML)
	}

	stateValue.PendingUpgrade = &PendingUpgrade{HelperUnitName: unitName}
	cleanupWindowsUpgradeHelperTask(stateValue)
	if len(calls) != 3 || calls[2][0] != "/Delete" || calls[2][2] != unitName {
		t.Fatalf("expected /Delete cleanup call for %s, calls = %#v", unitName, calls)
	}
}

func TestRunLocalBinaryUpgradePersistsHelperUnitAndRoutesBeforeLaunch(t *testing.T) {
	dir := t.TempDir()
	homeDir := t.TempDir()
	statePath := defaultInstallStatePathForInstance(dir, defaultInstanceID)
	currentBinary := seedBinary(t, filepath.Join(dir, "bin", xutil.ExecutableName(runtime.GOOS)), "old-bin")
	sourceBinary := seedBinary(t, filepath.Join(dir, "src", xutil.ExecutableName(runtime.GOOS)), "new-bin")

	originalGOOS := serviceRuntimeGOOS
	originalHome := serviceUserHomeDir
	originalStart := upgradeHelperStartSystemdUserTransientFunc
	originalSystemctl := systemctlUserRunner
	defer func() {
		serviceRuntimeGOOS = originalGOOS
		serviceUserHomeDir = originalHome
		upgradeHelperStartSystemdUserTransientFunc = originalStart
		systemctlUserRunner = originalSystemctl
	}()
	serviceRuntimeGOOS = "linux"
	serviceUserHomeDir = func() (string, error) { return homeDir, nil }
	systemctlUserRunner = func(_ context.Context, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "is-enabled" {
			return "enabled\n", nil
		}
		return "", nil
	}

	unitFile := filepath.Join(homeDir, ".config", "systemd", "user", "codex-remote.service")
	if err := os.MkdirAll(filepath.Dir(unitFile), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(unitFile, []byte("[Service]\nExecStart=/bin/true\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := WriteState(statePath, InstallState{
		InstanceID:        defaultInstanceID,
		BaseDir:           dir,
		StatePath:         statePath,
		ServiceManager:    ServiceManagerSystemdUser,
		CurrentVersion:    "v1.0.0",
		CurrentBinaryPath: currentBinary,
		VersionsRoot:      filepath.Join(dir, "releases"),
	}); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	var diskPhaseDuringLaunch string
	var diskUnitDuringLaunch string
	var diskSurfaceDuringLaunch string
	upgradeHelperStartSystemdUserTransientFunc = func(_ context.Context, opts systemdUserTransientCommandOptions) (string, error) {
		loaded, loadErr := LoadState(statePath)
		if loadErr != nil {
			t.Fatalf("LoadState during launch: %v", loadErr)
		}
		diskPhaseDuringLaunch = loaded.PendingUpgrade.Phase
		diskUnitDuringLaunch = loaded.PendingUpgrade.HelperUnitName
		diskSurfaceDuringLaunch = loaded.PendingUpgrade.SurfaceSessionID
		if diskUnitDuringLaunch != opts.UnitName {
			t.Fatalf("disk HelperUnitName = %q, launch opts UnitName = %q", diskUnitDuringLaunch, opts.UnitName)
		}
		return opts.UnitName, nil
	}

	if _, err := RunLocalBinaryUpgradeWithStatePath(LocalBinaryUpgradeOptions{
		StatePath:        statePath,
		SourceBinary:     sourceBinary,
		GatewayID:        "main",
		SurfaceSessionID: "feishu:main:chat:99",
		ChatID:           "chat-99",
		ActorUserID:      "user-99",
		SourceMessageID:  "msg-99",
	}); err != nil {
		t.Fatalf("RunLocalBinaryUpgradeWithStatePath: %v", err)
	}
	if diskPhaseDuringLaunch != PendingUpgradePhasePrepared || diskUnitDuringLaunch == "" || diskSurfaceDuringLaunch != "feishu:main:chat:99" {
		t.Fatalf("pre-launch state mismatch: phase=%q unit=%q surface=%q", diskPhaseDuringLaunch, diskUnitDuringLaunch, diskSurfaceDuringLaunch)
	}
}

func TestObserveUpgradeForStateVersionFingerprintAndLANListenHost(t *testing.T) {
	reportedVersion := "v1.1.0"
	reportedFP := ""
	bootstrapStatus := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz", "/api/admin/runtime-status", "/v1/status":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/admin/bootstrap-state":
			if bootstrapStatus != http.StatusOK {
				w.WriteHeader(bootstrapStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"setupRequired": false,
				"product": map[string]any{
					"version":          reportedVersion,
					"buildFingerprint": reportedFP,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	listenAddr := strings.TrimPrefix(server.URL, "http://")
	host, portStr, _, _ := netHostPortForTest(listenAddr)

	cfg := config.LoadedAppConfig{
		Config: config.AppConfig{
			Admin: config.AdminSettings{
				ListenHost: host,
				ListenPort: portStr,
			},
		},
	}
	stateValue := InstallState{
		PendingUpgrade: &PendingUpgrade{
			Source:        UpgradeSourceRelease,
			TargetVersion: "v1.1.0",
		},
	}

	if err := observeUpgradeForState(context.Background(), cfg, stateValue); err != nil {
		t.Fatalf("observeUpgradeForState exact match: %v", err)
	}

	reportedVersion = "v1.0.0"
	start := time.Now()
	err := observeUpgradeForState(context.Background(), cfg, stateValue)
	if err == nil || !strings.Contains(err.Error(), "reported version v1.0.0, expected v1.1.0") {
		t.Fatalf("expected version mismatch error, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("expected immediate fail on version mismatch, took %s", time.Since(start))
	}

	// Non-loopback LAN listenHost returns 401 on bootstrap-state while /healthz is 200 -> healthy.
	cfg.Config.Admin.ListenHost = "192.168.1.50"
	// Point fallbackAdminURL via ListenHost? Note fallbackAdminURL connects to displayAdminHost(ListenHost),
	// so verify probeUpgradeHealthForState directly for the LAN 401 path:
	bootstrapStatus = http.StatusUnauthorized
	coreOK, gwOK, probeErr := probeUpgradeHealthForState(
		context.Background(),
		server.URL+"/healthz",
		server.URL+"/api/admin/bootstrap-state",
		server.URL+"/api/admin/runtime-status",
		server.URL+"/v1/status",
		"192.168.1.50",
		"v1.1.0",
		"",
		true,
	)
	if probeErr != nil || !coreOK || !gwOK {
		t.Fatalf("LAN listenHost 401 probe = (%v, %v, %v), want (true, true, nil)", coreOK, gwOK, probeErr)
	}
}

func TestRollbackUpgradeStatePreservesRestoredUnitAcrossLinuxAndWindows(t *testing.T) {
	originalGOOS := serviceRuntimeGOOS
	originalSleep := upgradeHelperSleepFunc
	originalSystemctl := systemctlUserRunner
	originalTask := taskSchedulerRunner
	originalPS := taskSchedulerPowerShellRunner
	defer func() {
		serviceRuntimeGOOS = originalGOOS
		upgradeHelperSleepFunc = originalSleep
		systemctlUserRunner = originalSystemctl
		taskSchedulerRunner = originalTask
		taskSchedulerPowerShellRunner = originalPS
	}()
	upgradeHelperSleepFunc = func(time.Duration) {}

	// Linux systemd_user rollback preserves backed-up unit and runs daemon-reload.
	serviceRuntimeGOOS = "linux"
	dir := t.TempDir()
	homeDir := t.TempDir()
	originalHome := serviceUserHomeDir
	serviceUserHomeDir = func() (string, error) { return homeDir, nil }
	defer func() { serviceUserHomeDir = originalHome }()

	unitPath := systemdUserUnitPathForInstance(dir, defaultInstanceID)
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		t.Fatalf("MkdirAll unit: %v", err)
	}
	originalUnitContent := "[Unit]\nDescription=Original\n[Service]\nExecStart=/old/bin\n"
	if err := os.WriteFile(unitPath, []byte(originalUnitContent), 0o644); err != nil {
		t.Fatalf("WriteFile unit: %v", err)
	}
	oldBin := seedBinary(t, filepath.Join(dir, "bin", xutil.ExecutableName(runtime.GOOS)), "old-bin")
	stateValue := InstallState{
		InstanceID:        defaultInstanceID,
		BaseDir:           dir,
		ConfigPath:        filepath.Join(dir, "config.json"),
		StatePath:         filepath.Join(dir, "install-state.json"),
		ServiceManager:    ServiceManagerSystemdUser,
		ServiceUnitPath:   unitPath,
		CurrentVersion:    "v1.0.0",
		CurrentBinaryPath: oldBin,
		PendingUpgrade:    &PendingUpgrade{Phase: PendingUpgradePhaseObserving, TargetVersion: "v1.1.0"},
	}
	rb, err := PrepareRollbackCandidate(stateValue, "v1.1.0")
	if err != nil {
		t.Fatalf("PrepareRollbackCandidate: %v", err)
	}
	stateValue.RollbackCandidate = rb
	if err := os.WriteFile(unitPath, []byte("[Service]\nExecStart=/broken/new/bin\n"), 0o644); err != nil {
		t.Fatalf("overwrite unit: %v", err)
	}

	var calls []string
	systemctlUserRunner = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) > 0 && args[0] == "show" {
			return "inactive\n0\n", nil
		}
		return "", nil
	}
	_ = rollbackUpgradeState(context.Background(), stateValue.StatePath, stateValue, config.LoadedAppConfig{}, RuntimePathsForState(stateValue), os.ErrInvalid)

	gotUnit, _ := os.ReadFile(unitPath)
	if string(gotUnit) != originalUnitContent {
		t.Fatalf("rollback overwrote restored systemd unit:\ngot:  %q\nwant: %q", string(gotUnit), originalUnitContent)
	}
	if strings.Join(calls, "\n") != "stop codex-remote.service\nshow --property=ActiveState --property=MainPID codex-remote.service\ndaemon-reload\nstart codex-remote.service" {
		t.Fatalf("unexpected rollback systemd calls: %#v", calls)
	}
}

func TestRepairRuntimeStateDetectsDarwinLaunchdAndWindowsTaskScheduler(t *testing.T) {
	originalGOOS := serviceRuntimeGOOS
	originalLaunchctl := launchctlUserRunner
	originalPS := taskSchedulerPowerShellRunner
	originalTask := taskSchedulerRunner
	originalHome := serviceUserHomeDir
	defer func() {
		serviceRuntimeGOOS = originalGOOS
		launchctlUserRunner = originalLaunchctl
		taskSchedulerPowerShellRunner = originalPS
		taskSchedulerRunner = originalTask
		serviceUserHomeDir = originalHome
	}()

	homeDir := t.TempDir()
	serviceUserHomeDir = func() (string, error) { return homeDir, nil }

	serviceRuntimeGOOS = "darwin"
	launchctlUserRunner = func(context.Context, ...string) (string, error) {
		return "state = running\npid = 4321\n", nil
	}
	st := InstallState{InstanceID: defaultInstanceID, BaseDir: t.TempDir()}
	if !RepairRuntimeState(&st, RuntimeStateRepairOptions{PID: 4321}) {
		t.Fatal("expected RepairRuntimeState to detect darwin launchd_user for matching pid")
	}
	if st.ServiceManager != ServiceManagerLaunchdUser || !strings.HasSuffix(st.ServiceUnitPath, ".plist") {
		t.Fatalf("darwin repaired state = %#v", st)
	}

	serviceRuntimeGOOS = "windows"
	taskSchedulerPowerShellRunner = func(context.Context, string) (string, error) { return "Running\n", nil }
	winState := InstallState{InstanceID: defaultInstanceID, BaseDir: t.TempDir()}
	if !RepairRuntimeState(&winState, RuntimeStateRepairOptions{PID: 100}) {
		t.Fatal("expected RepairRuntimeState to detect windows task_scheduler_logon")
	}
	if winState.ServiceManager != ServiceManagerTaskSchedulerLogon || !strings.HasSuffix(winState.ServiceUnitPath, ".xml") {
		t.Fatalf("windows repaired state = %#v", winState)
	}
}

func TestServiceBootstrapPreservesUseSystemProxy(t *testing.T) {
	baseDir := t.TempDir()
	binSrc := seedBinary(t, filepath.Join(t.TempDir(), xutil.ExecutableName(runtime.GOOS)), "bin")
	svc := NewService()

	_, err := svc.Bootstrap(Options{
		InstanceID:        defaultInstanceID,
		BaseDir:           baseDir,
		InstallBinDir:     filepath.Join(baseDir, "bin"),
		BinaryPath:        binSrc,
		UseSystemProxy:    true,
		UseSystemProxySet: true,
	})
	if err != nil {
		t.Fatalf("initial Bootstrap: %v", err)
	}

	// Re-run without -use-system-proxy flag -> must preserve true.
	state2, err := svc.Bootstrap(Options{
		InstanceID:        defaultInstanceID,
		BaseDir:           baseDir,
		InstallBinDir:     filepath.Join(baseDir, "bin"),
		BinaryPath:        binSrc,
		UseSystemProxy:    false,
		UseSystemProxySet: false,
	})
	if err != nil {
		t.Fatalf("re-run Bootstrap: %v", err)
	}
	loaded, err := config.LoadAppConfigAtPath(state2.ConfigPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if !loaded.Config.Feishu.UseSystemProxy {
		t.Fatal("expected UseSystemProxy=true to be preserved when flag was omitted")
	}

	// Explicit -use-system-proxy=false updates config.
	if _, err := svc.Bootstrap(Options{
		InstanceID:        defaultInstanceID,
		BaseDir:           baseDir,
		InstallBinDir:     filepath.Join(baseDir, "bin"),
		BinaryPath:        binSrc,
		UseSystemProxy:    false,
		UseSystemProxySet: true,
	}); err != nil {
		t.Fatalf("explicit false Bootstrap: %v", err)
	}
	loaded2, _ := config.LoadAppConfigAtPath(state2.ConfigPath)
	if loaded2.Config.Feishu.UseSystemProxy {
		t.Fatal("expected UseSystemProxy=false when explicitly set")
	}
}

func TestRunPackagedRepairRejectsRecentActiveUpgradeButAllowsStale(t *testing.T) {
	baseDir := t.TempDir()
	statePath := defaultInstallStatePathForInstance(baseDir, defaultInstanceID)
	liveBinary := seedBinary(t, filepath.Join(baseDir, "bin", xutil.ExecutableName(runtime.GOOS)), "old-bin")
	recent := time.Now().UTC()
	if err := WriteState(statePath, InstallState{
		InstanceID:        defaultInstanceID,
		BaseDir:           baseDir,
		StatePath:         statePath,
		ServiceManager:    ServiceManagerDetached,
		CurrentVersion:    "v1.0.0",
		CurrentBinaryPath: liveBinary,
		VersionsRoot:      filepath.Join(baseDir, "releases"),
		PendingUpgrade: &PendingUpgrade{
			Phase:       PendingUpgradePhasePrepared,
			RequestedAt: &recent,
		},
	}); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	_, err := runPackagedRepair(context.Background(), nil, packagedInstallOptions{
		StatePath:    statePath,
		SourceBinary: liveBinary,
	})
	if err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("expected active recent pending upgrade to block repair, got %v", err)
	}
}

func TestPruneUpgradeArtifactsKeepsRecentAndActive(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state", "install-state.json")
	versionsRoot := filepath.Join(dir, "state", "releases")
	backupsRoot := filepath.Join(dir, "state", "upgrade-backups")
	shimDir := filepath.Join(dir, "state", "upgrade-helper")
	_ = os.MkdirAll(versionsRoot, 0o755)
	_ = os.MkdirAll(backupsRoot, 0o755)
	_ = os.MkdirAll(shimDir, 0o755)

	slots := []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.3.0", "v1.4.0"}
	baseTime := time.Now().Add(-5 * time.Hour)
	for i, s := range slots {
		p := filepath.Join(versionsRoot, s)
		_ = os.MkdirAll(p, 0o755)
		ts := baseTime.Add(time.Duration(i) * time.Hour)
		_ = os.Chtimes(p, ts, ts)
		bp := filepath.Join(backupsRoot, s)
		_ = os.MkdirAll(bp, 0o755)
		_ = os.Chtimes(bp, ts, ts)
		sp := filepath.Join(shimDir, "codex-remote-upgrade-helper-"+s)
		_ = os.WriteFile(sp, []byte("x"), 0o755)
		_ = os.WriteFile(sp+".remote.json", []byte("{}"), 0o644)
		_ = os.Chtimes(sp, ts, ts)
	}

	pruneUpgradeArtifacts(InstallState{
		StatePath:      statePath,
		VersionsRoot:   versionsRoot,
		CurrentSlot:    "v1.4.0",
		CurrentVersion: "v1.4.0",
		RollbackCandidate: &RollbackCandidate{
			Version:    "v1.1.0",
			BinaryPath: filepath.Join(backupsRoot, "v1.1.0", "codex-remote"),
		},
	})

	// v1.0.0 is oldest and neither CurrentSlot nor RollbackCandidate -> pruned; v1.1.0 (rollback), v1.2.0, v1.3.0, v1.4.0 kept.
	if _, err := os.Stat(filepath.Join(versionsRoot, "v1.0.0")); !os.IsNotExist(err) {
		t.Fatalf("expected old release v1.0.0 to be pruned")
	}
	if _, err := os.Stat(filepath.Join(versionsRoot, "v1.1.0")); err != nil {
		t.Fatalf("expected rollback release v1.1.0 to be preserved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(shimDir, "codex-remote-upgrade-helper-v1.0.0")); !os.IsNotExist(err) {
		t.Fatalf("expected old shim v1.0.0 to be pruned")
	}
	if _, err := os.Stat(filepath.Join(shimDir, "codex-remote-upgrade-helper-v1.0.0.remote.json")); !os.IsNotExist(err) {
		t.Fatalf("expected old shim sidecar v1.0.0 to be pruned")
	}
	if _, err := os.Stat(filepath.Join(shimDir, "codex-remote-upgrade-helper-v1.4.0")); err != nil {
		t.Fatalf("expected newest shim v1.4.0 to be kept: %v", err)
	}
}

func TestReloadRestoredServiceUnitWindowsUsesPowerShellAndMergeEnvVarsDeduplicates(t *testing.T) {
	mergedUnix := MergeEnvVars([]string{"PATH=/usr/bin", "FOO=1"}, []string{"FOO=2", "BAR=3"}, false)
	if strings.Join(mergedUnix, ";") != "PATH=/usr/bin;FOO=2;BAR=3" {
		t.Fatalf("unexpected Unix MergeEnvVars: %v", mergedUnix)
	}
	mergedWin := MergeEnvVars([]string{"Path=C:\\bin", "XDG_STATE_HOME=old"}, []string{"PATH=C:\\new", "xdg_state_home=new"}, true)
	if len(mergedWin) != 2 || mergedWin[0] != "PATH=C:\\new" || mergedWin[1] != "xdg_state_home=new" {
		t.Fatalf("unexpected Windows case-insensitive MergeEnvVars: %v", mergedWin)
	}

	withWindowsGOOS(t)
	baseDir := t.TempDir()
	xmlPath := filepath.Join(baseDir, "task-scheduler-logon.xml")
	if err := os.WriteFile(xmlPath, []byte("<Task/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	psCalled := false
	withMockTaskSchedulerPowerShell(t, func(_ context.Context, script string) (string, error) {
		psCalled = strings.Contains(script, "Register-ScheduledTask")
		return "", nil
	})
	withMockTaskScheduler(t, func(_ context.Context, args ...string) (string, error) {
		t.Fatalf("schtasks should not run when PowerShell succeeds: %v", args)
		return "", nil
	})
	err := reloadRestoredServiceUnit(context.Background(), InstallState{
		InstanceID:      "stable",
		BaseDir:         baseDir,
		ServiceManager:  ServiceManagerTaskSchedulerLogon,
		ServiceUnitPath: xmlPath,
	})
	if err != nil || !psCalled {
		t.Fatalf("expected PowerShell rollback reload to succeed: psCalled=%v err=%v", psCalled, err)
	}
}

func netHostPortForTest(hostPort string) (string, int, bool, error) {
	host, portRaw, ok := strings.Cut(hostPort, ":")
	if !ok {
		return "", 0, false, os.ErrInvalid
	}
	var port int
	for _, r := range portRaw {
		port = port*10 + int(r-'0')
	}
	return host, port, true, nil
}
