package daemon

import (
	"errors"
	"net/http"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

type adminTeamRoleKitResponse struct {
	Kit team.RoleKitSnapshot `json:"kit"`
}

func (a *App) resolveRoleKitTarget(w http.ResponseWriter, r *http.Request) (*TeamRuntime, team.Role, string, bool) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return nil, team.Role{}, "", false
	}
	roleID := strings.TrimSpace(r.PathValue("id"))
	if roleID == "" {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "缺少角色 ID。",
		})
		return nil, team.Role{}, "", false
	}
	role, err := tr.Store.GetRole(r.Context(), roleID)
	if errors.Is(err, team.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, apiError{
			Code:    "role_not_found",
			Message: "未找到指定的团队角色。",
		})
		return nil, team.Role{}, "", false
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "role_lookup_failed",
			Message: "读取团队角色失败。",
			Details: err.Error(),
		})
		return nil, team.Role{}, "", false
	}
	stateDir := ""
	if tr.Workspaces != nil {
		stateDir = strings.TrimSpace(tr.Workspaces.StateDir())
	}
	if stateDir == "" {
		stateDir = strings.TrimSpace(a.headlessRuntime.Paths.StateDir)
	}
	if stateDir == "" {
		stateDir = "."
	}
	return tr, role, stateDir, true
}

func (a *App) handleAdminTeamRoleKitGet(w http.ResponseWriter, r *http.Request) {
	_, role, stateDir, ok := a.resolveRoleKitTarget(w, r)
	if !ok {
		return
	}
	kit, err := a.inspectTeamRoleKit(r.Context(), role, stateDir)
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{Code: "role_kit_unavailable", Message: "无法读取执行节点的角色专属技能与工具。", Details: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, adminTeamRoleKitResponse{Kit: kit})
}

func (a *App) handleAdminTeamRoleKitDeleteSkill(w http.ResponseWriter, r *http.Request) {
	a.handleAdminTeamRoleKitDelete(w, r, true)
}

func (a *App) handleAdminTeamRoleKitDeleteTool(w http.ResponseWriter, r *http.Request) {
	a.handleAdminTeamRoleKitDelete(w, r, false)
}

func (a *App) handleAdminTeamRoleKitDelete(w http.ResponseWriter, r *http.Request, isSkill bool) {
	tr, role, stateDir, ok := a.resolveRoleKitTarget(w, r)
	if !ok {
		return
	}
	entryName := strings.TrimSpace(r.PathValue("name"))
	kind := "bin"
	if isSkill {
		kind = "skills"
	}
	err := a.deleteTeamRoleKitEntry(r.Context(), role, stateDir, kind, entryName)
	if errors.Is(err, team.ErrInvalidArgument) {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_kit_entry",
			Message: "非法的技能或工具名称。",
		})
		return
	}
	if errors.Is(err, team.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, apiError{
			Code:    "kit_entry_not_found",
			Message: "未找到指定的技能或工具。",
		})
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "kit_delete_failed",
			Message: "删除角色专属技能或工具失败。",
			Details: err.Error(),
		})
		return
	}
	if tr.Carrier != nil {
		tr.Carrier.ReleaseRoleWarmCarriers(role.ID)
	}
	kit, err := a.inspectTeamRoleKit(r.Context(), role, stateDir)
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{Code: "role_kit_unavailable", Message: "删除后无法重新读取执行节点的角色专属技能与工具。", Details: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, adminTeamRoleKitResponse{Kit: kit})
}
