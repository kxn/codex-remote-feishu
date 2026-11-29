package codexupgrade

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func npmInvocationWithEnv(env []string, name string, args []string) (string, []string, []string, error) {
	hasExplicitEnv := len(env) > 0
	baseEnv := env
	if !hasExplicitEnv {
		baseEnv = os.Environ()
	}
	var resolved string
	if res, err := config.ResolveExecutableInEnv(baseEnv, name); err == nil {
		resolved = res
	} else if !hasExplicitEnv {
		if res, lookErr := exec.LookPath(name); lookErr == nil {
			resolved = res
		} else if runtime.GOOS == "windows" {
			return "", nil, nil, lookErr
		}
	} else if runtime.GOOS == "windows" {
		return "", nil, nil, err
	}

	if resolved == "" {
		resolved = name
	}
	execEnv := append([]string{}, baseEnv...)
	if dir := filepath.Dir(resolved); dir != "" && dir != "." && filepath.IsAbs(dir) {
		execEnv = prependPATHDir(execEnv, dir)
	}
	if runtime.GOOS != "windows" {
		return resolved, args, execEnv, nil
	}
	execPath, execArgs, err := windowsNPMInvocation(resolved, args)
	if err != nil {
		return "", nil, nil, err
	}
	if nodeDir := filepath.Dir(execPath); nodeDir != "" && nodeDir != "." && filepath.IsAbs(nodeDir) {
		execEnv = prependPATHDir(execEnv, nodeDir)
	}
	return execPath, execArgs, execEnv, nil
}

func prependPATHDir(env []string, dir string) []string {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" {
		return env
	}
	var cur string
	if runtime.GOOS == "windows" {
		cur = envutil.LookupFoldOrEmpty(env, "PATH")
	} else {
		cur = envutil.LookupOrEmpty(env, "PATH")
	}
	next := dir
	if strings.TrimSpace(cur) != "" {
		next = dir + string(os.PathListSeparator) + cur
	}
	if runtime.GOOS == "windows" {
		return envutil.UpsertFold(env, "PATH", next)
	}
	return envutil.Upsert(env, "PATH", next)
}

// npm's .cmd is a launcher, never interpreted as a shell command. Use the
// corresponding installed node/npm-cli.js pair for both inspection and install.
func windowsNPMInvocation(resolved string, args []string) (string, []string, error) {
	if !strings.EqualFold(filepath.Ext(resolved), ".cmd") {
		return resolved, args, nil
	}
	if !strings.EqualFold(filepath.Base(resolved), "npm.cmd") {
		return "", nil, fmt.Errorf("only the npm launcher is supported for tracked maintenance")
	}
	directory := filepath.Dir(resolved)
	script := filepath.Join(directory, "node_modules", "npm", "bin", "npm-cli.js")
	node := filepath.Join(directory, "node.exe")
	for _, path := range []string{script, node} {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return "", nil, fmt.Errorf("native npm installation is missing node/npm-cli.js")
		}
	}
	return node, append([]string{script}, args...), nil
}
