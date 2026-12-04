//go:build !windows

package execlaunch

import (
	"os/exec"
	"syscall"
)

// PrepareHeadlessProcessTree isolates cmd into its own Unix process group and
// returns a cleanup closure that kills any surviving process-group descendants
// after exit or cancellation.
func PrepareHeadlessProcessTree(cmd *exec.Cmd) func() {
	if cmd == nil {
		return func() {}
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true

	prevCancel := cmd.Cancel
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		if prevCancel != nil {
			return prevCancel()
		}
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}

	return func() {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
}
