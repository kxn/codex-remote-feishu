package team

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
)

const interruptedTurnCode = "runtime_exit_before_turn_completed"
const maxInterruptedTurnRetries = 2

const interruptedTurnResumeContext = "\n\n<runtime-interrupted-recovery>\n上一轮原生运行在真实 turn.completed 前退出；已产生的文本、会话和工作区仍然保留。请续接原会话，先核对当前任务、工作区和已经执行的外部操作/回执，只继续尚未完成的部分；不要重做已确认完成的发送、发布、提交或其他外部操作。若原会话不可恢复，也先读取已有产出再继续，不要重建或清空工作区。\n</runtime-interrupted-recovery>"

type interruptedTurnRecovery struct {
	matched   bool
	requeue   bool
	exhausted bool
	reason    string
}

func isInterruptedTurnFailure(reason string) bool {
	reason = strings.TrimSpace(reason)
	return reason == interruptedTurnCode || strings.HasPrefix(reason, interruptedTurnCode+":")
}

// The wire's explicit failure-code prefix is trusted lifecycle metadata. A
// mention in arbitrary assistant text or another failure's message is not.
func (c *Coordinator) planInterruptedTurnRecovery(ctx context.Context, run AgentRun, handle *activeRunHandle, status RunStatus, reason string) (interruptedTurnRecovery, error) {
	plan := interruptedTurnRecovery{reason: reason}
	if status != RunFailed || run.Status == RunStopping || !isInterruptedTurnFailure(reason) || handle == nil || handle.inboxID == "" || handle.stopped {
		return plan, nil
	}
	if run.TaskID == "" && c.guards != nil && c.guards.HasOutboundActivity(run.ID) {
		return plan, nil
	}
	marker := fmt.Sprintf("[recovery-inbox-sha256:%x]", sha256.Sum256([]byte(handle.inboxID)))
	err := c.store.WithTx(ctx, func(tx *sql.Tx) error {
		role, err := getRoleTx(ctx, tx, run.RoleID)
		if err != nil {
			return err
		}
		project, err := getProjectTx(ctx, tx, run.ProjectID)
		if err != nil {
			return err
		}
		if project.Status != ProjectActive || NormalizeNodeID(role.NodeID) != NormalizeNodeID(run.NodeID) ||
			!strings.EqualFold(role.Backend, string(handle.backend)) || ProjectWorkspaceIdentity(project) != handle.workspaceIdentity {
			return nil
		}
		member, err := getProjectMemberTx(ctx, tx, run.ProjectID, run.RoleID)
		if err != nil {
			return err
		}
		if member.Status != MemberActive {
			return nil
		}
		var inboxProject, inboxRole, inboxStatus string
		if err := tx.QueryRowContext(ctx, `SELECT project_id, target_role_id, status FROM inbox_messages WHERE id = ?`, handle.inboxID).Scan(&inboxProject, &inboxRole, &inboxStatus); err != nil {
			return err
		}
		if inboxProject != run.ProjectID || inboxRole != run.RoleID || InboxStatus(inboxStatus) == InboxCanceled {
			return nil
		}
		if run.TaskID != "" {
			task, err := getTaskTx(ctx, tx, run.TaskID)
			if err != nil {
				return err
			}
			if task.OwnerRoleID != run.RoleID || task.SpecVersion != run.SpecVersion || IsTerminalTaskStatus(task.Status) || task.Status == TaskReview || task.Status == TaskWaitingHuman {
				return nil
			}
		}
		var previousFailures int
		prefix := interruptedTurnCode + ":"
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM agent_runs
			WHERE project_id = ? AND role_id = ? AND status = ? AND id <> ?
			  AND substr(exit_reason, 1, ?) = ?
			  AND substr(exit_reason, -?) = ?
		`, run.ProjectID, run.RoleID, string(RunFailed), run.ID, len(prefix), prefix, len(marker), marker).Scan(&previousFailures); err != nil {
			return err
		}
		plan.matched = true
		plan.requeue = previousFailures < maxInterruptedTurnRetries
		plan.exhausted = !plan.requeue
		detail := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(reason), interruptedTurnCode))
		detail = strings.TrimSpace(strings.TrimPrefix(detail, ":"))
		plan.reason = fmt.Sprintf("%s: %s [automatic-resume-attempt=%d] %s", interruptedTurnCode, detail, previousFailures+1, marker)
		if plan.requeue {
			// Preserve the original input and append one idempotent continuation
			// instruction, so a resume verifies past side effects before acting.
			_, err = tx.ExecContext(ctx, `UPDATE inbox_messages SET content = CASE
				WHEN substr(content, -length(?)) = ? THEN content ELSE content || ? END WHERE id = ?`,
				interruptedTurnResumeContext, interruptedTurnResumeContext, interruptedTurnResumeContext, handle.inboxID)
			return err
		}
		if run.TaskID != "" {
			// A running task with a settled inbox would otherwise be resurrected
			// by the stalled-task guard under a fresh inbox and a fresh budget.
			_, err = tx.ExecContext(ctx, `UPDATE tasks SET status = ?, blocked_reason = ?, updated_at = ?
				WHERE id = ? AND owner_role_id = ? AND status IN ('pending', 'running', 'waiting_node')`,
				string(TaskWaitingHuman), "runtime_exit_recovery_exhausted", formatTime(c.cfg.Now().UTC()), run.TaskID, run.RoleID)
			return err
		}
		return nil
	})
	return plan, err
}

func (c *Coordinator) notifyInterruptedTurnExhausted(ctx context.Context, run AgentRun) {
	text := "原生运行连续退出且未完成当前轮次，已用完本条输入的 2 次自动续接；已保留会话、工作区和现有产出，停止自动循环。请检查运行环境后重新发送指令继续，团队不会把这次执行标记为完成。"
	_, _, _ = c.store.AppendMessage(ctx, TeamMessage{
		ProjectID: run.ProjectID, Target: "#group", TaskID: run.TaskID,
		SenderType: "system", SenderID: "system:runtime-recovery", SenderName: "系统", Kind: "system", Body: text,
	})
	c.postGuardFeishuNotice(ctx, run.ProjectID, run.RoleID, text, true)
}
