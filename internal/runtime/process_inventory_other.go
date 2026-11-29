//go:build !linux && !darwin && !windows

package relayruntime

import (
	"fmt"
	"runtime"
)

func listCurrentUserProcesses() ([]HostProcess, error) {
	return nil, fmt.Errorf("process inventory is unsupported on %s", runtime.GOOS)
}

func isZombieProcess(pid int) bool {
	return false
}
