package daemon

import (
	"context"
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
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
			// DSH subprocess sandbox strips env vars matching /KEY|PASSWORD|SECRET|TOKEN/i;
			// TEAMCTL_AUTH_FILE carries only the file path so teamctl still locates the token file.
			env = config.UpsertEnvValue(env, "TEAMCTL_AUTH_FILE", strings.TrimSpace(req.TokenFilePath))
		}
		if strings.TrimSpace(req.TeamctlPath) != "" {
			env = config.UpsertEnvValue(env, "CODEX_REMOTE_TEAMCTL_PATH", strings.TrimSpace(req.TeamctlPath))
		}
		if strings.TrimSpace(req.TeamHomeDir) != "" {
			env = config.UpsertEnvValue(env, "CODEX_REMOTE_TEAM_HOME", strings.TrimSpace(req.TeamHomeDir))
		}
		if strings.TrimSpace(req.TeamBinDir) != "" {
			env = prependRuntimePathDirs(env, req.TeamBinDir)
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
	env = prependRuntimePathDirs(env, pathEntries...)
	switch backend {
	case agentproto.BackendClaude:
		env = config.UpsertEnvValue(env, config.ClaudeAdditionalDirsEnv, roleHomeDir)
	case agentproto.BackendAntigravity:
		env = config.UpsertEnvValue(env, config.AntigravityAdditionalDirsEnv, roleHomeDir)
	}
	return env
}

func prependRuntimePathDirs(env []string, dirs ...string) []string {
	for i := len(dirs) - 1; i >= 0; i-- {
		dir := strings.TrimSpace(dirs[i])
		if dir != "" {
			env = team.PrependPathEnv(env, dir)
		}
	}
	sep := string(os.PathListSeparator)
	existing := envutil.LookupOrEmpty(env, config.PrependPATHOverrideEnv)
	merged := make([]string, 0, len(dirs)+1)
	seen := make(map[string]struct{}, len(dirs)+2)
	add := func(raw string) {
		for _, part := range strings.Split(raw, sep) {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			key := part
			if os.PathListSeparator == ';' {
				key = strings.ToLower(key)
			}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			merged = append(merged, part)
		}
	}
	for _, dir := range dirs {
		add(dir)
	}
	add(existing)
	if len(merged) > 0 {
		env = config.UpsertEnvValue(env, config.PrependPATHOverrideEnv, strings.Join(merged, sep))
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
