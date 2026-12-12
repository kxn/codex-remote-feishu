package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

type UpgradeHelperLaunchOptions struct {
	State        InstallState
	HelperBinary string
	StatePath    string
	LogPath      string
	UnitName     string
	Env          []string
	WorkDir      string
	DirectExec   bool
}

type systemdUserTransientCommandOptions struct {
	UnitName   string
	BinaryPath string
	Args       []string
	Env        []string
	WorkDir    string
	LogPath    string
}

type UpgradeHelperLaunchResult struct {
	UnitName string
}

// NodeUpgradeHelperLaunchOptions configures supervisor-escaped execution of `node apply-upgrade`.
type NodeUpgradeHelperLaunchOptions struct {
	BinaryPath    string
	Args          []string
	Env           []string
	WorkDir       string
	LogPath       string
	ServiceStatus NodeServiceStatus
	TaskName      string
}

// NodeUpgradeHelperLaunchResult identifies the transient OS supervisor unit/task launched for node upgrade.
type NodeUpgradeHelperLaunchResult struct {
	UnitName        string
	WindowsTaskName string
}

var (
	upgradeHelperStartDetachedCommandFunc      = relayruntime.StartDetachedCommand
	upgradeHelperStartSystemdUserTransientFunc = startSystemdUserTransientCommand
	upgradeHelperStartSystemdSysTransientFunc  = startSystemdSystemTransientCommand
)

func StartUpgradeHelperProcess(ctx context.Context, opts UpgradeHelperLaunchOptions) (UpgradeHelperLaunchResult, error) {
	helperBinary := normalizeUpgradeHelperLaunchPath(opts.HelperBinary)
	if helperBinary == "" {
		return UpgradeHelperLaunchResult{}, fmt.Errorf("helper binary path is required")
	}
	statePath := normalizeUpgradeHelperLaunchPath(opts.StatePath)
	if statePath == "" {
		return UpgradeHelperLaunchResult{}, fmt.Errorf("state path is required")
	}
	workDir := normalizeUpgradeHelperLaunchPath(opts.WorkDir)
	logPath := normalizeUpgradeHelperLaunchPath(opts.LogPath)

	args := []string{"upgrade-helper", "-state-path", statePath}
	if opts.DirectExec {
		args = nil
	}
	if effectiveServiceManager(opts.State) == ServiceManagerSystemdUser && serviceRuntimeGOOS == "linux" {
		unitName := strings.TrimSpace(opts.UnitName)
		if unitName == "" {
			unitName = uniqueUpgradeHelperUnitName()
		}
		_, err := upgradeHelperStartSystemdUserTransientFunc(ctx, systemdUserTransientCommandOptions{
			UnitName:   unitName,
			BinaryPath: helperBinary,
			Args:       args,
			Env:        sanitizeUpgradeHelperEnv(opts.Env, false),
			WorkDir:    workDir,
			LogPath:    logPath,
		})
		if err != nil {
			return UpgradeHelperLaunchResult{}, err
		}
		return UpgradeHelperLaunchResult{UnitName: unitName}, nil
	}
	if effectiveServiceManager(opts.State) == ServiceManagerTaskSchedulerLogon && serviceRuntimeGOOS == "windows" {
		unitName := strings.TrimSpace(opts.UnitName)
		if unitName == "" {
			unitName = uniqueWindowsUpgradeHelperTaskName()
		}
		if _, err := upgradeHelperStartWindowsTaskTransientFunc(ctx, windowsTaskTransientCommandOptions{
			TaskName:   unitName,
			BinaryPath: helperBinary,
			Args:       args,
			Env:        sanitizeUpgradeHelperEnv(opts.Env, true),
			WorkDir:    workDir,
		}); err != nil {
			return UpgradeHelperLaunchResult{}, err
		}
		return UpgradeHelperLaunchResult{UnitName: unitName}, nil
	}

	_, err := upgradeHelperStartDetachedCommandFunc(relayruntime.DetachedCommandOptions{
		BinaryPath: helperBinary,
		Args:       args,
		Env:        sanitizeUpgradeHelperEnv(opts.Env, serviceRuntimeGOOS == "windows"),
		WorkDir:    workDir,
		StdoutPath: logPath,
		StderrPath: logPath,
	})
	if err != nil {
		return UpgradeHelperLaunchResult{}, err
	}
	return UpgradeHelperLaunchResult{}, nil
}

// StartNodeUpgradeHelperProcess launches `node apply-upgrade` outside the managed node service
// cgroup / Task Scheduler job so stopping `codex-remote-node` does not terminate the upgrader itself.
func StartNodeUpgradeHelperProcess(ctx context.Context, opts NodeUpgradeHelperLaunchOptions) (NodeUpgradeHelperLaunchResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	helperBinary := normalizeUpgradeHelperLaunchPath(opts.BinaryPath)
	if helperBinary == "" {
		return NodeUpgradeHelperLaunchResult{}, fmt.Errorf("helper binary path is required")
	}
	workDir := normalizeUpgradeHelperLaunchPath(opts.WorkDir)
	logPath := normalizeUpgradeHelperLaunchPath(opts.LogPath)
	detailLower := strings.ToLower(strings.TrimSpace(opts.ServiceStatus.Detail))

	if serviceRuntimeGOOS == "linux" && opts.ServiceStatus.Installed {
		unitName := fmt.Sprintf("codex-remote-node-upgrade-helper-%d.service", time.Now().UTC().UnixNano())
		transientOpts := systemdUserTransientCommandOptions{
			UnitName:   unitName,
			BinaryPath: helperBinary,
			Args:       opts.Args,
			Env:        sanitizeUpgradeHelperEnv(opts.Env, false),
			WorkDir:    workDir,
			LogPath:    logPath,
		}
		if strings.Contains(detailLower, "systemd system") {
			if _, err := upgradeHelperStartSystemdSysTransientFunc(ctx, transientOpts); err == nil {
				return NodeUpgradeHelperLaunchResult{UnitName: unitName}, nil
			} else if !errors.Is(err, exec.ErrNotFound) {
				return NodeUpgradeHelperLaunchResult{}, err
			}
		} else if strings.Contains(detailLower, "systemd user") {
			if _, err := upgradeHelperStartSystemdUserTransientFunc(ctx, transientOpts); err == nil {
				return NodeUpgradeHelperLaunchResult{UnitName: unitName}, nil
			} else if !errors.Is(err, exec.ErrNotFound) {
				return NodeUpgradeHelperLaunchResult{}, err
			}
		}
	}

	if serviceRuntimeGOOS == "windows" && opts.ServiceStatus.Installed && strings.Contains(detailLower, "scheduled task") {
		taskName := strings.TrimSpace(opts.TaskName)
		if taskName == "" {
			taskName = UniqueWindowsNodeUpgradeHelperTaskName()
		}
		if _, err := upgradeHelperStartWindowsTaskTransientFunc(ctx, windowsTaskTransientCommandOptions{
			TaskName:   taskName,
			BinaryPath: helperBinary,
			Args:       opts.Args,
			Env:        sanitizeUpgradeHelperEnv(opts.Env, true),
			WorkDir:    workDir,
		}); err != nil {
			return NodeUpgradeHelperLaunchResult{}, err
		}
		return NodeUpgradeHelperLaunchResult{WindowsTaskName: taskName}, nil
	}

	_, err := upgradeHelperStartDetachedCommandFunc(relayruntime.DetachedCommandOptions{
		BinaryPath: helperBinary,
		Args:       opts.Args,
		Env:        sanitizeUpgradeHelperEnv(opts.Env, serviceRuntimeGOOS == "windows"),
		WorkDir:    workDir,
		StdoutPath: logPath,
		StderrPath: logPath,
	})
	if err != nil {
		return NodeUpgradeHelperLaunchResult{}, err
	}
	return NodeUpgradeHelperLaunchResult{}, nil
}

// UniqueWindowsNodeUpgradeHelperTaskName returns a unique transient Scheduled Task path for node OTA upgrades.
func UniqueWindowsNodeUpgradeHelperTaskName() string {
	return fmt.Sprintf(`\CodexRemoteFeishu\node-upgrade-helper-%d`, time.Now().UTC().UnixNano())
}

// DeleteWindowsNodeUpgradeHelperTask cleans up a transient Windows Scheduled Task left by node OTA upgrade.
func DeleteWindowsNodeUpgradeHelperTask(ctx context.Context, taskName string) error {
	if serviceRuntimeGOOS != "windows" {
		return nil
	}
	taskName = strings.TrimSpace(taskName)
	if taskName == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return upgradeHelperCleanupWindowsTaskFunc(ctx, taskName)
}

func startSystemdUserTransientCommand(ctx context.Context, opts systemdUserTransientCommandOptions) (string, error) {
	return startSystemdTransientCommand(ctx, true, "codex-remote upgrade helper", opts)
}

func startSystemdSystemTransientCommand(ctx context.Context, opts systemdUserTransientCommandOptions) (string, error) {
	return startSystemdTransientCommand(ctx, false, "codex-remote node upgrade helper", opts)
}

func startSystemdTransientCommand(ctx context.Context, userScope bool, description string, opts systemdUserTransientCommandOptions) (string, error) {
	workDir := normalizeUpgradeHelperLaunchPath(opts.WorkDir)
	logPath := normalizeUpgradeHelperLaunchPath(opts.LogPath)
	var args []string
	if userScope {
		args = append(args, "--user")
	}
	args = append(args,
		"--no-block",
		"--collect",
		"--quiet",
		"--service-type=exec",
		"--unit", strings.TrimSpace(opts.UnitName),
		"--description", description,
	)
	if workDir != "" {
		args = append(args, "--working-directory", workDir)
	}
	if logPath != "" {
		args = append(args,
			"--property", "StandardOutput=append:"+logPath,
			"--property", "StandardError=append:"+logPath,
		)
	}
	for _, entry := range MergeEnvVars(nil, opts.Env, false) {
		args = append(args, "--setenv="+entry)
	}
	args = append(args, normalizeUpgradeHelperLaunchPath(opts.BinaryPath))
	args = append(args, opts.Args...)

	cmd := execlaunch.CommandContext(ctx, "systemd-run", args...)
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

// BuildUpgradeHelperEnv merges the current process environment with state-derived
// XDG runtime overrides without duplicating keys or leaking headless process
// tree markers.
func BuildUpgradeHelperEnv(stateValue InstallState) []string {
	caseInsensitive := serviceRuntimeGOOS == "windows"
	return sanitizeUpgradeHelperEnv(MergeEnvVars(os.Environ(), RuntimeEnvForState(stateValue), caseInsensitive), caseInsensitive)
}

func sanitizeUpgradeHelperEnv(env []string, caseInsensitive bool) []string {
	return execlaunch.StripHeadlessProcessTreeEnv(MergeEnvVars(nil, env, caseInsensitive))
}

// MergeEnvVars combines base and override KEY=VALUE slices while preserving order
// and deduplicating keys (case-insensitively on Windows).
func MergeEnvVars(base, overrides []string, caseInsensitive bool) []string {
	result := make([]string, 0, len(base)+len(overrides))
	indexByKey := make(map[string]int, len(base)+len(overrides))
	addList := func(entries []string) {
		for _, raw := range entries {
			entry := strings.TrimSpace(raw)
			if entry == "" {
				continue
			}
			key, _, hasEq := strings.Cut(entry, "=")
			if !hasEq || strings.TrimSpace(key) == "" {
				continue
			}
			normKey := strings.TrimSpace(key)
			if caseInsensitive {
				normKey = strings.ToLower(normKey)
			}
			if idx, ok := indexByKey[normKey]; ok {
				result[idx] = entry
				continue
			}
			indexByKey[normKey] = len(result)
			result = append(result, entry)
		}
	}
	addList(base)
	addList(overrides)
	return result
}

// NextUpgradeHelperUnitName returns a pre-assigned transient service/task name
// for platforms where the upgrade helper runs in a supervisor-managed unit.
func NextUpgradeHelperUnitName(state InstallState) string {
	switch effectiveServiceManager(state) {
	case ServiceManagerSystemdUser:
		if serviceRuntimeGOOS == "linux" {
			return uniqueUpgradeHelperUnitName()
		}
	case ServiceManagerTaskSchedulerLogon:
		if serviceRuntimeGOOS == "windows" {
			return uniqueWindowsUpgradeHelperTaskName()
		}
	}
	return ""
}

func uniqueUpgradeHelperUnitName() string {
	return fmt.Sprintf("codex-remote-upgrade-helper-%d.service", time.Now().UTC().UnixNano())
}

func normalizeUpgradeHelperLaunchPath(path string) string {
	return pathcanon.Native(path)
}
