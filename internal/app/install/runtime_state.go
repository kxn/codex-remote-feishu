package install

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
	"github.com/kxn/codex-remote-feishu/internal/pathcompare"
)

type RuntimeStateRepairOptions struct {
	CurrentBinaryPath string
	CurrentVersion    string
	ConfigPath        string
	PID               int
}

func RepairRuntimeState(state *InstallState, opts RuntimeStateRepairOptions) bool {
	if state == nil {
		return false
	}

	changed := false
	if currentBinary := pathcanon.Native(opts.CurrentBinaryPath); currentBinary != "" {
		if !sameInstallStatePath(state.CurrentBinaryPath, currentBinary) {
			state.CurrentBinaryPath = currentBinary
			changed = true
		}
	}
	if currentVersion := strings.TrimSpace(opts.CurrentVersion); currentVersion != "" && strings.TrimSpace(state.CurrentVersion) != currentVersion {
		state.CurrentVersion = currentVersion
		changed = true
	}
	if configPath := pathcanon.Native(opts.ConfigPath); configPath != "" {
		if !sameInstallStatePath(state.ConfigPath, configPath) {
			state.ConfigPath = configPath
			changed = true
		}
	}
	switch serviceRuntimeGOOS {
	case "linux":
		if unitPath, ok := detectRuntimeSystemdUserUnit(*state, opts.PID); ok {
			if state.ServiceManager != ServiceManagerSystemdUser {
				state.ServiceManager = ServiceManagerSystemdUser
				changed = true
			}
			if strings.TrimSpace(state.ServiceUnitPath) != unitPath {
				state.ServiceUnitPath = unitPath
				changed = true
			}
		}
	case "darwin":
		if plistPath, ok := detectRuntimeLaunchdUserService(*state, opts.PID); ok {
			if state.ServiceManager != ServiceManagerLaunchdUser {
				state.ServiceManager = ServiceManagerLaunchdUser
				changed = true
			}
			if strings.TrimSpace(state.ServiceUnitPath) != plistPath {
				state.ServiceUnitPath = plistPath
				changed = true
			}
		}
	case "windows":
		if taskXMLPath, ok := detectRuntimeTaskSchedulerService(*state); ok {
			if state.ServiceManager != ServiceManagerTaskSchedulerLogon {
				state.ServiceManager = ServiceManagerTaskSchedulerLogon
				changed = true
			}
			if strings.TrimSpace(state.ServiceUnitPath) != taskXMLPath {
				state.ServiceUnitPath = taskXMLPath
				changed = true
			}
		}
	}
	return changed
}

func sameInstallStatePath(left, right string) bool {
	return pathcompare.SameCleanPlatformPath(left, right)
}

func repairCurrentPlatformManagedServiceState(state *InstallState) bool {
	if state == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var manager ServiceManager
	var ok bool
	if activeMgr, activeOK := detectActiveRuntimeServiceManager(ctx, *state); activeOK {
		manager, ok = activeMgr, true
	} else {
		manager, ok = probeEnabledOrActiveServiceManagerForState(ctx, *state)
	}
	if !ok {
		return false
	}

	changed := false
	if state.ServiceManager != manager {
		state.ServiceManager = manager
		changed = true
	}
	if driver, ok := managedServiceDriverForManager(manager); ok {
		unitPath := driver.ServiceUnitPath(state.BaseDir, state.InstanceID)
		if strings.TrimSpace(state.ServiceUnitPath) != unitPath {
			state.ServiceUnitPath = unitPath
			changed = true
		}
	} else if strings.TrimSpace(state.ServiceUnitPath) != "" {
		state.ServiceUnitPath = ""
		changed = true
	}
	return changed
}

func detectActiveRuntimeServiceManager(ctx context.Context, state InstallState) (ServiceManager, bool) {
	switch serviceRuntimeGOOS {
	case "linux":
		probe := normalizedServiceState(InstallState{
			InstanceID:     state.InstanceID,
			BaseDir:        state.BaseDir,
			ServiceManager: ServiceManagerSystemdUser,
		})
		if st, err := systemdUserReadUnitState(ctx, probe); err == nil && strings.EqualFold(strings.TrimSpace(st.ActiveState), "active") {
			return ServiceManagerSystemdUser, true
		}
	case "darwin":
		if _, ok := detectRuntimeLaunchdUserService(state, 0); ok {
			return ServiceManagerLaunchdUser, true
		}
	case "windows":
		if _, ok := detectRuntimeTaskSchedulerService(state); ok {
			return ServiceManagerTaskSchedulerLogon, true
		}
	}
	return "", false
}

func probeEnabledOrActiveServiceManagerForState(ctx context.Context, state InstallState) (ServiceManager, bool) {
	driver, ok := managedServiceDriverForGOOS(serviceRuntimeGOOS)
	if !ok {
		return "", false
	}
	probeState := InstallState{
		InstanceID:      state.InstanceID,
		BaseDir:         state.BaseDir,
		ServiceUnitPath: driver.ServiceUnitPath(state.BaseDir, state.InstanceID),
		ServiceManager:  driver.Manager,
	}
	configured, enabled, _, err := driver.AutostartProbe(ctx, probeState)
	if err != nil {
		return "", false
	}
	if configured && enabled {
		return driver.Manager, true
	}
	return ServiceManagerDetached, true
}

func detectRuntimeSystemdUserUnit(state InstallState, pid int) (string, bool) {
	if serviceRuntimeGOOS != "linux" || pid <= 0 {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	state.ServiceManager = ServiceManagerSystemdUser
	state.ServiceUnitPath = ""
	state = normalizedServiceState(state)
	current, err := systemdUserReadUnitState(ctx, state)
	if err != nil {
		return "", false
	}
	if strings.TrimSpace(current.MainPID) != strconv.Itoa(pid) {
		return "", false
	}
	unitPath := strings.TrimSpace(state.ServiceUnitPath)
	if unitPath == "" {
		unitPath = systemdUserUnitPathForInstance(state.BaseDir, state.InstanceID)
	}
	if unitPath == "" {
		return "", false
	}
	return unitPath, true
}

func detectRuntimeLaunchdUserService(state InstallState, pid int) (string, bool) {
	if serviceRuntimeGOOS != "darwin" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	probe := normalizedServiceState(InstallState{
		InstanceID:     state.InstanceID,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerLaunchdUser,
	})
	output, err := launchctlUserRunner(ctx, "print", launchdUserServiceTarget(probe))
	if err != nil {
		return "", false
	}
	if pid > 0 {
		if parsedPID, ok := parseLaunchdPrintPID(output); ok {
			if parsedPID != pid {
				return "", false
			}
		} else if !strings.Contains(strings.ToLower(output), "state = running") {
			return "", false
		}
	} else if !strings.Contains(strings.ToLower(output), "state = running") {
		return "", false
	}
	plistPath := strings.TrimSpace(probe.ServiceUnitPath)
	if plistPath == "" {
		plistPath = launchdUserPlistPathForInstance(probe.BaseDir, probe.InstanceID)
	}
	if plistPath == "" {
		return "", false
	}
	return plistPath, true
}

func parseLaunchdPrintPID(output string) (int, bool) {
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(strings.ToLower(line))
		if !strings.HasPrefix(trimmed, "pid =") {
			continue
		}
		_, rhs, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(rhs))
		if err == nil && n > 0 {
			return n, true
		}
	}
	return 0, false
}

func detectRuntimeTaskSchedulerService(state InstallState) (string, bool) {
	if serviceRuntimeGOOS != "windows" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	probe := normalizedServiceState(InstallState{
		InstanceID:     state.InstanceID,
		BaseDir:        state.BaseDir,
		ServiceManager: ServiceManagerTaskSchedulerLogon,
	})
	running, err := taskSchedulerLogonIsRunning(ctx, probe)
	if err != nil || !running {
		return "", false
	}
	xmlPath := strings.TrimSpace(probe.ServiceUnitPath)
	if xmlPath == "" {
		xmlPath = taskSchedulerXMLPathForInstance(probe.BaseDir, probe.InstanceID)
	}
	if xmlPath == "" {
		return "", false
	}
	return xmlPath, true
}
