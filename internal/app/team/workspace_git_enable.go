package team

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// WorkspaceGitEnabler lets the project Leader upgrade a project's workspace to
// a Git repository + Hub bare Git Relay on demand.
type WorkspaceGitEnabler func(ctx context.Context, projectID, rawPath string) (Project, string, error)

// SanitizePathToken exposes safe filesystem token normalization for callers outside package team.
func SanitizePathToken(raw, fallback string) string {
	return sanitizePathToken(raw, fallback)
}

func (c *Coordinator) SetWorkspaceGitEnabler(fn WorkspaceGitEnabler) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.workspaceGitEnabler = fn
	c.mu.Unlock()
}

func (c *Coordinator) EnableProjectGitWorkspace(ctx context.Context, projectID, rawPath string) (Project, string, error) {
	if c == nil || c.store == nil {
		return Project{}, "", fmt.Errorf("coordinator unavailable")
	}
	c.mu.Lock()
	fn := c.workspaceGitEnabler
	c.mu.Unlock()
	if fn == nil {
		return Project{}, "", fmt.Errorf("workspace git enabler unavailable")
	}
	return fn(ctx, projectID, rawPath)
}

func registerWorkspaceGitRoutes(mux *http.ServeMux, withCaller func(func(http.ResponseWriter, *http.Request, callerContext)) http.HandlerFunc, coord *Coordinator) {
	mux.HandleFunc("POST /api/team/v1/workspace/enable-git", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		isLeader := caller.Role.ID == caller.Project.LeaderRoleID || caller.Role.IsLeader
		if !isLeader || caller.Auth.IsTemporaryHelper {
			writeJSONError(w, http.StatusForbidden, "leader_only", "only the project leader can run workspace enable-git")
			return
		}
		var req struct {
			Path string `json:"path"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		wasEnabled := strings.TrimSpace(caller.Project.GitRelayBareDir) != ""
		proj, notice, err := coord.EnableProjectGitWorkspace(r.Context(), caller.Project.ID, strings.TrimSpace(req.Path))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "enable_git_failed", err.Error())
			return
		}
		coord.ClearWorkspaceUnavailableNotice(caller.Project.ID)
		writeJSONOK(w, map[string]any{
			"ok":              true,
			"alreadyEnabled":  wasEnabled && strings.TrimSpace(proj.GitRelayBareDir) != "",
			"workspaceRoot":   proj.WorkspaceRoot,
			"gitRelayBareDir": proj.GitRelayBareDir,
			"notice":          notice,
		})
	}))
}
