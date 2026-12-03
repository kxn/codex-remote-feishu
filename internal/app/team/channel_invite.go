package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
)

const feishuMaxInviteBotsPerCall = 5

// ChatInviteResult mirrors the platform per-ID breakdown returned after
// attempting to add application bots to a Feishu group chat.
type ChatInviteResult struct {
	InvalidIDs         []string
	NotExistedIDs      []string
	PendingApprovalIDs []string
}

// ChatMemberInviter adds configured application bots into a Feishu group chat
// using one gateway's credentials (typically the project Leader's bot).
type ChatMemberInviter interface {
	AddChatBots(ctx context.Context, gatewayID, chatID string, botAppIDs []string) (ChatInviteResult, error)
}

type channelInvitePayload struct {
	Role  string   `json:"role"`
	Roles []string `json:"roles"`
}

// CandidateRoleView describes a configured team role not yet active in the current group.
type CandidateRoleView struct {
	RoleID         string `json:"roleId"`
	Name           string `json:"name"`
	Archetype      string `json:"archetype,omitempty"`
	ModelProfile   string `json:"modelProfile,omitempty"`
	Specialties    string `json:"specialties,omitempty"`
	MaxConcurrency int    `json:"maxConcurrency"`
	CanInvite      bool   `json:"canInvite"`
}

func (c *Coordinator) buildCandidateRoles(ctx context.Context, projectID string) []Role {
	if c == nil || c.store == nil {
		return nil
	}
	roles, err := c.store.ListRoles(ctx)
	if err != nil {
		return nil
	}
	members, _ := c.store.ListProjectMembers(ctx, projectID)
	activeSet := make(map[string]bool, len(members))
	for _, m := range members {
		if m.Status == MemberActive {
			activeSet[m.RoleID] = true
		}
	}
	candidates := make([]Role, 0, len(roles))
	for _, r := range roles {
		if activeSet[r.ID] {
			continue
		}
		candidates = append(candidates, r)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Name == candidates[j].Name {
			return candidates[i].ID < candidates[j].ID
		}
		return candidates[i].Name < candidates[j].Name
	})
	return candidates
}

func buildCandidateRoleViews(candidates []Role) []CandidateRoleView {
	out := make([]CandidateRoleView, 0, len(candidates))
	for _, r := range candidates {
		out = append(out, CandidateRoleView{
			RoleID:         r.ID,
			Name:           r.Name,
			Archetype:      r.Archetype,
			ModelProfile:   r.ModelProfile,
			Specialties:    r.Specialties,
			MaxConcurrency: r.EffectiveMaxConcurrency(),
			CanInvite:      strings.TrimSpace(r.BotAppID) != "",
		})
	}
	return out
}

func formatMemberJoinedNotice(role Role) string {
	extra := ""
	if spec := strings.TrimSpace(role.Specialties); spec != "" {
		extra = "｜专长：" + spec
	}
	return fmt.Sprintf("➕ **%s** 已加入本项目协作（并发上限 %d%s）。", role.Name, role.EffectiveMaxConcurrency(), extra)
}

func enqueueMemberJoinedNotice(ctx context.Context, coord *Coordinator, project Project, role Role, fallbackGW string) {
	if coord == nil || coord.store == nil {
		return
	}
	replyGW := firstNonEmptyTrimmed(role.GatewayID, fallbackGW)
	chatID := strings.TrimSpace(project.ChatID)
	if replyGW == "" || chatID == "" {
		return
	}
	payload, _ := json.Marshal(map[string]string{"text": formatMemberJoinedNotice(role)})
	if _, err := coord.store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID:   replyGW,
		ChatID:      chatID,
		MsgKind:     OutboxKindText,
		PayloadJSON: string(payload),
	}); err == nil && coord.outbox != nil {
		coord.outbox.Wake()
	}
}

func parseInviteRoleRefs(req channelInvitePayload) []string {
	var refs []string
	seen := map[string]bool{}
	add := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			t := strings.TrimSpace(part)
			if t == "" || seen[t] {
				continue
			}
			seen[t] = true
			refs = append(refs, t)
		}
	}
	for _, r := range req.Roles {
		add(r)
	}
	add(req.Role)
	return refs
}

func resolveRoleRef(ref string, roles []Role) (Role, bool) {
	trimmed := strings.TrimSpace(ref)
	for _, r := range roles {
		if r.ID == trimmed {
			return r, true
		}
	}
	for _, r := range roles {
		if strings.TrimSpace(r.Name) == trimmed {
			return r, true
		}
	}
	for _, r := range roles {
		if strings.EqualFold(strings.TrimSpace(r.Name), trimmed) {
			return r, true
		}
	}
	return Role{}, false
}

func inviteRoleSummary(role Role) map[string]any {
	return map[string]any{
		"roleId":         role.ID,
		"name":           role.Name,
		"archetype":      role.Archetype,
		"botAppId":       role.BotAppID,
		"specialties":    role.Specialties,
		"maxConcurrency": role.EffectiveMaxConcurrency(),
	}
}

func classifyChannelInviteError(err error) (reason, manualHint string) {
	if err == nil {
		return "", ""
	}
	var blockedErr *feishu.PermissionBlockedError
	if errors.As(err, &blockedErr) && blockedErr != nil {
		return "missing_permission", "请提醒用户在飞书群手动拉入对应机器人，并到管理后台「机器人 -> 权限检查」复制全量权限 JSON 为负责人补齐 im:chat.members:write_only 权限。"
	}
	if _, ok := feishu.ExtractPermissionGap(err); ok {
		return "missing_permission", "请提醒用户在飞书群手动拉入对应机器人，并到管理后台「机器人 -> 权限检查」复制全量权限 JSON 为负责人补齐 im:chat.members:write_only 权限。"
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		switch apiErr.Code {
		case 232014, 232033, 232005, 232002, 232006:
			return "group_invite_restricted", "当前飞书群可能开启了「仅群主和群管理员可添加群成员」，请提醒用户在群里手动拉入对应机器人，或将负责人设为群管理员。"
		case 232019:
			return "rate_limited", "触发飞书拉人频控，请稍后重试或请用户手动拉入。"
		case 99991672, 99991663, 99991664, 99991668:
			return "missing_permission", "请提醒用户在飞书群手动拉入对应机器人，并到管理后台「机器人 -> 权限检查」复制全量权限 JSON 为负责人补齐 im:chat.members:write_only 权限。"
		}
		if apiErr.StatusCode == http.StatusForbidden || len(apiErr.PermissionViolations) > 0 {
			return "missing_permission", "请提醒用户在飞书群手动拉入对应机器人，并到管理后台「机器人 -> 权限检查」复制全量权限 JSON 为负责人补齐 im:chat.members:write_only 权限。"
		}
		if apiErr.StatusCode == http.StatusTooManyRequests {
			return "rate_limited", "触发飞书拉人频控，请稍后重试或请用户手动拉入。"
		}
	}
	return "invite_failed", "自动拉入飞书群失败，请提醒用户在群里手动添加对应机器人。"
}

func stringSetFromSlice(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, s := range items {
		if t := strings.TrimSpace(s); t != "" {
			out[t] = true
		}
	}
	return out
}

func handleChannelInvite(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	if !caller.Role.IsLeader {
		writeJSONError(w, http.StatusForbidden, "leader_only", "仅项目负责人可自动邀请成员入群")
		return
	}
	var req channelInvitePayload
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	refs := parseInviteRoleRefs(req)
	if len(refs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "missing_roles", "missing --role parameter")
		return
	}

	ctx := r.Context()
	roles, err := coord.store.ListRoles(ctx)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "roles_query_failed", err.Error())
		return
	}
	members, err := coord.store.ListProjectMembers(ctx, caller.Project.ID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "members_query_failed", err.Error())
		return
	}
	activeSet := make(map[string]bool, len(members))
	for _, m := range members {
		if m.Status == MemberActive {
			activeSet[m.RoleID] = true
		}
	}

	var (
		notFound         []string
		alreadyInChannel []map[string]any
		missingBotApp    []map[string]any
		toInvite         []Role
	)
	seenToInvite := map[string]bool{}
	seenAlready := map[string]bool{}
	seenMissingBot := map[string]bool{}

	for _, ref := range refs {
		role, ok := resolveRoleRef(ref, roles)
		if !ok {
			notFound = append(notFound, ref)
			continue
		}
		if activeSet[role.ID] {
			if !seenAlready[role.ID] {
				seenAlready[role.ID] = true
				alreadyInChannel = append(alreadyInChannel, inviteRoleSummary(role))
			}
			continue
		}
		if strings.TrimSpace(role.BotAppID) == "" {
			if !seenMissingBot[role.ID] {
				seenMissingBot[role.ID] = true
				missingBotApp = append(missingBotApp, inviteRoleSummary(role))
			}
			continue
		}
		if !seenToInvite[role.ID] {
			seenToInvite[role.ID] = true
			toInvite = append(toInvite, role)
		}
	}

	if len(toInvite) == 0 {
		if len(alreadyInChannel) > 0 {
			writeJSONOK(w, map[string]any{
				"ok":               true,
				"fallbackRequired": len(missingBotApp) > 0,
				"invited":          []map[string]any{},
				"alreadyInChannel": alreadyInChannel,
				"notFound":         notFound,
				"missingBotApp":    missingBotApp,
			})
			return
		}
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{
			"ok":            false,
			"error":         "no_invitable_roles",
			"message":       "未找到可自动拉入的角色（可能角色不存在或尚未绑定飞书机器人）",
			"notFound":      notFound,
			"missingBotApp": missingBotApp,
		})
		return
	}

	chatID := strings.TrimSpace(caller.Project.ChatID)
	leaderGW := strings.TrimSpace(caller.Role.GatewayID)
	if coord.cfg.MemberInviter == nil || chatID == "" || leaderGW == "" {
		w.Header().Set("X-Team-Activity-Skip", "1")
		writeJSONOK(w, map[string]any{
			"ok":               false,
			"fallbackRequired": true,
			"reason":           "inviter_unavailable",
			"detail":           "当前运行环境未挂载飞书拉人能力，或项目未绑定飞书群/负责人网关",
			"manualActionHint": "请提醒用户在飞书群里手动拉入所需机器人成员。",
			"invited":          []map[string]any{},
			"alreadyInChannel": alreadyInChannel,
			"notFound":         notFound,
			"missingBotApp":    missingBotApp,
		})
		return
	}

	var (
		invited         []map[string]any
		pendingApproval []map[string]any
		invalidRoles    []map[string]any
	)
	for i := 0; i < len(toInvite); i += feishuMaxInviteBotsPerCall {
		end := i + feishuMaxInviteBotsPerCall
		if end > len(toInvite) {
			end = len(toInvite)
		}
		chunk := toInvite[i:end]
		botAppIDs := make([]string, 0, len(chunk))
		for _, role := range chunk {
			botAppIDs = append(botAppIDs, strings.TrimSpace(role.BotAppID))
		}
		res, invErr := coord.cfg.MemberInviter.AddChatBots(ctx, leaderGW, chatID, botAppIDs)
		if invErr != nil {
			reason, manualHint := classifyChannelInviteError(invErr)
			failedRoles := make([]map[string]any, 0, len(toInvite)-i)
			for _, rem := range toInvite[i:] {
				failedRoles = append(failedRoles, inviteRoleSummary(rem))
			}
			w.Header().Set("X-Team-Activity-Skip", "1")
			writeJSONOK(w, map[string]any{
				"ok":               false,
				"fallbackRequired": true,
				"reason":           reason,
				"detail":           invErr.Error(),
				"manualActionHint": manualHint,
				"invited":          invited,
				"failedRoles":      failedRoles,
				"alreadyInChannel": alreadyInChannel,
				"notFound":         notFound,
				"missingBotApp":    missingBotApp,
			})
			return
		}
		pendingSet := stringSetFromSlice(res.PendingApprovalIDs)
		invalidSet := stringSetFromSlice(res.InvalidIDs)
		notExistedSet := stringSetFromSlice(res.NotExistedIDs)

		for _, role := range chunk {
			appID := strings.TrimSpace(role.BotAppID)
			if pendingSet[appID] {
				pendingApproval = append(pendingApproval, inviteRoleSummary(role))
				continue
			}
			if invalidSet[appID] || notExistedSet[appID] {
				invalidRoles = append(invalidRoles, inviteRoleSummary(role))
				continue
			}
			if _, uErr := coord.store.UpsertProjectMember(ctx, ProjectMember{
				ProjectID: caller.Project.ID,
				RoleID:    role.ID,
				Status:    MemberActive,
			}); uErr != nil {
				writeJSONError(w, http.StatusInternalServerError, "member_upsert_failed", uErr.Error())
				return
			}
			if coord.workspaces != nil && NormalizeNodeID(role.NodeID) == LocalNodeID {
				if wt, wErr := coord.workspaces.EnsureMemberWorkspace(ctx, caller.Project, role.ID); wErr == nil && strings.TrimSpace(wt) != "" {
					_ = coord.store.UpdateMemberSessionAndWorktree(ctx, caller.Project.ID, role.ID, "", wt)
				}
			}
			enqueueMemberJoinedNotice(ctx, coord, caller.Project, role, leaderGW)
			coord.NotifyStatusCard(caller.Project.ID, true)
			invited = append(invited, inviteRoleSummary(role))
		}
	}

	fallbackRequired := len(pendingApproval) > 0 || len(invalidRoles) > 0 || len(missingBotApp) > 0
	ok := len(invited) > 0 || (len(alreadyInChannel) > 0 && len(pendingApproval) == 0 && len(invalidRoles) == 0)
	manualHint := ""
	if len(pendingApproval) > 0 {
		manualHint = "目标群聊开启了入群审批，请提醒群主/管理员通过入群申请，或手动将对应机器人拉入群聊。"
	} else if len(invalidRoles) > 0 {
		manualHint = "飞书返回部分目标机器人 App ID 无效或未开启机器人能力，请检查后台机器人配置或由用户手动拉入。"
	} else if len(missingBotApp) > 0 {
		manualHint = "部分角色尚未在管理后台绑定飞书机器人（缺少 BotAppID），请提醒用户在后台绑定后再拉入。"
	}

	writeJSONOK(w, map[string]any{
		"ok":               ok,
		"fallbackRequired": fallbackRequired,
		"manualActionHint": manualHint,
		"invited":          invited,
		"alreadyInChannel": alreadyInChannel,
		"pendingApproval":  pendingApproval,
		"invalidRoles":     invalidRoles,
		"missingBotApp":    missingBotApp,
		"notFound":         notFound,
	})
}
