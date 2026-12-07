package node

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

var codexKeyringStorePattern = regexp.MustCompile(`(?m)^\s*cli_auth_credentials_store\s*=\s*["']keyring["']`)

var codexInheritedEntries = []string{
	"config.toml",
	"AGENTS.md",
	"skills",
	"plugins",
	"rules",
	"packages",
	"models.json",
	"installation_id",
}

var claudeInheritedEntries = []string{
	"settings.json",
	"settings.local.json",
	"CLAUDE.md",
	"skills",
	"plugins",
	"commands",
	"agents",
	"hooks",
}

// prepareIsolatedLocalCodexHome builds an isolated CODEX_HOME under roleHome for
// node_local AI Team runs while projecting user settings, instructions, skills,
// plugins, rules, and file-backed auth so execution matches single-chat DM.
// When authentication relies purely on OS keyring (bound to CODEX_HOME path),
// it returns isolated=false so the caller safely falls back to the default home.
func prepareIsolatedLocalCodexHome(roleHome string, baseEnv []string) (string, bool, error) {
	if strings.TrimSpace(roleHome) == "" {
		return "", false, nil
	}
	srcHome, err := resolveSourceCodexHome(baseEnv)
	if err != nil || srcHome == "" {
		return "", false, err
	}
	hasEnvAuth := hasExplicitCodexEnvAuth(baseEnv)
	srcAuth := filepath.Join(srcHome, "auth.json")
	hasFileAuth := nonEmptyRegularTarget(srcAuth)
	if !hasEnvAuth && (!hasFileAuth || codexConfigForcesKeyringStore(filepath.Join(srcHome, "config.toml"))) {
		return "", false, nil
	}

	dstHome := filepath.Join(roleHome, "codex-local-home")
	if sameCleanPath(srcHome, dstHome) {
		return dstHome, true, nil
	}
	if err := os.MkdirAll(dstHome, 0o700); err != nil {
		return "", false, err
	}

	for _, name := range codexInheritedEntries {
		if err := projectNonSecretEntry(filepath.Join(srcHome, name), filepath.Join(dstHome, name)); err != nil {
			return "", false, err
		}
	}
	if hasFileAuth {
		ok, err := projectAuthLink(srcAuth, filepath.Join(dstHome, "auth.json"))
		if err != nil {
			return "", false, err
		}
		if !ok && !hasEnvAuth {
			return "", false, nil
		}
	} else {
		removeIfManagedSymlink(filepath.Join(dstHome, "auth.json"))
	}
	return dstHome, true, nil
}

// prepareIsolatedLocalClaudeHome builds an isolated CLAUDE_CONFIG_DIR under roleHome
// for node_local AI Team runs while projecting settings, skills, plugins, hooks,
// global mcpServers (from ~/.claude.json), and file-backed OAuth credentials.
// Keychain-only native auth falls back safely (isolated=false).
func prepareIsolatedLocalClaudeHome(roleHome string, baseEnv []string, profile config.ClaudeProfile) (string, bool, error) {
	if strings.TrimSpace(roleHome) == "" {
		return "", false, nil
	}
	srcDir, explicitDir, err := resolveSourceClaudeDir(baseEnv)
	if err != nil || srcDir == "" {
		return "", false, err
	}
	hasTokenAuth := profile.AuthMode == config.ClaudeAuthModeAuthToken || hasExplicitClaudeEnvAuth(baseEnv)
	srcCreds := filepath.Join(srcDir, ".credentials.json")
	hasFileCreds := nonEmptyRegularTarget(srcCreds)
	if !hasTokenAuth && !hasFileCreds {
		return "", false, nil
	}

	dstDir := filepath.Join(roleHome, "claude-local-home")
	if sameCleanPath(srcDir, dstDir) {
		return dstDir, true, nil
	}
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return "", false, err
	}

	for _, name := range claudeInheritedEntries {
		if err := projectNonSecretEntry(filepath.Join(srcDir, name), filepath.Join(dstDir, name)); err != nil {
			return "", false, err
		}
	}
	if !hasTokenAuth && hasFileCreds {
		ok, err := projectAuthLink(srcCreds, filepath.Join(dstDir, ".credentials.json"))
		if err != nil {
			return "", false, err
		}
		if !ok {
			return "", false, nil
		}
	} else {
		removeIfManagedSymlink(filepath.Join(dstDir, ".credentials.json"))
	}

	if err := syncIsolatedClaudeStateFile(srcDir, explicitDir, dstDir); err != nil {
		return "", false, err
	}
	return dstDir, true, nil
}

func resolveSourceCodexHome(baseEnv []string) (string, error) {
	if configured := strings.TrimSpace(envutil.LookupPlatformOrEmpty(baseEnv, "CODEX_HOME")); configured != "" {
		return filepath.Clean(configured), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

func resolveSourceClaudeDir(baseEnv []string) (dir string, explicit bool, err error) {
	if configured := strings.TrimSpace(envutil.LookupPlatformOrEmpty(baseEnv, "CLAUDE_CONFIG_DIR")); configured != "" {
		return filepath.Clean(configured), true, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", false, err
	}
	return filepath.Join(home, ".claude"), false, nil
}

func hasExplicitCodexEnvAuth(env []string) bool {
	for _, key := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN"} {
		if strings.TrimSpace(envutil.LookupPlatformOrEmpty(env, key)) != "" {
			return true
		}
	}
	return false
}

func hasExplicitClaudeEnvAuth(env []string) bool {
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if strings.TrimSpace(envutil.LookupPlatformOrEmpty(env, key)) != "" {
			return true
		}
	}
	return false
}

func codexConfigForcesKeyringStore(configPath string) bool {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return false
	}
	return codexKeyringStorePattern.Match(raw)
}

func nonEmptyRegularTarget(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

func sameCleanPath(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// projectAuthLink symlinks src into dst without ever duplicating credential files on disk.
// If dst became a newer regular file (e.g. atomic rename on token refresh), preserve it.
func projectAuthLink(src, dst string) (bool, error) {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return false, nil
	}
	if linkTarget, lErr := os.Readlink(dst); lErr == nil {
		if sameCleanPath(resolveLinkTarget(dst, linkTarget), src) {
			return true, nil
		}
		_ = os.Remove(dst)
	} else if dstInfo, sErr := os.Lstat(dst); sErr == nil {
		if !dstInfo.IsDir() && !dstInfo.ModTime().Before(srcInfo.ModTime()) {
			return true, nil
		}
		if err := os.RemoveAll(dst); err != nil {
			return false, err
		}
	}
	if err := os.Symlink(src, dst); err != nil {
		// Do not copy OAuth credentials onto disk when symlinks are unavailable.
		return false, nil
	}
	return true, nil
}

func projectNonSecretEntry(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		if os.IsNotExist(err) {
			removeIfManagedSymlink(dst)
			return nil
		}
		return err
	}
	if linkTarget, lErr := os.Readlink(dst); lErr == nil {
		if sameCleanPath(resolveLinkTarget(dst, linkTarget), src) {
			return nil
		}
		if err := os.Remove(dst); err != nil {
			return err
		}
	} else if _, sErr := os.Lstat(dst); sErr == nil {
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
	}
	if err := os.Symlink(src, dst); err == nil {
		return nil
	}
	if srcInfo.IsDir() {
		return copyDirContents(src, dst)
	}
	return copyFileContents(src, dst, srcInfo.Mode().Perm())
}

func removeIfManagedSymlink(path string) {
	info, err := os.Lstat(path)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		_ = os.Remove(path)
	}
}

func resolveLinkTarget(linkPath, target string) string {
	if filepath.IsAbs(target) {
		return filepath.Clean(target)
	}
	return filepath.Clean(filepath.Join(filepath.Dir(linkPath), target))
}

func syncIsolatedClaudeStateFile(srcDir string, explicitSrcDir bool, dstDir string) error {
	srcStatePath := filepath.Join(srcDir, ".claude.json")
	if !explicitSrcDir {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			globalPath := filepath.Join(home, ".claude.json")
			if _, statErr := os.Stat(globalPath); statErr == nil {
				srcStatePath = globalPath
			}
		}
	}

	dstStatePath := filepath.Join(dstDir, ".claude.json")
	dstState := map[string]any{}
	if existing, err := os.ReadFile(dstStatePath); err == nil && len(existing) > 0 {
		_ = json.Unmarshal(existing, &dstState)
	}
	if dstState == nil {
		dstState = map[string]any{}
	}

	if rawSrc, err := os.ReadFile(srcStatePath); err == nil && len(rawSrc) > 0 {
		var srcState map[string]any
		if json.Unmarshal(rawSrc, &srcState) == nil {
			if mcpServers, ok := srcState["mcpServers"]; ok {
				dstState["mcpServers"] = mcpServers
			} else {
				delete(dstState, "mcpServers")
			}
		}
	}
	dstState["hasCompletedOnboarding"] = true

	encoded, err := json.MarshalIndent(dstState, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(dstStatePath, append(encoded, '\n'), 0o600)
}

func copyFileContents(src, dst string, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o600
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func copyDirContents(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())
		info, err := os.Stat(srcPath)
		if err != nil {
			continue
		}
		if info.IsDir() {
			if err := copyDirContents(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		if err := copyFileContents(srcPath, dstPath, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}
