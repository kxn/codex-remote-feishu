//go:build windows

package execlaunch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ResolveWindowsCmdShimTarget inspects a Windows .cmd/.bat shim and resolves
// its direct underlying executable and prefix arguments (along with any static
// env overrides) without invoking cmd.exe.
func ResolveWindowsCmdShimTarget(cmdPath string, env []string) (WindowsCmdShimResolved, bool) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(cmdPath)))
	if ext != ".cmd" && ext != ".bat" {
		return WindowsCmdShimResolved{}, false
	}
	f, err := os.Open(cmdPath)
	if err != nil {
		return WindowsCmdShimResolved{}, false
	}
	defer f.Close()
	buf := make([]byte, 64*1024+1)
	n, readErr := f.Read(buf)
	if n == 0 || (readErr != nil && n > 64*1024) || n > 64*1024 {
		return WindowsCmdShimResolved{}, false
	}
	parsed, ok := ParseWindowsCmdShim(cmdPath, buf[:n])
	if !ok || len(parsed.InterpreterTokens) == 0 {
		return WindowsCmdShimResolved{}, false
	}

	exePath := resolveShimExecutable(parsed.InterpreterTokens[0], parsed.FallbackInterpreter, cmdPath, env)
	if exePath == "" {
		return WindowsCmdShimResolved{}, false
	}
	// Never unwrap into another batch script.
	exeExt := strings.ToLower(filepath.Ext(exePath))
	if exeExt == ".cmd" || exeExt == ".bat" {
		return WindowsCmdShimResolved{}, false
	}

	if parsed.ScriptPath != "" {
		if info, err := os.Stat(parsed.ScriptPath); err != nil || !info.Mode().IsRegular() {
			return WindowsCmdShimResolved{}, false
		}
	}

	return WindowsCmdShimResolved{
		Executable:   exePath,
		PrefixArgs:   append([]string(nil), parsed.FixedArgs...),
		ScriptPath:   parsed.ScriptPath,
		EnvOverrides: parsed.EnvOverrides,
	}, true
}

func applyWindowsCmdShimOrEscape(cmd *exec.Cmd, env []string) {
	if cmd == nil || cmd.Err != nil {
		return
	}
	targetPath := strings.TrimSpace(cmd.Path)
	ext := strings.ToLower(filepath.Ext(targetPath))
	if ext != ".cmd" && ext != ".bat" {
		return
	}
	if resolved, ok := ResolveWindowsCmdShimTarget(targetPath, env); ok {
		origArgs := cmd.Args
		var userArgs []string
		if len(origArgs) > 1 {
			userArgs = origArgs[1:]
		}
		cmd.Path = resolved.Executable
		newArgs := make([]string, 0, 1+len(resolved.PrefixArgs)+len(userArgs))
		newArgs = append(newArgs, resolved.Executable)
		newArgs = append(newArgs, resolved.PrefixArgs...)
		newArgs = append(newArgs, userArgs...)
		cmd.Args = newArgs
		if len(resolved.EnvOverrides) > 0 {
			cmd.Env = applyCmdEnvOverrides(cmd.Env, resolved.EnvOverrides)
		}
		return
	}
	applyWindowsCmdExeFallback(cmd)
}

func resolveShimExecutable(primary, fallback, cmdPath string, env []string) string {
	candidates := make([]string, 0, 4)
	if strings.TrimSpace(primary) != "" {
		candidates = append(candidates, primary)
	}
	if fallback != "" && !strings.EqualFold(fallback, primary) {
		candidates = append(candidates, fallback)
	}
	for _, cand := range candidates {
		if filepath.IsAbs(cand) {
			if isRegularWindowsBinary(cand) {
				return filepath.Clean(cand)
			}
			continue
		}
		// Prefer node.exe alongside the shim first, then search caller env PATH,
		// then process PATH / standard Node.js install locations.
		cmdDir := filepath.Dir(cmdPath)
		localCand := cand
		if !strings.HasSuffix(strings.ToLower(localCand), ".exe") {
			localCand += ".exe"
		}
		if sibling := filepath.Join(cmdDir, localCand); isRegularWindowsBinary(sibling) {
			return sibling
		}
		if found := lookupExecutableInWindowsEnv(cand, env); found != "" {
			return found
		}
		if found, err := exec.LookPath(cand); err == nil && isRegularWindowsBinary(found) {
			return found
		}
		if strings.EqualFold(cand, "node") || strings.EqualFold(cand, "node.exe") {
			for _, dir := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramW6432")} {
				if strings.TrimSpace(dir) == "" {
					continue
				}
				stdNode := filepath.Join(dir, "nodejs", "node.exe")
				if isRegularWindowsBinary(stdNode) {
					return stdNode
				}
			}
		}
	}
	return ""
}

func isRegularWindowsBinary(path string) bool {
	info, err := os.Stat(strings.TrimSpace(path))
	return err == nil && info.Mode().IsRegular()
}

func lookupExecutableInWindowsEnv(name string, env []string) string {
	pathVal := lookupFoldEnv(env, "PATH")
	if strings.TrimSpace(pathVal) == "" {
		return ""
	}
	hasExt := filepath.Ext(name) != ""
	for _, entry := range filepath.SplitList(pathVal) {
		dir := strings.Trim(strings.TrimSpace(entry), `"`)
		if dir == "" {
			continue
		}
		if hasExt {
			cand := filepath.Join(dir, name)
			if isRegularWindowsBinary(cand) {
				return cand
			}
			continue
		}
		for _, ext := range []string{".exe", ".com"} {
			cand := filepath.Join(dir, name+ext)
			if isRegularWindowsBinary(cand) {
				return cand
			}
		}
	}
	return ""
}

func lookupFoldEnv(env []string, key string) string {
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		if strings.EqualFold(kv[:eq], key) {
			return kv[eq+1:]
		}
	}
	return ""
}

func applyCmdEnvOverrides(base []string, overrides map[string]string) []string {
	if len(base) == 0 {
		base = os.Environ()
	} else {
		base = append([]string(nil), base...)
	}
	for k, v := range overrides {
		replaced := false
		for i, kv := range base {
			if eq := strings.IndexByte(kv, '='); eq > 0 && strings.EqualFold(kv[:eq], k) {
				base[i] = k + "=" + v
				replaced = true
				break
			}
		}
		if !replaced {
			base = append(base, k+"="+v)
		}
	}
	return base
}
