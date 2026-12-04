package node

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func (a *Agent) handleRoleKitRequest(env nodehub.Envelope) (any, *nodehub.RPCError) {
	var req team.RoleKitRequest
	if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.RoleID) == "" {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: "role_id is required"}
	}
	home := filepath.Join(a.cfg.StateDir, "roles", sanitizeNodeToken(req.RoleID, "role"))
	if env.Method == nodehub.MethodRoleKitDelete {
		if err := team.DeleteRoleKitHomeEntry(home, req.Kind, req.Name); err != nil {
			if errors.Is(err, team.ErrInvalidArgument) {
				return nil, &nodehub.RPCError{Code: "INVALID_ARGUMENT", Message: err.Error()}
			}
			if errors.Is(err, team.ErrNotFound) {
				return nil, &nodehub.RPCError{Code: "NOT_FOUND", Message: err.Error()}
			}
			return nil, &nodehub.RPCError{Code: "ROLE_KIT_DELETE_FAILED", Message: err.Error()}
		}
	}
	return team.InspectRoleKitHome(home, req.RoleID), nil
}
