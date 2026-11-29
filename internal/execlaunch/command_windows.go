//go:build windows

package execlaunch

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func preparePlatform(cmd *exec.Cmd) {
	preparePlatformWithEnv(cmd, nil)
}

func preparePlatformWithEnv(cmd *exec.Cmd, env []string) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW

	if cmd.Cancel != nil {
		cmd.Cancel = func() error {
			return killWindowsProcessTree(cmd)
		}
	}

	effectiveEnv := cmd.Env
	if len(effectiveEnv) == 0 {
		effectiveEnv = env
	}
	applyWindowsCmdShimOrEscape(cmd, effectiveEnv)
}
