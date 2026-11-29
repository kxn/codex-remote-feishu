//go:build !linux && !darwin && !windows

package relayruntime

import (
	"fmt"
	"runtime"
)

func listCurrentUserProcesses() ([]HostProcess, error) {
	return nil, fmt.Errorf("process inventory is unsupported on %s", runtime.GOOS)
}
