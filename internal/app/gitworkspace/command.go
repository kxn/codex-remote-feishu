package gitworkspace

import (
	"os"
	"os/exec"
	"runtime"

	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

// PrepareCommand applies the shared non-interactive Git process defaults used
// by both interactive workspace import and Cron repo materialization.
func PrepareCommand(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	execlaunch.Prepare(cmd)
	baseEnv := cmd.Env
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	env := append([]string{}, baseEnv...)
	upsert := envutil.Upsert
	if runtime.GOOS == "windows" {
		upsert = envutil.UpsertFold
	}
	env = upsert(env, "GIT_TERMINAL_PROMPT", "0")
	env = upsert(env, "GCM_INTERACTIVE", "Never")
	env = upsert(env, "LC_MESSAGES", "C")
	env = upsert(env, "LANGUAGE", "C")
	cmd.Env = env
}
