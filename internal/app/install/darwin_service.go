package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

var launchctlUserRunner = runLaunchctl

func runLaunchctl(ctx context.Context, args ...string) (string, error) {
	cmd := execlaunch.CommandContext(ctx, "launchctl", args...)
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

func ensureDarwinLaunchdUserSupport() error {
	if serviceRuntimeGOOS != "darwin" {
		return fmt.Errorf("launchd user service is only supported on darwin (current: %s)", serviceRuntimeGOOS)
	}
	return nil
}

func launchdUserGUITarget() string {
	return "gui/" + strconv.Itoa(os.Getuid())
}

func launchdUserServiceTarget(state InstallState) string {
	return launchdUserGUITarget() + "/" + launchdLabelForInstance(state.InstanceID)
}

func isLaunchdAlreadyLoadedErr(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(text, "already loaded")
}

func isLaunchdMissingErr(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(text, "could not find") ||
		strings.Contains(text, "no such process") ||
		strings.Contains(text, "service is not loaded")
}

func isLaunchdNonGUISessionErr(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(text, "could not find domain") ||
		strings.Contains(text, "domain does not support") ||
		strings.Contains(text, "bad request") ||
		strings.Contains(text, "not privileged") ||
		strings.Contains(text, "operation not permitted")
}

func launchdUserServiceState(state InstallState) (InstallState, error) {
	if err := ensureDarwinLaunchdUserSupport(); err != nil {
		return InstallState{}, err
	}
	return managedServiceState(state, ServiceManagerLaunchdUser, launchdUserPlistPathForInstance, "launchd user plist path")
}

func xmlEscape(value string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	)
	return replacer.Replace(strings.TrimSpace(value))
}

func renderLaunchdUserPlist(state InstallState) (string, error) {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return "", err
	}
	binaryPath := normalizeServicePathValue(strings.TrimSpace(state.CurrentBinaryPath))
	if binaryPath == "" {
		return "", fmt.Errorf("installed binary path is missing")
	}

	layout := installLayoutForInstance(state.BaseDir, state.InstanceID)
	configHome := normalizeServicePathValue(layout.ConfigHome)
	dataHome := normalizeServicePathValue(layout.DataHome)
	stateHome := normalizeServicePathValue(layout.StateHome)
	label := launchdLabelForInstance(state.InstanceID)
	logPath := normalizeServicePathValue(filepath.Join(layout.StateDir, "logs", "codex-remote-relayd.log"))

	envVars := []string{
		`        <key>XDG_CONFIG_HOME</key>`,
		`        <string>` + xmlEscape(configHome) + `</string>`,
		`        <key>XDG_DATA_HOME</key>`,
		`        <string>` + xmlEscape(dataHome) + `</string>`,
		`        <key>XDG_STATE_HOME</key>`,
		`        <string>` + xmlEscape(stateHome) + `</string>`,
		`        <key>PATH</key>`,
		`        <string>` + xmlEscape(darwinLaunchdServicePATH()) + `</string>`,
	}
	if shell := resolveServiceLoginShell(); shell != "" {
		envVars = append(envVars,
			`        <key>SHELL</key>`,
			`        <string>`+xmlEscape(shell)+`</string>`,
		)
	}
	if zdotdir := strings.TrimSpace(os.Getenv("ZDOTDIR")); zdotdir != "" {
		envVars = append(envVars,
			`        <key>ZDOTDIR</key>`,
			`        <string>`+xmlEscape(zdotdir)+`</string>`,
		)
	}
	if codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); codexHome != "" {
		envVars = append(envVars,
			`        <key>CODEX_HOME</key>`,
			`        <string>`+xmlEscape(codexHome)+`</string>`,
		)
	}

	lines := []string{
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">`,
		`<plist version="1.0">`,
		`<dict>`,
		`    <key>Label</key>`,
		`    <string>` + xmlEscape(label) + `</string>`,
		`    <key>ProgramArguments</key>`,
		`    <array>`,
		`        <string>` + xmlEscape(binaryPath) + `</string>`,
		`        <string>daemon</string>`,
		`    </array>`,
		`    <key>WorkingDirectory</key>`,
		`    <string>` + xmlEscape(normalizeServicePathValue(state.BaseDir)) + `</string>`,
		`    <key>EnvironmentVariables</key>`,
		`    <dict>`,
	}
	lines = append(lines, envVars...)
	lines = append(lines,
		`    </dict>`,
		`    <key>RunAtLoad</key>`,
		`    <true/>`,
		`    <key>KeepAlive</key>`,
		`    <dict>`,
		`        <key>SuccessfulExit</key>`,
		`        <false/>`,
		`    </dict>`,
		`    <key>AbandonProcessGroup</key>`,
		`    <true/>`,
		`    <key>StandardOutPath</key>`,
		`    <string>`+xmlEscape(logPath)+`</string>`,
		`    <key>StandardErrorPath</key>`,
		`    <string>`+xmlEscape(logPath)+`</string>`,
		`</dict>`,
		`</plist>`,
		``,
	)
	return strings.Join(lines, "\n"), nil
}

func installLaunchdUserPlist(ctx context.Context, state InstallState) (InstallState, error) {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return InstallState{}, err
	}
	plistContent, err := renderLaunchdUserPlist(state)
	if err != nil {
		return InstallState{}, err
	}
	layout := installLayoutForInstance(state.BaseDir, state.InstanceID)
	logsDir := filepath.Join(layout.StateDir, "logs")
	if err := serviceMkdirAll(logsDir, 0o755); err != nil {
		return InstallState{}, err
	}
	if err := serviceMkdirAll(filepath.Dir(state.ServiceUnitPath), 0o755); err != nil {
		return InstallState{}, err
	}
	if err := serviceWriteFile(state.ServiceUnitPath, []byte(plistContent), 0o644); err != nil {
		return InstallState{}, err
	}
	return state, nil
}

func uninstallLaunchdUserPlist(ctx context.Context, state InstallState) error {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return err
	}
	_, _ = launchctlUserRunner(ctx, "enable", launchdUserServiceTarget(state))
	_ = launchdUserBootout(ctx, state)
	if err := serviceRemoveFile(state.ServiceUnitPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func launchdUserBootstrap(ctx context.Context, state InstallState) error {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return err
	}
	_, err = launchctlUserRunner(ctx, "bootstrap", launchdUserGUITarget(), state.ServiceUnitPath)
	if isLaunchdAlreadyLoadedErr(err) {
		return nil
	}
	return err
}

func launchdUserBootout(ctx context.Context, state InstallState) error {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return err
	}
	_, err = launchctlUserRunner(ctx, "bootout", launchdUserServiceTarget(state))
	if isLaunchdMissingErr(err) {
		return nil
	}
	return err
}

func launchdUserEnable(ctx context.Context, state InstallState) error {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return err
	}
	if _, err := launchctlUserRunner(ctx, "enable", launchdUserServiceTarget(state)); err != nil {
		return err
	}
	return launchdUserBootstrap(ctx, state)
}

func launchdUserDisable(ctx context.Context, state InstallState) error {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return err
	}
	if _, err := launchctlUserRunner(ctx, "disable", launchdUserServiceTarget(state)); err != nil {
		return err
	}
	return launchdUserBootout(ctx, state)
}

func detectLaunchdUserEnabled(ctx context.Context, state InstallState) (bool, string, error) {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return false, "", err
	}
	output, err := launchctlUserRunner(ctx, "print-disabled", launchdUserGUITarget())
	if err != nil {
		if isLaunchdNonGUISessionErr(err) {
			return false, "当前非 macOS 图形登录会话，无法查询 launchd GUI 自启动状态。", nil
		}
		return false, output, err
	}
	enabled, ok := parseLaunchdPrintDisabled(output, launchdLabelForInstance(state.InstanceID))
	if !ok {
		return false, "无法解析自动启动状态。", nil
	}
	return enabled, "", nil
}

func parseLaunchdPrintDisabled(output, label string) (bool, bool) {
	label = strings.TrimSpace(label)
	if label == "" {
		return false, false
	}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.Contains(line, label) {
			continue
		}
		left, right, ok := strings.Cut(line, "=>")
		if !ok || !strings.Contains(left, label) {
			continue
		}
		switch strings.Trim(strings.TrimSpace(strings.ToLower(right)), ";") {
		case "true":
			return false, true
		case "false":
			return true, true
		default:
			return false, false
		}
	}
	// launchd services are enabled unless a disabled override says otherwise.
	return true, true
}

func launchdUserStart(ctx context.Context, state InstallState) error {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return err
	}
	if err := launchdUserBootstrap(ctx, state); err != nil {
		return err
	}
	_, err = launchctlUserRunner(ctx, "kickstart", launchdUserServiceTarget(state))
	return err
}

func launchdUserStop(ctx context.Context, state InstallState) error {
	return launchdUserBootout(ctx, state)
}

func launchdUserStopAndWait(ctx context.Context, state InstallState, timeout, poll time.Duration) error {
	if err := launchdUserStop(ctx, state); err != nil {
		return err
	}
	label := launchdLabelForInstance(state.InstanceID)
	return pollUntilServiceStopped(ctx, timeout, poll, func() (bool, string, error) {
		unloaded, err := launchdUserIsUnloaded(ctx, state)
		if err != nil {
			return false, "", fmt.Errorf("confirm launchd stop for %s: %w", label, err)
		}
		return unloaded, fmt.Sprintf("launchd service %s still active after %s", label, timeout), nil
	})
}

func launchdUserRestart(ctx context.Context, state InstallState) error {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return err
	}
	if err := launchdUserStopAndWait(ctx, state, 5*time.Second, 100*time.Millisecond); err != nil {
		return err
	}
	return launchdUserBootstrap(ctx, state)
}

func darwinLaunchdServicePATH() string {
	parts := mergeNormalizedPathLists(
		systemdUserServicePATH(),
		"/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin",
	)
	return strings.Join(parts, servicePathListSeparator())
}

func resolveServiceLoginShell() string {
	if shell := strings.TrimSpace(os.Getenv("SHELL")); shell != "" {
		return shell
	}
	return config.DetectUserLoginShell(os.Environ())
}

func launchdUserStatus(ctx context.Context, state InstallState) (string, error) {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return "", err
	}
	return launchctlUserRunner(ctx, "print", launchdUserServiceTarget(state))
}

// launchdUserIsUnloaded 仅在服务已从 launchd domain 完全卸载后返回 true。
// bootout 之后服务会先进入 state = SIGTERMed（进程仍在优雅关闭），此时对同一 label
// 执行 bootstrap 会得到 "Bootstrap failed: 5: Input/output error"，而该错误既不是
// "already loaded" 也不是 missing，会被上层当成未知失败并触发回滚。
// 因此这里必须等到 print 报 missing，不能只判断 state 是否等于 running。
func launchdUserIsUnloaded(ctx context.Context, state InstallState) (bool, error) {
	state, err := launchdUserServiceState(state)
	if err != nil {
		return false, err
	}
	if _, err := launchctlUserRunner(ctx, "print", launchdUserServiceTarget(state)); err != nil {
		if isLaunchdMissingErr(err) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}
