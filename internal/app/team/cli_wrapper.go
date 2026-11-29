package team

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// EnsureTeamctlWrapper generates an executable `teamctl` wrapper inside
// `<stateDir>/team-bin` that invokes `<binaryPath> teamctl "$@"` so child agent
// shells can run `teamctl ...` directly regardless of host PATH.
func EnsureTeamctlWrapper(stateDir, binaryPath string) (string, error) {
	binaryPath = strings.TrimSpace(binaryPath)
	if binaryPath == "" {
		return "", nil
	}
	base := strings.TrimSpace(stateDir)
	if base == "" {
		base = os.TempDir()
	}
	binDir := filepath.Join(filepath.Clean(base), "team-bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", fmt.Errorf("create teamctl wrapper dir: %w", err)
	}

	if runtime.GOOS == "windows" {
		if err := ensureWindowsTeamctlBinary(binDir, binaryPath); err != nil {
			return "", err
		}
		return binDir, nil
	}

	target := filepath.Join(binDir, "teamctl")
	escaped := strings.ReplaceAll(binaryPath, `'`, `'"'"'`)
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' teamctl \"$@\"\n", escaped)
	if existing, err := os.ReadFile(target); err == nil && string(existing) == script {
		return binDir, nil
	}
	if err := os.WriteFile(target, []byte(script), 0o755); err != nil {
		return "", fmt.Errorf("write teamctl wrapper: %w", err)
	}
	_ = os.Chmod(target, 0o755)
	return binDir, nil
}

// ensureWindowsTeamctlBinary materializes a native multicall `teamctl.exe`
// via NTFS hardlink (falling back to atomic copy across volumes) and removes
// any retired `teamctl.cmd` shim so Windows child shells never go through cmd.exe.
func ensureWindowsTeamctlBinary(binDir, binaryPath string) error {
	_ = os.Remove(filepath.Join(binDir, "teamctl.cmd"))
	srcInfo, err := os.Stat(binaryPath)
	if err != nil {
		return fmt.Errorf("stat teamctl source binary %q: %w", binaryPath, err)
	}
	target := filepath.Join(binDir, "teamctl.exe")
	if dstInfo, err := os.Stat(target); err == nil {
		if os.SameFile(srcInfo, dstInfo) {
			return nil
		}
		if dstInfo.Size() == srcInfo.Size() && dstInfo.ModTime().Equal(srcInfo.ModTime()) {
			return nil
		}
	}
	_ = os.Remove(target)
	if err := os.Link(binaryPath, target); err == nil {
		return nil
	}
	src, err := os.Open(binaryPath)
	if err != nil {
		return fmt.Errorf("open teamctl source binary %q: %w", binaryPath, err)
	}
	defer src.Close()
	tmpFile, err := os.CreateTemp(binDir, "teamctl-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp windows teamctl binary: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := io.Copy(tmpFile, src); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("copy windows teamctl binary: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close windows teamctl binary: %w", err)
	}
	_ = os.Chmod(tmpPath, 0o755)
	_ = os.Chtimes(tmpPath, srcInfo.ModTime(), srcInfo.ModTime())
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("install windows teamctl binary: %w", err)
	}
	return nil
}

// PrependPathEnv returns a cloned env slice with binDir placed ahead of existing PATH entries.
func PrependPathEnv(env []string, binDir string) []string {
	binDir = strings.TrimSpace(binDir)
	if binDir == "" {
		return append([]string{}, env...)
	}
	sep := string(os.PathListSeparator)
	out := make([]string, 0, len(env)+1)
	found := false
	for _, entry := range env {
		key, val, ok := splitEnvPair(entry)
		if !ok || !strings.EqualFold(key, "PATH") {
			out = append(out, entry)
			continue
		}
		if !found {
			nextVal := binDir
			if strings.TrimSpace(val) != "" {
				nextVal = binDir + sep + val
			}
			out = append(out, key+"="+nextVal)
			found = true
		}
	}
	if !found {
		out = append(out, "PATH="+binDir)
	}
	return out
}

func splitEnvPair(entry string) (key, val string, ok bool) {
	idx := strings.IndexByte(entry, '=')
	if idx <= 0 {
		return "", "", false
	}
	return entry[:idx], entry[idx+1:], true
}
