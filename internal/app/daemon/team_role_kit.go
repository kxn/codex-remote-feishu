package daemon

import (
	"context"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type roleDMRunSink interface {
	OnPhase(phase string)
	OnAssistantDelta(itemID, delta string)
	OnAssistantItemCompleted(itemID, text string)
	OnCompleted(ctx context.Context, sessionID string, status team.RunStatus, reason string)
}

func applyTeamControlEnv(env []string, backend agentproto.Backend, req team.CarrierLaunchRequest) []string {
	env = applyRoleKitLaunchEnv(env, backend, req.RoleHomeDir)
	if !req.IsDirectChat {
		if strings.TrimSpace(req.ToolBaseURL) != "" {
			env = config.UpsertEnvValue(env, "TEAMCTL_URL", strings.TrimSpace(req.ToolBaseURL))
		}
		if strings.TrimSpace(req.ToolToken) != "" {
			env = config.UpsertEnvValue(env, "TEAMCTL_TOKEN", strings.TrimSpace(req.ToolToken))
		}
		if strings.TrimSpace(req.TokenFilePath) != "" {
			env = config.UpsertEnvValue(env, "TEAMCTL_TOKEN_FILE", strings.TrimSpace(req.TokenFilePath))
		}
		if strings.TrimSpace(req.TeamctlPath) != "" {
			env = config.UpsertEnvValue(env, "CODEX_REMOTE_TEAMCTL_PATH", strings.TrimSpace(req.TeamctlPath))
		}
		if strings.TrimSpace(req.TeamHomeDir) != "" {
			env = config.UpsertEnvValue(env, "CODEX_REMOTE_TEAM_HOME", strings.TrimSpace(req.TeamHomeDir))
		}
		if strings.TrimSpace(req.TeamBinDir) != "" {
			env = team.PrependPathEnv(env, req.TeamBinDir)
		}
	}
	return env
}

func applyRoleKitLaunchEnv(env []string, backend agentproto.Backend, roleHomeDir string) []string {
	roleHomeDir = strings.TrimSpace(roleHomeDir)
	if roleHomeDir == "" {
		return env
	}
	env = config.UpsertEnvValue(env, config.RoleHomeEnv, roleHomeDir)
	pathEntries := team.RoleKitPathEntries(roleHomeDir)
	for i := len(pathEntries) - 1; i >= 0; i-- {
		env = team.PrependPathEnv(env, pathEntries[i])
	}
	switch backend {
	case agentproto.BackendClaude:
		env = config.UpsertEnvValue(env, config.ClaudeAdditionalDirsEnv, roleHomeDir)
	case agentproto.BackendAntigravity:
		env = config.UpsertEnvValue(env, config.AntigravityAdditionalDirsEnv, roleHomeDir)
	}
	return env
}

// ReleaseRoleWarmCarriers evicts all idle warm carrier slots belonging to `roleID`
// across both group projects and Role DM chats so updated prompts/kits apply immediately.
func (r *TeamCarrierRuntime) ReleaseRoleWarmCarriers(roleID string) {
	roleID = strings.TrimSpace(roleID)
	if r == nil || roleID == "" {
		return
	}
	type retired struct {
		carrierID string
		connID    uint64
		pid       int
	}
	var targets []retired
	r.mu.Lock()
	for key, slot := range r.idleSlots {
		if slot == nil || strings.TrimSpace(slot.roleID) != roleID {
			continue
		}
		delete(r.idleSlots, key)
		carrierID, connID, pid := r.retireSlotLocked(slot)
		targets = append(targets, retired{carrierID: carrierID, connID: connID, pid: pid})
	}
	r.mu.Unlock()

	for _, t := range targets {
		r.cleanupFinishedCarrier(t.carrierID, t.connID, t.pid)
	}
}
