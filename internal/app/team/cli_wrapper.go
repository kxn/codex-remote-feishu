package team

import (
	"fmt"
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
		target := filepath.Join(binDir, "teamctl.cmd")
		escaped := strings.ReplaceAll(binaryPath, `"`, `""`)
		script := fmt.Sprintf("@echo off\r\n\"%s\" teamctl %%*\r\n", escaped)
		if existing, err := os.ReadFile(target); err == nil && string(existing) == script {
			return binDir, nil
		}
		if err := os.WriteFile(target, []byte(script), 0o755); err != nil {
			return "", fmt.Errorf("write windows teamctl wrapper: %w", err)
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
