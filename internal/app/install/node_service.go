package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	NodeLinuxSystemdUnitName = "codex-remote-node.service"
	NodeDarwinLaunchdLabel   = "com.codex-remote-node.service"
	NodeWindowsTaskName      = "CodexRemoteNode"
)

var (
	systemctlSystemRunner    = runSystemctlSystem
	scRunner                 = runSCCommand
	nodeServiceCurrentUser   = serviceCurrentUser
	nodeLinuxSystemUnitDir   = "/etc/systemd/system"
	nodeDarwinSystemPlistDir = "/Library/LaunchDaemons"
	nodeServicePollInterval  = 100 * time.Millisecond
	nodeServiceStopTimeout   = 10 * time.Second
	nodeServiceStartTimeout  = 10 * time.Second

	ErrReleaseAssetNotFound = errors.New("release asset not found")
)

type NodeServiceOptions struct {
	BaseDir    string
	BinaryPath string
	ConfigPath string
}

type NodeServiceResult struct {
	Manager  ServiceManager `json:"manager"`
	UnitPath string         `json:"unitPath"`
	TaskName string         `json:"taskName"`
}

type NodeServiceStatus struct {
	Installed   bool   `json:"installed"`
	Running     bool   `json:"running"`
	ServiceName string `json:"serviceName"`
	Platform    string `json:"platform"`
	Detail      string `json:"detail,omitempty"`
}

type PlatformReleaseBinaryOptions struct {
	Repository     string
	BaseURL        string
	Version        string
	TargetOS       string
	TargetArch     string
	DestBinaryPath string
	Client         *http.Client
}

func resolveNodeBaseDir(baseDir string) (string, error) {
	if trimmed := strings.TrimSpace(baseDir); trimmed != "" {
		return trimmed, nil
	}
	return serviceUserHomeDir()
}

func nodeLinuxUnitPath(baseDir string) string {
	return filepath.Join(baseDir, ".config", "systemd", "user", NodeLinuxSystemdUnitName)
}

func nodeDarwinPlistPath(baseDir string) string {
	return filepath.Join(baseDir, "Library", "LaunchAgents", NodeDarwinLaunchdLabel+".plist")
}

func nodeWindowsTaskXMLPath(baseDir string) string {
	return filepath.Join(baseDir, "AppData", "Local", "codex-remote-node", NodeWindowsTaskName+".xml")
}

func nodeCommandArgs(configPath string) []string {
	args := []string{"node", "run"}
	if trimmed := strings.TrimSpace(configPath); trimmed != "" {
		args = append(args, "--config", trimmed)
	}
	return args
}

// InstallNodeService registers and enables the standalone `codex-remote-node` OS autostart service,
// completely isolated from Hub daemon's `codex-remote` service identifiers.
func InstallNodeService(opts NodeServiceOptions) (NodeServiceResult, error) {
	binPath := strings.TrimSpace(opts.BinaryPath)
	if binPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return NodeServiceResult{}, fmt.Errorf("resolve current executable: %w", err)
		}
		binPath = exe
	}
	baseDir, err := resolveNodeBaseDir(opts.BaseDir)
	if err != nil {
		return NodeServiceResult{}, err
	}
	ctx := context.Background()
	args := nodeCommandArgs(opts.ConfigPath)

	switch serviceRuntimeGOOS {
	case "linux":
		unitPath := nodeLinuxUnitPath(baseDir)
		if err := serviceMkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
			return NodeServiceResult{}, err
		}
		execLine := quoteSystemdExecArgs(append([]string{binPath}, args...))
		unit := fmt.Sprintf(`[Unit]
Description=Codex Remote Edge Node Agent
After=network-online.target

[Service]
Type=simple
KillMode=process
ExecStart=%s
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`, execLine)
		if err := serviceWriteFile(unitPath, []byte(unit), 0o644); err != nil {
			return NodeServiceResult{}, err
		}
		if _, err := systemctlUserRunner(ctx, "daemon-reload"); err != nil {
			return NodeServiceResult{}, err
		}
		if _, err := systemctlUserRunner(ctx, "enable", NodeLinuxSystemdUnitName); err != nil {
			return NodeServiceResult{}, err
		}
		if _, err := systemctlUserRunner(ctx, "restart", NodeLinuxSystemdUnitName); err != nil {
			return NodeServiceResult{}, err
		}
		return NodeServiceResult{Manager: ServiceManagerSystemdUser, UnitPath: unitPath, TaskName: NodeLinuxSystemdUnitName}, nil

	case "darwin":
		plistPath := nodeDarwinPlistPath(baseDir)
		if err := serviceMkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
			return NodeServiceResult{}, err
		}
		progArgs := append([]string{binPath}, args...)
		var argLines strings.Builder
		for _, a := range progArgs {
			argLines.WriteString("    <string>" + xmlEscape(a) + "</string>\n")
		}
		logPath := filepath.Join(baseDir, "Library", "Logs", "codex-remote-node.log")
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
%s  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, xmlEscape(NodeDarwinLaunchdLabel), argLines.String(), xmlEscape(logPath), xmlEscape(logPath))
		if err := serviceWriteFile(plistPath, []byte(plist), 0o644); err != nil {
			return NodeServiceResult{}, err
		}
		_, _ = launchctlUserRunner(ctx, "bootout", launchdUserGUITarget()+"/"+NodeDarwinLaunchdLabel)
		if _, err := launchctlUserRunner(ctx, "bootstrap", launchdUserGUITarget(), plistPath); err != nil {
			return NodeServiceResult{}, err
		}
		return NodeServiceResult{Manager: ServiceManagerLaunchdUser, UnitPath: plistPath, TaskName: NodeDarwinLaunchdLabel}, nil

	case "windows":
		xmlPath := nodeWindowsTaskXMLPath(baseDir)
		if err := serviceMkdirAll(filepath.Dir(xmlPath), 0o755); err != nil {
			return NodeServiceResult{}, err
		}
		winArgs := append([]string{"node", "run", "--watch-parent"}, args[2:]...)
		conhostArgs := append([]string{"--headless", binPath}, winArgs...)
		cmdArgs := windowsCommandLineArgs(conhostArgs...)
		workDir := filepath.Dir(binPath)
		currentUser, _ := nodeServiceCurrentUser()
		currentUser = strings.TrimSpace(currentUser)
		logonUserXML := ""
		principalsXML := ""
		if currentUser != "" {
			logonUserXML = "\n      <UserId>" + xmlEscape(currentUser) + "</UserId>"
			principalsXML = fmt.Sprintf(`  <Principals>
    <Principal id="Author">
      <UserId>%s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
`, xmlEscape(currentUser))
		}
		xmlBody := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Codex Remote Edge Node Agent</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>%s
    </LogonTrigger>
  </Triggers>
%s  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <Enabled>true</Enabled>
    <Hidden>true</Hidden>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>5</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>conhost.exe</Command>
      <Arguments>%s</Arguments>
      <WorkingDirectory>%s</WorkingDirectory>
    </Exec>
  </Actions>
</Task>
`, logonUserXML, principalsXML, xmlEscape(cmdArgs), xmlEscape(workDir))
		if err := serviceWriteFile(xmlPath, encodeUTF16LEWithBOM(xmlBody), 0o644); err != nil {
			return NodeServiceResult{}, err
		}
		script := fmt.Sprintf(
			"Register-ScheduledTask -TaskName %s -Xml (Get-Content -LiteralPath %s -Raw) -Force | Out-Null",
			psSingleQuote(NodeWindowsTaskName),
			psSingleQuote(xmlPath),
		)
		if _, err := taskSchedulerPowerShellRunner(ctx, script); err != nil {
			return NodeServiceResult{}, err
		}
		_, _ = taskSchedulerRunner(ctx, "/End", "/TN", NodeWindowsTaskName)
		_, _ = taskSchedulerRunner(ctx, "/Run", "/TN", NodeWindowsTaskName)
		return NodeServiceResult{Manager: ServiceManagerTaskSchedulerLogon, UnitPath: xmlPath, TaskName: NodeWindowsTaskName}, nil

	default:
		return NodeServiceResult{}, fmt.Errorf("unsupported OS %q for codex-remote-node service install", serviceRuntimeGOOS)
	}
}

// UninstallNodeService stops and removes the `codex-remote-node` autostart definition.
func UninstallNodeService(opts NodeServiceOptions) error {
	baseDir, err := resolveNodeBaseDir(opts.BaseDir)
	if err != nil {
		return err
	}
	ctx := context.Background()

	switch serviceRuntimeGOOS {
	case "linux":
		_, _ = systemctlUserRunner(ctx, "disable", "--now", NodeLinuxSystemdUnitName)
		_ = serviceRemoveFile(nodeLinuxUnitPath(baseDir))
		_, _ = systemctlUserRunner(ctx, "daemon-reload")
		return nil
	case "darwin":
		_, _ = launchctlUserRunner(ctx, "bootout", launchdUserGUITarget()+"/"+NodeDarwinLaunchdLabel)
		_ = serviceRemoveFile(nodeDarwinPlistPath(baseDir))
		return nil
	case "windows":
		_, _ = taskSchedulerRunner(ctx, "/Delete", "/TN", NodeWindowsTaskName, "/F")
		_ = serviceRemoveFile(nodeWindowsTaskXMLPath(baseDir))
		return nil
	default:
		return fmt.Errorf("unsupported OS %q for codex-remote-node service uninstall", serviceRuntimeGOOS)
	}
}

func quoteSystemdExecArgs(parts []string) string {
	quoted := make([]string, 0, len(parts))
	for _, p := range parts {
		escaped := strings.ReplaceAll(p, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		quoted = append(quoted, `"`+escaped+`"`)
	}
	return strings.Join(quoted, " ")
}

func encodeUTF16LEWithBOM(s string) []byte {
	runes := []rune(s)
	out := make([]byte, 2+len(runes)*2)
	out[0] = 0xFF
	out[1] = 0xFE
	pos := 2
	for _, r := range runes {
		out[pos] = byte(r)
		out[pos+1] = byte(r >> 8)
		pos += 2
	}
	return out
}

func runSystemctlSystem(ctx context.Context, args ...string) (string, error) {
	cmd := execlaunch.CommandContext(ctx, "systemctl", args...)
	output, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(output))
	if err != nil {
		if trimmed == "" {
			return "", err
		}
		return trimmed, fmt.Errorf("%w: %s", err, trimmed)
	}
	return trimmed, nil
}

func runSCCommand(ctx context.Context, args ...string) (string, error) {
	cmd := execlaunch.CommandContext(ctx, "sc.exe", args...)
	output, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(decodeTaskSchedulerOutput(output))
	if err != nil {
		if trimmed == "" {
			return "", err
		}
		return trimmed, fmt.Errorf("%w: %s", err, trimmed)
	}
	return trimmed, nil
}

// InspectNodeService reports installation and running state for the standalone edge node OS service.
func InspectNodeService(ctx context.Context) (NodeServiceStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	switch serviceRuntimeGOOS {
	case "linux":
		return inspectLinuxNodeService(ctx)
	case "darwin":
		return inspectDarwinNodeService(ctx)
	case "windows":
		return inspectWindowsNodeService(ctx)
	default:
		return NodeServiceStatus{
			Platform: serviceRuntimeGOOS,
			Detail:   "unsupported platform",
		}, fmt.Errorf("unsupported OS %q for codex-remote-node service inspect", serviceRuntimeGOOS)
	}
}

// StopNodeService stops the standalone edge node OS service and waits briefly for exit.
func StopNodeService(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	switch serviceRuntimeGOOS {
	case "linux":
		return stopLinuxNodeService(ctx)
	case "darwin":
		return stopDarwinNodeService(ctx)
	case "windows":
		return stopWindowsNodeService(ctx)
	default:
		return fmt.Errorf("unsupported OS %q for codex-remote-node service stop", serviceRuntimeGOOS)
	}
}

// StartNodeService starts the standalone edge node OS service.
func StartNodeService(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	switch serviceRuntimeGOOS {
	case "linux":
		return startLinuxNodeService(ctx)
	case "darwin":
		return startDarwinNodeService(ctx)
	case "windows":
		return startWindowsNodeService(ctx)
	default:
		return fmt.Errorf("unsupported OS %q for codex-remote-node service start", serviceRuntimeGOOS)
	}
}

// RestartNodeService restarts the standalone edge node OS service.
func RestartNodeService(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	switch serviceRuntimeGOOS {
	case "linux":
		scope, _, err := resolveLinuxNodeServiceScope(ctx)
		if err != nil {
			return err
		}
		if scope == "" {
			return fmt.Errorf("node service %s is not installed", NodeLinuxSystemdUnitName)
		}
		runner := linuxNodeServiceRunner(scope)
		_, err = runner(ctx, "restart", NodeLinuxSystemdUnitName)
		return err
	case "darwin", "windows":
		if err := StopNodeService(ctx); err != nil {
			return err
		}
		return StartNodeService(ctx)
	default:
		return fmt.Errorf("unsupported OS %q for codex-remote-node service restart", serviceRuntimeGOOS)
	}
}

func linuxNodeServiceRunner(scope string) func(context.Context, ...string) (string, error) {
	if scope == "system" {
		return systemctlSystemRunner
	}
	return systemctlUserRunner
}

func inspectLinuxNodeService(ctx context.Context) (NodeServiceStatus, error) {
	status := NodeServiceStatus{
		ServiceName: NodeLinuxSystemdUnitName,
		Platform:    "linux",
	}
	scope, stateInfo, err := resolveLinuxNodeServiceScope(ctx)
	if err != nil {
		return status, err
	}
	if scope == "" {
		status.Detail = "not installed"
		return status, nil
	}
	status.Installed = true
	status.Running = strings.EqualFold(strings.TrimSpace(stateInfo.ActiveState), "active")
	status.Detail = fmt.Sprintf("systemd %s (active=%s mainPID=%s)", scope, xutil.FirstNonEmpty(stateInfo.ActiveState, "unknown"), xutil.FirstNonEmpty(stateInfo.MainPID, "0"))
	return status, nil
}

func resolveLinuxNodeServiceScope(ctx context.Context) (string, systemdUserUnitState, error) {
	baseDir, _ := resolveNodeBaseDir("")
	userUnitExists := false
	if strings.TrimSpace(baseDir) != "" {
		userUnitExists = nodeRegularFileExists(nodeLinuxUnitPath(baseDir))
	}
	userState, userLoaded, userErr := probeLinuxUnit(ctx, systemctlUserRunner, NodeLinuxSystemdUnitName)
	if userUnitExists || userLoaded {
		return "user", userState, nil
	}

	sysUnitExists := nodeRegularFileExists(filepath.Join(nodeLinuxSystemUnitDir, NodeLinuxSystemdUnitName))
	sysState, sysLoaded, sysErr := probeLinuxUnit(ctx, systemctlSystemRunner, NodeLinuxSystemdUnitName)
	if sysUnitExists || sysLoaded {
		return "system", sysState, nil
	}

	if userErr != nil && !isSystemdUnitMissingErr(userErr) && sysErr != nil && !isSystemdUnitMissingErr(sysErr) {
		return "", systemdUserUnitState{}, userErr
	}
	return "", systemdUserUnitState{}, nil
}

func probeLinuxUnit(ctx context.Context, runner func(context.Context, ...string) (string, error), unitName string) (systemdUserUnitState, bool, error) {
	out, err := runner(ctx, "show", "--property=LoadState", "--property=ActiveState", "--property=MainPID", unitName)
	if err != nil {
		return systemdUserUnitState{}, false, err
	}
	var state systemdUserUnitState
	var loadState string
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "LoadState":
			loadState = strings.TrimSpace(v)
		case "ActiveState":
			state.ActiveState = strings.TrimSpace(v)
		case "MainPID":
			state.MainPID = strings.TrimSpace(v)
		}
	}
	loaded := strings.EqualFold(loadState, "loaded") || strings.EqualFold(state.ActiveState, "active")
	return state, loaded, nil
}

func stopLinuxNodeService(ctx context.Context) error {
	scope, _, err := resolveLinuxNodeServiceScope(ctx)
	if err != nil {
		return err
	}
	if scope == "" {
		return fmt.Errorf("node service %s is not installed", NodeLinuxSystemdUnitName)
	}
	runner := linuxNodeServiceRunner(scope)
	if _, err := runner(ctx, "stop", NodeLinuxSystemdUnitName); err != nil {
		return err
	}
	return pollUntilServiceStopped(ctx, nodeServiceStopTimeout, nodeServicePollInterval, func() (bool, string, error) {
		st, _, pErr := probeLinuxUnit(ctx, runner, NodeLinuxSystemdUnitName)
		if pErr != nil {
			return false, "", fmt.Errorf("confirm stop for %s: %w", NodeLinuxSystemdUnitName, pErr)
		}
		if st.ActiveState == "" {
			return true, "", nil
		}
		return systemdUserUnitStopped(st), fmt.Sprintf("node service %s still active (state=%s pid=%s)", NodeLinuxSystemdUnitName, st.ActiveState, st.MainPID), nil
	})
}

func startLinuxNodeService(ctx context.Context) error {
	scope, _, err := resolveLinuxNodeServiceScope(ctx)
	if err != nil {
		return err
	}
	if scope == "" {
		return fmt.Errorf("node service %s is not installed", NodeLinuxSystemdUnitName)
	}
	runner := linuxNodeServiceRunner(scope)
	_, err = runner(ctx, "start", NodeLinuxSystemdUnitName)
	return err
}

func inspectDarwinNodeService(ctx context.Context) (NodeServiceStatus, error) {
	status := NodeServiceStatus{
		ServiceName: NodeDarwinLaunchdLabel,
		Platform:    "darwin",
	}
	baseDir, _ := resolveNodeBaseDir("")
	userPlist := ""
	if strings.TrimSpace(baseDir) != "" {
		userPlist = nodeDarwinPlistPath(baseDir)
	}
	userTarget := launchdUserGUITarget() + "/" + NodeDarwinLaunchdLabel
	if out, err := launchctlUserRunner(ctx, "print", userTarget); err == nil {
		status.Installed = true
		status.Running = parseLaunchdPrintRunning(out)
		status.Detail = "launchd user service"
		return status, nil
	} else if !isLaunchdMissingErr(err) {
		if userPlist != "" && nodeRegularFileExists(userPlist) {
			status.Installed = true
		}
		return status, err
	}
	if userPlist != "" && nodeRegularFileExists(userPlist) {
		status.Installed = true
		status.Detail = "launchd user plist present (not loaded)"
		return status, nil
	}

	sysPlist := filepath.Join(nodeDarwinSystemPlistDir, NodeDarwinLaunchdLabel+".plist")
	sysTarget := "system/" + NodeDarwinLaunchdLabel
	if out, err := launchctlUserRunner(ctx, "print", sysTarget); err == nil {
		status.Installed = true
		status.Running = parseLaunchdPrintRunning(out)
		status.Detail = "launchd system service"
		return status, nil
	} else if nodeRegularFileExists(sysPlist) {
		status.Installed = true
		status.Detail = "launchd system plist present (not loaded)"
		return status, nil
	}

	status.Detail = "not installed"
	return status, nil
}

func stopDarwinNodeService(ctx context.Context) error {
	baseDir, _ := resolveNodeBaseDir("")
	userPlist := ""
	if strings.TrimSpace(baseDir) != "" {
		userPlist = nodeDarwinPlistPath(baseDir)
	}
	userTarget := launchdUserGUITarget() + "/" + NodeDarwinLaunchdLabel
	sysPlist := filepath.Join(nodeDarwinSystemPlistDir, NodeDarwinLaunchdLabel+".plist")
	sysTarget := "system/" + NodeDarwinLaunchdLabel

	target := userTarget
	if (userPlist == "" || !nodeRegularFileExists(userPlist)) && nodeRegularFileExists(sysPlist) {
		target = sysTarget
	} else if _, err := launchctlUserRunner(ctx, "print", userTarget); err != nil && isLaunchdMissingErr(err) {
		if _, sysErr := launchctlUserRunner(ctx, "print", sysTarget); sysErr == nil {
			target = sysTarget
		} else if userPlist == "" || !nodeRegularFileExists(userPlist) {
			return fmt.Errorf("node service %s is not installed", NodeDarwinLaunchdLabel)
		}
	}

	if _, err := launchctlUserRunner(ctx, "bootout", target); err != nil && !isLaunchdMissingErr(err) {
		return err
	}
	return pollUntilServiceStopped(ctx, nodeServiceStopTimeout, nodeServicePollInterval, func() (bool, string, error) {
		_, err := launchctlUserRunner(ctx, "print", target)
		if err != nil {
			if isLaunchdMissingErr(err) {
				return true, "", nil
			}
			return false, "", err
		}
		return false, fmt.Sprintf("launchd service %s still loaded", NodeDarwinLaunchdLabel), nil
	})
}

func startDarwinNodeService(ctx context.Context) error {
	baseDir, _ := resolveNodeBaseDir("")
	userPlist := ""
	if strings.TrimSpace(baseDir) != "" {
		userPlist = nodeDarwinPlistPath(baseDir)
	}
	domain := launchdUserGUITarget()
	plist := userPlist
	target := domain + "/" + NodeDarwinLaunchdLabel
	if plist == "" || !nodeRegularFileExists(plist) {
		sysPlist := filepath.Join(nodeDarwinSystemPlistDir, NodeDarwinLaunchdLabel+".plist")
		if nodeRegularFileExists(sysPlist) {
			domain = "system"
			plist = sysPlist
			target = "system/" + NodeDarwinLaunchdLabel
		} else {
			return fmt.Errorf("node service %s is not installed", NodeDarwinLaunchdLabel)
		}
	}
	if _, err := launchctlUserRunner(ctx, "bootstrap", domain, plist); err != nil && !isLaunchdAlreadyLoadedErr(err) {
		return err
	}
	_, err := launchctlUserRunner(ctx, "kickstart", target)
	return err
}

func inspectWindowsNodeService(ctx context.Context) (NodeServiceStatus, error) {
	status := NodeServiceStatus{
		ServiceName: NodeWindowsTaskName,
		Platform:    "windows",
	}
	out, err := scRunner(ctx, "query", NodeWindowsTaskName)
	if err == nil {
		status.Installed = true
		status.Running = windowsSCOutputRunning(out)
		status.Detail = "windows service (sc.exe)"
		return status, nil
	}
	if !isWindowsSCMNotFoundErr(err) {
		return status, err
	}

	if installed, running, ok := queryWindowsScheduledTaskState(ctx, NodeWindowsTaskName); ok {
		if installed {
			status.Installed = true
			status.Running = running
			status.Detail = "windows scheduled task"
			return status, nil
		}
		if baseDir, bErr := resolveNodeBaseDir(""); bErr == nil && nodeRegularFileExists(nodeWindowsTaskXMLPath(baseDir)) {
			status.Installed = true
			status.Detail = "windows scheduled task xml present"
			return status, nil
		}
		status.Detail = "not installed"
		return status, nil
	}

	taskOut, tErr := taskSchedulerRunner(ctx, "/Query", "/TN", NodeWindowsTaskName, "/FO", "LIST", "/V")
	if tErr == nil {
		status.Installed = true
		status.Running = windowsTaskOutputRunning(taskOut)
		status.Detail = "windows scheduled task"
		return status, nil
	}
	if isTaskSchedulerMissingErr(tErr) || (serviceRuntimeGOOS != runtime.GOOS && errors.Is(tErr, exec.ErrNotFound)) {
		if baseDir, bErr := resolveNodeBaseDir(""); bErr == nil && nodeRegularFileExists(nodeWindowsTaskXMLPath(baseDir)) {
			status.Installed = true
			status.Detail = "windows scheduled task xml present"
			return status, nil
		}
		status.Detail = "not installed"
		return status, nil
	}
	return status, tErr
}

func stopWindowsNodeService(ctx context.Context) error {
	out, err := scRunner(ctx, "query", NodeWindowsTaskName)
	if err == nil {
		if windowsSCOutputStopped(out) {
			return nil
		}
		if _, stopErr := scRunner(ctx, "stop", NodeWindowsTaskName); stopErr != nil && !isWindowsSCNotStartedErr(stopErr) {
			return stopErr
		}
		return pollUntilServiceStopped(ctx, nodeServiceStopTimeout, nodeServicePollInterval, func() (bool, string, error) {
			qOut, qErr := scRunner(ctx, "query", NodeWindowsTaskName)
			if qErr != nil {
				return false, "", qErr
			}
			return windowsSCOutputStopped(qOut), fmt.Sprintf("windows service %s still running", NodeWindowsTaskName), nil
		})
	}
	if !isWindowsSCMNotFoundErr(err) {
		return err
	}
	if _, tErr := taskSchedulerRunner(ctx, "/End", "/TN", NodeWindowsTaskName); tErr != nil && !isTaskSchedulerNotRunningErr(tErr) {
		return tErr
	}
	return pollUntilServiceStopped(ctx, nodeServiceStopTimeout, nodeServicePollInterval, func() (bool, string, error) {
		if installed, running, ok := queryWindowsScheduledTaskState(ctx, NodeWindowsTaskName); ok {
			if !installed {
				return true, "", nil
			}
			return !running, fmt.Sprintf("windows scheduled task %s still running", NodeWindowsTaskName), nil
		}
		qOut, qErr := taskSchedulerRunner(ctx, "/Query", "/TN", NodeWindowsTaskName, "/FO", "LIST", "/V")
		if qErr != nil {
			if isTaskSchedulerMissingErr(qErr) {
				return true, "", nil
			}
			return false, "", qErr
		}
		return !windowsTaskOutputRunning(qOut), fmt.Sprintf("windows scheduled task %s still running", NodeWindowsTaskName), nil
	})
}

func queryWindowsScheduledTaskState(ctx context.Context, taskName string) (installed bool, running bool, ok bool) {
	trimmedName := strings.TrimPrefix(strings.TrimSpace(taskName), `\`)
	if trimmedName == "" {
		return false, false, false
	}
	script := fmt.Sprintf(
		"[Console]::OutputEncoding=[System.Text.Encoding]::UTF8; $ErrorActionPreference='Stop'; "+
			"$t = Get-ScheduledTask -TaskName %s -ErrorAction SilentlyContinue; if ($null -eq $t) { 'MISSING' } else { [string]$t.State }",
		psSingleQuote(trimmedName),
	)
	out, psErr := taskSchedulerPowerShellRunner(ctx, script)
	if psErr != nil {
		return false, false, false
	}
	switch strings.ToLower(strings.TrimSpace(out)) {
	case "running", "4":
		return true, true, true
	case "ready", "disabled", "queued", "unknown", "0", "1", "2", "3":
		return true, false, true
	case "missing":
		return false, false, true
	default:
		return false, false, false
	}
}

func startWindowsNodeService(ctx context.Context) error {
	out, err := scRunner(ctx, "query", NodeWindowsTaskName)
	if err == nil {
		if windowsSCOutputRunning(out) {
			return nil
		}
		if _, startErr := scRunner(ctx, "start", NodeWindowsTaskName); startErr != nil && !isWindowsSCAlreadyRunningErr(startErr) {
			return startErr
		}
		return pollUntilServiceStopped(ctx, nodeServiceStartTimeout, nodeServicePollInterval, func() (bool, string, error) {
			qOut, qErr := scRunner(ctx, "query", NodeWindowsTaskName)
			if qErr != nil {
				return false, "", qErr
			}
			return windowsSCOutputRunning(qOut), fmt.Sprintf("windows service %s did not reach RUNNING state", NodeWindowsTaskName), nil
		})
	}
	if !isWindowsSCMNotFoundErr(err) {
		return err
	}
	_, tErr := taskSchedulerRunner(ctx, "/Run", "/TN", NodeWindowsTaskName)
	return tErr
}

func parseLaunchdPrintRunning(output string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(strings.ToLower(line))
		if strings.HasPrefix(trimmed, "state = ") {
			return strings.Contains(trimmed, "running")
		}
	}
	return false
}

func windowsSCOutputRunning(output string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		upper := strings.ToUpper(strings.TrimSpace(line))
		if strings.Contains(upper, "STATE") && (strings.Contains(upper, "RUNNING") || strings.Contains(upper, ": 4")) {
			return true
		}
	}
	return false
}

func windowsSCOutputStopped(output string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		upper := strings.ToUpper(strings.TrimSpace(line))
		if strings.Contains(upper, "STATE") {
			return strings.Contains(upper, "STOPPED") || strings.Contains(upper, ": 1")
		}
	}
	return false
}

func windowsTaskOutputRunning(output string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		idx := strings.IndexAny(line, ":：")
		if idx < 0 {
			continue
		}
		sepWidth := 1
		if strings.HasPrefix(line[idx:], "：") {
			sepWidth = len("：")
		}
		k := strings.TrimSpace(strings.ToLower(line[:idx]))
		if k != "status" && k != "状态" && k != "狀態" {
			continue
		}
		v := strings.TrimSpace(line[idx+sepWidth:])
		return strings.EqualFold(v, "running") || strings.Contains(v, "正在运行") || strings.Contains(v, "运行中") || strings.Contains(v, "執行中")
	}
	return false
}

func isSystemdUnitMissingErr(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "not loaded") || strings.Contains(text, "could not be found") || strings.Contains(text, "not found")
}

func isWindowsSCMNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "1060") ||
		strings.Contains(text, "does not exist") ||
		strings.Contains(text, "未安装") ||
		strings.Contains(text, "找不到") ||
		strings.Contains(text, "not found")
}

func isWindowsSCNotStartedErr(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "1062") || strings.Contains(text, "not been started") || strings.Contains(text, "未启动")
}

func isWindowsSCAlreadyRunningErr(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "1056") || strings.Contains(text, "already running") || strings.Contains(text, "已经在运行")
}

func nodeRegularFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// FetchReleaseBinaryForPlatform downloads the exact release archive for targetOS/targetArch,
// verifies its SHA256 against checksums.txt, extracts the binary, writes it atomically to
// opts.DestBinaryPath, and returns the extracted binary SHA256 hex digest.
func FetchReleaseBinaryForPlatform(ctx context.Context, opts PlatformReleaseBinaryOptions) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	version := strings.TrimSpace(opts.Version)
	targetOS := strings.ToLower(strings.TrimSpace(opts.TargetOS))
	targetArch := strings.ToLower(strings.TrimSpace(opts.TargetArch))
	destPath := strings.TrimSpace(opts.DestBinaryPath)
	if version == "" || targetOS == "" || targetArch == "" || destPath == "" {
		return "", "", fmt.Errorf("version, targetOS, targetArch, and destBinaryPath are required")
	}

	assetName := releaseAssetName(version, targetOS, targetArch)
	expectedArchiveSHA256, err := resolveReleaseAssetChecksum(ctx, opts.Client, opts.Repository, opts.BaseURL, version, assetName)
	if err != nil {
		if strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "missing entry") {
			return "", "", fmt.Errorf("%w: %v", ErrReleaseAssetNotFound, err)
		}
		return "", "", err
	}

	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	tempDir, err := os.MkdirTemp("", "codex-remote-node-bin-*")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(tempDir)

	archivePath := filepath.Join(tempDir, assetName)
	assetURL := releaseAssetURL(opts.Repository, opts.BaseURL, version, assetName)
	if err := downloadFile(ctx, client, assetURL, archivePath); err != nil {
		if strings.Contains(err.Error(), "http 404") {
			return "", "", fmt.Errorf("%w: %s returned 404", ErrReleaseAssetNotFound, assetURL)
		}
		return "", "", err
	}
	if err := verifyDownloadedChecksum(archivePath, expectedArchiveSHA256); err != nil {
		return "", "", err
	}
	if err := extractReleaseArchive(archivePath, tempDir, targetOS); err != nil {
		return "", "", err
	}

	pkgLabel := strings.TrimPrefix(version, "v")
	extractedBin := filepath.Join(tempDir, packageDirForVersionLabel(pkgLabel, targetOS, targetArch), xutil.ExecutableName(targetOS))
	info, err := os.Stat(extractedBin)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("extracted archive missing binary %s", filepath.Base(extractedBin))
	}

	binFile, err := os.Open(extractedBin)
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, binFile)
	_ = binFile.Close()
	if copyErr != nil {
		return "", "", copyErr
	}
	binSHA256 := hex.EncodeToString(h.Sum(nil))

	if err := copyFile(extractedBin, destPath); err != nil {
		return "", "", err
	}
	if targetOS != "windows" {
		_ = os.Chmod(destPath, 0o755)
	}
	return destPath, binSHA256, nil
}
