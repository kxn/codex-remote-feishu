package codexupgrade

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/pathcompare"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func Inspect(ctx context.Context, opts InspectOptions) Installation {
	hasExplicitEnv := len(opts.Env) > 0
	env := opts.Env
	if !hasExplicitEnv {
		env = os.Environ()
	}
	info := Installation{
		ConfiguredBinary: strings.TrimSpace(opts.ConfiguredBinary),
		NPMCommand:       xutil.FirstNonEmpty(strings.TrimSpace(opts.NPMCommand), defaultNPMCommand),
		PackageName:      defaultPackageName,
		SourceKind:       SourceUnknown,
	}
	if info.ConfiguredBinary == "" {
		info.NPMCommand = resolveNPMCommand(env, hasExplicitEnv, info.NPMCommand, "", "")
		info.Problem = "missing configured codex binary"
		return info
	}

	effectiveResolved, err := wrapper.ResolveNormalCodexBinaryPreviewWithEnv(env, info.ConfiguredBinary)
	if err != nil {
		info.Problem = err.Error()
		info.EffectiveBinary = info.ConfiguredBinary
	} else {
		info.EffectiveBinary = strings.TrimSpace(effectiveResolved.Path)
	}
	if resolved, err := resolveExecutablePathWithEnv(env, hasExplicitEnv, info.EffectiveBinary); err == nil {
		info.ResolvedBinary = resolved
	} else if info.Problem == "" {
		info.Problem = err.Error()
	}

	// Resolve npm sibling to the active codex binary first, then freeze the
	// actual installer location in confirmation fingerprints.
	info.NPMCommand = resolveNPMCommand(env, hasExplicitEnv, info.NPMCommand, info.EffectiveBinary, info.ResolvedBinary)

	if looksLikeBundle(info.EffectiveBinary) || looksLikeBundle(info.ResolvedBinary) {
		info.SourceKind = SourceVSCodeBundle
	}

	info.NPMPrefix = loadNPMPrefix(ctx, info.NPMCommand, env)
	info.NPMRoot = loadNPMRoot(ctx, info.NPMCommand, env)
	info.PackageRoot, info.PackageVersion, info.PackageBinPath = loadGlobalPackageMetadata(info.NPMRoot, info.PackageName)
	info.GlobalBinPath = globalBinPathForPrefix(info.NPMPrefix)
	info.GlobalBinScript = canonicalPath(filepath.Join(info.PackageRoot, "bin", "codex.js"))

	if info.SourceKind == SourceVSCodeBundle {
		return info
	}
	if matchesGlobalNPMInstallation(info) {
		info.SourceKind = SourceStandaloneNPM
		return info
	}
	if info.ResolvedBinary != "" || info.EffectiveBinary != "" {
		info.SourceKind = SourceStandaloneOther
	}
	return info
}

func resolveNPMCommand(env []string, hasExplicitEnv bool, configuredNPM string, binaryCandidates ...string) string {
	configuredNPM = xutil.FirstNonEmpty(strings.TrimSpace(configuredNPM), defaultNPMCommand)
	if !strings.ContainsAny(configuredNPM, `/\`) {
		for _, candidate := range binaryCandidates {
			cleaned := strings.TrimSpace(candidate)
			if cleaned == "" {
				continue
			}
			dir := filepath.Dir(cleaned)
			if dir != "" && dir != "." {
				if sibling := findSiblingNPMInDir(dir); sibling != "" {
					return sibling
				}
			}
		}
	}
	if resolved, err := resolveExecutablePathWithEnv(env, hasExplicitEnv, configuredNPM); err == nil {
		return resolved
	}
	return configuredNPM
}

func findSiblingNPMInDir(dir string) string {
	var names []string
	if runtime.GOOS == "windows" {
		names = []string{"npm.cmd", "npm.exe", "npm"}
	} else {
		names = []string{"npm"}
	}
	for _, name := range names {
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			continue
		}
		return filepath.Clean(candidate)
	}
	return ""
}

func loadNPMPrefix(ctx context.Context, npmCommand string, env []string) string {
	out, err := runCommandStdoutWithEnv(ctx, env, npmCommand, "config", "get", "prefix", "--json")
	if err == nil {
		cleaned := cleanCommandOutput(out)
		if strings.HasPrefix(cleaned, `"`) && strings.HasSuffix(cleaned, `"`) {
			var decoded string
			if decErr := json.Unmarshal([]byte(cleaned), &decoded); decErr == nil {
				cleaned = strings.TrimSpace(decoded)
			}
		}
		if cleaned != "" && cleaned != "undefined" && cleaned != "null" {
			return cleaned
		}
	}
	out, err = runCommandStdoutWithEnv(ctx, env, npmCommand, "prefix", "-g")
	if err != nil {
		return ""
	}
	return cleanCommandOutput(out)
}

func loadNPMRoot(ctx context.Context, npmCommand string, env []string) string {
	out, err := runCommandStdoutWithEnv(ctx, env, npmCommand, "root", "-g")
	if err != nil {
		return ""
	}
	return cleanCommandOutput(out)
}

func loadGlobalPackageMetadata(npmRoot, packageName string) (string, string, string) {
	npmRoot = strings.TrimSpace(npmRoot)
	packageName = strings.TrimSpace(packageName)
	if npmRoot == "" || packageName == "" {
		return "", "", ""
	}
	packageRoot := filepath.Join(npmRoot, filepath.FromSlash(packageName))
	raw, err := os.ReadFile(filepath.Join(packageRoot, "package.json"))
	if err != nil {
		return "", "", ""
	}
	var pkg struct {
		Name    string          `json:"name"`
		Version string          `json:"version"`
		Bin     json.RawMessage `json:"bin"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return "", "", ""
	}
	if strings.TrimSpace(pkg.Name) != packageName {
		return "", "", ""
	}
	return canonicalPath(packageRoot), strings.TrimSpace(pkg.Version), resolvePackageBinPath(packageRoot, pkg.Bin)
}

func resolvePackageBinPath(packageRoot string, raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return canonicalPath(filepath.Join(packageRoot, strings.TrimSpace(single)))
	}
	var bins map[string]string
	if err := json.Unmarshal(raw, &bins); err != nil {
		return ""
	}
	if value := strings.TrimSpace(bins["codex"]); value != "" {
		return canonicalPath(filepath.Join(packageRoot, value))
	}
	for _, value := range bins {
		if strings.TrimSpace(value) == "" {
			continue
		}
		return canonicalPath(filepath.Join(packageRoot, value))
	}
	return ""
}

func matchesGlobalNPMInstallation(info Installation) bool {
	if info.PackageRoot == "" || info.PackageVersion == "" {
		return false
	}
	activeCandidates := make([]string, 0, 2)
	if strings.TrimSpace(info.ResolvedBinary) != "" {
		activeCandidates = append(activeCandidates, info.ResolvedBinary)
	}
	if strings.TrimSpace(info.EffectiveBinary) != "" {
		activeCandidates = append(activeCandidates, info.EffectiveBinary)
	}
	for _, candidate := range activeCandidates {
		if samePath(candidate, info.PackageBinPath) || samePath(candidate, info.GlobalBinScript) || samePath(candidate, info.GlobalBinPath) {
			return true
		}
		if samePath(candidate, info.PackageRoot) || pathWithinRoot(candidate, info.PackageRoot) {
			return true
		}
	}
	return false
}

func globalBinPathForPrefix(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return ""
	}
	switch runtime.GOOS {
	case "windows":
		return canonicalPath(filepath.Join(prefix, "codex.cmd"))
	default:
		return canonicalPath(filepath.Join(prefix, "bin", "codex"))
	}
}

func looksLikeBundle(path string) bool {
	return wrapper.LooksLikeVSCodeBundleCodexPath(path)
}

func resolveExecutablePathWithEnv(env []string, hasExplicitEnv bool, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", exec.ErrNotFound
	}
	if resolved, err := config.ResolveExecutableInEnv(env, value); err == nil {
		return canonicalPath(resolved), nil
	} else if hasExplicitEnv {
		return "", err
	}
	resolved, err := exec.LookPath(value)
	if err != nil {
		return "", err
	}
	return canonicalPath(resolved), nil
}

func canonicalPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil && strings.TrimSpace(resolved) != "" {
		path = resolved
	}
	return filepath.Clean(path)
}

func samePath(left, right string) bool {
	left = canonicalPath(left)
	right = canonicalPath(right)
	return pathcompare.SameCleanPlatformPath(left, right)
}

func pathWithinRoot(path, root string) bool {
	path = canonicalPath(path)
	root = canonicalPath(root)
	if path == "" || root == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	rel = filepath.Clean(rel)
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
