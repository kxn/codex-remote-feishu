package team

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var ErrConflict = errors.New("conflict")

type TaskHistoryReport struct {
	Task      Task          `json:"task"`
	Messages  []TeamMessage `json:"messages"`
	Artifacts []Artifact    `json:"artifacts"`
	Runs      []AgentRun    `json:"runs"`
}

func (s *Store) UnassignTask(ctx context.Context, projectID, taskRef, callerRoleID string, allowOverride bool) (Task, error) {
	projectID = strings.TrimSpace(projectID)
	callerRoleID = strings.TrimSpace(callerRoleID)
	if projectID == "" || callerRoleID == "" {
		return Task{}, ErrInvalidArgument
	}
	now := s.nowUTC()
	var updated Task
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		t, err := getTaskByRefTx(ctx, tx, projectID, taskRef)
		if err != nil {
			return err
		}
		if IsTerminalTaskStatus(t.Status) {
			return fmt.Errorf("%w: cannot unassign terminal task (%s)", ErrInvalidArgument, t.Status)
		}
		if t.OwnerRoleID != "" && t.OwnerRoleID != callerRoleID && !allowOverride {
			return fmt.Errorf("%w: task #%d is owned by %s", ErrForbidden, t.TaskNumber, t.OwnerRoleID)
		}
		t.OwnerRoleID = ""
		t.AssigneeReason = ""
		if t.Status == TaskRunning || t.Status == TaskWaitingHuman {
			t.Status = TaskPending
		}
		t.Revision++
		t.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET owner_role_id = '', assignee_reason = '', status = ?, revision = ?, updated_at = ? WHERE id = ?
		`, string(t.Status), t.Revision, formatTime(now), t.ID); err != nil {
			return err
		}
		updated = t
		return nil
	})
	return updated, err
}

func (s *Store) DeleteTask(ctx context.Context, projectID, taskRef, callerRoleID, reason string, allowOverride bool) (Task, error) {
	projectID = strings.TrimSpace(projectID)
	callerRoleID = strings.TrimSpace(callerRoleID)
	reason = strings.TrimSpace(reason)
	if projectID == "" || callerRoleID == "" {
		return Task{}, ErrInvalidArgument
	}
	now := s.nowUTC()
	var updated Task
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
		updated = t
		return nil
	})
	return updated, err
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
