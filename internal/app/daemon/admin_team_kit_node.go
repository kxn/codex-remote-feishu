package daemon

import (
	"context"
	"errors"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

var teamRoleKitDispatchLocks sync.Map

// A template snapshot must not race the management operation deleting that template.
func lockTeamRoleKitDispatch(roleID string) func() {
	value, _ := teamRoleKitDispatchLocks.LoadOrStore(roleID, &sync.Mutex{})
	value.(*sync.Mutex).Lock()
	return value.(*sync.Mutex).Unlock
}

func (a *App) inspectTeamRoleKit(ctx context.Context, role team.Role, stateDir string) (team.RoleKitSnapshot, error) {
	if team.NormalizeNodeID(role.NodeID) == team.LocalNodeID {
		return team.InspectRoleKit(stateDir, role.ID), nil
	}
	nh := a.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(role.NodeID) {
		return team.RoleKitSnapshot{}, team.ErrNodeOffline
	}
	kit, err := nodehub.NewRemoteNodeProvider(role.NodeID, nh.Registry(), nh.BaseURL()).InspectRoleKit(ctx, role.ID)
	if err != nil {
		return team.RoleKitSnapshot{}, err
	}
	return *kit, nil
}

func (a *App) deleteTeamRoleKitEntry(ctx context.Context, role team.Role, stateDir, kind, name string) error {
	unlock := lockTeamRoleKitDispatch(role.ID)
	defer unlock()
	if team.NormalizeNodeID(role.NodeID) != team.LocalNodeID {
		// Remove the Hub-supplied template first so a failed or offline remote delete
		// cannot resurrect the deleted entry on the next prepare.
		hubErr := team.DeleteRoleKitHomeEntry(team.RoleHomeDir(stateDir, role.ID), kind, name)
		hubMissing := errors.Is(hubErr, team.ErrNotFound)
		if hubErr != nil && !hubMissing {
			return hubErr
		}
		nh := a.activeNodeHub()
		if nh == nil || !nh.Registry().IsOnline(role.NodeID) {
			return team.ErrNodeOffline
		}
		_, err := nodehub.NewRemoteNodeProvider(role.NodeID, nh.Registry(), nh.BaseURL()).DeleteRoleKitEntry(ctx, team.RoleKitRequest{RoleID: role.ID, Kind: kind, Name: name})
		if errors.Is(err, team.ErrNotFound) {
			if hubMissing {
				return err
			}
			return nil
		}
		return err
	}
	return team.DeleteRoleKitHomeEntry(team.RoleHomeDir(stateDir, role.ID), kind, name)
}
