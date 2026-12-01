package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type windowsTaskTransientCommandOptions struct {
	TaskName   string
	BinaryPath string
	Args       []string
	Env        []string
	WorkDir    string
}

var (
	upgradeHelperStartWindowsTaskTransientFunc = startWindowsTaskSchedulerTransientCommand
	upgradeHelperCleanupWindowsTaskFunc        = deleteWindowsUpgradeHelperTask
)

func uniqueWindowsUpgradeHelperTaskName() string {
	return fmt.Sprintf(`\CodexRemoteFeishu\upgrade-helper-%d`, time.Now().UTC().UnixNano())
}

func renderWindowsUpgradeHelperTaskXML(opts windowsTaskTransientCommandOptions) (string, error) {
	currentUser, err := serviceCurrentUser()
	if err != nil {
		return "", err
	}
	binaryPath := normalizeUpgradeHelperLaunchPath(opts.BinaryPath)
	if binaryPath == "" {
		return "", fmt.Errorf("windows upgrade helper binary path is required")
	}
	workDir := normalizeUpgradeHelperLaunchPath(opts.WorkDir)
	if workDir == "" {
		workDir = filepath.Dir(binaryPath)
	}
	arguments := windowsCommandLineArgs(opts.Args...)
	lines := []string{
		`<?xml version="1.0" encoding="UTF-16"?>`,
		`<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">`,
		`  <RegistrationInfo>`,
		`    <Description>codex-remote transient upgrade helper</Description>`,
		`  </RegistrationInfo>`,
		`  <Principals>`,
		`    <Principal id="Author">`,
		`      <UserId>` + xmlEscape(currentUser) + `</UserId>`,
		`      <LogonType>InteractiveToken</LogonType>`,
		`      <RunLevel>LeastPrivilege</RunLevel>`,
		`    </Principal>`,
		`  </Principals>`,
		`  <Settings>`,
		`    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>`,
		`    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>`,
		`    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>`,
		`    <AllowHardTerminate>true</AllowHardTerminate>`,
		`    <StartWhenAvailable>false</StartWhenAvailable>`,
		`    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>`,
		`    <Enabled>true</Enabled>`,
		`    <Hidden>true</Hidden>`,
		`    <ExecutionTimeLimit>PT10M</ExecutionTimeLimit>`,
		`  </Settings>`,
		`  <Actions Context="Author">`,
		`    <Exec>`,
		`      <Command>` + xmlEscape(binaryPath) + `</Command>`,
		`      <Arguments>` + xmlEscape(arguments) + `</Arguments>`,
		`      <WorkingDirectory>` + xmlEscape(workDir) + `</WorkingDirectory>`,
		`    </Exec>`,
		`  </Actions>`,
		`</Task>`,
		``,
	}
	return strings.Join(lines, "\n"), nil
}

func startWindowsTaskSchedulerTransientCommand(ctx context.Context, opts windowsTaskTransientCommandOptions) (string, error) {
	if err := ensureWindowsTaskSchedulerSupport(); err != nil {
		return "", err
	}
	taskName := strings.TrimSpace(opts.TaskName)
	if taskName == "" {
		taskName = uniqueWindowsUpgradeHelperTaskName()
	}
	xmlText, err := renderWindowsUpgradeHelperTaskXML(opts)
	if err != nil {
		return "", err
	}
	tmpFile, err := os.CreateTemp("", "codex-remote-upgrade-helper-*.xml")
	if err != nil {
		return "", err
	}
	xmlPath := tmpFile.Name()
	defer os.Remove(xmlPath)
	if _, err := tmpFile.Write(utf16LEWithBOM(xmlText)); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}
	if out, err := taskSchedulerRunner(ctx, "/Create", "/TN", taskName, "/XML", xmlPath, "/F"); err != nil {
		return out, fmt.Errorf("register windows upgrade helper task %s: %w", taskName, err)
	}
	if out, err := taskSchedulerRunner(ctx, "/Run", "/TN", taskName); err != nil {
		_, _ = taskSchedulerRunner(context.Background(), "/Delete", "/TN", taskName, "/F")
		return out, fmt.Errorf("run windows upgrade helper task %s: %w", taskName, err)
	}
	return taskName, nil
}

func cleanupWindowsUpgradeHelperTask(stateValue InstallState) {
	if serviceRuntimeGOOS != "windows" || effectiveServiceManager(stateValue) != ServiceManagerTaskSchedulerLogon {
		return
	}
	if stateValue.PendingUpgrade == nil {
		return
	}
	taskName := strings.TrimSpace(stateValue.PendingUpgrade.HelperUnitName)
	if taskName == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = upgradeHelperCleanupWindowsTaskFunc(ctx, taskName)
}

func deleteWindowsUpgradeHelperTask(ctx context.Context, taskName string) error {
	taskName = strings.TrimSpace(taskName)
	if taskName == "" {
		return nil
	}
	_, err := taskSchedulerRunner(ctx, "/Delete", "/TN", taskName, "/F")
	if err != nil && isTaskSchedulerMissingErr(err) {
		return nil
	}
	return err
}
