package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/pathcompare"
)

func lookupPlatformEnv(env []string, key string) (string, bool) {
	if runtime.GOOS == "windows" {
		return envutil.LookupFold(env, key)
	}
	return envutil.Lookup(env, key)
}

func lookupPlatformEnvOrEmpty(env []string, key string) string {
	value, _ := lookupPlatformEnv(env, key)
	return value
}

func upsertPlatformEnv(env []string, key, value string) []string {
	if runtime.GOOS == "windows" {
		return envutil.UpsertFold(env, key, value)
	}
	return envutil.Upsert(env, key, value)
}

func removePlatformEnv(env []string, keys ...string) []string {
	if runtime.GOOS == "windows" {
		return envutil.RemoveFold(env, keys...)
	}
	return envutil.Remove(env, keys...)
}

func stripPathEntryQuotes(part string) string {
	trimmed := strings.TrimSpace(part)
	if len(trimmed) >= 2 {
		if (trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"') ||
			(trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'') {
			trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
		}
	}
	return trimmed
}

func isUsablePlatformHomeDir(home string) bool {
	trimmed := strings.TrimSpace(home)
	if trimmed == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		// Ignore POSIX-style HOME injected by Git Bash / MSYS2 / WSL (e.g. /c/Users/..., /home/...).
		if strings.HasPrefix(trimmed, "/") || (strings.HasPrefix(trimmed, `\`) && !strings.HasPrefix(trimmed, `\\`)) {
			return false
		}
		return filepath.VolumeName(trimmed) != "" || strings.HasPrefix(trimmed, `\\`)
	}
	return filepath.IsAbs(trimmed)
}

func isTempTestHome(home string) bool {
	cleaned := filepath.ToSlash(filepath.Clean(strings.TrimSpace(home)))
	if cleaned == "" || cleaned == "." {
		return true
	}
	tmp := filepath.ToSlash(filepath.Clean(os.TempDir()))
	for _, prefix := range []string{tmp, "/tmp", "/var/folders", "/private/var/folders"} {
		if prefix == "" || prefix == "/" {
			continue
		}
		if cleaned == prefix || strings.HasPrefix(cleaned, strings.TrimSuffix(prefix, "/")+"/") {
			return true
		}
	}
	return false
}

func HomeDirFromEnv(env []string) string {
	return homeDirFromEnv(env)
}

func homeDirFromEnv(env []string) string {
	home := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "HOME"))
	if isUsablePlatformHomeDir(home) {
		return home
	}
	if userProfile := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "USERPROFILE")); isUsablePlatformHomeDir(userProfile) {
		return userProfile
	}
	if runtime.GOOS == "windows" {
		drive := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "HOMEDRIVE"))
		path := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "HOMEPATH"))
		if drive != "" && path != "" {
			if combined := filepath.Clean(drive + path); isUsablePlatformHomeDir(combined) {
				return combined
			}
		}
	}
	if !isUsablePlatformHomeDir(home) {
		home = currentUserHomeDir()
	}
	return home
}

func pathDedupKey(part, separator string) string {
	cleaned := strings.TrimSpace(part)
	if cleaned == "" {
		return ""
	}
	if separator == ";" {
		for len(cleaned) > 3 && strings.HasSuffix(cleaned, `\`) {
			cleaned = strings.TrimSuffix(cleaned, `\`)
		}
		return strings.ToLower(cleaned)
	}
	for len(cleaned) > 1 && strings.HasSuffix(cleaned, "/") {
		cleaned = strings.TrimSuffix(cleaned, "/")
	}
	return cleaned
}

func isCurrentExecutablePath(path string) bool {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return false
	}
	selfPath, err := os.Executable()
	if err != nil || strings.TrimSpace(selfPath) == "" {
		return false
	}
	if pathcompare.SameCleanPlatformPath(trimmed, selfPath) {
		return true
	}
	cleanTarget := canonicalExecutablePath(trimmed)
	cleanSelf := canonicalExecutablePath(selfPath)
	return cleanTarget != "" && cleanSelf != "" && pathcompare.SameCleanPlatformPath(cleanTarget, cleanSelf)
}

func canonicalExecutablePath(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	if abs, err := filepath.Abs(cleaned); err == nil && strings.TrimSpace(abs) != "" {
		cleaned = filepath.Clean(abs)
	}
	if real, err := filepath.EvalSymlinks(cleaned); err == nil && strings.TrimSpace(real) != "" {
		return filepath.Clean(real)
	}
	return cleaned
}
