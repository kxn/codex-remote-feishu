package team

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const defaultRejectionArbitrationThreshold = 3

func isTaskIsolatedRun(role Role, taskPtr *Task) bool {
	return role.EffectiveMaxConcurrency() > 1 && taskPtr != nil && strings.TrimSpace(taskPtr.ID) != ""
}

type preparedRunExec struct {
	worktreePath   string
	sessionID      string
	isFreshSession bool
	recycleReason  string
	taskIsolated   bool
}

func (c *Coordinator) prepareRunExecutionContext(
	ctx context.Context,
	project Project,
	role Role,
	member ProjectMember,
	taskPtr *Task,
	now time.Time,
) (preparedRunExec, error) {
	isolated := isTaskIsolatedRun(role, taskPtr)
	if isolated {
		worktreePath := strings.TrimSpace(taskPtr.WorktreePath)
		if c.workspaces != nil {
			wt, branch, err := c.workspaces.EnsureTaskWorkspace(ctx, project, *taskPtr)
			if err != nil {
				return preparedRunExec{}, err
			}
			worktreePath = wt
			_ = c.store.UpdateTaskWorkspace(ctx, taskPtr.ID, wt, branch)
		} else if worktreePath == "" {
			worktreePath = member.WorktreePath
		}
		sessionID := strings.TrimSpace(taskPtr.NativeSessionID)
		return preparedRunExec{
			worktreePath:   worktreePath,
			sessionID:      sessionID,
			isFreshSession: sessionID == "",
			taskIsolated:   true,
		}, nil
	}

	worktreePath := member.WorktreePath
	if c.workspaces != nil {
		wt, err := c.workspaces.EnsureMemberWorkspace(ctx, project, role.ID)
		if err != nil {
			return preparedRunExec{}, err
		}
		worktreePath = wt
		_ = c.store.UpdateMemberSessionAndWorktree(ctx, project.ID, role.ID, "", worktreePath)
	}
	ctxTokens := c.guards.ContextTokens(project.ID, role.ID)
	ctxPct := c.guards.ContextUtilization(project.ID, role.ID)
	recycled, recycleReason := ShouldRecycleSessionWithUsage(member, ctxTokens, ctxPct, now, c.effectiveRecyclePolicy())
	sessionID := strings.TrimSpace(member.NativeSessionID)
	if recycled {
		_ = c.store.ClearMemberSession(ctx, project.ID, role.ID)
		c.releaseWarmRole(project.ID, role.ID)
		c.ledger.ResetSession(project.ID, role.ID)
		c.guards.ResetContextUtilization(project.ID, role.ID)
		c.liveStall.RecordProgress(project.ID, role.ID)
		sessionID = ""
	}
	return preparedRunExec{
		worktreePath:   worktreePath,
		sessionID:      sessionID,
		isFreshSession: sessionID == "",
		recycleReason:  recycleReason,
	}, nil
}

func (c *Coordinator) releaseRunToken(handle *activeRunHandle, projectID, roleID string) {
	if handle != nil {
		if strings.TrimSpace(handle.tokenFilePath) != "" {
			if strings.TrimSpace(handle.token) != "" {
				ClearTokenFileIfMatches(handle.tokenFilePath, handle.token)
			} else {
				ClearTokenFile(handle.tokenFilePath)
			}
			return
		}
		if !handle.taskIsolated {
			ClearRoleTokenFile(handle.teamHomeDir)
		}
		return
	}
	if th := c.projectRoleTeamHomeDir(projectID, roleID); th != "" {
		ClearRoleTokenFile(th)
	}
}

func isReviewRejection(caller Role, prev Task, toRoleID string) bool {
	if caller.IsLeader {
		return false
	}
	target := strings.TrimSpace(toRoleID)
	if target == "" || target == caller.ID {
		return false
	}
	if caller.ReviewerIsolation || strings.EqualFold(strings.TrimSpace(caller.Archetype), "verify-gate") {
		return true
	}
	return prev.Status == TaskReview
}

func executeTaskAssignWithArbitration(
	ctx context.Context,
	coord *Coordinator,
	caller callerContext,
	existing Task,
	req taskAssignPayload,
) (Task, *InboxMessage, bool, error) {
	if coord == nil || coord.store == nil {
		return Task{}, nil, false, ErrInvalidArgument
	}
	opts := AssignTaskOptions{}
	escalated := false
	targetRoleID := strings.TrimSpace(req.ToRoleID)
	reason := strings.TrimSpace(req.Reason)

	if caller.Role.IsLeader {
		opts.ResetReject = true
	} else if isReviewRejection(caller.Role, existing, targetRoleID) {
		opts.IncrementReject = true
		nextRejectCount := existing.RejectCount + 1
		leaderID := strings.TrimSpace(caller.Project.LeaderRoleID)
		if nextRejectCount >= defaultRejectionArbitrationThreshold && leaderID != "" && leaderID != caller.Role.ID {
			if m, err := coord.store.GetProjectMember(ctx, caller.Project.ID, leaderID); err == nil && m.Status == MemberActive {
				targetRoleID = leaderID
				escalated = true
				reviewerLabel := firstNonEmptyTrimmed(caller.Role.Name, caller.Role.ID)
				intendedTarget := strings.TrimSpace(req.ToRoleID)
				opts.InboxContentOverride = fmt.Sprintf(
					"[连续打回仲裁 #%d（累计第 %d 轮打回）] 任务：%s\n原审核人：%s | 拟退回给：%s\n最新退回原因：%s\n\n请总负责人评估当前卡点并做仲裁（`task assign` 重新派单会自动清零打回计数）：\n1. 若原开发能力不足或偏航：改派强模型角色接手收口，或补充明确约束后再重修；\n2. 若属无关紧要的微差挑刺：核对事实后直接更新为 `done` 放行；\n3. 若涉及主观审美/需求歧义：用 `teamctl decision ask` 附现状说明/对比图交由人类拍板。",
					existing.TaskNumber, nextRejectCount, existing.Title, reviewerLabel, intendedTarget, firstNonEmptyTrimmed(reason, "(未填写详细原因)"),
				)
				if reason == "" {
					reason = fmt.Sprintf("连续第 %d 轮审核未过，升级总负责人仲裁", nextRejectCount)
				} else {
					reason = fmt.Sprintf("连续第 %d 轮打回仲裁：%s", nextRejectCount, reason)
				}
			}
		}
	}

	updated, inbox, err := coord.store.AssignTaskWithOptions(ctx, caller.Project.ID, req.Task, targetRoleID, reason, caller.Role.ID, opts)
	return updated, inbox, escalated, err
}

func formatConcurrentMemberStatusLines(
	now time.Time,
	activeMembers []ProjectMember,
	roles map[string]Role,
	tasks []Task,
	activeRuns []ActiveRunSnapshot,
) (memberLines []string, busyHeaderParts []string, busySlotCount int) {
	runsByRole := map[string][]ActiveRunSnapshot{}
	for _, run := range activeRuns {
		runsByRole[run.RoleID] = append(runsByRole[run.RoleID], run)
	}
	taskNumbers := make(map[string]int, len(tasks))
	for _, t := range tasks {
		if t.ID != "" && t.TaskNumber > 0 {
			taskNumbers[t.ID] = t.TaskNumber
		}
	}

	for _, m := range activeMembers {
		role := roles[m.RoleID]
		roleLabel := firstNonEmptyTrimmed(role.Name, m.RoleID)
		runs := runsByRole[m.RoleID]
		if len(runs) == 0 {
			memberLines = append(memberLines, fmt.Sprintf("- **%s**：空闲", roleLabel))
			continue
		}
		busySlotCount += len(runs)
		maxConc := role.EffectiveMaxConcurrency()
		if maxConc <= 1 && len(runs) == 1 {
			run := runs[0]
			phase := firstNonEmptyTrimmed(run.Phase, "处理中")
			elapsed := formatCompactDuration(now.Sub(run.StartedAt))
			memberLines = append(memberLines, fmt.Sprintf("- **%s**：%s（%s）", roleLabel, phase, elapsed))
			if len(busyHeaderParts) < 2 {
				busyHeaderParts = append(busyHeaderParts, fmt.Sprintf("%s(%s/%s)", compactLine(roleLabel, 10), compactLine(phase, 8), elapsed))
			}
			continue
		}

		slotSummaries := make([]string, 0, len(runs))
		for _, run := range runs {
			phase := firstNonEmptyTrimmed(run.Phase, "处理中")
			elapsed := formatCompactDuration(now.Sub(run.StartedAt))
			if num := taskNumbers[run.TaskID]; num > 0 {
				slotSummaries = append(slotSummaries, fmt.Sprintf("#%d %s(%s)", num, compactLine(phase, 8), elapsed))
			} else {
				slotSummaries = append(slotSummaries, fmt.Sprintf("%s(%s)", compactLine(phase, 10), elapsed))
			}
		}
		memberLines = append(memberLines, fmt.Sprintf("- **%s (%d/%d)**：%s", roleLabel, len(runs), maxConc, strings.Join(slotSummaries, " · ")))
		if len(busyHeaderParts) < 2 {
			longest := formatCompactDuration(now.Sub(runs[0].StartedAt))
			busyHeaderParts = append(busyHeaderParts, fmt.Sprintf("%s(%d/%d·%s)", compactLine(roleLabel, 8), len(runs), maxConc, longest))
		}
	}
	return memberLines, busyHeaderParts, busySlotCount
}
