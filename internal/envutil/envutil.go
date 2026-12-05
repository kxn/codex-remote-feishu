package envutil

import (
	"runtime"
	"strings"
)

func platformFold() bool {
	return runtime.GOOS == "windows"
}

// LookupPlatformOrEmpty returns the value of key in env using host-OS key
// semantics (case-insensitive on Windows, case-sensitive on POSIX).
func LookupPlatformOrEmpty(env []string, key string) string {
	value, _ := lookup(env, key, platformFold())
	return value
}

// UpsertPlatform returns a copy of env with key set to value using host-OS key semantics.
func UpsertPlatform(env []string, key, value string) []string {
	return upsert(env, key, value, platformFold())
}

// RemovePlatform returns a copy of env without entries matching keys using host-OS key semantics.
func RemovePlatform(env []string, keys ...string) []string {
	return remove(env, platformFold(), keys...)
}

// Lookup returns the value of the named environment variable from env using
// last-wins semantics (matching exec.Cmd.Env) and reports whether it was found.
func Lookup(env []string, key string) (string, bool) {
	return lookup(env, key, false)
}

// LookupOrEmpty returns the value of key in env, or "" if unset.
func LookupOrEmpty(env []string, key string) string {
	value, _ := Lookup(env, key)
	return value
}

// LookupFold performs a case-insensitive last-wins lookup for key in env.
func LookupFold(env []string, key string) (string, bool) {
	return lookup(env, key, true)
}

// LookupFoldOrEmpty returns the case-insensitive value of key in env, or "".
func LookupFoldOrEmpty(env []string, key string) string {
	value, _ := LookupFold(env, key)
	return value
}

func lookup(env []string, key string, fold bool) (string, bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", false
	}
	var foundValue string
	found := false
	for _, entry := range env {
		currentKey, currentValue, ok := strings.Cut(entry, "=")
		if !ok || !keyMatches(currentKey, key, fold) {
			continue
		}
		foundValue = currentValue
		found = true
	}
	return foundValue, found
}

// Upsert returns a copy of env with exact key set to value, replacing any first
// matching entry and dropping duplicate exact entries.
func Upsert(env []string, key, value string) []string {
	return upsert(env, key, value, false)
}

// UpsertFold returns a copy of env with case-insensitive key set to value,
// replacing the first matching entry and dropping duplicates.
func UpsertFold(env []string, key, value string) []string {
	return upsert(env, key, value, true)
}

func upsert(env []string, key, value string, fold bool) []string {
	key = strings.TrimSpace(key)
	if key == "" {
		return append([]string{}, env...)
	}
	entry := key + "=" + value
	updated := make([]string, 0, len(env)+1)
	replaced := false
	for _, item := range env {
		currentKey, _, ok := strings.Cut(item, "=")
		if ok && keyMatches(currentKey, key, fold) {
			if !replaced {
				updated = append(updated, entry)
				replaced = true
			}
			continue
		}
		updated = append(updated, item)
	}
	if !replaced {
		updated = append(updated, entry)
	}
	return updated
}

// Remove returns a copy of env without any entries matching keys exactly.
func Remove(env []string, keys ...string) []string {
	return remove(env, false, keys...)
}

// RemoveFold returns a copy of env without any entries matching keys case-insensitively.
func RemoveFold(env []string, keys ...string) []string {
	return remove(env, true, keys...)
}

func remove(env []string, fold bool, keys ...string) []string {
	if len(env) == 0 {
		return nil
	}
	normalized := make([]string, 0, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key != "" {
			normalized = append(normalized, key)
		}
	}
	if len(normalized) == 0 {
		return append([]string{}, env...)
	}
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		currentKey, _, ok := strings.Cut(entry, "=")
		if ok && matchesAnyKey(currentKey, normalized, fold) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// ToMap parses KEY=VALUE entries into a map using last-wins semantics.
func ToMap(env []string) map[string]string {
	values := make(map[string]string, len(env))
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		values[key] = value
	}
	return values
}

func keyMatches(candidate, target string, fold bool) bool {
	if fold {
		return strings.EqualFold(candidate, target)
	}
	return candidate == target
}

func matchesAnyKey(candidate string, targets []string, fold bool) bool {
	for _, target := range targets {
		if keyMatches(candidate, target, fold) {
			return true
		}
	}
	return false
}
