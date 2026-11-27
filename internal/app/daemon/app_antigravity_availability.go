package daemon

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func resolveAntigravityAvailability(baseEnv []string, configuredBinaryPath string) state.AntigravityAvailability {
	resolved, err := resolveAntigravityBinaryForRuntimeRequirements(baseEnv, strings.TrimSpace(configuredBinaryPath))
	avail := state.AntigravityAvailability{
		Checked:        true,
		BinaryResolved: err == nil && strings.TrimSpace(resolved) != "",
		BinaryPath:     strings.TrimSpace(resolved),
	}
	if err != nil {
		avail.ErrorMessage = err.Error()
	}
	return avail
}

func (a *App) syncAntigravityAvailabilityLocked(cfg config.AppConfig) {
	if a == nil || a.service == nil {
		return
	}
	avail := resolveAntigravityAvailability(a.effectiveHeadlessBaseEnvLocked(), cfg.Antigravity.BinaryPath)
	a.service.SetAntigravityAvailability(avail)
}
