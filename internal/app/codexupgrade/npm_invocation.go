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
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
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
	execPath, execArgs, err := windowsNPMInvocationWithEnv(resolved, args, execEnv)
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
	return windowsNPMInvocationWithEnv(resolved, args, nil)
}

func windowsNPMInvocationWithEnv(resolved string, args, env []string) (string, []string, error) {
	if !strings.EqualFold(filepath.Ext(resolved), ".cmd") {
		return resolved, args, nil
	}
	base := filepath.Base(resolved)
	if !strings.EqualFold(base, "npm.cmd") {
		return "", nil, fmt.Errorf("only the npm launcher is supported for tracked maintenance")
	}
	directory := filepath.Dir(resolved)
	script := filepath.Join(directory, "node_modules", "npm", "bin", "npm-cli.js")
	siblingNode := filepath.Join(directory, "node.exe")
	if isRegularFile(script) && isRegularFile(siblingNode) {
		return siblingNode, append([]string{script}, args...), nil
	}
	if unwrapped, ok := execlaunch.ResolveWindowsCmdShimTarget(resolved, env); ok && unwrapped.Executable != "" {
		return unwrapped.Executable, append(append([]string(nil), unwrapped.PrefixArgs...), args...), nil
	}
	if isRegularFile(script) {
		if nodePath := findNodeExecutableInEnv(env); nodePath != "" {
			return nodePath, append([]string{script}, args...), nil
		}
	}
	return "", nil, fmt.Errorf("native npm installation is missing node/npm-cli.js")
}

func isRegularFile(path string) bool {
	info, err := os.Stat(strings.TrimSpace(path))
	return err == nil && info.Mode().IsRegular()
}

func findNodeExecutableInEnv(env []string) string {
	for _, candidateName := range []string{"node.exe", "node"} {
		if resolved, err := config.ResolveExecutableInEnv(env, candidateName); err == nil && isRegularFile(resolved) {
			return resolved
		}
	}
	if pathVal := envutil.LookupFoldOrEmpty(env, "PATH"); strings.TrimSpace(pathVal) != "" {
		for _, entry := range filepath.SplitList(pathVal) {
			dir := strings.Trim(strings.TrimSpace(entry), `"`)
			if dir == "" {
				continue
			}
			cand := filepath.Join(dir, "node.exe")
			if isRegularFile(cand) {
				return cand
			}
		}
	}
	if resolved, err := exec.LookPath("node.exe"); err == nil && isRegularFile(resolved) {
		return resolved
	}
	return ""
}
