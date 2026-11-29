//go:build windows

package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"golang.org/x/sys/windows/registry"
)

func lookupPlatformShellEnvValue(env []string, key string) (string, error) {
	if strings.EqualFold(strings.TrimSpace(key), "PATH") {
		machinePath, machineErr := readWindowsRegistryEnvValue(
			registry.LOCAL_MACHINE,
			`SYSTEM\CurrentControlSet\Control\Session Manager\Environment`,
			"Path",
		)
		userPath, userErr := readWindowsRegistryEnvValue(
			registry.CURRENT_USER,
			`Environment`,
			"Path",
		)
		if machineErr != nil && userErr != nil {
			if fallback := strings.TrimSpace(envutil.LookupOrEmpty(env, "PATH")); fallback != "" {
				return fallback, nil
			}
			return "", fmt.Errorf("lookup windows registry PATH: %w", userErr)
		}
		merged := mergePATHLists(
			string(os.PathListSeparator),
			normalizePathListBySeparator(machinePath, string(os.PathListSeparator)),
			normalizePathListBySeparator(userPath, string(os.PathListSeparator)),
		)
		if strings.TrimSpace(merged) == "" {
			if fallback := strings.TrimSpace(envutil.LookupOrEmpty(env, "PATH")); fallback != "" {
				return fallback, nil
			}
			return "", fmt.Errorf("windows registry PATH is empty")
		}
		return merged, nil
	}

	if value, err := readWindowsRegistryEnvValue(registry.CURRENT_USER, `Environment`, key); err == nil && strings.TrimSpace(value) != "" {
		return value, nil
	}
	if value, err := readWindowsRegistryEnvValue(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, key); err == nil && strings.TrimSpace(value) != "" {
		return value, nil
	}
	if value, ok := envutil.Lookup(env, key); ok {
		return value, nil
	}
	return "", nil
}

func readWindowsRegistryEnvValue(root registry.Key, subkey, name string) (string, error) {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	raw, _, err := k.GetStringValue(name)
	if err != nil {
		return "", err
	}
	expanded, err := registry.ExpandString(raw)
	if err != nil {
		return raw, nil
	}
	return expanded, nil
}
