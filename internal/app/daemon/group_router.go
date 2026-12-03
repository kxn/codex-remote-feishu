package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
)

// GroupActionHandler handles inbound Feishu group chat actions outside the
// single-chat daemon lock so group collaboration pipelines stay isolated from p2p.
type GroupActionHandler interface {
	HandleGroupAction(ctx context.Context, action control.Action) *feishu.ActionResult
}

// SetGroupActionHandler installs the group chat action handler.
func (a *App) SetGroupActionHandler(h GroupActionHandler) {
	a.groupHandlerMu.Lock()
	defer a.groupHandlerMu.Unlock()
	a.groupHandler = h
}

func (a *App) groupActionHandler() GroupActionHandler {
	a.groupHandlerMu.RLock()
	defer a.groupHandlerMu.RUnlock()
	return a.groupHandler
}

func isGroupAction(action control.Action) bool {
	if action.Kind == control.ActionFeishuBotAddedToGroup ||
		action.Kind == control.ActionFeishuBotRemovedFromGroup ||
		action.Kind == control.ActionTeamDecision ||
		action.Kind == control.ActionTeamStatusControl {
		return true
	}
	ref, ok := feishuidentity.ParseSurfaceRef(action.SurfaceSessionID)
	return ok && ref.IsChat()
}

func isTeamOnlyGroupAction(kind control.ActionKind) bool {
	return kind == control.ActionTeamDecision ||
		kind == control.ActionTeamStatusControl ||
		kind == control.ActionFeishuBotRemovedFromGroup
}

func groupActionChatID(action control.Action) string {
	if chatID := strings.TrimSpace(action.ChatID); chatID != "" {
		return chatID
	}
	if ref, ok := feishuidentity.ParseSurfaceRef(action.SurfaceSessionID); ok && ref.IsChat() {
		return strings.TrimSpace(ref.ScopeID)
	}
	return ""
}

func groupActionGatewayID(action control.Action) string {
	if gw := canonicalGatewayID(action.GatewayID); gw != "" {
		return gw
	}
	if ref, ok := feishuidentity.ParseSurfaceRef(action.SurfaceSessionID); ok {
		return canonicalGatewayID(ref.GatewayID)
	}
	return ""
}

type freeGroupConflict struct {
	WorkspaceKey         string
	PrimaryGatewayID     string
	UnboundGateways      []string
	HasWorkspaceConflict bool
}

func (a *App) tryRouteGroupAction(ctx context.Context, action control.Action) (*feishu.ActionResult, bool) {
	handler := a.groupActionHandler()
	if handler == nil {
		return nil, false
	}
	tr := a.activeTeamRuntime()
	// Compatibility / team-only fast path: never acquire a.mu when no Team Store is wired
	// or for team-exclusive callbacks/removals.
	if tr == nil || tr.Store == nil || isTeamOnlyGroupAction(action.Kind) {
		return handler.HandleGroupAction(ctx, action), true
	}
	if ctx == nil {
		ctx = context.Background()
	}

	chatID := groupActionChatID(action)
	gatewayID := groupActionGatewayID(action)

	// Case 1: The group already has an active AI Team Project -> strictly locked to Team mode.
	if chatID != "" {
		project, projErr := tr.Store.GetProjectByChatID(ctx, chatID)
		if projErr == nil {
			if gatewayID != "" {
				_, roleErr := tr.Store.GetRoleByGatewayID(ctx, gatewayID)
				if roleErr == nil {
					return handler.HandleGroupAction(ctx, action), true
				}
				if !errors.Is(roleErr, team.ErrNotFound) {
					log.Printf("group router role lookup failed (chat=%s gateway=%s): %v", chatID, gatewayID, roleErr)
					return nil, true
				}
			}
			if !a.shouldSuppressGroupModeNotice(ctx, tr.Store, action) {
				projectLabel := strings.TrimSpace(project.Name)
				if projectLabel == "" {
					projectLabel = project.ID
				}
				body := fmt.Sprintf(
					"当前群聊已处于 **AI 团队协作模式**（项目：`%s`），而本机器人（`%s`）尚未绑定任何团队角色。\n\n为避免与团队协作状态冲突，未绑定角色的机器人不会在此群退回自由群模式。请在 `/admin` 管理后台为该机器人绑定团队角色，或将其移出本群。",
					projectLabel,
					gatewayID,
				)
				a.sendGroupModeNoticeCard(ctx, action, "ℹ️ 本群已处于 AI 团队协作模式", body, "info")
			}
			return nil, true
		}
		if !errors.Is(projErr, team.ErrNotFound) {
			log.Printf("group router project lookup failed (chat=%s gateway=%s): %v", chatID, gatewayID, projErr)
			return nil, true
		}
	}

	// Case 2: No Team Project exists in this group yet.
	if gatewayID == "" {
		return nil, false
	}
	role, roleErr := tr.Store.GetRoleByGatewayID(ctx, gatewayID)
	if errors.Is(roleErr, team.ErrNotFound) {
		// Unbound bot -> fall through to traditional free group room mode.
		return nil, false
	}
	if roleErr != nil {
		log.Printf("group router role lookup failed (chat=%s gateway=%s): %v", chatID, gatewayID, roleErr)
		return nil, true
	}

	// Bound role bot entering a non-project group: enforce Option A1 mutual exclusion
	// against any active free-group state so rollback remains lossless.
	conflict, hasConflict, shuttingDown := a.detectActiveFreeGroupConflict(ctx, tr.Store, chatID)
	if shuttingDown {
		return nil, true
	}
	if hasConflict {
		if !a.shouldSuppressGroupModeNotice(ctx, tr.Store, action) {
			a.sendGroupModeNoticeCard(
				ctx,
				action,
				"⚠️ 当前群存在自由群会话，未启动 AI 团队",
				formatFreeGroupConflictNotice(role, gatewayID, conflict),
				"warning",
			)
		}
		return nil, true
	}
	return handler.HandleGroupAction(ctx, action), true
}

func (a *App) detectActiveFreeGroupConflict(ctx context.Context, store *team.Store, chatID string) (freeGroupConflict, bool, bool) {
	if a == nil {
		return freeGroupConflict{}, false, false
	}
	roomID := state.FeishuRoomKey(chatID)
	if roomID == "" {
		return freeGroupConflict{}, false, false
	}

	var (
		workspaceKey         string
		primaryCandidateGW   string
		hasWorkspaceConflict bool
		candidateGatewaysSet = map[string]struct{}{}
	)

	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return freeGroupConflict{}, false, true
	}
	if a.feishuRoomState.workspaceConflicts != nil && a.feishuRoomState.workspaceConflicts[roomID] {
		hasWorkspaceConflict = true
	}
	inspectRoomRecord := func(rec state.FeishuRoomStateRecord) {
		normalized, ok := state.NormalizeFeishuRoomStateRecord(rec)
		if !ok || state.FeishuRoomKey(normalized.ChatID) != roomID {
			return
		}
		if ws := strings.TrimSpace(normalized.WorkspaceKey); ws != "" && workspaceKey == "" {
			workspaceKey = ws
		}
		if pgw := canonicalGatewayID(normalized.PrimaryGatewayID); pgw != "" && primaryCandidateGW == "" {
			primaryCandidateGW = pgw
		}
	}
	resolveSurfaceGateway := func(surfaceGW, refGW string) string {
		if gw := canonicalGatewayID(surfaceGW); gw != "" {
			return gw
		}
		return canonicalGatewayID(refGW)
	}
	if a.service != nil {
		for _, rec := range a.service.FeishuRoomState() {
			inspectRoomRecord(rec)
		}
		for _, surface := range a.service.Surfaces() {
			if surface == nil {
				continue
			}
			if ref, ok := feishuidentity.ParseSurfaceRef(surface.SurfaceSessionID); ok && ref.IsChat() && state.FeishuRoomKey(ref.ScopeID) == roomID {
				if gw := resolveSurfaceGateway(surface.GatewayID, ref.GatewayID); gw != "" {
					candidateGatewaysSet[gw] = struct{}{}
				}
			}
		}
	}
	if a.feishuRoomState.store != nil {
		if rec, ok := a.feishuRoomState.store.Get(roomID); ok {
			inspectRoomRecord(rec)
		}
	}
	if a.surfaceResumeRuntime.store != nil {
		for surfaceID, entry := range a.surfaceResumeRuntime.store.Entries() {
			if ref, ok := feishuidentity.ParseSurfaceRef(surfaceID); ok && ref.IsChat() && state.FeishuRoomKey(ref.ScopeID) == roomID {
				if gw := resolveSurfaceGateway(entry.GatewayID, ref.GatewayID); gw != "" {
					candidateGatewaysSet[gw] = struct{}{}
				}
			}
		}
	}
	a.mu.Unlock()

	conflict := freeGroupConflict{
		WorkspaceKey:         workspaceKey,
		HasWorkspaceConflict: hasWorkspaceConflict,
	}
	if primaryCandidateGW != "" && store != nil {
		if _, err := store.GetRoleByGatewayID(ctx, primaryCandidateGW); errors.Is(err, team.ErrNotFound) {
			conflict.PrimaryGatewayID = primaryCandidateGW
		}
	}
	if len(candidateGatewaysSet) > 0 && store != nil {
		gateways := make([]string, 0, len(candidateGatewaysSet))
		for gw := range candidateGatewaysSet {
			gateways = append(gateways, gw)
		}
		sort.Strings(gateways)
		for _, gw := range gateways {
			if _, err := store.GetRoleByGatewayID(ctx, gw); errors.Is(err, team.ErrNotFound) {
				conflict.UnboundGateways = append(conflict.UnboundGateways, gw)
			}
		}
	}

	hasConflict := conflict.WorkspaceKey != "" ||
		conflict.PrimaryGatewayID != "" ||
		len(conflict.UnboundGateways) > 0 ||
		conflict.HasWorkspaceConflict
	return conflict, hasConflict, false
}

func (a *App) shouldSuppressGroupModeNotice(ctx context.Context, store *team.Store, action control.Action) bool {
	if a == nil || (ctx != nil && ctx.Err() != nil) {
		return true
	}
	if action.Kind == control.ActionReactionCreated || action.Kind == control.ActionMessageRecalled {
		return true
	}
	if action.Inbound != nil {
		switch strings.ToLower(strings.TrimSpace(action.Inbound.SenderType)) {
		case "app", "bot":
			return true
		}
	}
	if actor := strings.TrimSpace(action.ActorUserID); actor != "" && store != nil {
		if _, err := store.GetRoleByBotOpenID(ctx, actor); err == nil {
			return true
		}
	}
	return inboundVerdict(a.classifyInboundAction(action)) == control.InboundLifecycleOld
}

func (a *App) sendGroupModeNoticeCard(ctx context.Context, action control.Action, title, body, theme string) {
	if a == nil || a.gateway == nil {
		return
	}
	gatewayID := groupActionGatewayID(action)
	chatID := groupActionChatID(action)
	if gatewayID == "" || chatID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	op := feishu.Operation{
		Kind:             feishu.OperationSendCard,
		GatewayID:        gatewayID,
		SurfaceSessionID: strings.TrimSpace(action.SurfaceSessionID),
		ReceiveID:        chatID,
		ReceiveIDType:    "chat_id",
		ChatID:           chatID,
		CardTitle:        title,
		CardBody:         body,
		CardThemeKey:     theme,
	}
	if msgID := strings.TrimSpace(action.MessageID); msgID != "" && action.Kind != control.ActionFeishuBotAddedToGroup {
		op.ReplyToMessageID = msgID
	}
	if err := a.gateway.Apply(ctx, []feishu.Operation{op}); err != nil {
		log.Printf("group mode notice card failed (gateway=%s chat=%s): %v", gatewayID, chatID, err)
	}
}

func formatFreeGroupConflictNotice(role team.Role, gatewayID string, conflict freeGroupConflict) string {
	var details []string
	if conflict.WorkspaceKey != "" {
		details = append(details, fmt.Sprintf("- 自由群已绑定工作区：`%s`", conflict.WorkspaceKey))
	}
	if conflict.PrimaryGatewayID != "" {
		details = append(details, fmt.Sprintf("- 当前自由群主机器人：`%s`", conflict.PrimaryGatewayID))
	}
	if len(conflict.UnboundGateways) > 0 {
		details = append(details, fmt.Sprintf("- 群内仍有未绑定角色的自由机器人：`%s`", strings.Join(conflict.UnboundGateways, "`, `")))
	}
	if conflict.HasWorkspaceConflict {
		details = append(details, "- 检测到自由群工作区恢复状态冲突")
	}

	var b strings.Builder
	fmt.Fprintf(&b, "本机器人（`%s`）已绑定团队角色「**%s**」，但检测到当前群仍保留自由群会话状态，已拒绝在此群创建 AI 团队项目以保留原状态并支持无损回滚。\n", gatewayID, role.Name)
	if len(details) > 0 {
		b.WriteString("\n检测到的自由群状态：\n")
		b.WriteString(strings.Join(details, "\n"))
		b.WriteString("\n")
	}
	b.WriteString("\n可选处理方式：\n")
	b.WriteString("1. **新建一个飞书群** 并拉入团队角色机器人开展 AI 团队协作；\n")
	fmt.Fprintf(&b, "2. **恢复此机器人回自由群**：在 `/admin` 管理后台解绑或删除角色「%s」，即可立即继续按原自由群工作区使用；\n", role.Name)
	b.WriteString("3. 若确实要把本群改用为团队群，请先在自由群模式下由主机器人执行 `/workspace detach` 并移出未绑定的自由机器人后再试。")
	return b.String()
}
