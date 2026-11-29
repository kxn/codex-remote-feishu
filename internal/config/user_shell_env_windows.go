//go:build windows

package config

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"
)

func macOSUserLoginShell(_ []string) string { return "" }

func currentUserShellFromNSS(_ string) string { return "" }

func lookupPlatformShellEnvValue(env []string, key string) (string, error) {
	regVars, regErr := loadWindowsRegistryEnvVars(env)
	if strings.EqualFold(strings.TrimSpace(key), "PATH") {
		machinePath, machineErr := readWindowsRegistryEnvValueWithMap(
			registry.LOCAL_MACHINE,
			`SYSTEM\CurrentControlSet\Control\Session Manager\Environment`,
			"Path",
			regVars,
		)
		userPath, userErr := readWindowsRegistryEnvValueWithMap(
			registry.CURRENT_USER,
			`Environment`,
			"Path",
			regVars,
		)
		if machineErr != nil && userErr != nil {
			if fallback := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "PATH")); fallback != "" {
				return fallback, nil
			}
			if regErr != nil {
				return "", fmt.Errorf("lookup windows registry PATH: %w", regErr)
			}
			return "", fmt.Errorf("lookup windows registry PATH: %w", userErr)
		}
		merged := mergePATHLists(
			string(os.PathListSeparator),
			normalizePathListBySeparator(machinePath, string(os.PathListSeparator)),
			normalizePathListBySeparator(userPath, string(os.PathListSeparator)),
		)
		if strings.TrimSpace(merged) == "" {
			if fallback := strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "PATH")); fallback != "" {
				return fallback, nil
			}
			return "", fmt.Errorf("windows registry PATH is empty")
		}
		return merged, nil
	}

	if value, err := readWindowsRegistryEnvValueWithMap(registry.CURRENT_USER, `Environment`, key, regVars); err == nil && strings.TrimSpace(value) != "" {
		return value, nil
	}
	if value, err := readWindowsRegistryEnvValueWithMap(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, key, regVars); err == nil && strings.TrimSpace(value) != "" {
		return value, nil
	}
	if value, ok := lookupPlatformEnv(env, key); ok {
		return value, nil
	}
	return "", nil
}

func loadWindowsRegistryEnvVars(env []string) (map[string]string, error) {
	vars := make(map[string]string, 32)
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok && strings.TrimSpace(k) != "" {
			vars[strings.ToUpper(strings.TrimSpace(k))] = v
		}
	}
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && strings.TrimSpace(k) != "" {
			vars[strings.ToUpper(strings.TrimSpace(k))] = v
		}
	}
	machineErr := readRegistryKeyAllStrings(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, vars)
	userErr := readRegistryKeyAllStrings(registry.CURRENT_USER, `Environment`, vars)
	if machineErr != nil && userErr != nil {
		return vars, userErr
	}
	return vars, nil
}

func readRegistryKeyAllStrings(root registry.Key, subkey string, dst map[string]string) error {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	names, err := k.ReadValueNames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if strings.EqualFold(name, "Path") {
			continue
		}
		val, _, err := k.GetStringValue(name)
		if err != nil {
			continue
		}
		dst[strings.ToUpper(strings.TrimSpace(name))] = val
	}
	return nil
}

func readWindowsRegistryEnvValueWithMap(root registry.Key, subkey, name string, vars map[string]string) (string, error) {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	raw, _, err := k.GetStringValue(name)
	if err != nil {
		return "", err
	}
	return expandWindowsVars(raw, vars), nil
}

func expandWindowsVars(raw string, vars map[string]string) string {
	current := raw
	for pass := 0; pass < 4; pass++ {
		changed := false
		var out strings.Builder
		i := 0
		for i < len(current) {
			if current[i] == '%' {
				end := strings.IndexByte(current[i+1:], '%')
				if end > 0 {
					varName := strings.ToUpper(strings.TrimSpace(current[i+1 : i+1+end]))
					if val, ok := vars[varName]; ok {
						out.WriteString(val)
						i = i + 1 + end + 1
						changed = true
						continue
					}
				}
			}
			out.WriteByte(current[i])
			i++
		}
		next := out.String()
		current = next
		if !changed || !strings.Contains(current, "%") {
			break
		}
	}
	return current
}
