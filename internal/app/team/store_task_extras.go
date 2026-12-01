package team

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrConflict = errors.New("conflict")

type TaskHistoryReport struct {
	Task      Task          `json:"task"`
	Messages  []TeamMessage `json:"messages"`
	Artifacts []Artifact    `json:"artifacts"`
	Runs      []AgentRun    `json:"runs"`
}

func (s *Store) UnassignTask(ctx context.Context, projectID, taskRef, callerRoleID string, allowOverride bool) (Task, error) {
	return s.releaseTaskOwner(ctx, projectID, taskRef, callerRoleID, allowOverride, false, "unassign")
}

func (s *Store) unassignTaskWithCanceledDecisions(ctx context.Context, projectID, taskRef, callerRoleID string, allowOverride bool) (Task, []HumanDecision, error) {
	return s.releaseTaskOwnerWithCanceledDecisions(ctx, projectID, taskRef, callerRoleID, allowOverride, false, "unassign")
}

func (s *Store) DeleteTask(ctx context.Context, projectID, taskRef, callerRoleID, reason string, allowOverride bool) (Task, error) {
	updated, _, err := s.deleteTaskWithCanceledDecisions(ctx, projectID, taskRef, callerRoleID, reason, allowOverride)
	return updated, err
}

func (s *Store) deleteTaskWithCanceledDecisions(ctx context.Context, projectID, taskRef, callerRoleID, reason string, allowOverride bool) (Task, []HumanDecision, error) {
	projectID = strings.TrimSpace(projectID)
	callerRoleID = strings.TrimSpace(callerRoleID)
	reason = strings.TrimSpace(reason)
	if projectID == "" || callerRoleID == "" {
		return Task{}, nil, ErrInvalidArgument
	}
	now := s.nowUTC()
	var updated Task
	var canceled []HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		t, err := getTaskByRefTx(ctx, tx, projectID, taskRef)
		if err != nil {
			return err
		}
		if t.OwnerRoleID != "" && t.OwnerRoleID != callerRoleID && !allowOverride {
			return fmt.Errorf("%w: task #%d is owned by %s", ErrForbidden, t.TaskNumber, t.OwnerRoleID)
		}
		var activeCount int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM agent_runs WHERE task_id = ? AND status IN ('starting', 'running', 'stopping')
		`, t.ID).Scan(&activeCount); err != nil {
			return err
		}
		if activeCount > 0 {
			return fmt.Errorf("%w: task #%d has %d active run(s)", ErrConflict, t.TaskNumber, activeCount)
		}
		t.Status = TaskCanceled
		if reason != "" {
			t.ResultSummary = reason
		} else if strings.TrimSpace(t.ResultSummary) == "" {
			t.ResultSummary = "deleted by " + callerRoleID
		}
		t.Revision++
		t.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET status = ?, result_summary = ?, revision = ?, updated_at = ? WHERE id = ?
		`, string(t.Status), t.ResultSummary, t.Revision, formatTime(now), t.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE inbox_messages SET status = ? WHERE task_id = ? AND status = ?
		`, string(InboxCanceled), t.ID, string(InboxPending)); err != nil {
			return err
		}
		var cancelErr error
		canceled, cancelErr = cancelPendingTaskDecisionsTx(ctx, tx, t.ID, fmt.Sprintf("任务 #%d 已撤消", t.TaskNumber), "system:canceled", now)
		if cancelErr != nil {
			return cancelErr
		}
		updated = t
		return nil
	})
	return updated, canceled, err
}

// CleanupRemovedRoleWork cancels unclaimable pending inbox items and releases non-terminal
// tasks owned by a removed or deleted role so they can be picked up or reassigned.
func (s *Store) CleanupRemovedRoleWork(ctx context.Context, projectID, roleID, reason string) ([]Task, []HumanDecision, error) {
	projectID = strings.TrimSpace(projectID)
	roleID = strings.TrimSpace(roleID)
	if s == nil || roleID == "" {
		return nil, nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var orphaned []Task
	var canceled []HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var txErr error
		orphaned, canceled, txErr = cleanupRemovedRoleWorkTx(ctx, tx, projectID, roleID, reason, s.nowUTC())
		return txErr
	})
	return orphaned, canceled, err
}

func cleanupRemovedRoleWorkTx(ctx context.Context, tx *sql.Tx, projectID, roleID, reason string, now time.Time) ([]Task, []HumanDecision, error) {
	roleID = strings.TrimSpace(roleID)
	projectID = strings.TrimSpace(projectID)
	if tx == nil || roleID == "" {
		return nil, nil, nil
	}
	if projectID != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE inbox_messages SET status = ? WHERE project_id = ? AND target_role_id = ? AND status = ?
		`, string(InboxCanceled), projectID, roleID, string(InboxPending)); err != nil {
			return nil, nil, err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE inbox_messages SET status = ? WHERE target_role_id = ? AND status = ?
		`, string(InboxCanceled), roleID, string(InboxPending)); err != nil {
			return nil, nil, err
		}
	}

	taskQuery := `
		SELECT ` + taskSelectColumns + `
		FROM tasks
		WHERE owner_role_id = ? AND status NOT IN ('done', 'canceled', 'failed')
	`
	taskArgs := []any{roleID}
	if projectID != "" {
		taskQuery += ` AND project_id = ?`
		taskArgs = append(taskArgs, projectID)
	}
	taskQuery += ` ORDER BY rowid ASC`
	tasks, err := queryListTx(ctx, tx, scanTaskRow, taskQuery, taskArgs...)
	if err != nil {
		return nil, nil, err
	}
	var canceled []HumanDecision
	for i := range tasks {
		t := &tasks[i]
		t.OwnerRoleID = ""
		t.AssigneeReason = ""
		t.NativeSessionID = ""
		if t.Status == TaskRunning || t.Status == TaskWaitingHuman {
			t.Status = TaskPending
		}
		t.Revision++
		t.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET owner_role_id = '', assignee_reason = '', native_session_id = '', status = ?, revision = ?, updated_at = ? WHERE id = ?
		`, string(t.Status), t.Revision, formatTime(now), t.ID); err != nil {
			return nil, nil, err
		}
		decCanceled, cErr := cancelPendingTaskDecisionsTx(ctx, tx, t.ID, reason, "system:canceled", now)
		if cErr != nil {
			return nil, nil, cErr
		}
		canceled = append(canceled, decCanceled...)
	}
	return tasks, canceled, nil
}

func (s *Store) GetTaskHistory(ctx context.Context, projectID, taskRef string, limit int) (TaskHistoryReport, error) {
	t, err := s.GetTaskByRef(ctx, projectID, taskRef)
	if err != nil {
		return TaskHistoryReport{}, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	workroomTarget := fmt.Sprintf("#group:#%d", t.TaskNumber)
	var msgs []TeamMessage
	var runs []AgentRun
	if err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT `+messageSelectColumns+`
			FROM messages
			WHERE project_id = ? AND (task_id = ? OR target = ?)
			ORDER BY seq ASC LIMIT ?
		`, t.ProjectID, t.ID, workroomTarget, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m, scanErr := scanMessageRow(rows)
			if scanErr != nil {
				return scanErr
			}
			msgs = append(msgs, m)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		runRows, err := tx.QueryContext(ctx, `
			SELECT id, project_id, role_id, task_id, carrier_instance_id,
			       native_session_id, native_turn_id, worktree_path, spec_version,
			       status, exit_reason, started_at, ended_at
			FROM agent_runs
			WHERE task_id = ?
			ORDER BY started_at ASC LIMIT ?
		`, t.ID, limit)
		if err != nil {
			return err
		}
		defer runRows.Close()
		for runRows.Next() {
			var r AgentRun
			var st, sa, ea string
			if err := runRows.Scan(&r.ID, &r.ProjectID, &r.RoleID, &r.TaskID, &r.CarrierInstanceID,
				&r.NativeSessionID, &r.NativeTurnID, &r.WorktreePath, &r.SpecVersion,
				&st, &r.ExitReason, &sa, &ea); err != nil {
				return err
			}
			r.Status = RunStatus(st)
			r.StartedAt = parseTime(sa)
			r.EndedAt = parseTime(ea)
			runs = append(runs, r)
		}
		return runRows.Err()
	}); err != nil {
		return TaskHistoryReport{}, err
	}
	arts, err := s.ListArtifacts(ctx, t.ProjectID, t.ID)
	if err != nil {
		return TaskHistoryReport{}, err
	}
	return TaskHistoryReport{
		Task:      t,
		Messages:  msgs,
		Artifacts: arts,
		Runs:      runs,
	}, nil
}

func (s *Store) ConvertMessageToTask(ctx context.Context, projectID, msgRef, title, desc, ownerRoleID, callerRoleID string) (Task, *InboxMessage, TeamMessage, error) {
	srcMsg, err := s.GetMessageByRef(ctx, projectID, msgRef)
	if err != nil {
		return Task{}, nil, TeamMessage{}, err
	}
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		firstLine := srcMsg.Body
		if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
			firstLine = firstLine[:idx]
		}
		cleanTitle = compactLine(firstLine, 64)
		if cleanTitle == "" {
			cleanTitle = "跟进消息 " + firstNonEmpty(srcMsg.ShortID, srcMsg.ID)
		}
	}
	cleanDesc := strings.TrimSpace(desc)
	if cleanDesc == "" {
		cleanDesc = strings.TrimSpace(srcMsg.Body)
	}
	task, inbox, err := s.CreateTask(ctx, CreateTaskRequest{
		ProjectID:       projectID,
		Title:           cleanTitle,
		Description:     cleanDesc,
		OwnerRoleID:     strings.TrimSpace(ownerRoleID),
		FromActor:       "role:" + strings.TrimSpace(callerRoleID),
		SourceMsgID:     firstNonEmpty(srcMsg.FeishuMsgID, srcMsg.ID),
		ThreadRootMsgID: strings.TrimSpace(srcMsg.FeishuMsgID),
	})
	if err != nil {
		return Task{}, nil, TeamMessage{}, err
	}
	return task, inbox, srcMsg, nil
}
