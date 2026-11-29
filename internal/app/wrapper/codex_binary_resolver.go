package wrapper

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/adapter/editor"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func resolveNormalCodexBinary(configPath, configured string) (string, error) {
	resolved, err := resolveNormalCodexBinaryWithOptions(configPath, configured, os.Environ(), true)
	if err != nil {
		return "", err
	}
	return resolved.Path, nil
}

// ResolveNormalCodexBinaryPreview returns the same effective binary selection
// that the wrapper would use at runtime, but without rewriting config.
func ResolveNormalCodexBinaryPreview(configured string) (string, error) {
	resolved, err := resolveNormalCodexBinaryWithOptions("", configured, os.Environ(), false)
	if err != nil {
		return "", err
	}
	return resolved.Path, nil
}

// ResolveNormalCodexBinaryPreviewWithEnv resolves the effective Codex binary and
// its source metadata against the supplied environment without rewriting config.
func ResolveNormalCodexBinaryPreviewWithEnv(env []string, configured string) (config.ResolvedBackendBinary, error) {
	return resolveNormalCodexBinaryWithOptions("", configured, env, false)
}

// ResolveNormalCodexBinaryDetailedWithEnv resolves Codex using config + fresh env,
// optionally self-healing legacy VS Code bundle paths back to symbolic "codex".
func ResolveNormalCodexBinaryDetailedWithEnv(configPath, configured string, env []string, persist bool) (config.ResolvedBackendBinary, error) {
	return resolveNormalCodexBinaryWithOptions(configPath, configured, env, persist)
}

// LooksLikeVSCodeBundleCodexPath reports whether the given path points into a
// VS Code bundled Codex installation.
func LooksLikeVSCodeBundleCodexPath(path string) bool {
	return looksLikeVSCodeBundleCodexPath(path)
}

// LooksLikeLegacyManagedCodexPath reports whether the given path points into a
// legacy relay-managed Codex runtime directory (codex-remote/codex-runtime).
func LooksLikeLegacyManagedCodexPath(path string) bool {
	return looksLikeLegacyManagedCodexPath(path)
}

func resolveNormalCodexBinaryWithOptions(configPath, configured string, env []string, persist bool) (config.ResolvedBackendBinary, error) {
	configured = strings.TrimSpace(configured)
	if len(env) == 0 {
		env = os.Environ()
	}
	envOverride := envutil.LookupOrEmpty(env, config.CodexRealBinaryEnv)
	if runtime.GOOS == "windows" {
		envOverride = envutil.LookupFoldOrEmpty(env, config.CodexRealBinaryEnv)
	}
	if strings.TrimSpace(envOverride) != "" {
		return config.ResolveCodexBinaryDetailed(env, configured, nil)
	}
	if configured == "" {
		configured = "codex"
	}

	fallback := func(_ []string, target string) (config.ResolvedBackendBinary, bool) {
		seed := target
		if seed == "" || !looksLikeVSCodeBundleCodexPath(seed) {
			seed = configured
		}
		bundle := firstUsableVSCodeBundleCodex(seed)
		if bundle == "" {
			return config.ResolvedBackendBinary{}, false
		}
		return config.ResolvedBackendBinary{
			Path:   bundle,
			Source: config.BinarySourceVSCodeBundle,
		}, true
	}

	if looksLikeVSCodeBundleCodexPath(configured) || looksLikeLegacyManagedCodexPath(configured) {
		legacyManaged := looksLikeLegacyManagedCodexPath(configured)
		resolved, err := config.ResolveCodexBinaryDetailed(env, "codex", fallback)
		if err != nil {
			if legacyManaged {
				return config.ResolvedBackendBinary{}, fmt.Errorf("shared normal codex binary points to legacy managed runtime path %q and no PATH codex or usable vscode bundle codex is available", configured)
			}
			return config.ResolvedBackendBinary{}, fmt.Errorf("shared normal codex binary points to vscode bundle path %q and no PATH codex or usable vscode bundle codex is available", configured)
		}
		if persist {
			persistNormalCodexBinary(configPath, "codex")
		}
		resolved.StaleConfiguredPath = configured
		kindLabel := "vscode bundle path"
		if legacyManaged {
			kindLabel = "legacy managed runtime path"
		}
		if resolved.Source == config.BinarySourceVSCodeBundle {
			resolved.FallbackWarning = fmt.Sprintf("configured normal codex binary %q points to a %s; PATH codex is unavailable, temporarily using vscode bundle codex %q", configured, kindLabel, resolved.Path)
			log.Printf("wrapper: shared normal codex binary points to %s %q; PATH codex unavailable, temporarily using vscode bundle codex %q", kindLabel, configured, resolved.Path)
		} else {
			log.Printf("wrapper: shared normal codex binary self-healed from %s %q to %s (%s)", kindLabel, configured, resolved.Path, resolved.Source)
		}
		return resolved, nil
	}

	resolved, err := config.ResolveCodexBinaryWithStaleFallback(env, configured, fallback)
	if err != nil {
		if looksLikePATHCodexCommand(configured) {
			return config.ResolvedBackendBinary{}, fmt.Errorf("configured codex binary %q is not available in PATH and no usable vscode bundle codex is available", configured)
		}
		return config.ResolvedBackendBinary{}, err
	}
	if resolved.FallbackWarning != "" {
		log.Printf("wrapper: %s", resolved.FallbackWarning)
	}
	if looksLikePATHCodexCommand(configured) && resolved.Source == config.BinarySourceVSCodeBundle {
		log.Printf("wrapper: PATH codex binary %q is unavailable; temporarily using vscode bundle codex %q", configured, resolved.Path)
	}
	return resolved, nil
}

func looksLikePATHCodexCommand(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "codex", "codex.exe", "codex.cmd":
		return true
	default:
		return false
	}
}

func persistNormalCodexBinary(configPath, target string) {
	configPath = strings.TrimSpace(configPath)
	target = strings.TrimSpace(target)
	if configPath == "" || target == "" {
		return
	}
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		log.Printf("wrapper: normal codex self-heal skipped config rewrite for %q: %v", configPath, err)
		return
	}
	if strings.TrimSpace(loaded.Config.Wrapper.CodexRealBinary) == target {
		return
	}
	loaded.Config.Wrapper.CodexRealBinary = target
	if err := config.WriteAppConfig(configPath, loaded.Config); err != nil {
		log.Printf("wrapper: normal codex self-heal failed to rewrite %q: %v", configPath, err)
	}
}

func firstUsableVSCodeBundleCodex(configured string) string {
	candidates := []string{configured}
	candidates = append(candidates, siblingVSCodeBundleCodexCandidates(configured)...)
	if defaults, err := editor.DetectRuntimeBundleEntrypoints(); err == nil {
		candidates = append(candidates, defaults...)
	}

	seen := map[string]bool{}
	for _, candidate := range candidates {
		resolved := usableVSCodeBundleCodexPath(candidate)
		if resolved == "" {
			continue
		}
		key := normalizedPathKey(resolved)
		if seen[key] {
			continue
		}
		seen[key] = true
		return resolved
	}
	return ""
}

func siblingVSCodeBundleCodexCandidates(configured string) []string {
	root := vscodeBundleExtensionsRoot(configured)
	if root == "" {
		return nil
	}

	type candidate struct {
		path    string
		modTime int64
	}

	dirs, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	found := make([]candidate, 0, len(dirs))
	for _, dir := range dirs {
		if !dir.IsDir() || !strings.HasPrefix(dir.Name(), "openai.chatgpt-") {
			continue
		}
		info, err := dir.Info()
		if err != nil {
			continue
		}
		for _, path := range vscodeBundleExtensionCandidates(filepath.Join(root, dir.Name())) {
			found = append(found, candidate{
				path:    path,
				modTime: info.ModTime().UnixNano(),
			})
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].modTime == found[j].modTime {
			return strings.Compare(found[i].path, found[j].path) < 0
		}
		return found[i].modTime > found[j].modTime
	})

	values := make([]string, 0, len(found))
	seen := map[string]bool{}
	for _, item := range found {
		key := normalizedPathKey(item.path)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		values = append(values, item.path)
	}
	return values
}

func vscodeBundleExtensionsRoot(path string) string {
	path = cleanPath(path)
	if path == "" || !looksLikeVSCodeBundleCodexPath(path) {
		return ""
	}
	extensionDir := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	if !strings.HasPrefix(filepath.Base(extensionDir), "openai.chatgpt-") {
		return ""
	}
	return filepath.Dir(extensionDir)
}

func vscodeBundleExtensionCandidates(extensionDir string) []string {
	binDir := filepath.Join(strings.TrimSpace(extensionDir), "bin")
	dirs, err := os.ReadDir(binDir)
	if err != nil {
		return nil
	}
	native := make([]string, 0, len(dirs))
	other := make([]string, 0, len(dirs))
	nativePrefix := runtime.GOOS + "-"
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		dirName := strings.ToLower(strings.TrimSpace(dir.Name()))
		if runtime.GOOS == "windows" && !strings.HasPrefix(dirName, "windows-") {
			continue
		}
		bundleDir := filepath.Join(binDir, dir.Name())
		dst := &other
		if strings.HasPrefix(dirName, nativePrefix) {
			dst = &native
		}
		for _, name := range []string{"codex", "codex.exe", "codex.real", "codex.real.exe"} {
			path := filepath.Join(bundleDir, name)
			if regularFileExists(path) {
				*dst = append(*dst, path)
			}
		}
	}
	sort.Strings(native)
	sort.Strings(other)
	return append(native, other...)
}

func usableVSCodeBundleCodexPath(path string) string {
	path = cleanPath(path)
	if path == "" || !looksLikeVSCodeBundleCodexPath(path) {
		return ""
	}

	switch strings.ToLower(filepath.Base(path)) {
	case "codex.real", "codex.real.exe":
		if regularFileExists(path) {
			return path
		}
		return ""
	case "codex", "codex.exe":
		realPath := editor.ManagedShimRealBinaryPath(path)
		if regularFileExists(realPath) {
			return realPath
		}
		status, err := editor.DetectManagedShim(path, "")
		if err == nil && status.SidecarExists {
			return ""
		}
		if regularFileExists(path) {
			return path
		}
		return ""
	default:
		return ""
	}
}

func looksLikeVSCodeBundleCodexPath(path string) bool {
	normalized := normalizedPathKey(path)
	if normalized == "" {
		return false
	}
	if !strings.Contains(normalized, "/openai.chatgpt-") || !strings.Contains(normalized, "/bin/") {
		return false
	}
	base := filepath.Base(normalized)
	switch base {
	case "codex", "codex.exe", "codex.real", "codex.real.exe":
		return true
	default:
		return false
	}
}

func looksLikeLegacyManagedCodexPath(path string) bool {
	normalized := normalizedPathKey(path)
	if normalized == "" {
		return false
	}
	if !strings.Contains(normalized, "/codex-runtime/versions/") && !strings.Contains(normalized, "/codex-remote/codex-runtime/") {
		return false
	}
	base := filepath.Base(normalized)
	switch base {
	case "codex", "codex.exe", "codex.cmd", "codex.real", "codex.real.exe":
		return true
	default:
		return false
	}
}

func regularFileExists(path string) bool {
	info, err := os.Stat(strings.TrimSpace(path))
	return err == nil && info.Mode().IsRegular()
}

func normalizedPathKey(path string) string {
	path = cleanPath(path)
	if path == "" {
		return ""
	}
	key := strings.ReplaceAll(path, "\\", "/")
	key = strings.TrimPrefix(key, "//?/")
	return strings.ToLower(key)
}

func cleanPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}
