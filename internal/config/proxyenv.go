package config

import (
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

var ProxyEnvKeys = []string{
	"http_proxy",
	"https_proxy",
	"all_proxy",
	"HTTP_PROXY",
	"HTTPS_PROXY",
	"ALL_PROXY",
}

func CaptureAndClearProxyEnv() []string {
	return captureProxyEnv(true)
}

func CaptureProxyEnv() []string {
	return captureProxyEnv(false)
}

func captureProxyEnv(clear bool) []string {
	var restored []string
	for _, key := range ProxyEnvKeys {
		if value, ok := os.LookupEnv(key); ok {
			restored = append(restored, key+"="+value)
			if clear {
				_ = os.Unsetenv(key)
			}
		}
	}
	return restored
}

func FilterEnvWithoutProxy(env []string) []string {
	filtered := env[:0]
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if xutil.ContainsString(ProxyEnvKeys, key) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// RestoreChildProxyEnv removes inherited proxy variables from baseEnv,
// appends captured proxyEnv overrides, and ensures loopback NO_PROXY entries.
func RestoreChildProxyEnv(baseEnv, proxyEnv []string) []string {
	env := FilterEnvWithoutProxy(append([]string{}, baseEnv...))
	env = append(env, proxyEnv...)
	return EnsureLoopbackNoProxy(env)
}

// EnsureLoopbackNoProxy preserves existing NO_PROXY / no_proxy entries while
// appending 127.0.0.1 and localhost so local loopback connections bypass proxies.
func EnsureLoopbackNoProxy(env []string) []string {
	seen := make(map[string]struct{})
	var merged []string
	addList := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			item := strings.TrimSpace(part)
			if item == "" {
				continue
			}
			key := strings.ToLower(item)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			merged = append(merged, item)
		}
	}
	for _, kv := range env {
		key, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(key, "NO_PROXY") {
			addList(val)
		}
	}
	addList("127.0.0.1")
	addList("localhost")
	value := strings.Join(merged, ",")
	updated := append([]string(nil), env...)
	updated = UpsertEnvValue(updated, "NO_PROXY", value)
	updated = UpsertEnvValue(updated, "no_proxy", value)
	return updated
}
