package daemon

import (
	headlessruntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func controlToHeadlessLaunch(cfg HeadlessRuntimeConfig, env []string, workDir, instanceID string) relayruntime.HeadlessLaunchOptions {
	return relayruntime.HeadlessLaunchOptions{
		BinaryPath: cfg.BinaryPath,
		ConfigPath: cfg.ConfigPath,
		Env:        env,
		Paths:      cfg.Paths,
		WorkDir:    workDir,
		InstanceID: instanceID,
		LaunchMode: relayruntime.HeadlessLaunchModeAppServer,
		Args:       cfg.LaunchArgs,
	}
}

func (a *App) noteManagedHeadlessDisconnectedLocked(instanceID string) {
	if managed := a.managedHeadlessRuntime.Processes[instanceID]; managed != nil {
		if managed.Status == headlessruntime.StatusStopping {
			managed.DisconnectedWhileStopping = true
		} else {
			managed.Status = headlessruntime.StatusOffline
		}
		managed.RefreshInFlight = false
		managed.RefreshCommandID = ""
	}
}
