package team

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type SideAskRequest struct {
	Project   Project
	Role      Role
	Member    ProjectMember
	Question  string
	SessionID string
	CWD       string
}

// SideAskExecutor optionally answers read-only side questions (e.g. Claude
// `--fork-session` ephemeral helper) without interrupting active role turns.
type SideAskExecutor interface {
	RunReadOnlySideAsk(ctx context.Context, req SideAskRequest) (string, error)
}

// BuildReadOnlyForkPromptDispatchPlan builds an ephemeral read-only fork plan
// for Claude Code side-asks so the main active thread remains completely untouched.
func BuildReadOnlyForkPromptDispatchPlan(sessionID, cwd string) agentproto.PromptDispatchPlan {
	return agentproto.NormalizePromptDispatchPlan(agentproto.PromptDispatchPlan{
		ExecutionMode:        agentproto.PromptExecutionModeForkEphemeral,
		SourceThreadID:       strings.TrimSpace(sessionID),
		SurfaceBindingPolicy: agentproto.SurfaceBindingPolicyKeepSurfaceSelection,
		CWD:                  strings.TrimSpace(cwd),
		InternalHelper:       true,
	})
}

func (g *GroupIngress) handleSideAskCommand(ctx context.Context, project Project, leader Role, action control.Action, arg string) {
	chatID := strings.TrimSpace(action.ChatID)
	targetRole, question := g.resolveSideAskTargetAndQuestion(ctx, project, leader, action, arg)
	replyGW := strings.TrimSpace(action.GatewayID)
	if replyGW == "" {
		replyGW = strings.TrimSpace(targetRole.GatewayID)
	}
	if replyGW == "" {
		replyGW = strings.TrimSpace(leader.GatewayID)
	}

	var forkAnswer string
	if strings.TrimSpace(question) != "" &&
		g.coord != nil &&
		g.coord.cfg.SideAskExecutor != nil &&
		strings.EqualFold(targetRole.Backend, string(agentproto.BackendClaude)) {
		if member, mErr := g.store.GetProjectMember(ctx, project.ID, targetRole.ID); mErr == nil && strings.TrimSpace(member.NativeSessionID) != "" {
			forkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			ans, err := g.coord.cfg.SideAskExecutor.RunReadOnlySideAsk(forkCtx, SideAskRequest{
				Project:   project,
				Role:      targetRole,
				Member:    member,
				Question:  question,
				SessionID: member.NativeSessionID,
				CWD:       member.WorktreePath,
			})
			cancel()
			if err == nil && strings.TrimSpace(ans) != "" {
				forkAnswer = strings.TrimSpace(ans)
			}
		}
	}

	snapshot := BuildRoleStatusSnapshot(ctx, g.store, project.ID, targetRole, g.coordNow())
	var out strings.Builder
	out.WriteString(snapshot)
	if forkAnswer != "" {
		fmt.Fprintf(&out, "\n\n**只读快速回答**：\n%s", forkAnswer)
	} else if strings.TrimSpace(question) != "" {
		out.WriteString("\n\n提示：当前直接返回实时状态快照（不中断或抢占主队列）。如需在下一轮正式处理该问题，请直接 `@` 对应角色发送消息。")
	}
	if replyGW != "" {
		g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, out.String())
	}
}

func (g *GroupIngress) coordNow() time.Time {
	if g != nil && g.coord != nil && g.coord.cfg.Now != nil {
		return g.coord.cfg.Now().UTC()
	}
	return time.Now().UTC()
}

func (g *GroupIngress) resolveSideAskTargetAndQuestion(ctx context.Context, project Project, leader Role, action control.Action, arg string) (Role, string) {
	targetID, _, _ := g.resolveMessageTarget(ctx, project, action)
	rest := strings.TrimSpace(arg)
	members, _ := g.store.ListProjectMembers(ctx, project.ID)
	roles := make([]Role, 0, len(members))
	for _, m := range members {
		if m.Status != MemberActive {
			continue
		}
		if r, err := g.store.GetRole(ctx, m.RoleID); err == nil {
			roles = append(roles, r)
		}
	}

	if fields := strings.Fields(rest); len(fields) > 0 {
		first := strings.TrimPrefix(fields[0], "@")
		for _, r := range roles {
			if strings.EqualFold(first, r.ID) || strings.EqualFold(first, r.Name) {
				targetID = r.ID
				rest = strings.TrimSpace(strings.TrimPrefix(rest, fields[0]))
				break
			}
		}
	}

	if targetID != "" {
		for _, r := range roles {
			if r.ID == targetID {
				return r, rest
			}
		}
		if r, err := g.store.GetRole(ctx, targetID); err == nil {
			return r, rest
		}
	}
	if leader.ID != "" {
		return leader, rest
	}
	if len(roles) > 0 {
		return roles[0], rest
	}
	return Role{ID: targetID, Name: targetID}, rest
}

func BuildRoleStatusSnapshot(ctx context.Context, store *Store, projectID string, role Role, now time.Time) string {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	runs, _ := store.ListActiveRuns(ctx, projectID)
	var activeRun *AgentRun
	for i := range runs {
		if runs[i].RoleID == role.ID {
			activeRun = &runs[i]
			break
		}
	}
	tasks, _ := store.ListTasksFiltered(ctx, projectID, "", role.ID)
	var activeTask *Task
	openCount := 0
	for i := range tasks {
		if !IsTerminalTaskStatus(tasks[i].Status) {
			openCount++
			if activeRun != nil && tasks[i].ID == activeRun.TaskID {
				activeTask = &tasks[i]
			} else if activeTask == nil && tasks[i].Status == TaskRunning {
				activeTask = &tasks[i]
			}
		}
	}

	var b strings.Builder
	name := strings.TrimSpace(role.Name)
	if name == "" {
		name = role.ID
	}
	if activeRun != nil {
		elapsed := now.Sub(activeRun.StartedAt.UTC()).Round(time.Second)
		if elapsed < 0 {
			elapsed = 0
		}
		fmt.Fprintf(&b, "⏳ **%s** (`%s`) 正在执行中（已耗时 %s，run=`%s`）", name, role.ID, elapsed, activeRun.ID)
	} else {
		fmt.Fprintf(&b, "🟢 **%s** (`%s`) 当前空闲", name, role.ID)
	}
	if activeTask != nil {
		fmt.Fprintf(&b, "\n当前任务：#%d %s (`%s`)", activeTask.TaskNumber, activeTask.Title, activeTask.Status)
		if msgs, mErr := store.ListMessages(ctx, ListMessagesQuery{
			ProjectID: projectID,
			Target:    fmt.Sprintf("#group:#%d", activeTask.TaskNumber),
			Limit:     1,
		}); mErr == nil && len(msgs) > 0 {
			fmt.Fprintf(&b, "\n工作间最新动态（%s）：%s", msgs[0].SenderName, compactLine(msgs[0].Body, 120))
		}
	} else {
		fmt.Fprintf(&b, "\n名下未终结任务：%d 项", openCount)
	}
	return b.String()
}
