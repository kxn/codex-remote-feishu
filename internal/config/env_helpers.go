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
	if len(trimmed) >= 2 && strings.HasPrefix(trimmed, `"`) && strings.HasSuffix(trimmed, `"`) {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	return trimmed
}

func homeDirFromEnv(env []string) string {
	home := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "HOME"))
	if home == "" {
		home = strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "USERPROFILE"))
	}
	if home == "" {
		home = currentUserHomeDir()
	}
	return home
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
