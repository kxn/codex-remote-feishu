package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

var ErrSelfExecutableLoop = errors.New("resolved executable points to current binary")

type BinaryResolveSource string

const (
	BinarySourceEnvOverride    BinaryResolveSource = "env_override"
	BinarySourceConfigOverride BinaryResolveSource = "config_override"
	BinarySourceUserShellPATH  BinaryResolveSource = "user_shell_path"
	BinarySourceProcessPATH    BinaryResolveSource = "process_path"
	BinarySourceFallbackDir    BinaryResolveSource = "fallback_dir"
	BinarySourceManagedDaemon  BinaryResolveSource = "managed_daemon"
	BinarySourceVSCodeBundle   BinaryResolveSource = "vscode_bundle"
)

type ResolvedBackendBinary struct {
	Path                string              `json:"path"`
	RealPath            string              `json:"realPath,omitempty"`
	Source              BinaryResolveSource `json:"source"`
	Configured          string              `json:"configured,omitempty"`
	EnvKey              string              `json:"envKey,omitempty"`
	StaleConfiguredPath string              `json:"staleConfiguredPath,omitempty"`
	FallbackWarning     string              `json:"fallbackWarning,omitempty"`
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

func resolveBackendBinaryWithStaleFallback(env []string, spec backendBinaryResolveSpec) (ResolvedBackendBinary, error) {
	resolved, err := resolveBackendBinaryDetailed(env, spec)
	if err == nil {
		return resolved, nil
	}
	for _, envName := range spec.EnvKeys {
		if configured, ok := lookupPlatformEnv(env, envName); ok && strings.TrimSpace(configured) != "" {
			return ResolvedBackendBinary{}, err
		}
	}
	configured := strings.TrimSpace(spec.ConfiguredBinary)
	if configured == "" || matchesSymbolicDefaultName(configured, spec.SymbolicDefaultNames) || !looksLikeExecutablePath(configured) {
		return ResolvedBackendBinary{}, err
	}
	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, exec.ErrNotFound) {
		return ResolvedBackendBinary{}, err
	}
	fallbackSpec := spec
	fallbackSpec.ConfiguredBinary = ""
	fallbackResolved, fallbackErr := resolveBackendBinaryDetailed(env, fallbackSpec)
	if fallbackErr != nil {
		return ResolvedBackendBinary{}, err
	}
	fallbackResolved.Configured = configured
	fallbackResolved.StaleConfiguredPath = configured
	fallbackResolved.FallbackWarning = fmt.Sprintf(
		"Configured %s (%s) does not exist; using %s (%s) instead.",
		spec.ConfigFieldLabel,
		configured,
		fallbackResolved.Path,
		fallbackResolved.Source,
	)
	return fallbackResolved, nil
}

func resolveBackendBinaryDetailed(env []string, spec backendBinaryResolveSpec) (ResolvedBackendBinary, error) {
	env = ensureHomeEnv(append([]string{}, env...))
	for _, envName := range spec.EnvKeys {
		if configured, ok := lookupPlatformEnv(env, envName); ok && strings.TrimSpace(configured) != "" {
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
			if resolved, err := resolveExecutableFromPATHValue(spec.DefaultBinaryName, fallbackDirs, lookupPlatformEnvOrEmpty(env, "PATHEXT")); err == nil && strings.TrimSpace(resolved) != "" {
				return withRealExecutablePath(ResolvedBackendBinary{
					Path:       resolved,
					Source:     BinarySourceFallbackDir,
					Configured: strings.TrimSpace(spec.ConfiguredBinary),
				}), nil
			}
		}
	}
	if spec.FallbackResolver != nil {
		if fallback, ok := spec.FallbackResolver(env, strings.TrimSpace(spec.ConfiguredBinary)); ok && strings.TrimSpace(fallback.Path) != "" && !isCurrentExecutablePath(fallback.Path) {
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
	value = stripPathEntryQuotes(value)
	if value == "" {
		return "", fmt.Errorf("empty executable")
	}
	pathExt := lookupPlatformEnvOrEmpty(env, "PATHEXT")
	if looksLikeExecutablePath(value) {
		return resolveExplicitExecutablePathWithEnv(value, pathExt)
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
	return resolveExecutableFromPATHValue(name, pathValue, lookupPlatformEnvOrEmpty(env, "PATHEXT"))
}

func resolveExecutableFromEnvPATH(env []string, name string) (string, error) {
	return resolveExecutableFromPATHValue(name, lookupPlatformEnvOrEmpty(env, "PATH"), lookupPlatformEnvOrEmpty(env, "PATHEXT"))
}

func resolveExecutableFromPATHValue(name, pathValue, pathExt string) (string, error) {
	name = stripPathEntryQuotes(name)
	if name == "" {
		return "", fmt.Errorf("empty executable")
	}
	if looksLikeExecutablePath(name) {
		return resolveExplicitExecutablePathWithEnv(name, pathExt)
	}
	for _, dir := range splitPathEntries(pathValue) {
		for _, candidate := range executableCandidatesInDir(dir, name, pathExt) {
			if resolved, ok := usableExecutablePath(candidate); ok {
				if isCurrentExecutablePath(resolved) {
					continue
				}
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
		part = stripPathEntryQuotes(part)
		if part == "" || part == "." || !filepath.IsAbs(part) {
			continue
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
	seen := make(map[string]struct{}, 4)
	for _, part := range rawParts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.HasPrefix(part, ".") {
			part = "." + part
		}
		lower := strings.ToLower(part)
		switch lower {
		case ".com", ".exe", ".bat", ".cmd":
			if _, ok := seen[lower]; !ok {
				seen[lower] = struct{}{}
				values = append(values, lower)
			}
		}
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
	return resolveExplicitExecutablePathWithEnv(path, os.Getenv("PATHEXT"))
}

func resolveExplicitExecutablePathWithEnv(path, pathExt string) (string, error) {
	trimmed := stripPathEntryQuotes(path)
	if trimmed == "" {
		return "", fmt.Errorf("empty executable: %w", exec.ErrNotFound)
	}
	candidates := []string{trimmed}
	if runtime.GOOS == "windows" && filepath.Ext(trimmed) == "" {
		exts := windowsExecutableExtensions(pathExt)
		candidates = make([]string, 0, len(exts)+1)
		for _, ext := range exts {
			candidates = append(candidates, trimmed+ext)
		}
		candidates = append(candidates, trimmed)
	}
	var firstErr error
	for _, candidate := range candidates {
		resolved, err := statUsableExecutablePath(candidate)
		if err == nil {
			if isCurrentExecutablePath(resolved) {
				return "", ErrSelfExecutableLoop
			}
			return resolved, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = exec.ErrNotFound
	}
	return "", firstErr
}

func usableExecutablePath(path string) (string, bool) {
	resolved, err := statUsableExecutablePath(path)
	if err != nil {
		return "", false
	}
	return resolved, true
}

func statUsableExecutablePath(path string) (string, error) {
	path = stripPathEntryQuotes(path)
	if path == "" {
		return "", fmt.Errorf("empty executable: %w", exec.ErrNotFound)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a directory", path)
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("%s is not executable", path)
	}
	if runtime.GOOS == "windows" {
		if isELFBinaryFile(path) {
			return "", fmt.Errorf("%s is a Linux ELF binary: %w", path, exec.ErrNotFound)
		}
		if filepath.Ext(path) == "" && isPOSIXShebangFile(path) {
			return "", fmt.Errorf("%s is a POSIX script without Windows extension: %w", path, exec.ErrNotFound)
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.Clean(path), nil
}

func isPOSIXShebangFile(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	var buf [2]byte
	n, err := io.ReadFull(file, buf[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return false
	}
	return n >= 2 && bytes.Equal(buf[:2], []byte("#!"))
}

func isELFBinaryFile(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	var buf [4]byte
	n, err := io.ReadFull(file, buf[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return false
	}
	return n >= 4 && bytes.Equal(buf[:4], []byte("\x7fELF"))
}
