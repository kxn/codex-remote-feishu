package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type codexPackageManifest struct {
	Version    string `json:"version"`
	Entrypoint string `json:"entrypoint"`
}

var codexBinaryVersionCache sync.Map // map[string]string

func resolveCodexHomeForManagedDaemon(env []string) string {
	if configured, ok := lookupPlatformEnv(env, "CODEX_HOME"); ok {
		trimmed := strings.TrimSpace(configured)
		if trimmed != "" && filepath.IsAbs(trimmed) {
			return filepath.Clean(trimmed)
		}
	}
	home := strings.TrimSpace(homeDirFromEnv(env))
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".codex")
}

func resolveCodexManagedDaemonCandidate(env []string) (ResolvedBackendBinary, string, bool) {
	codexHome := resolveCodexHomeForManagedDaemon(env)
	if codexHome == "" {
		return ResolvedBackendBinary{}, "", false
	}
	currentDir := filepath.Join(codexHome, "packages", "app-server-daemon", "current")
	manifestRaw, err := os.ReadFile(filepath.Join(currentDir, "codex-package.json"))
	if err != nil {
		return ResolvedBackendBinary{}, "", false
	}
	var manifest codexPackageManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return ResolvedBackendBinary{}, "", false
	}
	version := strings.TrimSpace(manifest.Version)
	if version == "" {
		return ResolvedBackendBinary{}, "", false
	}
	if _, ok := xutil.ParseSemver(version); !ok {
		return ResolvedBackendBinary{}, "", false
	}
	entrypoint := strings.TrimSpace(manifest.Entrypoint)
	if entrypoint == "" {
		if runtime.GOOS == "windows" {
			entrypoint = "bin/codex.exe"
		} else {
			entrypoint = "bin/codex"
		}
	}
	candidate := filepath.Clean(filepath.Join(currentDir, filepath.FromSlash(entrypoint)))
	if !pathWithinRoot(candidate, currentDir) {
		return ResolvedBackendBinary{}, "", false
	}
	usable, err := statUsableExecutablePath(candidate)
	if err != nil || isCurrentExecutablePath(usable) {
		return ResolvedBackendBinary{}, "", false
	}
	resolved := withRealExecutablePath(ResolvedBackendBinary{
		Path:   usable,
		Source: BinarySourceManagedDaemon,
	})
	return resolved, version, true
}

func pathWithinRoot(path, root string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil {
		return false
	}
	rel = filepath.Clean(rel)
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func readCodexBinaryVersionFast(env []string, resolved ResolvedBackendBinary) string {
	for _, candidate := range []string{resolved.RealPath, resolved.Path} {
		if ver := readCodexPackageJSONVersion(candidate); ver != "" {
			return ver
		}
	}
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(resolved.Path), ".cmd") {
		if unwrapped, ok := execlaunch.ResolveWindowsCmdShimTarget(resolved.Path, env); ok && strings.TrimSpace(unwrapped.ScriptPath) != "" {
			if ver := readCodexPackageJSONVersion(unwrapped.ScriptPath); ver != "" {
				return ver
			}
		}
	}
	target := strings.TrimSpace(resolved.RealPath)
	if target == "" {
		target = strings.TrimSpace(resolved.Path)
	}
	if target == "" {
		return ""
	}
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		return ""
	}
	cacheKey := fmt.Sprintf("%s|%d|%d", target, info.Size(), info.ModTime().UnixNano())
	if cached, ok := codexBinaryVersionCache.Load(cacheKey); ok {
		return cached.(string)
	}
	ver := probeCodexCLIVersion(env, target)
	if ver != "" {
		codexBinaryVersionCache.Store(cacheKey, ver)
	}
	return ver
}

func readCodexPackageJSONVersion(binaryPath string) string {
	cleaned := filepath.Clean(strings.TrimSpace(binaryPath))
	if cleaned == "" || cleaned == "." {
		return ""
	}
	if pkgRoot := inferScopedNodePackageRoot(cleaned, "@openai/codex"); pkgRoot != "" {
		if ver := readNPMManifestVersion(filepath.Join(pkgRoot, "package.json"), "@openai/codex"); ver != "" {
			return ver
		}
	}
	// Check sibling or parent codex-package.json (e.g. standalone / app-server-daemon packages).
	dir := filepath.Dir(cleaned)
	for i := 0; i < 2; i++ {
		if dir == "" || dir == "." || dir == filepath.Dir(dir) {
			break
		}
		raw, err := os.ReadFile(filepath.Join(dir, "codex-package.json"))
		if err == nil {
			var manifest codexPackageManifest
			if json.Unmarshal(raw, &manifest) == nil {
				ver := strings.TrimSpace(manifest.Version)
				if _, ok := xutil.ParseSemver(ver); ok {
					return ver
				}
			}
		}
		dir = filepath.Dir(dir)
	}
	return ""
}

func inferScopedNodePackageRoot(path, targetPackage string) string {
	normalized := filepath.ToSlash(filepath.Clean(strings.TrimSpace(path)))
	lower := strings.ToLower(normalized)
	needle := "/node_modules/" + strings.ToLower(strings.TrimSpace(targetPackage))
	idx := strings.LastIndex(lower, needle)
	if idx < 0 {
		return ""
	}
	end := idx + len(needle)
	if end < len(normalized) && normalized[end] != '/' {
		return ""
	}
	return filepath.FromSlash(normalized[:end])
}

func readNPMManifestVersion(manifestPath, expectedName string) string {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return ""
	}
	var pkg struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return ""
	}
	if expectedName != "" && strings.TrimSpace(pkg.Name) != expectedName {
		return ""
	}
	ver := strings.TrimSpace(pkg.Version)
	if _, ok := xutil.ParseSemver(ver); !ok {
		return ""
	}
	return ver
}

func probeCodexCLIVersion(env []string, binaryPath string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	cmd := execlaunch.CommandContextWithEnv(ctx, binaryPath, env, "--version")
	cmd.Stdin = nil
	stdout := xutil.NewLimitedUTF8Buffer(512)
	stderr := xutil.NewLimitedUTF8Buffer(512)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return ""
	}
	return extractCodexCLIVersion(stdout.String() + "\n" + stderr.String())
}

func extractCodexCLIVersion(raw string) string {
	cleaned := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.Contains(strings.ToLower(cleaned), "codex") {
		return ""
	}
	for _, line := range strings.Split(cleaned, "\n") {
		for _, field := range strings.Fields(strings.TrimSpace(line)) {
			token := strings.Trim(field, "(),[];:")
			if token == "" {
				continue
			}
			if _, ok := xutil.ParseSemver(token); ok {
				return strings.TrimPrefix(strings.TrimPrefix(token, "v"), "V")
			}
		}
	}
	return ""
}
