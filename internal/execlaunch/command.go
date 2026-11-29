package execlaunch

import (
	"context"
	"os/exec"
	"time"
)

const defaultWaitDelay = 3 * time.Second

// Command creates an external command with the repository's shared launch defaults.
func Command(name string, args ...string) *exec.Cmd {
	return Prepare(exec.Command(name, args...))
}

// CommandWithEnv creates an external command configured with env and shared launch defaults,
// allowing Windows .cmd/.bat shim unwrapping to inspect the child environment (e.g. PATH).
func CommandWithEnv(name string, env []string, args ...string) *exec.Cmd {
	return PrepareWithEnv(exec.Command(name, args...), env)
}

// CommandContext creates an external command with the repository's shared launch defaults.
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	return Prepare(exec.CommandContext(ctx, name, args...))
}

// CommandContextWithEnv creates an external command configured with ctx, env, and shared
// launch defaults, including Windows .cmd/.bat shim unwrapping and process-tree cancellation.
func CommandContextWithEnv(ctx context.Context, name string, env []string, args ...string) *exec.Cmd {
	return PrepareWithEnv(exec.CommandContext(ctx, name, args...), env)
}

// Prepare applies the repository's shared launch defaults to an existing command.
func Prepare(cmd *exec.Cmd) *exec.Cmd {
	return PrepareWithEnv(cmd, nil)
}

// PrepareWithEnv applies the repository's shared launch defaults (including WaitDelay,
// hidden console defaults, Windows .cmd shim unwrapping, and process-tree cancellation)
// using env when resolving shim interpreters if provided.
func PrepareWithEnv(cmd *exec.Cmd, env []string) *exec.Cmd {
	if cmd == nil {
		return nil
	}
	if len(env) > 0 && len(cmd.Env) == 0 {
		cmd.Env = append([]string(nil), env...)
	}
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = defaultWaitDelay
	}
	preparePlatformWithEnv(cmd, env)
	return cmd
}
