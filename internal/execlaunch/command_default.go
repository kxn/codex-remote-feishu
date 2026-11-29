//go:build !windows

package execlaunch

import "os/exec"

func preparePlatform(_ *exec.Cmd) {}

func preparePlatformWithEnv(_ *exec.Cmd, _ []string) {}

// ResolveWindowsCmdShimTarget is a no-op outside Windows and always returns ok=false.
func ResolveWindowsCmdShimTarget(_ string, _ []string) (WindowsCmdShimResolved, bool) {
	return WindowsCmdShimResolved{}, false
}
