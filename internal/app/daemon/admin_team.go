package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type adminTeamProjectSummary struct {
	ID                     string             `json:"id"`
	Name                   string             `json:"name"`
	ChatID                 string             `json:"chatId"`
	LeaderRoleID           string             `json:"leaderRoleId"`
	WorkspaceRoot          string             `json:"workspaceRoot"`
	PrimaryWorkspaceNodeID string             `json:"primaryWorkspaceNodeId,omitempty"`
	GitRelayBareDir        string             `json:"gitRelayBareDir,omitempty"`
	SeedObjectID           string             `json:"seedObjectId,omitempty"`
	Status                 team.ProjectStatus `json:"status"`
	ActiveRuns             int                `json:"activeRuns"`
	OpenTasks              int                `json:"openTasks"`
	PendingDecisions       int                `json:"pendingDecisions"`
	MembersCount           int                `json:"membersCount"`
	UpdatedAt              time.Time          `json:"updatedAt"`
}

type adminTeamOverviewResponse struct {
	Roles      []team.Role               `json:"roles"`
	Projects   []adminTeamProjectSummary `json:"projects"`
	Archetypes []team.ArchetypePreset    `json:"archetypes"`
	Nodes      []adminNodeSummary        `json:"nodes"`
}

type adminTeamRoleWriteRequest struct {
	ID                     string `json:"id"`
	Name                   string `json:"name"`
	Archetype              string `json:"archetype"`
	IsLeader               bool   `json:"isLeader"`
	ReviewerIsolation      bool   `json:"reviewerIsolation"`
	PlanBeforeEdit         bool   `json:"planBeforeEdit"`
	Specialties            string `json:"specialties"`
	MaxConcurrency         int    `json:"maxConcurrency"`
	Responsibilities       string `json:"responsibilities"`
	SystemPrompt           string `json:"systemPrompt"`
	DirectChatEnabled      bool   `json:"directChatEnabled"`
	Backend                string `json:"backend"`
	ModelProfile           string `json:"modelProfile"`
	NodeID                 string `json:"nodeId"`
	ModelSource            string `json:"modelSource"`
	LocalProfileName       string `json:"localProfileName"`
	HubProviderID          string `json:"hubProviderId"`
	ConfirmResetSingleChat bool   `json:"confirmResetSingleChat"`
	GatewayID              string `json:"gatewayId"`
}

type adminTeamRoleResponse struct {
	Role team.Role `json:"role"`
}

type adminTeamProjectResponse struct {
	Project adminTeamProjectSummary `json:"project"`
}

type adminTeamProjectWorkspaceRequest struct {
	WorkspaceRoot          string `json:"workspaceRoot"`
	PrimaryWorkspaceNodeID string `json:"primaryWorkspaceNodeId,omitempty"`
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
	nodes, nErr := a.buildAdminNodeSummaries(ctx, tr.Store)
	if nErr != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "nodes_query_failed",
			Message: "读取节点列表失败。",
			Details: nErr.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, adminTeamOverviewResponse{
		Roles:      roles,
		Projects:   summaries,
		Archetypes: team.BuiltinArchetypes(),
		Nodes:      nodes,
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
	nodeID := team.NormalizeNodeID(req.NodeID)
	if nodeID != team.LocalNodeID {
		if _, err := tr.Store.GetNode(ctx, nodeID); err != nil {
			if errors.Is(err, team.ErrNotFound) {
				writeAPIError(w, http.StatusBadRequest, apiError{
					Code:    "invalid_role_node",
					Message: fmt.Sprintf("指定的执行节点 %q 不存在。", nodeID),
				})
				return
			}
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "node_lookup_failed",
				Message: "读取节点信息失败。",
				Details: err.Error(),
			})
			return
		}
	}
	if installed, reason, checkErr := a.isBackendInstalledOnNode(ctx, nodeID, backend); checkErr != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "node_capability_check_failed",
			Message: "校验证节点后端可用性失败。",
			Details: checkErr.Error(),
		})
		return
	} else if !installed {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "node_backend_not_installed",
			Message: reason,
		})
		return
	}

	rawModelSource := strings.ToLower(strings.TrimSpace(req.ModelSource))
	if rawModelSource != "" && rawModelSource != team.ModelSourceNodeLocal && rawModelSource != team.ModelSourceHubDispatch {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_model_source",
			Message: "modelSource 仅支持 node_local 或 hub_dispatch。",
		})
		return
	}
	modelSource := team.NormalizeModelSource(rawModelSource)
	hubProviderID := strings.TrimSpace(req.HubProviderID)
	if modelSource == team.ModelSourceHubDispatch {
		loaded, cfgErr := a.loadAdminConfig()
		var cfg config.AppConfig
		if cfgErr == nil {
			cfg = loaded.Config
		}
		if code, msg := validateHubDispatchedProvider(cfg, backend, hubProviderID); code != "" {
			writeAPIError(w, http.StatusBadRequest, apiError{Code: code, Message: msg})
			return
		}
	}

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
		// Require explicit confirmation when binding a bot that previously held free single-chat state,
		// and always clear any orphan room primary / capability state even when sessionCount == 0.
		if existing == nil || canonicalGatewayID(existing.GatewayID) != canonicalGatewayID(gatewayID) {
			sessionCount, workspaces := a.inspectSingleChatGatewayState(gatewayID)
			if sessionCount > 0 && !req.ConfirmResetSingleChat {
				writeAPIError(w, http.StatusConflict, apiError{
					Code:    "confirm_reset_single_chat_required",
					Message: "该机器人曾运行过传统自由单聊模式。将其绑定为团队角色后，将清理并作废原有的飞书单聊会话绑定、选型缓存与旧交互卡片（磁盘上的 CLI 原始会话文件会保留不删除），并永久禁用自由单聊模式切回。请确认继续。",
					Details: map[string]any{
						"sessionCount": sessionCount,
						"workspaces":   workspaces,
					},
				})
				return
			}
			if err := a.resetSingleChatGatewayState(gatewayID); err != nil {
				writeAPIError(w, http.StatusInternalServerError, apiError{
					Code:    "single_chat_reset_failed",
					Message: "清理旧单聊绑定状态失败。",
					Details: err.Error(),
				})
				return
			}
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

	bindingGeneration := 1
	if existing != nil {
		bindingGeneration = existing.BindingGeneration
		if bindingGeneration <= 0 {
			bindingGeneration = 1
		}
		if canonicalGatewayID(existing.GatewayID) != canonicalGatewayID(gatewayID) {
			bindingGeneration++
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
		PlanBeforeEdit:    req.PlanBeforeEdit,
		Specialties:       strings.TrimSpace(req.Specialties),
		MaxConcurrency:    team.NormalizeMaxConcurrency(req.MaxConcurrency),
		Responsibilities:  responsibilities,
		SystemPrompt:      strings.TrimSpace(req.SystemPrompt),
		DirectChatEnabled: req.DirectChatEnabled,
		Backend:           backend,
		ModelProfile:      strings.TrimSpace(req.ModelProfile),
		NodeID:            nodeID,
		ModelSource:       modelSource,
		LocalProfileName:  strings.TrimSpace(req.LocalProfileName),
		HubProviderID:     hubProviderID,
		BindingGeneration: bindingGeneration,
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
	if existing != nil {
		nodeChanged := team.NormalizeNodeID(existing.NodeID) != team.NormalizeNodeID(saved.NodeID)
		backendChanged := !strings.EqualFold(strings.TrimSpace(existing.Backend), strings.TrimSpace(saved.Backend))
		if nodeChanged || backendChanged {
			if tr.RoleDM != nil {
				tr.RoleDM.InvalidateRoleSessions(saved.ID, nodeChanged)
			}
		}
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
	workspaceSpec := strings.TrimSpace(req.WorkspaceRoot)
	if workspaceSpec != "" && strings.TrimSpace(req.PrimaryWorkspaceNodeID) != "" {
		nodePrefix, rawPath := team.ParseNodeWorkspaceSpec(workspaceSpec)
		if nodePrefix == team.LocalNodeID && !strings.HasPrefix(workspaceSpec, team.LocalNodeID+":") {
			workspaceSpec = team.FormatNodeWorkspaceSpec(req.PrimaryWorkspaceNodeID, rawPath)
		}
	}
	ctx := r.Context()
	proj, _, err := a.bindProjectWorkspace(ctx, projectID, workspaceSpec)
	if err != nil {
		if errors.Is(err, team.ErrNotFound) || errors.Is(err, team.ErrInvalidArgument) {
			a.writeTeamProjectMutationError(w, "保存项目工作目录失败。", err)
			return
		}
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_workspace_path",
			Message: err.Error(),
		})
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

func validateHubDispatchedProvider(cfg config.AppConfig, backend, hubProviderID string) (string, string) {
	if backend == string(agentproto.BackendAntigravity) {
		return "ERR_OAUTH_DISPATCH_FORBIDDEN", "Antigravity 依赖本地 OAuth 与网关环境，禁止跨节点下发凭据（仅支持 node_local）。"
	}
	if hubProviderID == "" {
		return "ERR_OAUTH_DISPATCH_FORBIDDEN", "请选择已配置 API Key 的 Hub ModelProvider；禁止下发本机或 OAuth 凭据。"
	}
	for _, p := range cfg.ModelProviders {
		if strings.TrimSpace(p.ID) == hubProviderID {
			if strings.TrimSpace(p.APIKey) == "" {
				return "ERR_OAUTH_DISPATCH_FORBIDDEN", "所选 ModelProvider 未配置 API Key，禁止下发至远端节点。"
			}
			if !config.ModelProviderSupportsBackend(p.Protocol, backend) {
				return "provider_backend_incompatible", fmt.Sprintf(
					"所选 ModelProvider（协议 %q）与后端 %s 不兼容，请选择兼容协议的 API Key Provider。",
					p.Protocol, backend,
				)
			}
			return "", ""
		}
	}
	return "ERR_OAUTH_DISPATCH_FORBIDDEN", fmt.Sprintf("未找到可用于 API Key 下发的 ModelProvider %q（OAuth 账号禁止下发）。", hubProviderID)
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
		ID:                     proj.ID,
		Name:                   proj.Name,
		ChatID:                 proj.ChatID,
		LeaderRoleID:           proj.LeaderRoleID,
		WorkspaceRoot:          proj.WorkspaceRoot,
		PrimaryWorkspaceNodeID: team.NormalizeNodeID(proj.PrimaryWorkspaceNodeID),
		GitRelayBareDir:        proj.GitRelayBareDir,
		SeedObjectID:           proj.SeedObjectID,
		Status:                 proj.Status,
		ActiveRuns:             len(runs),
		OpenTasks:              openTasks,
		PendingDecisions:       len(decisions),
		MembersCount:           len(members),
		UpdatedAt:              proj.UpdatedAt,
	}, nil
}
