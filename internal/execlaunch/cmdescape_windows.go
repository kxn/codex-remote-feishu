//go:build windows

package execlaunch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func applyWindowsCmdExeFallback(cmd *exec.Cmd) {
	if cmd == nil || cmd.Err != nil {
		return
	}
	args := cmd.Args
	if len(args) == 0 {
		args = []string{cmd.Path}
	}
	if err := validateWindowsBatchFallbackArgs(cmd.Dir, args[1:]); err != nil {
		cmd.Err = err
		return
	}
	comSpec := resolveWindowsComSpec()
	cmdLine, err := buildWindowsCmdExeCommandLine(comSpec, args)
	if err != nil {
		cmd.Err = err
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.Path = comSpec
	cmd.SysProcAttr.CmdLine = cmdLine
}

func resolveWindowsComSpec() string {
	if v := strings.TrimSpace(os.Getenv("ComSpec")); v != "" {
		if info, err := os.Stat(v); err == nil && info.Mode().IsRegular() {
			return v
		}
	}
	if root := strings.TrimSpace(os.Getenv("SystemRoot")); root != "" {
		candidate := filepath.Join(root, "System32", "cmd.exe")
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate
		}
	}
	return `C:\Windows\System32\cmd.exe`
}
