package daemon

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func backendUpgradeAffectsInstance(backend agentproto.Backend, inst *state.InstanceRecord) bool {
	if inst == nil || state.InstanceIsRemote(inst) {
		return false
	}
	target := normalizeDaemonBackend(backend)
	instBackend := normalizeDaemonBackend(inst.Backend)
	if instBackend != target {
		return false
	}
	if target == agentproto.BackendCodex {
		return !state.IsVSCodeOrDefaultSource(inst.Source)
	}
	return true
}

func (a *App) backendUpgradeAffectsInstanceIDLocked(backend agentproto.Backend, instanceID string) bool {
	if strings.TrimSpace(instanceID) == "" {
		return false
	}
	return backendUpgradeAffectsInstance(backend, a.service.Instance(instanceID))
}

func (a *App) backendUpgradeAffectsSurfaceLocked(backend agentproto.Backend, surface *state.SurfaceConsoleRecord) bool {
	if surface == nil {
		return false
	}
	if a.isRemoteNodeIDValue(a.surfaceTargetNodeIDLocked(surface)) {
		return false
	}
	target := normalizeDaemonBackend(backend)
	if instanceID := strings.TrimSpace(surface.AttachedInstanceID); instanceID != "" {
		if inst := a.service.Instance(instanceID); inst != nil {
			return backendUpgradeAffectsInstance(target, inst)
		}
	}
	return normalizeDaemonBackend(surface.Backend) == target
}

func (a *App) backendUpgradeAffectsSurfaceIDLocked(backend agentproto.Backend, surfaceID string) bool {
	if strings.TrimSpace(surfaceID) == "" {
		return false
	}
	return a.backendUpgradeAffectsSurfaceLocked(backend, a.service.Surface(surfaceID))
}

func standaloneCodexUpgradeAffectsInstance(inst *state.InstanceRecord) bool {
	return backendUpgradeAffectsInstance(agentproto.BackendCodex, inst)
}

func (a *App) standaloneCodexUpgradeAffectsInstanceIDLocked(instanceID string) bool {
	return a.backendUpgradeAffectsInstanceIDLocked(agentproto.BackendCodex, instanceID)
}

func (a *App) standaloneCodexUpgradeAffectsSurfaceLocked(surface *state.SurfaceConsoleRecord) bool {
	return a.backendUpgradeAffectsSurfaceLocked(agentproto.BackendCodex, surface)
}

func (a *App) standaloneCodexUpgradeAffectsSurfaceIDLocked(surfaceID string) bool {
	return a.backendUpgradeAffectsSurfaceIDLocked(agentproto.BackendCodex, surfaceID)
}
