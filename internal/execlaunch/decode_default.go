//go:build !windows

package execlaunch

// DecodeConsoleOutput returns raw as string on non-Windows platforms.
func DecodeConsoleOutput(raw []byte) string {
	return string(raw)
}
