package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type ChatMembershipChecker interface {
	IsBotInChat(ctx context.Context, gatewayID, chatID string) (bool, error)
}

type GroupIngress struct {
	store             *Store
	coord             *Coordinator
	membershipChecker ChatMembershipChecker
	decisionReplyMu   sync.Mutex
	resolvedReplyMsgs map[string]time.Time
	controlDedup      map[string]time.Time
}

func NewGroupIngress(coord *Coordinator) *GroupIngress {
	var store *Store
	if coord != nil {
		store = coord.Store()
	}
	return &GroupIngress{
		store: store,
		coord: coord,
	}
}

func (g *GroupIngress) SetMembershipChecker(checker ChatMembershipChecker) {
	if g == nil {
		return
	}
	g.membershipChecker = checker
}

// PrimaryGatewayForChat returns the leader role's gateway ID for a group chat
// (or the default configured leader gateway before a project row exists).
func (g *GroupIngress) PrimaryGatewayForChat(chatID string) string {
	if g == nil || g.store == nil {
		return ""
	}
	ctx := context.Background()
	chatID = strings.TrimSpace(chatID)
	if chatID != "" {
		if project, err := g.store.GetProjectByChatID(ctx, chatID); err == nil && strings.TrimSpace(project.LeaderRoleID) != "" {
			if role, err := g.store.GetRole(ctx, project.LeaderRoleID); err == nil && strings.TrimSpace(role.GatewayID) != "" {
				return strings.TrimSpace(role.GatewayID)
			}
		}
	}
	if leader, err := g.store.FindDefaultLeaderRole(ctx); err == nil {
		return strings.TrimSpace(leader.GatewayID)
	}
	return ""
}

func (g *GroupIngress) HandleGroupAction(ctx context.Context, action control.Action) *feishu.ActionResult {
	if g == nil || g.store == nil || g.coord == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if g.shouldIgnoreBotEcho(ctx, action) {
		return nil
	}

	switch action.Kind {
	case control.ActionTeamDecision:
		return g.handleDecisionAction(ctx, action)
	case control.ActionTeamStatusControl:
		return g.handleStatusControlAction(ctx, action)
	case control.ActionFeishuBotAddedToGroup:
		g.handleBotAdded(ctx, action)
		return nil
	case control.ActionFeishuBotRemovedFromGroup:
		g.handleBotRemoved(ctx, action)
		return nil
	case control.ActionTextMessage,
		control.ActionImageMessage,
		control.ActionFileMessage,
		control.ActionStop,
		control.ActionStatus,
		control.ActionShowCommandHelp,
		control.ActionPrimaryCommand,
		control.ActionWorkspaceRoot:
		if strings.TrimSpace(action.ChatID) == "" {
			return nil
		}
		if cmd, arg, ok := parseGroupControlCommand(action); ok {
			g.handleControlCommand(ctx, action, cmd, arg)
			return nil
		}
		g.handleGroupMessage(ctx, action)
		return nil
	default:
		return nil
	}
}

func (g *GroupIngress) shouldIgnoreBotEcho(ctx context.Context, action control.Action) bool {
	if action.Inbound != nil && isBotSenderType(action.Inbound.SenderType) {
		return true
	}
	actor := strings.TrimSpace(action.ActorUserID)
	if actor == "" {
		return false
	}
	if _, err := g.store.GetRoleByBotOpenID(ctx, actor); err == nil {
		return true
	}
	return false
}

func isBotSenderType(senderType string) bool {
	switch strings.ToLower(strings.TrimSpace(senderType)) {
	case "app", "bot":
		return true
	default:
		return false
	}
}

func (g *GroupIngress) handleBotAdded(ctx context.Context, action control.Action) {
	chatID := strings.TrimSpace(action.ChatID)
	if chatID == "" {
		return
	}
	var joinCandidate Role
	if existingProj, pErr := g.store.GetProjectByChatID(ctx, chatID); pErr == nil && strings.TrimSpace(action.GatewayID) != "" {
		if role, rErr := g.store.GetRoleByGatewayID(ctx, action.GatewayID); rErr == nil {
			if mem, mErr := g.store.GetProjectMember(ctx, existingProj.ID, role.ID); errors.Is(mErr, ErrNotFound) || (mErr == nil && mem.Status == MemberRemoved) {
				joinCandidate = role
			}
		}
	}
	project, leader, created, err := g.ensureGroupProject(ctx, chatID, action.GatewayID)
	if err != nil {
		if errors.Is(err, ErrNotFound) && strings.TrimSpace(action.GatewayID) != "" {
			g.enqueueTextNotice(ctx, action.GatewayID, chatID, action.MessageID,
				"尚未配置 AI 团队角色，请先在管理后台添加至少一个团队角色后再开始群协作。")
		}
		return
	}
	if !created {
		if joinCandidate.ID != "" {
			if mem, mErr := g.store.GetProjectMember(ctx, project.ID, joinCandidate.ID); mErr == nil && mem.Status == MemberActive {
				replyGW := firstNonEmptyTrimmed(joinCandidate.GatewayID, action.GatewayID, leader.GatewayID)
				g.enqueueTextNotice(ctx, replyGW, chatID, "", formatMemberJoinedNotice(joinCandidate))
				if g.coord != nil {
					g.coord.NotifyStatusCard(project.ID, true)
				}
			}
		}
		return
	}
	replyGW := strings.TrimSpace(leader.GatewayID)
	if replyGW == "" {
		replyGW = strings.TrimSpace(action.GatewayID)
	}
	if replyGW == "" {
		return
	}
	members, _ := g.store.ListProjectMembers(ctx, project.ID)
	var names []string
	for _, m := range members {
		if m.Status != MemberActive {
			continue
		}
		if r, rErr := g.store.GetRole(ctx, m.RoleID); rErr == nil {
			label := r.Name
			if r.IsLeader {
				label += "(Leader)"
			}
			names = append(names, label)
		}
	}
	msg := fmt.Sprintf("AI 团队已就绪（项目：%s）。\n当前成员：%s。\n可直接发送需求给 %s，或使用 `/workspace <目录>` 绑定代码仓库、`/status` 查看状态。",
		project.Name, strings.Join(names, "、"), leader.Name)
	g.enqueueTextNotice(ctx, replyGW, chatID, "", msg)
	g.initProjectHandbookOnboarding(ctx, project, leader, replyGW)
}

func (g *GroupIngress) handleBotRemoved(ctx context.Context, action control.Action) {
	chatID := strings.TrimSpace(action.ChatID)
	gatewayID := strings.TrimSpace(action.GatewayID)
	if chatID == "" || gatewayID == "" {
		return
	}
	proj, err := g.store.GetProjectByChatID(ctx, chatID)
	if err != nil {
		return
	}
	role, err := g.store.GetRoleByGatewayID(ctx, gatewayID)
	if err != nil {
		return
	}
	_, _ = g.store.UpsertProjectMember(ctx, ProjectMember{
		ProjectID: proj.ID,
		RoleID:    role.ID,
		Status:    MemberRemoved,
	})
	_ = g.coord.StopRoleRuns(ctx, proj.ID, role.ID, "bot_removed_from_group")
	orphanedTasks, canceledDecisions, cleanupErr := g.store.CleanupRemovedRoleWork(ctx, proj.ID, role.ID, fmt.Sprintf("角色 %s 已移出群聊，原待确认决策已取消", role.Name))
	if cleanupErr == nil {
		enqueueCanceledDecisionCardPatches(ctx, g.store, g.coord.outbox, proj.ChatID, role.GatewayID, canceledDecisions)
		for _, ot := range orphanedTasks {
			enqueueTaskAnchorSync(ctx, g.coord, role.GatewayID, proj, ot)
		}
		if len(orphanedTasks) > 0 {
			nums := make([]string, 0, len(orphanedTasks))
			for _, ot := range orphanedTasks {
				nums = append(nums, fmt.Sprintf("#%d", ot.TaskNumber))
			}
			notice := fmt.Sprintf("ℹ️ 角色 %s 已移出群聊，名下未完成任务（%s）已释放为待认领，请 Leader 或成员重新指派接手。", role.Name, strings.Join(nums, ", "))
			if leader, ok := g.coord.resolveProjectLeader(ctx, proj.ID); ok && leader.ID != "" && leader.ID != role.ID {
				_, _, _ = g.store.EnqueueInbox(ctx, InboxMessage{
					DedupKey:     fmt.Sprintf("bot-removed:%s:%s:%d", proj.ID, role.ID, time.Now().UTC().UnixNano()),
					ProjectID:    proj.ID,
					TargetRoleID: leader.ID,
					FromActor:    "system:member-removed",
					Content:      notice,
				})
				g.coord.Wake()
			} else {
				g.coord.postGuardFeishuNotice(ctx, proj.ID, "", notice, false)
			}
		}
	}
}

func (g *GroupIngress) ensureGroupProject(ctx context.Context, chatID, gatewayID string) (Project, Role, bool, error) {
	chatID = strings.TrimSpace(chatID)
	gatewayID = strings.TrimSpace(gatewayID)
	if existing, err := g.store.GetProjectByChatID(ctx, chatID); err == nil {
		enrollProjectMemberIfMissing(ctx, g.store, existing.ID, gatewayID)
		leader, _ := g.store.GetRole(ctx, existing.LeaderRoleID)
		return existing, leader, false, nil
	}

	var leader Role
	if role, err := g.store.GetRoleByGatewayID(ctx, gatewayID); err == nil && role.IsLeader {
		leader = role
	} else if defLeader, err := g.store.FindDefaultLeaderRole(ctx); err == nil {
		leader = defLeader
	} else if role.ID != "" {
		leader = role
	} else {
		return Project{}, Role{}, false, ErrNotFound
	}

	suffix := chatID
	if len(suffix) > 8 {
		suffix = suffix[len(suffix)-8:]
	}
	projName := "群协作-" + suffix
	createdProj, err := g.store.CreateProject(ctx, Project{
		Name:         projName,
		ChatID:       chatID,
		LeaderRoleID: leader.ID,
		Status:       ProjectActive,
	})
	if err != nil {
		if existing, getErr := g.store.GetProjectByChatID(ctx, chatID); getErr == nil {
			enrollProjectMemberIfMissing(ctx, g.store, existing.ID, gatewayID)
			existingLeader, _ := g.store.GetRole(ctx, existing.LeaderRoleID)
			return existing, existingLeader, false, nil
		}
		return Project{}, Role{}, false, err
	}
	roles, _ := g.store.ListRoles(ctx)
	for _, r := range roles {
		enroll := g.membershipChecker == nil
		if !enroll {
			if strings.TrimSpace(r.GatewayID) != "" && strings.TrimSpace(r.GatewayID) == gatewayID {
				enroll = true
			} else if strings.TrimSpace(r.GatewayID) != "" {
				if inChat, checkErr := g.membershipChecker.IsBotInChat(ctx, r.GatewayID, chatID); checkErr == nil && inChat {
					enroll = true
				}
			}
		}
		if enroll {
			_, _ = g.store.UpsertProjectMember(ctx, ProjectMember{
				ProjectID: createdProj.ID,
				RoleID:    r.ID,
				Status:    MemberActive,
			})
		}
	}
	if _, memErr := g.store.GetProjectMember(ctx, createdProj.ID, leader.ID); errors.Is(memErr, ErrNotFound) {
		_, _ = g.store.UpsertProjectMember(ctx, ProjectMember{
			ProjectID: createdProj.ID,
			RoleID:    leader.ID,
			Status:    MemberActive,
		})
	}
	return createdProj, leader, true, nil
}

func (g *GroupIngress) handleDecisionAction(ctx context.Context, action control.Action) *feishu.ActionResult {
	if action.TeamDecision == nil {
		return nil
	}
	decisionID := strings.TrimSpace(action.TeamDecision.DecisionID)
	if decisionID == "" {
		return nil
	}
	choice := formatDecisionChoice(action.TeamDecision.OptionID, action.TeamDecision.Comment)
	dec, err := g.coord.ResolveDecision(ctx, decisionID, choice, action.ActorUserID)
	if err != nil {
		existing, getErr := g.store.GetDecision(ctx, decisionID)
		if getErr != nil || (existing.Status != DecisionDecided && existing.Status != DecisionCanceled) {
			return nil
		}
		dec = existing
	}
	chatID := strings.TrimSpace(action.ChatID)
	gwID := strings.TrimSpace(action.GatewayID)
	if dec.ProjectID != "" {
		if proj, err := g.store.GetProject(ctx, dec.ProjectID); err == nil {
			if chatID == "" {
				chatID = proj.ChatID
			}
			rememberHumanOwner(ctx, g.store, &proj, action.ActorUserID)
		}
	}
	if gwID == "" && dec.RequestedByRoleID != "" {
		if role, err := g.store.GetRole(ctx, dec.RequestedByRoleID); err == nil {
			gwID = role.GatewayID
		}
	}
	op := BuildResolvedDecisionCardOperation(DecisionCardSpec{
		GatewayID:        gwID,
		SurfaceSessionID: action.SurfaceSessionID,
		ChatID:           chatID,
		DecisionID:       dec.ID,
		TaskID:           dec.TaskID,
		RoleID:           dec.RequestedByRoleID,
		Question:         dec.Question,
	}, dec.Decision, dec.DecidedBy, false)
	return &feishu.ActionResult{ReplaceCurrentCard: &op}
}

func formatDecisionChoice(optionID, comment string) string {
	optionID = strings.TrimSpace(optionID)
	comment = strings.TrimSpace(comment)
	switch {
	case optionID != "" && comment != "":
		return optionID + "\n备注：" + comment
	case optionID != "":
		return optionID
	default:
		return comment
	}
}

func parseGroupControlCommand(action control.Action) (string, string, bool) {
	switch action.Kind {
	case control.ActionPrimaryCommand:
		return "ping", "", true
	case control.ActionStop:
		return "stop", stripCommandPrefix(action.Text, "/stop", action.Inbound), true
	case control.ActionStatus:
		return "status", "", true
	case control.ActionShowCommandHelp:
		return "help", "", true
	case control.ActionWorkspaceRoot:
		arg := stripCommandPrefix(action.Text, "/workspace", action.Inbound)
		if arg == "" {
			arg = strings.TrimSpace(action.LocalPath)
		}
		return "workspace", arg, true
	case control.ActionTextMessage:
		trimmed := stripLeadingMentionLabelsForAction(action.Text, action.Inbound)
		if trimmed == "" {
			if strings.TrimSpace(action.Text) != "" && action.Inbound != nil && len(action.Inbound.MentionedOpenIDs) > 0 {
				return "ping", "", true
			}
			return "", "", false
		}
		if !strings.HasPrefix(trimmed, "/") {
			return "", "", false
		}
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			return "", "", false
		}
		head := strings.ToLower(fields[0])
		arg := strings.TrimSpace(trimmed[len(fields[0]):])
		switch head {
		case "/pause":
			return "pause", arg, true
		case "/resume":
			return "resume", arg, true
		case "/stop":
			return "stop", arg, true
		case "/status":
			return "status", arg, true
		case "/workspace":
			return "workspace", arg, true
		case "/update":
			return "update", arg, true
		case "/tasks":
			return "tasks", arg, true
		case "/ask":
			return "ask", arg, true
		case "/pin-status":
			return "pin_status", arg, true
		case "/help":
			return "help", arg, true
		default:
			return "", "", false
		}
	default:
		return "", "", false
	}
}

func stripCommandPrefix(raw, cmd string, inbound ...*control.ActionInboundMeta) string {
	var meta *control.ActionInboundMeta
	if len(inbound) > 0 {
		meta = inbound[0]
	}
	trimmed := stripLeadingMentionLabelsForAction(raw, meta)
	fields := strings.Fields(trimmed)
	if len(fields) > 0 && strings.EqualFold(fields[0], cmd) {
		return strings.TrimSpace(trimmed[len(fields[0]):])
	}
	return ""
}

func stripLeadingMentionLabels(text string) string {
	return stripLeadingMentionLabelsForAction(text, nil)
}

func (g *GroupIngress) claimControlCommand(chatID, msgID string) bool {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return true
	}
	key := strings.TrimSpace(chatID) + "::" + msgID
	now := time.Now().UTC()
	g.decisionReplyMu.Lock()
	defer g.decisionReplyMu.Unlock()
	if g.controlDedup == nil {
		g.controlDedup = map[string]time.Time{}
	}
	if _, seen := g.controlDedup[key]; seen {
		return false
	}
	if len(g.controlDedup) > 256 {
		cutoff := now.Add(-10 * time.Minute)
		for k, ts := range g.controlDedup {
			if ts.Before(cutoff) {
				delete(g.controlDedup, k)
			}
		}
	}
	g.controlDedup[key] = now
	return true
}

func (g *GroupIngress) handleControlCommand(ctx context.Context, action control.Action, cmd, arg string) {
	chatID := strings.TrimSpace(action.ChatID)
	if !g.claimControlCommand(chatID, action.MessageID) {
		return
	}
	project, leader, _, err := g.ensureGroupProject(ctx, chatID, action.GatewayID)
	if err != nil {
		if strings.TrimSpace(action.GatewayID) != "" {
			g.enqueueTextNotice(ctx, action.GatewayID, chatID, action.MessageID,
				"尚未配置 AI 团队角色，请先在管理后台添加角色。")
		}
		return
	}
	rememberHumanOwner(ctx, g.store, &project, action.ActorUserID)
	replyGW := strings.TrimSpace(action.GatewayID)
	if replyGW == "" {
		replyGW = strings.TrimSpace(leader.GatewayID)
	}

	switch cmd {
	case "pause":
		if err := g.coord.PauseProject(ctx, project.ID); err != nil {
			g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("暂停项目失败：%v", err))
			return
		}
		g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, "⏸ 项目已暂停，正在执行的角色已中断；发送 `/resume` 可恢复调度。")

	case "resume":
		if err := g.coord.ResumeProject(ctx, project.ID); err != nil {
			g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("恢复项目失败：%v", err))
			return
		}
		g.coord.ClearProjectParks(ctx, project.ID)
		g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, "▶ 项目已恢复，待处理任务将继续执行。")

	case "stop":
		if arg != "" {
			t, tErr := g.store.GetTaskByRef(ctx, project.ID, arg)
			if tErr != nil {
				g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("未找到任务 `%s`：%v", arg, tErr))
				return
			}
			if err := g.coord.CancelTask(ctx, t.ID); err != nil {
				g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("停止任务 #%d 失败：%v", t.TaskNumber, err))
				return
			}
			if updated, gErr := g.store.GetTask(ctx, t.ID); gErr == nil {
				enqueueTaskAnchorSync(ctx, g.coord, replyGW, project, updated)
			}
			g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("⏹ 已停止并取消任务 #%d（%s）。", t.TaskNumber, t.Title))
			return
		}
		n, err := g.coord.CancelProjectActiveTasks(ctx, project.ID)
		if err != nil {
			g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("停止任务失败：%v", err))
			return
		}
		g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("⏹ 已停止当前项目下的全部活跃执行（取消 %d 个未终结任务）。", n))

	case "workspace":
		g.handleWorkspaceCommand(ctx, replyGW, chatID, project, action, arg)

	case "update":
		fields := strings.Fields(arg)
		if len(fields) < 2 {
			g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, "用法：`/update <#N 或 task_id> [--restart] <新的需求说明>`")
			return
		}
		targetTask, tErr := g.store.GetTaskByRef(ctx, project.ID, fields[0])
		if tErr != nil {
			g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("未找到任务 `%s`：%v", fields[0], tErr))
			return
		}
		rest := strings.TrimSpace(arg[len(fields[0]):])
		restart := false
		if strings.HasPrefix(rest, "--restart ") || rest == "--restart" {
			restart = true
			rest = strings.TrimSpace(strings.TrimPrefix(rest, "--restart"))
		}
		if rest == "" {
			g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, "用法：`/update <#N 或 task_id> [--restart] <新的需求说明>`")
			return
		}
		updated, err := g.coord.UpdateTaskSpec(ctx, UpdateTaskSpecRequest{
			TaskID:      targetTask.ID,
			Description: rest,
			FromActor:   userActorLabel(action.ActorUserID),
			SourceMsgID: action.MessageID,
			Restart:     restart,
		})
		if err != nil {
			g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("更新任务 #%d 失败：%v", targetTask.TaskNumber, err))
			return
		}
		enqueueTaskAnchorSync(ctx, g.coord, replyGW, project, updated)
		if restart {
			g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("已更新任务 #%d 至 v%d，旧执行已中止并将重新派发。", updated.TaskNumber, updated.SpecVersion))
		} else {
			g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("已更新任务 #%d 至 v%d，已通过在线提醒通知执行者吸收新要求。", updated.TaskNumber, updated.SpecVersion))
		}

	case "tasks":
		tasks, _ := g.store.ListTasks(ctx, project.ID)
		roleNames := map[string]string{}
		if roles, rErr := g.store.ListRoles(ctx); rErr == nil {
			for _, r := range roles {
				roleNames[r.ID] = r.Name
			}
		}
		op := BuildTasksDashboardCardOperation(project, tasks, roleNames, replyGW, chatID)
		if _, enqErr := g.store.EnqueueOutbox(ctx, OutboxItem{
			GatewayID:    replyGW,
			ChatID:       chatID,
			ReplyToMsgID: action.MessageID,
			MsgKind:      OutboxKindCard,
			PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{
				Title:    op.CardTitle,
				Subtitle: op.CardSubtitle,
				Body:     op.CardBody,
			}),
		}); enqErr == nil && g.coord.outbox != nil {
			g.coord.outbox.Wake()
		}

	case "ask":
		g.handleSideAskCommand(ctx, project, leader, action, arg)

	case "status", "ping":
		g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, g.formatStatusText(ctx, project, leader))

	case "pin_status":
		g.handlePinStatusCommand(ctx, replyGW, chatID, action.MessageID, project)

	case "help":
		g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, g.formatHelpText(project, leader))
	}
}

func (g *GroupIngress) formatStatusText(ctx context.Context, project Project, leader Role) string {
	runs, _ := g.store.ListActiveRuns(ctx, project.ID)
	tasks, _ := g.store.ListTasks(ctx, project.ID)
	decisions, _ := g.store.ListPendingDecisions(ctx, project.ID)
	blockingDecisions := 0
	for _, d := range decisions {
		if d.DecisionKind != "artifact_review" {
			blockingDecisions++
		}
	}

	openTasks := 0
	for _, t := range tasks {
		if !IsTerminalTaskStatus(t.Status) {
			openTasks++
		}
	}
	ws := project.WorkspaceRoot
	if ws == "" {
		ws = "(默认团队隔离工作区)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "项目：%s (`%s`) | 状态：`%s`\n", project.Name, project.ID, project.Status)
	if leader.Name != "" {
		fmt.Fprintf(&b, "Leader：%s (`%s`)\n", leader.Name, leader.ID)
	}
	fmt.Fprintf(&b, "工作区：%s\n", ws)
	fmt.Fprintf(&b, "运行中：%d | 未完成任务：%d | 待确认决策：%d\n", len(runs), openTasks, blockingDecisions)
	fmt.Fprintf(&b, "常用命令：`/status`、`/tasks`、`/ask [角色] <问题>`、`/pause`、`/resume`、`/stop [#N|task_id]`、`/workspace <路径>`、`/update <#N|task_id> <新要求>`")
	return b.String()
}

func (g *GroupIngress) formatHelpText(project Project, leader Role) string {
	leaderLabel := "负责人"
	if strings.TrimSpace(leader.Name) != "" {
		leaderLabel = strings.TrimSpace(leader.Name)
	}
	return fmt.Sprintf(
		"群协作命令帮助（项目：%s）：\n"+
			"- `/status`：查看当前工作区、运行中成员数、未完成任务与待拍板数\n"+
			"- `/tasks`：查看项目任务看板详情（含任务号 `#N` 与当前负责人）\n"+
			"- `/ask [角色] <问题>`：旁路提问团队或指定角色（不打断主线执行）\n"+
			"- `/workspace [绝对路径]`：查看或切换绑定的代码目录/Git 仓库\n"+
			"- `/update <#N|task_id> <新要求>`：调整指定任务需求并重新派发\n"+
			"- `/pause` / `/resume`：暂停全部调度（暂存新消息）或恢复执行\n"+
			"- `/pin-status`：重新将团队实时状态卡置顶到群顶部\n"+
			"- `/stop [#N|task_id]`：停止并取消全部活跃任务或指定任务 `#N`\n"+
			"提示：直接 `@%s` 或发需求消息即可驱动协作。",
		firstNonEmptyTrimmed(project.Name, project.ID),
		leaderLabel,
	)
}

func (g *GroupIngress) handleGroupMessage(ctx context.Context, action control.Action) {
	chatID := strings.TrimSpace(action.ChatID)
	project, _, _, err := g.ensureGroupProject(ctx, chatID, action.GatewayID)
	if err != nil {
		if errors.Is(err, ErrNotFound) && strings.TrimSpace(action.GatewayID) != "" {
			g.enqueueTextNotice(ctx, action.GatewayID, chatID, action.MessageID,
				"尚未配置 AI 团队角色，请先在管理后台配置角色与机器人后再试。")
		}
		return
	}
	rememberHumanOwner(ctx, g.store, &project, action.ActorUserID)

	content, attachmentsJSON, ok := extractInboundContent(action)
	if !ok {
		return
	}

	// If replying directly to a pending decision card or answering in plain group text, resolve it as human input.
	if handled := g.tryResolveDecisionReply(ctx, project, action, content, attachmentsJSON); handled {
		return
	}

	targetRoleID, taskID, ok := g.resolveMessageTarget(ctx, project, action)

	msgID := strings.TrimSpace(action.MessageID)
	if msgID == "" {
		msgID = NewID("inmsg")
	}
	savedMsg, _ := recordInboundFeishuMessage(ctx, g.store, project, action, msgID, content, attachmentsJSON, taskID)
	if !ok || strings.TrimSpace(targetRoleID) == "" {
		return
	}
	inboxContent := content
	if savedMsg.ID != "" {
		inboxContent = FormatMessageEnvelope(savedMsg)
	}
	if project.Status == ProjectPaused {
		dedupKey := fmt.Sprintf("feishu:%s:%s:%s", chatID, msgID, targetRoleID)
		_, inserted, err := g.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:        dedupKey,
			ProjectID:       project.ID,
			TaskID:          taskID,
			TargetRoleID:    targetRoleID,
			FromActor:       userActorLabel(action.ActorUserID),
			SourceMsgID:     msgID,
			Content:         inboxContent,
			AttachmentsJSON: attachmentsJSON,
		})
		if err == nil && inserted {
			replyGW := strings.TrimSpace(action.GatewayID)
			if replyGW == "" {
				replyGW = g.PrimaryGatewayForChat(chatID)
			}
			g.enqueueTextNotice(ctx, replyGW, chatID, msgID,
				"⏸ 当前项目已暂停，你的消息已暂存，发送 `/resume` 后团队会立即继续处理。")
		}
		return
	}
	g.coord.ClearRolePark(project.ID, targetRoleID)
	if action.Inbound != nil && len(action.Inbound.MentionedOpenIDs) > 0 {
		if cands, rErr := g.store.ListActiveRuns(ctx, project.ID); rErr == nil {
			hasActive := false
			for _, run := range cands {
				if run.RoleID == targetRoleID {
					hasActive = true
					break
				}
			}
			if hasActive && g.coord.TrySteerActiveRoleForTask(ctx, project.ID, targetRoleID, taskID, inboxContent) {
				if savedMsg.ID != "" && savedMsg.Seq > 0 {
					if g.coord.Ledger() != nil {
						g.coord.Ledger().RecordSeen(project.ID, targetRoleID, savedMsg.Target, savedMsg.Seq)
					}
					_ = g.store.AdvanceReadCursor(ctx, project.ID, targetRoleID, savedMsg.Target, savedMsg.Seq, savedMsg.ID)
				}
				if strings.TrimSpace(action.GatewayID) != "" {
					roleName := targetRoleID
					if role, roleErr := g.store.GetRole(ctx, targetRoleID); roleErr == nil && strings.TrimSpace(role.Name) != "" {
						roleName = role.Name
					}
					g.enqueueTextNotice(ctx, action.GatewayID, chatID, msgID,
						fmt.Sprintf("📨 已实时将你的补充信息并入 %s 的当前执行轮次。", roleName))
				}
				return
			}
		}
	}
	dedupKey := fmt.Sprintf("feishu:%s:%s:%s", chatID, msgID, targetRoleID)
	_, inserted, err := g.store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:        dedupKey,
		ProjectID:       project.ID,
		TaskID:          taskID,
		TargetRoleID:    targetRoleID,
		FromActor:       userActorLabel(action.ActorUserID),
		SourceMsgID:     msgID,
		Content:         inboxContent,
		AttachmentsJSON: attachmentsJSON,
	})
	if err != nil {
		return
	}
	if inserted {
		if action.Inbound != nil && len(action.Inbound.MentionedOpenIDs) > 0 && strings.TrimSpace(action.GatewayID) != "" {
			if runs, rErr := g.store.ListActiveRuns(ctx, project.ID); rErr == nil {
				for _, run := range runs {
					if run.RoleID == targetRoleID {
						roleName := targetRoleID
						if role, roleErr := g.store.GetRole(ctx, targetRoleID); roleErr == nil && strings.TrimSpace(role.Name) != "" {
							roleName = role.Name
						}
						g.enqueueTextNotice(ctx, action.GatewayID, chatID, msgID,
							fmt.Sprintf("⏳ %s 正在执行当前任务，你的消息已入队，本轮完成后会立即处理（如需只读快查可用 `/ask`）。", roleName))
						break
					}
				}
			}
		}
		g.coord.Wake()
	}
}

func (g *GroupIngress) resolveMessageTarget(ctx context.Context, project Project, action control.Action) (roleID string, taskID string, ok bool) {
	// Check workroom anchor card or source-thread affinity first.
	for _, msgID := range candidateReplyMessageIDs(action) {
		if task, err := g.store.FindTaskByWorkroomCardMsgID(ctx, project.ID, msgID); err == nil {
			if !IsTerminalTaskStatus(task.Status) && task.Status != TaskWaitingHuman {
				taskID = task.ID
			}
			roleID = task.OwnerRoleID
			break
		}
		if task, err := g.store.FindTaskByThreadRoot(ctx, project.ID, msgID); err == nil {
			if !IsTerminalTaskStatus(task.Status) && task.Status != TaskWaitingHuman {
				taskID = task.ID
			}
			roleID = task.OwnerRoleID
			break
		}
	}

	if action.Inbound != nil && len(action.Inbound.MentionedOpenIDs) > 0 {
		gwRole, err := g.store.GetRoleByGatewayID(ctx, action.GatewayID)
		if err == nil && strings.TrimSpace(gwRole.BotOpenID) != "" {
			if slices.Contains(action.Inbound.MentionedOpenIDs, strings.TrimSpace(gwRole.BotOpenID)) {
				return gwRole.ID, taskID, true
			}
			// Explicit mention targets other bots, not this gateway's bot.
			return "", "", false
		}
		for _, openID := range action.Inbound.MentionedOpenIDs {
			if r, rErr := g.store.GetRoleByBotOpenID(ctx, openID); rErr == nil {
				return r.ID, taskID, true
			}
		}
	}

	if strings.TrimSpace(roleID) != "" {
		return roleID, taskID, true
	}
	if strings.TrimSpace(project.LeaderRoleID) != "" {
		return project.LeaderRoleID, taskID, true
	}
	return "", "", false
}

func candidateReplyMessageIDs(action control.Action) []string {
	var candidates []string
	seen := map[string]struct{}{}
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		candidates = append(candidates, id)
	}
	add(action.TargetMessageID)
	if action.Inbound != nil {
		add(action.Inbound.RootMessageID)
		add(action.Inbound.ParentMessageID)
		add(action.Inbound.ThreadID)
	}
	return candidates
}

// ExtractInboundActionContent converts an inbound Feishu user message action
// into prompt text and serialized attachment metadata.
func ExtractInboundActionContent(action control.Action) (content, attachmentsJSON string, ok bool) {
	return extractInboundContent(action)
}

func extractInboundContent(action control.Action) (content, attachmentsJSON string, ok bool) {
	switch action.Kind {
	case control.ActionTextMessage:
		text := strings.TrimSpace(stripLeadingMentionLabelsForAction(action.Text, action.Inbound))
		if text == "" {
			text = strings.TrimSpace(action.Text)
		}
		var attachments []map[string]string
		seenPaths := map[string]bool{}
		addAttachment := func(item map[string]string) {
			key := firstNonEmpty(item["path"], item["url"])
			if key != "" {
				if seenPaths[key] {
					return
				}
				seenPaths[key] = true
			}
			attachments = append(attachments, item)
		}
		var quoteTexts []string
		for _, in := range action.Inputs {
			switch in.Type {
			case agentproto.InputLocalImage:
				if p := strings.TrimSpace(in.Path); p != "" {
					addAttachment(map[string]string{
						"type":     "image",
						"path":     p,
						"mimeType": strings.TrimSpace(in.MIMEType),
					})
				}
			case agentproto.InputRemoteImage:
				if u := strings.TrimSpace(in.URL); u != "" {
					addAttachment(map[string]string{
						"type":     "image",
						"url":      u,
						"mimeType": strings.TrimSpace(in.MIMEType),
					})
				}
			case agentproto.InputText:
				q := strings.TrimSpace(in.Text)
				if q != "" && q != strings.TrimSpace(action.Text) && !strings.Contains(action.Text, q) {
					quoteTexts = append(quoteTexts, q)
				}
			}
		}
		for _, f := range action.Files {
			if p := strings.TrimSpace(f.LocalPath); p != "" {
				addAttachment(map[string]string{
					"type":     "file",
					"path":     p,
					"fileName": strings.TrimSpace(f.FileName),
				})
			}
		}
		if text == "" && len(attachments) == 0 && len(quoteTexts) == 0 {
			return "", "", false
		}
		if text == "" {
			text = "[用户发送了附图/附件消息]"
		}
		if len(quoteTexts) > 0 {
			text = "[引用上下文]\n" + strings.Join(quoteTexts, "\n") + "\n\n" + text
		}
		if len(attachments) > 0 {
			if raw, err := json.Marshal(attachments); err == nil {
				attachmentsJSON = string(raw)
			}
		}
		if attachmentsJSON == "" {
			attachmentsJSON = "[]"
		}
		return text, attachmentsJSON, true

	case control.ActionImageMessage:
		raw, _ := json.Marshal([]map[string]string{{
			"type":     "image",
			"path":     action.LocalPath,
			"mimeType": action.MIMEType,
		}})
		return "[用户发送了一张图片，已保存到 `" + action.LocalPath + "`]", string(raw), true

	case control.ActionFileMessage:
		raw, _ := json.Marshal([]map[string]string{{
			"type":     "file",
			"path":     action.LocalPath,
			"fileName": action.FileName,
		}})
		return fmt.Sprintf("[用户发送了文件 `%s`，已保存到 `%s`]", action.FileName, action.LocalPath), string(raw), true

	default:
		return "", "", false
	}
}

func (g *GroupIngress) enqueueTextNotice(ctx context.Context, gatewayID, chatID, replyToMsgID, text string) {
	gatewayID = strings.TrimSpace(gatewayID)
	chatID = strings.TrimSpace(chatID)
	text = strings.TrimSpace(text)
	if gatewayID == "" || chatID == "" || text == "" {
		return
	}
	payload, _ := json.Marshal(map[string]string{"text": text})
	_, err := g.store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID:    gatewayID,
		ChatID:       chatID,
		ReplyToMsgID: strings.TrimSpace(replyToMsgID),
		MsgKind:      OutboxKindText,
		PayloadJSON:  string(payload),
	})
	if err == nil && g.coord != nil && g.coord.outbox != nil {
		g.coord.outbox.Wake()
	}
}

func userActorLabel(actorUserID string) string {
	actorUserID = strings.TrimSpace(actorUserID)
	if actorUserID == "" {
		return "user"
	}
	if strings.HasPrefix(actorUserID, "user:") || strings.HasPrefix(actorUserID, "role:") {
		return actorUserID
	}
	return "user:" + actorUserID
}
