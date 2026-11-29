//go:build windows

package backendupgrade

import (
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func prepareUpgradeProcess(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW
	cmd.WaitDelay = 2 * time.Second
}
