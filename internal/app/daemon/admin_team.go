package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type adminTeamProjectSummary struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	ChatID           string             `json:"chatId"`
	LeaderRoleID     string             `json:"leaderRoleId"`
	WorkspaceRoot    string             `json:"workspaceRoot"`
	Status           team.ProjectStatus `json:"status"`
	ActiveRuns       int                `json:"activeRuns"`
	OpenTasks        int                `json:"openTasks"`
	PendingDecisions int                `json:"pendingDecisions"`
	MembersCount     int                `json:"membersCount"`
	UpdatedAt        time.Time          `json:"updatedAt"`
}

type adminTeamOverviewResponse struct {
	Roles      []team.Role               `json:"roles"`
	Projects   []adminTeamProjectSummary `json:"projects"`
	Archetypes []team.ArchetypePreset    `json:"archetypes"`
}

type adminTeamRoleWriteRequest struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Archetype         string `json:"archetype"`
	IsLeader          bool   `json:"isLeader"`
	ReviewerIsolation bool   `json:"reviewerIsolation"`
	Specialties       string `json:"specialties"`
	MaxConcurrency    int    `json:"maxConcurrency"`
	Responsibilities  string `json:"responsibilities"`
	SystemPrompt      string `json:"systemPrompt"`
	DirectChatEnabled bool   `json:"directChatEnabled"`
	Backend           string `json:"backend"`
	ModelProfile      string `json:"modelProfile"`
	GatewayID         string `json:"gatewayId"`
}

type adminTeamRoleResponse struct {
	Role team.Role `json:"role"`
}

type adminTeamProjectResponse struct {
	Project adminTeamProjectSummary `json:"project"`
}

type adminTeamProjectWorkspaceRequest struct {
	WorkspaceRoot string `json:"workspaceRoot"`
}

func (a *App) activeTeamRuntime() *TeamRuntime {
	if a == nil {
		return nil
	}
	a.teamRuntimeMu.Lock()
	defer a.teamRuntimeMu.Unlock()
	return a.teamRuntime
}

func (a *App) requireTeamRuntime(w http.ResponseWriter) (*TeamRuntime, bool) {
	tr := a.activeTeamRuntime()
	if tr == nil || tr.Store == nil || tr.Coordinator == nil {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{
			Code:    "team_runtime_unavailable",
			Message: "团队协作运行时未启用。",
		})
		return nil, false
	}
	return tr, true
}

func (a *App) handleAdminTeamOverview(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	ctx := r.Context()
	roles, err := tr.Store.ListRoles(ctx)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "team_roles_query_failed",
			Message: "读取团队角色列表失败。",
			Details: err.Error(),
		})
		return
	}
	if roles == nil {
		roles = []team.Role{}
	}
	projects, err := tr.Store.ListProjects(ctx)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "team_projects_query_failed",
			Message: "读取群协作项目列表失败。",
			Details: err.Error(),
		})
		return
	}
	summaries := make([]adminTeamProjectSummary, 0, len(projects))
	for _, proj := range projects {
		summary, sErr := buildAdminTeamProjectSummary(ctx, tr.Store, proj)
		if sErr != nil {
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "team_project_summary_failed",
				Message: "读取项目统计失败。",
				Details: sErr.Error(),
			})
			return
		}
		summaries = append(summaries, summary)
	}
	writeJSON(w, http.StatusOK, adminTeamOverviewResponse{
		Roles:      roles,
		Projects:   summaries,
		Archetypes: team.BuiltinArchetypes(),
	})
}

func (a *App) handleAdminTeamRoleCreate(w http.ResponseWriter, r *http.Request) {
	a.handleAdminTeamRoleUpsert(w, r, "")
}

func (a *App) handleAdminTeamRoleUpdate(w http.ResponseWriter, r *http.Request) {
	roleID := strings.TrimSpace(r.PathValue("id"))
	if roleID == "" {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "缺少角色 ID。",
		})
		return
	}
	a.handleAdminTeamRoleUpsert(w, r, roleID)
}

func (a *App) handleAdminTeamRoleUpsert(w http.ResponseWriter, r *http.Request, pathRoleID string) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	var req adminTeamRoleWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "请求格式不正确。",
			Details: err.Error(),
		})
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_role_name",
			Message: "请填写同事角色名称。",
		})
		return
	}
	parsedBackend, ok := normalizeTeamRoleBackend(req.Backend)
	if !ok {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_role_backend",
			Message: "请选择受支持的对话后端（codex / claude / opencode / antigravity / deepseek）。",
		})
		return
	}
	backend := string(parsedBackend)

	ctx := r.Context()
	var existing *team.Role
	roleID := strings.TrimSpace(pathRoleID)
	if roleID != "" {
		found, err := tr.Store.GetRole(ctx, roleID)
		if errors.Is(err, team.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, apiError{
				Code:    "role_not_found",
				Message: "未找到指定的团队角色。",
			})
			return
		}
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "role_lookup_failed",
				Message: "读取团队角色失败。",
				Details: err.Error(),
			})
			return
		}
		existing = &found
	} else {
		roleID = strings.TrimSpace(req.ID)
		if roleID == "" {
			roleID = team.NewID("role")
		}
	}

	gatewayID := strings.TrimSpace(req.GatewayID)
	if gatewayID != "" {
		other, err := tr.Store.GetRoleByGatewayID(ctx, gatewayID)
		if err == nil && other.ID != roleID {
			writeAPIError(w, http.StatusConflict, apiError{
				Code:    "gateway_already_bound",
				Message: fmt.Sprintf("该飞书机器人已绑定到其他同事角色（%s），每个同事角色需绑定独立机器人。", other.Name),
			})
			return
		}
		if err != nil && !errors.Is(err, team.ErrNotFound) {
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "role_lookup_failed",
				Message: "校验机器人绑定关系失败。",
				Details: err.Error(),
			})
			return
		}
	}
	botAppID, botOpenID := a.resolveTeamRoleBotIdentity(gatewayID)
	if existing != nil && gatewayID == strings.TrimSpace(existing.GatewayID) {
		if botAppID == "" {
			botAppID = existing.BotAppID
		}
		if botOpenID == "" {
			botOpenID = existing.BotOpenID
		}
	}

	archetype := strings.TrimSpace(req.Archetype)
	responsibilities := strings.TrimSpace(req.Responsibilities)
	if archetype != "" && responsibilities == "" {
		if preset, ok := team.LookupArchetype(archetype); ok {
			responsibilities = preset.Responsibilities
		}
	}

	toSave := team.Role{
		ID:                roleID,
		Name:              name,
		Archetype:         archetype,
		IsLeader:          req.IsLeader,
		ReviewerIsolation: req.ReviewerIsolation,
		Specialties:       strings.TrimSpace(req.Specialties),
		MaxConcurrency:    team.NormalizeMaxConcurrency(req.MaxConcurrency),
		Responsibilities:  responsibilities,
		SystemPrompt:      strings.TrimSpace(req.SystemPrompt),
		DirectChatEnabled: req.DirectChatEnabled,
		Backend:           backend,
		ModelProfile:      strings.TrimSpace(req.ModelProfile),
		GatewayID:         gatewayID,
		BotAppID:          botAppID,
		BotOpenID:         botOpenID,
	}
	if existing != nil {
		toSave.CreatedAt = existing.CreatedAt
	}

	saved, err := tr.Store.UpsertRole(ctx, toSave)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "role_save_failed",
			Message: "保存团队角色失败。",
			Details: err.Error(),
		})
		return
	}
	if tr.Carrier != nil {
		tr.Carrier.ReleaseRoleWarmCarriers(saved.ID)
	}
	writeJSON(w, http.StatusOK, adminTeamRoleResponse{Role: saved})
}

func (a *App) handleAdminTeamRoleDelete(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	roleID := strings.TrimSpace(r.PathValue("id"))
	if roleID == "" {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "缺少角色 ID。",
		})
		return
	}
	err := tr.Store.DeleteRole(r.Context(), roleID)
	if errors.Is(err, team.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, apiError{
			Code:    "role_not_found",
			Message: "未找到指定的团队角色。",
		})
		return
	}
	if errors.Is(err, team.ErrInvalidArgument) {
		writeAPIError(w, http.StatusConflict, apiError{
			Code:    "role_has_active_runs",
			Message: "该角色当前有任务正在执行，请先暂停或停止后再删除。",
			Details: err.Error(),
		})
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "role_delete_failed",
			Message: "删除团队角色失败。",
			Details: err.Error(),
		})
		return
	}
	if tr.Carrier != nil {
		tr.Carrier.ReleaseRoleWarmCarriers(roleID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleAdminTeamProjectPause(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	projectID := strings.TrimSpace(r.PathValue("id"))
	ctx := r.Context()
	if err := tr.Coordinator.PauseProject(ctx, projectID); err != nil {
		a.writeTeamProjectMutationError(w, "暂停项目失败。", err)
		return
	}
	a.writeTeamProjectSummaryResponse(w, ctx, tr.Store, projectID)
}

func (a *App) handleAdminTeamProjectResume(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	projectID := strings.TrimSpace(r.PathValue("id"))
	ctx := r.Context()
	if err := tr.Coordinator.ResumeProject(ctx, projectID); err != nil {
		a.writeTeamProjectMutationError(w, "恢复项目失败。", err)
		return
	}
	a.writeTeamProjectSummaryResponse(w, ctx, tr.Store, projectID)
}

func (a *App) handleAdminTeamProjectWorkspaceUpdate(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	projectID := strings.TrimSpace(r.PathValue("id"))
	var req adminTeamProjectWorkspaceRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "请求格式不正确。",
			Details: err.Error(),
		})
		return
	}
	workspaceRoot := strings.TrimSpace(req.WorkspaceRoot)
	ctx := r.Context()
	if workspaceRoot != "" {
		workspaceRoot = filepath.Clean(workspaceRoot)
		if vErr := team.ValidateWorkspacePath(ctx, workspaceRoot); vErr != nil {
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "invalid_workspace_path",
				Message: vErr.Error(),
			})
			return
		}
	}
	proj, err := tr.Store.UpdateProjectWorkspace(ctx, projectID, workspaceRoot, "")
	if err != nil {
		a.writeTeamProjectMutationError(w, "保存项目工作目录失败。", err)
		return
	}
	summary, err := buildAdminTeamProjectSummary(ctx, tr.Store, proj)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "team_project_summary_failed",
			Message: "读取项目统计失败。",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, adminTeamProjectResponse{Project: summary})
}

func (a *App) writeTeamProjectMutationError(w http.ResponseWriter, message string, err error) {
	if errors.Is(err, team.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, apiError{
			Code:    "project_not_found",
			Message: "未找到指定的群协作项目。",
		})
		return
	}
	if errors.Is(err, team.ErrInvalidArgument) {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: message,
			Details: err.Error(),
		})
		return
	}
	writeAPIError(w, http.StatusInternalServerError, apiError{
		Code:    "project_update_failed",
		Message: message,
		Details: err.Error(),
	})
}

func (a *App) writeTeamProjectSummaryResponse(w http.ResponseWriter, ctx context.Context, store *team.Store, projectID string) {
	proj, err := store.GetProject(ctx, projectID)
	if err != nil {
		a.writeTeamProjectMutationError(w, "读取项目详情失败。", err)
		return
	}
	summary, err := buildAdminTeamProjectSummary(ctx, store, proj)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "team_project_summary_failed",
			Message: "读取项目统计失败。",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, adminTeamProjectResponse{Project: summary})
}

func (a *App) resolveTeamRoleBotIdentity(gatewayID string) (botAppID, botOpenID string) {
	gatewayID = strings.TrimSpace(gatewayID)
	if gatewayID == "" {
		return "", ""
	}
	if loaded, err := a.loadAdminConfig(); err == nil {
		if runtimeCfg, ok := a.runtimeGatewayConfigFor(loaded.Config, gatewayID); ok {
			botAppID = strings.TrimSpace(runtimeCfg.AppID)
			botOpenID = strings.TrimSpace(runtimeCfg.BotOpenID)
		}
	}
	if botOpenID == "" {
		botOpenID = strings.TrimSpace(a.feishuFactBotOpenID(gatewayID))
	}
	return botAppID, botOpenID
}

func normalizeTeamRoleBackend(backend string) (agentproto.Backend, bool) {
	if strings.TrimSpace(backend) == "" {
		return "", false
	}
	return agentproto.ParseBackend(agentproto.Backend(backend))
}

func buildAdminTeamProjectSummary(ctx context.Context, store *team.Store, proj team.Project) (adminTeamProjectSummary, error) {
	runs, err := store.ListActiveRuns(ctx, proj.ID)
	if err != nil {
		return adminTeamProjectSummary{}, err
	}
	tasks, err := store.ListTasks(ctx, proj.ID)
	if err != nil {
		return adminTeamProjectSummary{}, err
	}
	openTasks := 0
	for _, t := range tasks {
		if !team.IsTerminalTaskStatus(t.Status) {
			openTasks++
		}
	}
	decisions, err := store.ListPendingDecisions(ctx, proj.ID)
	if err != nil {
		return adminTeamProjectSummary{}, err
	}
	members, err := store.ListProjectMembers(ctx, proj.ID)
	if err != nil {
		return adminTeamProjectSummary{}, err
	}
	return adminTeamProjectSummary{
		ID:               proj.ID,
		Name:             proj.Name,
		ChatID:           proj.ChatID,
		LeaderRoleID:     proj.LeaderRoleID,
		WorkspaceRoot:    proj.WorkspaceRoot,
		Status:           proj.Status,
		ActiveRuns:       len(runs),
		OpenTasks:        openTasks,
		PendingDecisions: len(decisions),
		MembersCount:     len(members),
		UpdatedAt:        proj.UpdatedAt,
	}, nil
}
