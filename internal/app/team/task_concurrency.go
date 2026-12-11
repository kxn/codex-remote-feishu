package team

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const defaultRejectionArbitrationThreshold = 2

func isTaskIsolatedRun(role Role, taskPtr *Task) bool {
	return role.EffectiveMaxConcurrency() > 1 && taskPtr != nil && strings.TrimSpace(taskPtr.ID) != ""
}

type preparedRunExec struct {
	worktreePath   string
	gitBranch      string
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
	targetNodeID := NormalizeNodeID(role.NodeID)
	isolated := isTaskIsolatedRun(role, taskPtr)
	if targetNodeID != LocalNodeID {
		var sessionID, gitBranch string
		if isolated {
			if taskPtr != nil && NormalizeNodeID(taskPtr.AssignedNodeID) == targetNodeID {
				sessionID = strings.TrimSpace(taskPtr.NativeSessionID)
			}
			if taskPtr != nil {
				gitBranch = strings.TrimSpace(taskPtr.GitBranch)
				if gitBranch == "" {
					taskToken := sanitizePathToken(taskPtr.ID, "task")
					if taskPtr.TaskNumber > 0 {
						taskToken = fmt.Sprintf("task-%d", taskPtr.TaskNumber)
					}
					gitBranch = fmt.Sprintf("team/%s/%s", sanitizePathToken(project.ID, "project"), taskToken)
				}
			}
			return preparedRunExec{
				worktreePath:   "",
				gitBranch:      gitBranch,
				sessionID:      sessionID,
				isFreshSession: sessionID == "",
				taskIsolated:   true,
			}, nil
		}
		if NormalizeNodeID(member.SessionNodeID) == targetNodeID {
			sessionID = strings.TrimSpace(member.NativeSessionID)
		}
		gitBranch = fmt.Sprintf("team/%s/%s", sanitizePathToken(project.ID, "project"), sanitizePathToken(role.ID, "role"))
		if taskPtr != nil && strings.TrimSpace(taskPtr.GitBranch) != "" {
			gitBranch = strings.TrimSpace(taskPtr.GitBranch)
		}
		return preparedRunExec{
			worktreePath:   "",
			gitBranch:      gitBranch,
			sessionID:      sessionID,
			isFreshSession: sessionID == "",
			taskIsolated:   false,
		}, nil
	}

	if isolated {
		worktreePath := strings.TrimSpace(taskPtr.WorktreePath)
		gitBranch := strings.TrimSpace(taskPtr.GitBranch)
		if c.workspaces != nil {
			wt, branch, err := c.workspaces.EnsureTaskWorkspace(ctx, project, *taskPtr)
			if err != nil {
				return preparedRunExec{}, err
			}
			worktreePath = wt
			gitBranch = branch
			_ = c.store.UpdateTaskWorkspace(ctx, taskPtr.ID, wt, branch)
			taskPtr.WorktreePath = wt
			taskPtr.GitBranch = branch
		} else if worktreePath == "" {
			worktreePath = member.WorktreePath
		}
		sessionID := ""
		var recycled bool
		var recycleReason string
		if NormalizeNodeID(taskPtr.AssignedNodeID) == LocalNodeID {
			sessionID = strings.TrimSpace(taskPtr.NativeSessionID)
			if sessionID != "" && !taskPtr.UpdatedAt.IsZero() {
				ctxTokens := c.guards.ContextTokensForScope(project.ID, role.ID, taskPtr.ID)
				ctxPct := c.guards.ContextUtilizationForScope(project.ID, role.ID, taskPtr.ID)
				probe := ProjectMember{
					NativeSessionID: sessionID,
					LastActiveAt:    taskPtr.UpdatedAt,
				}
				recycled, recycleReason = ShouldRecycleSessionWithUsage(probe, ctxTokens, ctxPct, now, c.effectiveRecyclePolicy())
				if recycled {
					if c.store != nil {
						_ = c.store.ClearTaskSession(ctx, taskPtr.ID)
					}
					c.releaseWarmTask(project.ID, role.ID, taskPtr.ID)
					c.ledger.ResetSessionForScope(project.ID, role.ID, taskPtr.ID)
					c.guards.ResetContextUtilizationForScope(project.ID, role.ID, taskPtr.ID)
					c.liveStall.RecordProgress(project.ID, role.ID)
					sessionID = ""
				}
			}
		}
		return preparedRunExec{
			worktreePath:   worktreePath,
			gitBranch:      gitBranch,
			sessionID:      sessionID,
			isFreshSession: sessionID == "",
			recycleReason:  recycleReason,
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
	memberBranch := ""
	if isIsolatedFromMainWorkspace(project.WorkspaceRoot, worktreePath) && isGitWorkTree(ctx, worktreePath) {
		memberBranch = fmt.Sprintf("team/%s/%s", sanitizePathToken(project.ID, "project"), sanitizePathToken(role.ID, "role"))
	}
	var taskBranch string
	if taskPtr != nil && strings.TrimSpace(taskPtr.ID) != "" {
		if strings.TrimSpace(taskPtr.WorktreePath) == "" && !role.IsLeader && !role.ReviewerIsolation && memberBranch != "" && c.store != nil {
			_ = c.store.UpdateTaskWorkspace(ctx, taskPtr.ID, worktreePath, memberBranch)
			taskPtr.WorktreePath = worktreePath
			taskPtr.GitBranch = memberBranch
		}
		taskBranch = strings.TrimSpace(taskPtr.GitBranch)
	}
	sessionID := ""
	var recycled bool
	var recycleReason string
	if NormalizeNodeID(member.SessionNodeID) == LocalNodeID {
		ctxTokens := c.guards.ContextTokens(project.ID, role.ID)
		ctxPct := c.guards.ContextUtilization(project.ID, role.ID)
		recycled, recycleReason = ShouldRecycleSessionWithUsage(member, ctxTokens, ctxPct, now, c.effectiveRecyclePolicy())
		sessionID = strings.TrimSpace(member.NativeSessionID)
		if recycled {
			_ = c.store.ClearMemberSession(ctx, project.ID, role.ID)
			c.releaseWarmRole(project.ID, role.ID)
			c.ledger.ResetSession(project.ID, role.ID)
			c.guards.ResetContextUtilization(project.ID, role.ID)
			c.liveStall.RecordProgress(project.ID, role.ID)
			sessionID = ""
		}
	}
	return preparedRunExec{
		worktreePath:   worktreePath,
		gitBranch:      firstNonEmpty(taskBranch, memberBranch),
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

func (c *Coordinator) releaseWarmTask(projectID, roleID, taskID string) {
	if c == nil || c.runtime == nil {
		return
	}
	if ctrl, ok := c.runtime.(WarmTaskCarrierController); ok {
		ctrl.ReleaseWarmTask(projectID, roleID, taskID)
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

// canCallerAssignTask prevents non-leader, non-reviewer workers from bypassing the Leader
// to directly reassign tasks to other worker/QA teammates.
func canCallerAssignTask(caller callerContext, targetRoleID string) bool {
	leaderID := strings.TrimSpace(caller.Project.LeaderRoleID)
	if caller.Role.IsLeader || leaderID == "" || caller.Role.ID == leaderID {
		return true
	}
	if caller.Role.ReviewerIsolation || strings.EqualFold(strings.TrimSpace(caller.Role.Archetype), "verify-gate") {
		return true
	}
	target := strings.TrimSpace(targetRoleID)
	return target == leaderID || target == caller.Role.ID
}

func executeTaskAssignWithArbitration(
	ctx context.Context,
	coord *Coordinator,
	caller callerContext,
	existing Task,
	req taskAssignPayload,
) (Task, *InboxMessage, bool, error) {
	updated, inbox, escalated, _, err := executeTaskAssignWithArbitrationAndDecisions(ctx, coord, caller, existing, req)
	return updated, inbox, escalated, err
}

func executeTaskAssignWithArbitrationAndDecisions(
	ctx context.Context,
	coord *Coordinator,
	caller callerContext,
	existing Task,
	req taskAssignPayload,
) (Task, *InboxMessage, bool, []HumanDecision, error) {
	if coord == nil || coord.store == nil {
		return Task{}, nil, false, nil, ErrInvalidArgument
	}
	opts := AssignTaskOptions{}
	targetRoleID := strings.TrimSpace(req.ToRoleID)
	reason := strings.TrimSpace(req.Reason)

	if caller.Role.IsLeader {
		opts.ResetReject = true
	} else if isReviewRejection(caller.Role, existing, targetRoleID) {
		opts.IncrementReject = true
		opts.ArbitrationLeaderRoleID = strings.TrimSpace(caller.Project.LeaderRoleID)
		opts.ArbitrationThreshold = defaultRejectionArbitrationThreshold
		opts.ArbitrationCallerLabel = firstNonEmptyTrimmed(caller.Role.Name, caller.Role.ID)
	}

	updated, inbox, canceledDecisions, err := coord.store.assignTaskWithOptionsAndCanceledDecisions(ctx, caller.Project.ID, req.Task, targetRoleID, reason, caller.Role.ID, opts)
	if err != nil {
		return updated, inbox, false, nil, err
	}
	escalated := opts.IncrementReject &&
		opts.ArbitrationLeaderRoleID != "" &&
		updated.OwnerRoleID == opts.ArbitrationLeaderRoleID &&
		targetRoleID != opts.ArbitrationLeaderRoleID
	return updated, inbox, escalated, canceledDecisions, nil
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
			badges := formatActiveRunObservationBadges(now, run)
			memberLines = append(memberLines, fmt.Sprintf("- **%s**：%s（%s）%s", roleLabel, phase, elapsed, badges))
			if len(busyHeaderParts) < 2 {
				busyHeaderParts = append(busyHeaderParts, fmt.Sprintf("%s(%s/%s)", compactLine(roleLabel, 10), compactLine(phase, 8), elapsed))
			}
			continue
		}

		slotSummaries := make([]string, 0, len(runs))
		for _, run := range runs {
			phase := firstNonEmptyTrimmed(run.Phase, "处理中")
			elapsed := formatCompactDuration(now.Sub(run.StartedAt))
			badges := formatActiveRunObservationBadges(now, run)
			if num := taskNumbers[run.TaskID]; num > 0 {
				slotSummaries = append(slotSummaries, fmt.Sprintf("#%d %s(%s)%s", num, compactLine(phase, 8), elapsed, badges))
			} else {
				slotSummaries = append(slotSummaries, fmt.Sprintf("%s(%s)%s", compactLine(phase, 10), elapsed, badges))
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
