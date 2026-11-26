package daemon

import (
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func (a *App) syncAntigravityAvailabilityLocked(cfg config.AppConfig) {
	if a == nil || a.service == nil {
		return
	}
	env := a.headlessRuntime.BaseEnv
	if len(env) == 0 {
		env = os.Environ()
	}
	resolved, err := resolveAntigravityBinaryForRuntimeRequirements(env, strings.TrimSpace(cfg.Antigravity.BinaryPath))
	avail := state.AntigravityAvailability{
		Checked:        true,
		BinaryResolved: err == nil && strings.TrimSpace(resolved) != "",
		BinaryPath:     strings.TrimSpace(resolved),
	}
	if err != nil {
		avail.ErrorMessage = err.Error()
	}
	a.service.SetAntigravityAvailability(avail)
}
