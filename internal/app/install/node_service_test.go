package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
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
	if !strings.Contains(string(raw), "KillMode=process") {
		t.Fatalf("expected KillMode=process in linux node unit:\n%s", raw)
	}
	if len(calls) != 3 || calls[1] != "enable codex-remote-node.service" || calls[2] != "restart codex-remote-node.service" {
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

func TestNodeServiceLifecycleLinuxUserAndSystem(t *testing.T) {
	origGOOS := serviceRuntimeGOOS
	origHome := serviceUserHomeDir
	origUserRunner := systemctlUserRunner
	origSysRunner := systemctlSystemRunner
	origSysDir := nodeLinuxSystemUnitDir
	origPoll := nodeServicePollInterval
	origStopTimeout := nodeServiceStopTimeout
	t.Cleanup(func() {
		serviceRuntimeGOOS = origGOOS
		serviceUserHomeDir = origHome
		systemctlUserRunner = origUserRunner
		systemctlSystemRunner = origSysRunner
		nodeLinuxSystemUnitDir = origSysDir
		nodeServicePollInterval = origPoll
		nodeServiceStopTimeout = origStopTimeout
	})

	serviceRuntimeGOOS = "linux"
	nodeServicePollInterval = time.Millisecond
	nodeServiceStopTimeout = 50 * time.Millisecond
	homeDir := t.TempDir()
	serviceUserHomeDir = func() (string, error) { return homeDir, nil }
	sysDir := filepath.Join(t.TempDir(), "systemd-system")
	nodeLinuxSystemUnitDir = sysDir

	// 1. User unit active -> inspect, stop, start, restart.
	userUnit := nodeLinuxUnitPath(homeDir)
	if err := os.MkdirAll(filepath.Dir(userUnit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userUnit, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	userRunning := true
	var userCalls []string
	systemctlUserRunner = func(_ context.Context, args ...string) (string, error) {
		userCalls = append(userCalls, strings.Join(args, " "))
		switch args[0] {
		case "show":
			if userRunning {
				return "LoadState=loaded\nActiveState=active\nMainPID=4242\n", nil
			}
			return "LoadState=loaded\nActiveState=inactive\nMainPID=0\n", nil
		case "stop":
			userRunning = false
			return "", nil
		case "start", "restart":
			userRunning = true
			return "", nil
		}
		return "", nil
	}
	systemctlSystemRunner = func(_ context.Context, _ ...string) (string, error) {
		return "", os.ErrNotExist
	}

	st, err := InspectNodeService(context.Background())
	if err != nil {
		t.Fatalf("InspectNodeService user: %v", err)
	}
	if !st.Installed || !st.Running || st.ServiceName != NodeLinuxSystemdUnitName || st.Platform != "linux" {
		t.Fatalf("unexpected user status: %+v", st)
	}
	if err := StopNodeService(context.Background()); err != nil {
		t.Fatalf("StopNodeService user: %v", err)
	}
	st, _ = InspectNodeService(context.Background())
	if !st.Installed || st.Running {
		t.Fatalf("expected stopped user service, got %+v", st)
	}
	if err := StartNodeService(context.Background()); err != nil {
		t.Fatalf("StartNodeService user: %v", err)
	}
	if err := RestartNodeService(context.Background()); err != nil {
		t.Fatalf("RestartNodeService user: %v", err)
	}
	if st, _ = InspectNodeService(context.Background()); !st.Running {
		t.Fatalf("expected running after restart, got %+v", st)
	}

	// 2. Remove user unit, verify system unit fallback works.
	_ = os.Remove(userUnit)
	systemctlUserRunner = func(_ context.Context, _ ...string) (string, error) {
		return "LoadState=not-found\nActiveState=inactive\nMainPID=0\n", nil
	}
	sysUnit := filepath.Join(sysDir, NodeLinuxSystemdUnitName)
	if err := os.MkdirAll(filepath.Dir(sysUnit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sysUnit, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sysRunning := false
	var sysCalls []string
	systemctlSystemRunner = func(_ context.Context, args ...string) (string, error) {
		sysCalls = append(sysCalls, strings.Join(args, " "))
		switch args[0] {
		case "show":
			if sysRunning {
				return "LoadState=loaded\nActiveState=active\nMainPID=888\n", nil
			}
			return "LoadState=loaded\nActiveState=inactive\nMainPID=0\n", nil
		case "start":
			sysRunning = true
			return "", nil
		case "stop":
			sysRunning = false
			return "", nil
		}
		return "", nil
	}
	st, err = InspectNodeService(context.Background())
	if err != nil {
		t.Fatalf("InspectNodeService system: %v", err)
	}
	if !st.Installed || st.Running || !strings.Contains(st.Detail, "system") {
		t.Fatalf("unexpected system unit status: %+v", st)
	}
	if err := StartNodeService(context.Background()); err != nil {
		t.Fatalf("StartNodeService system: %v", err)
	}
	if len(sysCalls) == 0 {
		t.Fatal("expected systemctl system runner to be called")
	}
}

func TestNodeServiceLifecycleDarwin(t *testing.T) {
	origGOOS := serviceRuntimeGOOS
	origHome := serviceUserHomeDir
	origRunner := launchctlUserRunner
	origPoll := nodeServicePollInterval
	origStopTimeout := nodeServiceStopTimeout
	t.Cleanup(func() {
		serviceRuntimeGOOS = origGOOS
		serviceUserHomeDir = origHome
		launchctlUserRunner = origRunner
		nodeServicePollInterval = origPoll
		nodeServiceStopTimeout = origStopTimeout
	})

	serviceRuntimeGOOS = "darwin"
	nodeServicePollInterval = time.Millisecond
	nodeServiceStopTimeout = 50 * time.Millisecond
	homeDir := t.TempDir()
	serviceUserHomeDir = func() (string, error) { return homeDir, nil }
	plist := nodeDarwinPlistPath(homeDir)
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plist, []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}

	loaded := true
	launchctlUserRunner = func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "print":
			if !loaded {
				return "", errors.New("Could not find service")
			}
			return "gui/501/com.codex-remote-node.service = {\n\tstate = running\n\tpid = 9191\n}", nil
		case "bootout":
			loaded = false
			return "", nil
		case "bootstrap", "kickstart":
			loaded = true
			return "", nil
		}
		return "", nil
	}

	st, err := InspectNodeService(context.Background())
	if err != nil {
		t.Fatalf("InspectNodeService darwin: %v", err)
	}
	if !st.Installed || !st.Running || st.ServiceName != NodeDarwinLaunchdLabel {
		t.Fatalf("unexpected darwin status: %+v", st)
	}
	if err := RestartNodeService(context.Background()); err != nil {
		t.Fatalf("RestartNodeService darwin: %v", err)
	}
	if st, _ = InspectNodeService(context.Background()); !st.Running {
		t.Fatalf("expected running after darwin restart, got %+v", st)
	}
}

func TestNodeServiceLifecycleWindowsSCAndTaskFallback(t *testing.T) {
	origGOOS := serviceRuntimeGOOS
	origHome := serviceUserHomeDir
	origSC := scRunner
	origTask := taskSchedulerRunner
	origPoll := nodeServicePollInterval
	origStopTimeout := nodeServiceStopTimeout
	origStartTimeout := nodeServiceStartTimeout
	t.Cleanup(func() {
		serviceRuntimeGOOS = origGOOS
		serviceUserHomeDir = origHome
		scRunner = origSC
		taskSchedulerRunner = origTask
		nodeServicePollInterval = origPoll
		nodeServiceStopTimeout = origStopTimeout
		nodeServiceStartTimeout = origStartTimeout
	})

	serviceRuntimeGOOS = "windows"
	nodeServicePollInterval = time.Millisecond
	nodeServiceStopTimeout = 50 * time.Millisecond
	nodeServiceStartTimeout = 50 * time.Millisecond
	homeDir := t.TempDir()
	serviceUserHomeDir = func() (string, error) { return homeDir, nil }

	scRunning := true
	scRunner = func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "query":
			if scRunning {
				return "SERVICE_NAME: CodexRemoteNode\n        STATE              : 4  RUNNING\n", nil
			}
			return "SERVICE_NAME: CodexRemoteNode\n        STATE              : 1  STOPPED\n", nil
		case "stop":
			scRunning = false
			return "", nil
		case "start":
			scRunning = true
			return "", nil
		}
		return "", nil
	}
	taskSchedulerRunner = func(_ context.Context, _ ...string) (string, error) {
		t.Fatal("unexpected schtasks call when sc.exe service exists")
		return "", nil
	}

	st, err := InspectNodeService(context.Background())
	if err != nil {
		t.Fatalf("InspectNodeService windows sc: %v", err)
	}
	if !st.Installed || !st.Running || st.ServiceName != NodeWindowsTaskName {
		t.Fatalf("unexpected windows sc status: %+v", st)
	}
	if err := StopNodeService(context.Background()); err != nil {
		t.Fatalf("StopNodeService windows sc: %v", err)
	}
	if st, _ = InspectNodeService(context.Background()); st.Running {
		t.Fatalf("expected windows sc stopped, got %+v", st)
	}
	if err := StartNodeService(context.Background()); err != nil {
		t.Fatalf("StartNodeService windows sc: %v", err)
	}
	if st, _ = InspectNodeService(context.Background()); !st.Running {
		t.Fatalf("expected windows sc running, got %+v", st)
	}

	// Scheduled Task fallback when sc.exe reports service 1060 does not exist.
	scRunner = func(_ context.Context, _ ...string) (string, error) {
		return "", errors.New("OpenService FAILED 1060: The specified service does not exist")
	}
	taskRunning := true
	taskSchedulerRunner = func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "/Query":
			if taskRunning {
				return "TaskName: \\CodexRemoteNode\nStatus: Running\n", nil
			}
			return "TaskName: \\CodexRemoteNode\nStatus: Ready\n", nil
		case "/End":
			taskRunning = false
			return "", nil
		case "/Run":
			taskRunning = true
			return "", nil
		}
		return "", nil
	}
	st, err = InspectNodeService(context.Background())
	if err != nil {
		t.Fatalf("InspectNodeService windows task: %v", err)
	}
	if !st.Installed || !st.Running || !strings.Contains(st.Detail, "scheduled task") {
		t.Fatalf("unexpected windows task status: %+v", st)
	}
	if err := RestartNodeService(context.Background()); err != nil {
		t.Fatalf("RestartNodeService windows task: %v", err)
	}
	if st, _ = InspectNodeService(context.Background()); !st.Running {
		t.Fatalf("expected windows task running after restart, got %+v", st)
	}
}

func TestFetchReleaseBinaryForPlatform(t *testing.T) {
	payload := []byte("#!/bin/sh\necho v1.2.3\n")
	var tarBuf bytes.Buffer
	gzw := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gzw)
	entryName := "codex-remote-feishu_1.2.3_darwin_arm64/codex-remote"
	if err := tw.WriteHeader(&tar.Header{
		Name: entryName,
		Mode: 0o755,
		Size: int64(len(payload)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gzw.Close()

	archiveBytes := tarBuf.Bytes()
	archiveSum := sha256.Sum256(archiveBytes)
	archiveHex := hex.EncodeToString(archiveSum[:])
	assetName := "codex-remote-feishu_1.2.3_darwin_arm64.tar.gz"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", archiveHex, assetName)
		case "/" + assetName:
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "node-binaries", "v1.2.3", "darwin-arm64", "codex-remote")
	gotPath, gotSHA, err := FetchReleaseBinaryForPlatform(context.Background(), PlatformReleaseBinaryOptions{
		BaseURL:        srv.URL,
		Version:        "v1.2.3",
		TargetOS:       "darwin",
		TargetArch:     "arm64",
		DestBinaryPath: dest,
		Client:         srv.Client(),
	})
	if err != nil {
		t.Fatalf("FetchReleaseBinaryForPlatform: %v", err)
	}
	if gotPath != dest {
		t.Fatalf("gotPath=%q want %q", gotPath, dest)
	}
	wantBinSum := sha256.Sum256(payload)
	if gotSHA != hex.EncodeToString(wantBinSum[:]) {
		t.Fatalf("sha mismatch: got %s want %s", gotSHA, hex.EncodeToString(wantBinSum[:]))
	}
	gotContent, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(gotContent, payload) {
		t.Fatalf("dest content mismatch: err=%v len=%d", err, len(gotContent))
	}
}

func TestInstallNodeServiceWindowsHeadlessAndNoTimeLimit(t *testing.T) {
	origGOOS := serviceRuntimeGOOS
	origPS := taskSchedulerPowerShellRunner
	origSchtasks := taskSchedulerRunner
	origUser := nodeServiceCurrentUser
	t.Cleanup(func() {
		serviceRuntimeGOOS = origGOOS
		taskSchedulerPowerShellRunner = origPS
		taskSchedulerRunner = origSchtasks
		nodeServiceCurrentUser = origUser
	})
	serviceRuntimeGOOS = "windows"
	nodeServiceCurrentUser = func() (string, error) { return `AGENTBOX\kxn`, nil }

	var registeredScript string
	taskSchedulerPowerShellRunner = func(_ context.Context, script string) (string, error) {
		registeredScript = script
		return "", nil
	}
	taskSchedulerRunner = func(_ context.Context, _ ...string) (string, error) {
		return "", nil
	}

	baseDir := t.TempDir()
	res, err := InstallNodeService(NodeServiceOptions{
		BaseDir:    baseDir,
		BinaryPath: `C:\Users\kxn\codex-remote-node\bin\codex-remote.exe`,
		ConfigPath: `C:\Users\kxn\AppData\Roaming\codex-remote-node\node-config.json`,
	})
	if err != nil {
		t.Fatalf("InstallNodeService windows: %v", err)
	}
	if res.Manager != ServiceManagerTaskSchedulerLogon {
		t.Fatalf("expected manager %q, got %q", ServiceManagerTaskSchedulerLogon, res.Manager)
	}
	if !strings.Contains(registeredScript, "Register-ScheduledTask") {
		t.Fatalf("unexpected powershell register script: %s", registeredScript)
	}
	raw, err := os.ReadFile(res.UnitPath)
	if err != nil {
		t.Fatalf("read written XML: %v", err)
	}
	decoded := decodeTaskSchedulerOutput(raw)
	for _, want := range []string{
		`<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>`,
		`<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>`,
		`<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>`,
		`<Hidden>true</Hidden>`,
		`<Command>conhost.exe</Command>`,
		`--headless`,
		`--watch-parent`,
		`codex-remote.exe`,
		`<UserId>AGENTBOX\kxn</UserId>`,
	} {
		if !strings.Contains(decoded, want) {
			t.Fatalf("windows task XML missing %q:\n%s", want, decoded)
		}
	}
}

func TestStartNodeUpgradeHelperProcessRouting(t *testing.T) {
	origGOOS := serviceRuntimeGOOS
	origUser := upgradeHelperStartSystemdUserTransientFunc
	origSys := upgradeHelperStartSystemdSysTransientFunc
	origWin := upgradeHelperStartWindowsTaskTransientFunc
	origDetached := upgradeHelperStartDetachedCommandFunc
	t.Cleanup(func() {
		serviceRuntimeGOOS = origGOOS
		upgradeHelperStartSystemdUserTransientFunc = origUser
		upgradeHelperStartSystemdSysTransientFunc = origSys
		upgradeHelperStartWindowsTaskTransientFunc = origWin
		upgradeHelperStartDetachedCommandFunc = origDetached
	})

	t.Run("linux_user_unit", func(t *testing.T) {
		serviceRuntimeGOOS = "linux"
		called := ""
		upgradeHelperStartSystemdUserTransientFunc = func(_ context.Context, opts systemdUserTransientCommandOptions) (string, error) {
			called = opts.UnitName
			return opts.UnitName, nil
		}
		upgradeHelperStartSystemdSysTransientFunc = func(context.Context, systemdUserTransientCommandOptions) (string, error) {
			t.Fatal("unexpected system transient call")
			return "", nil
		}
		upgradeHelperStartDetachedCommandFunc = func(relayruntime.DetachedCommandOptions) (int, error) {
			t.Fatal("unexpected detached fallback")
			return 0, nil
		}
		res, err := StartNodeUpgradeHelperProcess(context.Background(), NodeUpgradeHelperLaunchOptions{
			BinaryPath:    "/tmp/staged",
			Args:          []string{"node", "apply-upgrade"},
			WorkDir:       "/tmp",
			LogPath:       "/tmp/node-upgrade.log",
			ServiceStatus: NodeServiceStatus{Installed: true, Detail: "systemd user (active=active mainPID=10)"},
		})
		if err != nil {
			t.Fatalf("StartNodeUpgradeHelperProcess: %v", err)
		}
		if !strings.HasPrefix(called, "codex-remote-node-upgrade-helper-") || res.UnitName != called {
			t.Fatalf("unexpected user unit routing: called=%q res=%+v", called, res)
		}
	})

	t.Run("linux_system_unit", func(t *testing.T) {
		serviceRuntimeGOOS = "linux"
		called := ""
		upgradeHelperStartSystemdUserTransientFunc = func(context.Context, systemdUserTransientCommandOptions) (string, error) {
			t.Fatal("unexpected user transient call")
			return "", nil
		}
		upgradeHelperStartSystemdSysTransientFunc = func(_ context.Context, opts systemdUserTransientCommandOptions) (string, error) {
			called = opts.UnitName
			return opts.UnitName, nil
		}
		upgradeHelperStartDetachedCommandFunc = func(relayruntime.DetachedCommandOptions) (int, error) {
			t.Fatal("unexpected detached fallback")
			return 0, nil
		}
		res, err := StartNodeUpgradeHelperProcess(context.Background(), NodeUpgradeHelperLaunchOptions{
			BinaryPath:    "/tmp/staged",
			Args:          []string{"node", "apply-upgrade"},
			WorkDir:       "/tmp",
			ServiceStatus: NodeServiceStatus{Installed: true, Detail: "systemd system (active=active mainPID=10)"},
		})
		if err != nil {
			t.Fatalf("StartNodeUpgradeHelperProcess: %v", err)
		}
		if !strings.HasPrefix(called, "codex-remote-node-upgrade-helper-") || res.UnitName != called {
			t.Fatalf("unexpected system unit routing: called=%q res=%+v", called, res)
		}
	})

	t.Run("windows_scheduled_task", func(t *testing.T) {
		serviceRuntimeGOOS = "windows"
		var gotOpts windowsTaskTransientCommandOptions
		upgradeHelperStartWindowsTaskTransientFunc = func(_ context.Context, opts windowsTaskTransientCommandOptions) (string, error) {
			gotOpts = opts
			return opts.TaskName, nil
		}
		upgradeHelperStartDetachedCommandFunc = func(relayruntime.DetachedCommandOptions) (int, error) {
			t.Fatal("unexpected detached fallback")
			return 0, nil
		}
		res, err := StartNodeUpgradeHelperProcess(context.Background(), NodeUpgradeHelperLaunchOptions{
			BinaryPath:    `C:\temp\staged.exe`,
			Args:          []string{"node", "apply-upgrade"},
			WorkDir:       `C:\temp`,
			ServiceStatus: NodeServiceStatus{Installed: true, Detail: "windows scheduled task"},
			TaskName:      `\CodexRemoteFeishu\node-upgrade-helper-123`,
		})
		if err != nil {
			t.Fatalf("StartNodeUpgradeHelperProcess windows: %v", err)
		}
		if res.WindowsTaskName != `\CodexRemoteFeishu\node-upgrade-helper-123` || gotOpts.TaskName != res.WindowsTaskName {
			t.Fatalf("unexpected windows task routing: gotOpts=%+v res=%+v", gotOpts, res)
		}
	})

	t.Run("unmanaged_detached", func(t *testing.T) {
		serviceRuntimeGOOS = "linux"
		detachedCalled := false
		upgradeHelperStartDetachedCommandFunc = func(opts relayruntime.DetachedCommandOptions) (int, error) {
			detachedCalled = true
			return 42, nil
		}
		res, err := StartNodeUpgradeHelperProcess(context.Background(), NodeUpgradeHelperLaunchOptions{
			BinaryPath:    "/tmp/staged",
			Args:          []string{"node", "apply-upgrade"},
			WorkDir:       "/tmp",
			ServiceStatus: NodeServiceStatus{Installed: false, Detail: "not installed"},
		})
		if err != nil || !detachedCalled || res.UnitName != "" || res.WindowsTaskName != "" {
			t.Fatalf("unexpected unmanaged routing: err=%v detached=%v res=%+v", err, detachedCalled, res)
		}
	})
}

func TestWindowsScheduledTaskInspectionPowerShellAndOutputParsing(t *testing.T) {
	origGOOS := serviceRuntimeGOOS
	origHome := serviceUserHomeDir
	origSC := scRunner
	origTask := taskSchedulerRunner
	origPS := taskSchedulerPowerShellRunner
	t.Cleanup(func() {
		serviceRuntimeGOOS = origGOOS
		serviceUserHomeDir = origHome
		scRunner = origSC
		taskSchedulerRunner = origTask
		taskSchedulerPowerShellRunner = origPS
	})

	serviceRuntimeGOOS = "windows"
	homeDir := t.TempDir()
	serviceUserHomeDir = func() (string, error) { return homeDir, nil }
	scRunner = func(_ context.Context, _ ...string) (string, error) {
		return "", errors.New("OpenService FAILED 1060: The specified service does not exist")
	}
	taskSchedulerRunner = func(_ context.Context, _ ...string) (string, error) {
		t.Fatal("unexpected schtasks fallback when PowerShell Get-ScheduledTask succeeds")
		return "", nil
	}

	for _, tc := range []struct {
		name          string
		psOut         string
		wantInstalled bool
		wantRunning   bool
	}{
		{name: "running_text", psOut: "Running\r\n", wantInstalled: true, wantRunning: true},
		{name: "running_numeric", psOut: "4\n", wantInstalled: true, wantRunning: true},
		{name: "ready_text", psOut: "Ready\n", wantInstalled: true, wantRunning: false},
		{name: "missing", psOut: "MISSING\n", wantInstalled: false, wantRunning: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			taskSchedulerPowerShellRunner = func(_ context.Context, script string) (string, error) {
				if !strings.Contains(script, "Get-ScheduledTask") || !strings.Contains(script, NodeWindowsTaskName) {
					t.Fatalf("unexpected PowerShell query script: %q", script)
				}
				return tc.psOut, nil
			}
			st, err := InspectNodeService(context.Background())
			if err != nil {
				t.Fatalf("InspectNodeService: %v", err)
			}
			if st.Installed != tc.wantInstalled || st.Running != tc.wantRunning {
				t.Fatalf("got Installed=%v Running=%v, want Installed=%v Running=%v (st=%+v)", st.Installed, st.Running, tc.wantInstalled, tc.wantRunning, st)
			}
		})
	}

	for _, tc := range []struct {
		name string
		out  string
		want bool
	}{
		{name: "english_running", out: "TaskName: \\CodexRemoteNode\nStatus: Running\n", want: true},
		{name: "chinese_zz_running", out: "任务名: \\CodexRemoteNode\n状态: 正在运行\n", want: true},
		{name: "chinese_fullwidth_running", out: "任务名：\\CodexRemoteNode\n状态：运行中\n", want: true},
		{name: "chinese_ready", out: "任务名: \\CodexRemoteNode\n状态: 就绪\n", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := windowsTaskOutputRunning(tc.out); got != tc.want {
				t.Fatalf("windowsTaskOutputRunning(%q) = %v, want %v", tc.out, got, tc.want)
			}
		})
	}
}
