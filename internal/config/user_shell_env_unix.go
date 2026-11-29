//go:build !windows

package config

import (
	"context"
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

const cleanUnixShellLookupBaselinePATH = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

func lookupPlatformShellEnvValue(env []string, key string) (string, error) {
	shellType, shellPath := detectUserShell(env)
	if shellPath == "" {
		return "", fmt.Errorf("lookup codex env %q: no supported user shell found", key)
	}
	ctx, cancel := context.WithTimeout(context.Background(), codexShellLookupTimeout)
	defer cancel()
	cmd := execlaunch.CommandContext(ctx, shellPath, shellLookupArgs(shellType, key)...)
	cmd.Env = buildShellLookupEnv(env, key)
	output, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("lookup codex env %q: shell lookup timed out", key)
	}
	if err != nil {
		return "", fmt.Errorf("lookup codex env %q via %s: %w", key, shellPath, err)
	}
	return parseShellLookupValue(output), nil
}

func buildShellLookupEnv(env []string, key string) []string {
	probeEnv := ensureHomeEnv(append([]string{}, env...))
	if strings.EqualFold(strings.TrimSpace(key), "PATH") {
		// Probe from a minimal clean system PATH so stale PATH entries frozen into
		// systemd/launchd service units cannot leak into the user's fresh shell setup.
		probeEnv = envutil.Upsert(probeEnv, "PATH", cleanUnixShellLookupBaselinePATH)
	}
	return probeEnv
}
