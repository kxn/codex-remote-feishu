package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

type BinaryResolveSource string

const (
	BinarySourceEnvOverride    BinaryResolveSource = "env_override"
	BinarySourceConfigOverride BinaryResolveSource = "config_override"
	BinarySourceUserShellPATH  BinaryResolveSource = "user_shell_path"
	BinarySourceProcessPATH    BinaryResolveSource = "process_path"
	BinarySourceFallbackDir    BinaryResolveSource = "fallback_dir"
	BinarySourceVSCodeBundle   BinaryResolveSource = "vscode_bundle"
)

type ResolvedBackendBinary struct {
	Path       string              `json:"path"`
	RealPath   string              `json:"realPath,omitempty"`
	Source     BinaryResolveSource `json:"source"`
	Configured string              `json:"configured,omitempty"`
	EnvKey     string              `json:"envKey,omitempty"`
}

type backendBinaryResolveSpec struct {
	EnvKeys              []string
	ConfiguredBinary     string
	ConfigFieldLabel     string
	DefaultBinaryName    string
	SymbolicDefaultNames []string
	ExtraFallbackDirs    func(env []string) string
	FallbackResolver     func(env []string, configured string) (ResolvedBackendBinary, bool)
	NotFoundMessage      string
}

func resolveBackendBinary(env []string, spec backendBinaryResolveSpec) (string, error) {
	resolved, err := resolveBackendBinaryDetailed(env, spec)
	if err != nil {
		return "", err
	}
	return resolved.Path, nil
}

func resolveBackendBinaryDetailed(env []string, spec backendBinaryResolveSpec) (ResolvedBackendBinary, error) {
	env = ensureHomeEnv(append([]string{}, env...))
	for _, envName := range spec.EnvKeys {
		if configured, ok := envutil.Lookup(env, envName); ok && strings.TrimSpace(configured) != "" {
			resolved, err := resolveNamedBinaryCandidate(env, configured)
			if err != nil {
				return ResolvedBackendBinary{}, fmt.Errorf("resolve %s %q: %w", envName, strings.TrimSpace(configured), err)
			}
			return withRealExecutablePath(ResolvedBackendBinary{
				Path:       resolved,
				Source:     BinarySourceEnvOverride,
				Configured: strings.TrimSpace(configured),
				EnvKey:     envName,
			}), nil
		}
	}
	if configured := strings.TrimSpace(spec.ConfiguredBinary); configured != "" && !matchesSymbolicDefaultName(configured, spec.SymbolicDefaultNames) {
		resolved, err := resolveNamedBinaryCandidate(env, configured)
		if err != nil {
			return ResolvedBackendBinary{}, fmt.Errorf("resolve %s %q: %w", spec.ConfigFieldLabel, configured, err)
		}
		return withRealExecutablePath(ResolvedBackendBinary{
			Path:       resolved,
			Source:     BinarySourceConfigOverride,
			Configured: configured,
		}), nil
	}
	if resolved, err := resolveExecutableFromShellPATH(env, spec.DefaultBinaryName); err == nil && strings.TrimSpace(resolved) != "" {
		return withRealExecutablePath(ResolvedBackendBinary{
			Path:       resolved,
			Source:     BinarySourceUserShellPATH,
			Configured: strings.TrimSpace(spec.ConfiguredBinary),
		}), nil
	}
	if resolved, err := resolveExecutableFromEnvPATH(env, spec.DefaultBinaryName); err == nil && strings.TrimSpace(resolved) != "" {
		return withRealExecutablePath(ResolvedBackendBinary{
			Path:       resolved,
			Source:     BinarySourceProcessPATH,
			Configured: strings.TrimSpace(spec.ConfiguredBinary),
		}), nil
	}
	if spec.ExtraFallbackDirs != nil {
		if fallbackDirs := strings.TrimSpace(spec.ExtraFallbackDirs(env)); fallbackDirs != "" {
			if resolved, err := resolveExecutableFromPATHValue(spec.DefaultBinaryName, fallbackDirs, envutil.LookupOrEmpty(env, "PATHEXT")); err == nil && strings.TrimSpace(resolved) != "" {
				return withRealExecutablePath(ResolvedBackendBinary{
					Path:       resolved,
					Source:     BinarySourceFallbackDir,
					Configured: strings.TrimSpace(spec.ConfiguredBinary),
				}), nil
			}
		}
	}
	if spec.FallbackResolver != nil {
		if fallback, ok := spec.FallbackResolver(env, strings.TrimSpace(spec.ConfiguredBinary)); ok && strings.TrimSpace(fallback.Path) != "" {
			if fallback.Configured == "" {
				fallback.Configured = strings.TrimSpace(spec.ConfiguredBinary)
			}
			return withRealExecutablePath(fallback), nil
		}
	}
	return ResolvedBackendBinary{}, fmt.Errorf("%s", spec.NotFoundMessage)
}

func matchesSymbolicDefaultName(value string, symbolic []string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(value))
	if trimmed == "" {
		return false
	}
	for _, candidate := range symbolic {
		if strings.ToLower(strings.TrimSpace(candidate)) == trimmed {
			return true
		}
	}
	return false
}

func withRealExecutablePath(resolved ResolvedBackendBinary) ResolvedBackendBinary {
	resolved.Path = filepath.Clean(strings.TrimSpace(resolved.Path))
	if resolved.Path == "" {
		return resolved
	}
	realPath := resolved.Path
	if target, err := filepath.EvalSymlinks(resolved.Path); err == nil && strings.TrimSpace(target) != "" {
		realPath = filepath.Clean(target)
	}
	resolved.RealPath = realPath
	return resolved
}

// ResolveExecutableInEnv resolves an executable path or symbolic command name
// using the supplied environment's shell PATH (if available) and process PATH.
func ResolveExecutableInEnv(env []string, name string) (string, error) {
	if len(env) == 0 {
		env = os.Environ()
	}
	return resolveNamedBinaryCandidate(ensureHomeEnv(append([]string{}, env...)), name)
}

func resolveNamedBinaryCandidate(env []string, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("empty executable")
	}
	if looksLikeExecutablePath(value) {
		return resolveExplicitExecutablePath(value)
	}
	if resolved, err := resolveExecutableFromShellPATH(env, value); err == nil && strings.TrimSpace(resolved) != "" {
		return resolved, nil
	}
	return resolveExecutableFromEnvPATH(env, value)
}

func resolveExecutableFromShellPATH(env []string, name string) (string, error) {
	pathValue, err := lookupUserShellEnvValue(env, "PATH")
	if err != nil {
		return "", err
	}
	return resolveExecutableFromPATHValue(name, pathValue, envutil.LookupOrEmpty(env, "PATHEXT"))
}

func resolveExecutableFromEnvPATH(env []string, name string) (string, error) {
	return resolveExecutableFromPATHValue(name, envutil.LookupOrEmpty(env, "PATH"), envutil.LookupOrEmpty(env, "PATHEXT"))
}

func resolveExecutableFromPATHValue(name, pathValue, pathExt string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("empty executable")
	}
	if looksLikeExecutablePath(name) {
		return resolveExplicitExecutablePath(name)
	}
	for _, dir := range splitPathEntries(pathValue) {
		for _, candidate := range executableCandidatesInDir(dir, name, pathExt) {
			if resolved, ok := usableExecutablePath(candidate); ok {
				return resolved, nil
			}
		}
	}
	return "", exec.ErrNotFound
}

func splitPathEntries(pathValue string) []string {
	parts := strings.Split(pathValue, string(os.PathListSeparator))
	values := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			part = "."
		}
		values = append(values, part)
	}
	return values
}

func executableCandidatesInDir(dir, name, pathExt string) []string {
	if runtime.GOOS != "windows" {
		return []string{filepath.Join(dir, name)}
	}
	extensions := windowsExecutableExtensions(pathExt)
	if hasKnownWindowsExecutableExtension(name, extensions) {
		return []string{filepath.Join(dir, name)}
	}
	values := make([]string, 0, len(extensions))
	for _, ext := range extensions {
		values = append(values, filepath.Join(dir, name+ext))
	}
	return values
}

func windowsExecutableExtensions(pathExt string) []string {
	if strings.TrimSpace(pathExt) == "" {
		pathExt = ".COM;.EXE;.BAT;.CMD"
	}
	rawParts := strings.Split(pathExt, ";")
	values := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.HasPrefix(part, ".") {
			part = "." + part
		}
		values = append(values, strings.ToLower(part))
	}
	if len(values) == 0 {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	return values
}

func hasKnownWindowsExecutableExtension(name string, extensions []string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, ext := range extensions {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func looksLikeExecutablePath(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	return filepath.IsAbs(value) ||
		filepath.VolumeName(value) != "" ||
		strings.ContainsRune(value, filepath.Separator) ||
		(filepath.Separator != '/' && strings.ContainsRune(value, '/')) ||
		(filepath.Separator != '\\' && strings.ContainsRune(value, '\\'))
}

func resolveExplicitExecutablePath(path string) (string, error) {
	resolved, ok := usableExecutablePath(path)
	if !ok {
		return "", exec.ErrNotFound
	}
	return resolved, nil
}

func usableExecutablePath(path string) (string, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", false
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return "", false
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.Clean(path), true
}
