//go:build windows

package execlaunch

import "os/exec"

// PrepareHeadlessProcessTree returns a process-tree cleanup closure backed by
// Windows tree termination so canceled/completed headless runs leave no orphans.
func PrepareHeadlessProcessTree(cmd *exec.Cmd) func() {
	if cmd == nil {
		return func() {}
	}
	return func() {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			_ = killWindowsProcessTree(cmd)
		}
	}
}
