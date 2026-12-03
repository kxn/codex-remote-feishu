package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	NodeLinuxSystemdUnitName = "codex-remote-node.service"
	NodeDarwinLaunchdLabel   = "com.codex-remote-node.service"
	NodeWindowsTaskName      = "CodexRemoteNode"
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
		if _, err := systemctlUserRunner(ctx, "enable", "--now", NodeLinuxSystemdUnitName); err != nil {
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
		cmdArgs := strings.Join(quoteWindowsArgs(args), " ")
		xmlBody := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Triggers>
    <LogonTrigger><Enabled>true</Enabled></LogonTrigger>
  </Triggers>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>5</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>%s</Arguments>
    </Exec>
  </Actions>
</Task>
`, xmlEscape(binPath), xmlEscape(cmdArgs))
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

func quoteWindowsArgs(parts []string) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if strings.ContainsAny(p, " \t\"") {
			out = append(out, `"`+strings.ReplaceAll(p, `"`, `\"`)+`"`)
		} else {
			out = append(out, p)
		}
	}
	return out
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
