package team

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const messageSelectColumns = `seq, id, short_id, project_id, target, sender_type, sender_id, sender_name, kind, body, feishu_msg_id, source_msg_id, task_id, attachments_json, created_at`

func scanMessageRow(r rowScanner) (TeamMessage, error) {
	var m TeamMessage
	var createdAt string
	err := r.Scan(
		&m.Seq, &m.ID, &m.ShortID, &m.ProjectID, &m.Target, &m.SenderType, &m.SenderID,
		&m.SenderName, &m.Kind, &m.Body, &m.FeishuMsgID, &m.SourceMsgID, &m.TaskID,
		&m.AttachmentsJSON, &createdAt,
	)
	if err != nil {
		return TeamMessage{}, err
	}
	m.CreatedAt = parseTime(createdAt)
	return m, nil
}

func nextTaskNumberTx(ctx context.Context, tx *sql.Tx, projectID string) (int, error) {
	var maxNum int
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(task_number), 0) FROM tasks WHERE project_id = ?
	`, strings.TrimSpace(projectID)).Scan(&maxNum); err != nil {
		return 0, err
	}
	return maxNum + 1, nil
}

func ParseTaskNumberRef(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "#group:")
	s = strings.TrimPrefix(s, "task:")
	s = strings.TrimPrefix(s, "#")
	if s == "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func (s *Store) GetTaskByRef(ctx context.Context, projectID, ref string) (Task, error) {
	projectID = strings.TrimSpace(projectID)
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Task{}, ErrInvalidArgument
	}
	var out Task
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = getTaskByRefTx(ctx, tx, projectID, ref)
		return err
	})
	return out, err
}

func getTaskByRefTx(ctx context.Context, tx *sql.Tx, projectID, ref string) (Task, error) {
	if num, ok := ParseTaskNumberRef(ref); ok && projectID != "" {
		return queryOneTx(ctx, tx, scanTaskRow, `
			SELECT `+taskSelectColumns+`
			FROM tasks WHERE project_id = ? AND task_number = ?
			LIMIT 1
		`, projectID, num)
	}
	t, err := getTaskTx(ctx, tx, ref)
	if err != nil {
		return Task{}, err
	}
	if projectID != "" && t.ProjectID != projectID {
		return Task{}, ErrNotFound
	}
	return t, nil
}

func (s *Store) ListTasksFiltered(ctx context.Context, projectID, status, ownerRoleID string) ([]Task, error) {
	query := `SELECT ` + taskSelectColumns + ` FROM tasks WHERE project_id = ?`
	args := []any{strings.TrimSpace(projectID)}
	if status = strings.TrimSpace(status); status != "" {
		query += ` AND status = ?`
		args = append(args, status)
	}
	if ownerRoleID = strings.TrimSpace(ownerRoleID); ownerRoleID != "" {
		query += ` AND owner_role_id = ?`
		args = append(args, ownerRoleID)
	}
	query += ` ORDER BY CASE WHEN task_number > 0 THEN task_number ELSE 999999 END ASC, created_at ASC, id ASC`
	return queryList(ctx, s, scanTaskRow, query, args...)
}

func (s *Store) CreateTask(ctx context.Context, req CreateTaskRequest) (Task, *InboxMessage, error) {
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.Title = strings.TrimSpace(req.Title)
	req.OwnerRoleID = strings.TrimSpace(req.OwnerRoleID)
	if req.ProjectID == "" || req.Title == "" {
		return Task{}, nil, ErrInvalidArgument
	}
	now := s.nowUTC()
	var task Task
	var inbox *InboxMessage
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		project, err := getProjectTx(ctx, tx, req.ProjectID)
		if err != nil {
			return err
		}
		if project.Status != ProjectActive {
			return ErrInactiveProject
		}
		if req.OwnerRoleID != "" {
			member, err := getProjectMemberTx(ctx, tx, req.ProjectID, req.OwnerRoleID)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					return ErrInactiveMember
				}
				return err
			}
			if member.Status != MemberActive {
				return ErrInactiveMember
			}
		}
		taskNum, err := nextTaskNumberTx(ctx, tx, req.ProjectID)
		if err != nil {
			return err
		}
		assignedNodeID := LocalNodeID
		if strings.TrimSpace(req.OwnerRoleID) != "" {
			if rRow, rErr := getRoleTx(ctx, tx, req.OwnerRoleID); rErr == nil {
				assignedNodeID = NormalizeNodeID(rRow.NodeID)
			}
		}
		task = Task{
			ID:               NewID("task"),
			TaskNumber:       taskNum,
			ProjectID:        req.ProjectID,
			ParentTaskID:     strings.TrimSpace(req.ParentTaskID),
			Title:            req.Title,
			Description:      strings.TrimSpace(req.Description),
			OwnerRoleID:      req.OwnerRoleID,
			AssignedNodeID:   assignedNodeID,
			ArtifactRefsJSON: "[]",
			AssigneeReason:   strings.TrimSpace(req.AssigneeReason),
			SourceMsgID:      strings.TrimSpace(req.SourceMsgID),
			ThreadRootMsgID:  strings.TrimSpace(req.ThreadRootMsgID),
			BaseRef:          strings.TrimSpace(req.BaseRef),
			SpecVersion:      1,
			Revision:         1,
			Status:           TaskPending,
			CreatedAt:        now,
			UpdatedAt:        now,
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO tasks (
				id, task_number, project_id, parent_task_id, title, description, owner_role_id,
				assigned_node_id, blocked_reason, artifact_refs_json,
				assignee_reason, source_msg_id, thread_root_msg_id, workroom_card_msg_id,
				base_ref, spec_version, revision, status, result_summary, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', '[]', ?, ?, ?, '', ?, ?, ?, ?, '', ?, ?)
		`, task.ID, task.TaskNumber, task.ProjectID, task.ParentTaskID, task.Title, task.Description, task.OwnerRoleID,
			task.AssignedNodeID,
			task.AssigneeReason, task.SourceMsgID, task.ThreadRootMsgID,
			task.BaseRef, task.SpecVersion, task.Revision, string(task.Status), formatTime(now), formatTime(now)); err != nil {
			return err
		}
		if req.OwnerRoleID != "" {
			content := fmt.Sprintf("[新任务 #%d] %s", task.TaskNumber, task.Title)
			if task.AssigneeReason != "" {
				content += "\n指派原因：" + task.AssigneeReason
			}
			if task.Description != "" {
				content += "\n\n" + task.Description
			}
			msg, inserted, err := insertInboxTx(ctx, tx, InboxMessage{
				DedupKey:     "task_create:" + task.ID + ":v1",
				ProjectID:    req.ProjectID,
				TaskID:       task.ID,
				TargetRoleID: req.OwnerRoleID,
				FromActor:    strings.TrimSpace(req.FromActor),
				SourceMsgID:  strings.TrimSpace(req.SourceMsgID),
				Content:      content,
			}, now)
			if err != nil {
				return err
			}
			if inserted {
				inbox = &msg
			}
		}
		return nil
	})
	return task, inbox, err
}

func (s *Store) ClaimTask(ctx context.Context, projectID, taskRef, callerRoleID string) (Task, error) {
	updated, _, err := s.claimTaskWithCanceledDecisions(ctx, projectID, taskRef, callerRoleID)
	return updated, err
}

func (s *Store) claimTaskWithCanceledDecisions(ctx context.Context, projectID, taskRef, callerRoleID string) (Task, []HumanDecision, error) {
	projectID = strings.TrimSpace(projectID)
	callerRoleID = strings.TrimSpace(callerRoleID)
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
		if IsTerminalTaskStatus(t.Status) {
			return fmt.Errorf("%w: cannot claim terminal task (%s)", ErrInvalidArgument, t.Status)
		}
		if t.OwnerRoleID != "" && t.OwnerRoleID != callerRoleID {
			return fmt.Errorf("%w: task #%d already claimed by %s", ErrInvalidArgument, t.TaskNumber, t.OwnerRoleID)
		}
		member, err := getProjectMemberTx(ctx, tx, projectID, callerRoleID)
		if err != nil || member.Status != MemberActive {
			return ErrInactiveMember
		}
		var roleNodeID string
		_ = tx.QueryRowContext(ctx, `SELECT node_id FROM roles WHERE id = ?`, callerRoleID).Scan(&roleNodeID)
		prevOwner := strings.TrimSpace(t.OwnerRoleID)
		t.OwnerRoleID = callerRoleID
		t.AssignedNodeID = NormalizeNodeID(roleNodeID)
		t.Status = TaskRunning
		if prevOwner != callerRoleID {
			t.NativeSessionID = ""
		}
		t.Revision++
		t.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET owner_role_id = ?, assigned_node_id = ?, status = ?, native_session_id = ?, revision = ?, updated_at = ? WHERE id = ?
		`, t.OwnerRoleID, t.AssignedNodeID, string(t.Status), t.NativeSessionID, t.Revision, formatTime(now), t.ID); err != nil {
			return err
		}
		if prevOwner != "" && prevOwner != callerRoleID {
			if _, err := tx.ExecContext(ctx, `
				UPDATE inbox_messages SET status = ? WHERE project_id = ? AND task_id = ? AND target_role_id = ? AND status = ?
			`, string(InboxCanceled), projectID, t.ID, prevOwner, string(InboxPending)); err != nil {
				return err
			}
		}
		var cancelErr error
		canceled, cancelErr = cancelPendingTaskDecisionsTx(ctx, tx, t.ID, fmt.Sprintf("任务 #%d 已被认领执行", t.TaskNumber), "system:canceled", now)
		if cancelErr != nil {
			return cancelErr
		}
		updated = t
		return nil
	})
	return updated, canceled, err
}

func (s *Store) UnclaimTask(ctx context.Context, projectID, taskRef, callerRoleID string, allowLeaderOverride bool) (Task, error) {
	updated, _, err := s.releaseTaskOwnerWithCanceledDecisions(ctx, projectID, taskRef, callerRoleID, allowLeaderOverride, true, "unclaim")
	return updated, err
}

func (s *Store) releaseTaskOwner(ctx context.Context, projectID, taskRef, callerRoleID string, allowOverride, forcePending bool, action string) (Task, error) {
	updated, _, err := s.releaseTaskOwnerWithCanceledDecisions(ctx, projectID, taskRef, callerRoleID, allowOverride, forcePending, action)
	return updated, err
}

func (s *Store) releaseTaskOwnerWithCanceledDecisions(ctx context.Context, projectID, taskRef, callerRoleID string, allowOverride, forcePending bool, action string) (Task, []HumanDecision, error) {
	projectID = strings.TrimSpace(projectID)
	callerRoleID = strings.TrimSpace(callerRoleID)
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
		if IsTerminalTaskStatus(t.Status) {
			return fmt.Errorf("%w: cannot %s terminal task (%s)", ErrInvalidArgument, action, t.Status)
		}
		if t.OwnerRoleID != "" && t.OwnerRoleID != callerRoleID && !allowOverride {
			return fmt.Errorf("%w: task #%d is owned by %s", ErrForbidden, t.TaskNumber, t.OwnerRoleID)
		}
		prevOwner := strings.TrimSpace(t.OwnerRoleID)
		t.OwnerRoleID = ""
		t.AssigneeReason = ""
		t.NativeSessionID = ""
		if forcePending || t.Status == TaskRunning || t.Status == TaskWaitingHuman {
			t.Status = TaskPending
		}
		t.Revision++
		t.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET owner_role_id = '', assignee_reason = '', native_session_id = '', status = ?, revision = ?, updated_at = ? WHERE id = ?
		`, string(t.Status), t.Revision, formatTime(now), t.ID); err != nil {
			return err
		}
		if prevOwner != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE inbox_messages SET status = ? WHERE project_id = ? AND task_id = ? AND target_role_id = ? AND status = ?
			`, string(InboxCanceled), projectID, t.ID, prevOwner, string(InboxPending)); err != nil {
				return err
			}
		}
		var cancelErr error
		canceled, cancelErr = cancelPendingTaskDecisionsTx(ctx, tx, t.ID, fmt.Sprintf("任务 #%d 已取消指派/释放", t.TaskNumber), "system:canceled", now)
		if cancelErr != nil {
			return cancelErr
		}
		updated = t
		return nil
	})
	return updated, canceled, err
}

type AssignTaskOptions struct {
	IncrementReject         bool
	ResetReject             bool
	InboxContentOverride    string
	ArbitrationLeaderRoleID string
	ArbitrationThreshold    int
	ArbitrationCallerLabel  string
}

func (s *Store) AssignTask(ctx context.Context, projectID, taskRef, toRoleID, reason, fromRoleID string) (Task, *InboxMessage, error) {
	return s.AssignTaskWithOptions(ctx, projectID, taskRef, toRoleID, reason, fromRoleID, AssignTaskOptions{})
}

func (s *Store) AssignTaskWithOptions(
	ctx context.Context,
	projectID, taskRef, toRoleID, reason, fromRoleID string,
	opts AssignTaskOptions,
) (Task, *InboxMessage, error) {
	updated, inbox, _, err := s.assignTaskWithOptionsAndCanceledDecisions(ctx, projectID, taskRef, toRoleID, reason, fromRoleID, opts)
	return updated, inbox, err
}

func (s *Store) assignTaskWithOptionsAndCanceledDecisions(
	ctx context.Context,
	projectID, taskRef, toRoleID, reason, fromRoleID string,
	opts AssignTaskOptions,
) (Task, *InboxMessage, []HumanDecision, error) {
	projectID = strings.TrimSpace(projectID)
	toRoleID = strings.TrimSpace(toRoleID)
	reason = strings.TrimSpace(reason)
	if projectID == "" || toRoleID == "" {
		return Task{}, nil, nil, ErrInvalidArgument
	}
	now := s.nowUTC()
	var updated Task
	var inbox *InboxMessage
	var canceled []HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		t, err := getTaskByRefTx(ctx, tx, projectID, taskRef)
		if err != nil {
			return err
		}
		if IsTerminalTaskStatus(t.Status) {
			return fmt.Errorf("%w: cannot assign terminal task (%s)", ErrInvalidArgument, t.Status)
		}
		prevOwner := strings.TrimSpace(t.OwnerRoleID)
		intendedTarget := toRoleID
		if opts.IncrementReject {
			t.RejectCount++
			if t.Status == TaskReview {
				t.Status = TaskPending
			}
			leaderID := strings.TrimSpace(opts.ArbitrationLeaderRoleID)
			if opts.ArbitrationThreshold > 0 && t.RejectCount >= opts.ArbitrationThreshold && leaderID != "" && leaderID != strings.TrimSpace(fromRoleID) {
				if lm, lErr := getProjectMemberTx(ctx, tx, projectID, leaderID); lErr == nil && lm.Status == MemberActive {
					toRoleID = leaderID
					reviewerLabel := firstNonEmptyTrimmed(opts.ArbitrationCallerLabel, fromRoleID)
					opts.InboxContentOverride = fmt.Sprintf(
						"[连续打回仲裁 #%d（累计第 %d 轮打回）] 任务：%s\n原审核人：%s | 拟退回给：%s\n最新退回原因：%s\n\n请总负责人评估当前卡点并做仲裁（`task assign` 重新派单会自动清零打回计数）：\n1. 若原开发能力不足或偏航：改派强模型角色接手收口，或补充明确约束后再重修；\n2. 若属无关紧要的微差挑刺：核对事实后直接更新为 `done` 放行；\n3. 若涉及主观审美/需求歧义：用 `teamctl decision ask` 附现状说明/对比图交由人类拍板。",
						t.TaskNumber, t.RejectCount, t.Title, reviewerLabel, intendedTarget, firstNonEmptyTrimmed(reason, "(未填写详细原因)"),
					)
					if reason == "" {
						reason = fmt.Sprintf("连续第 %d 轮审核未过，升级总负责人仲裁", t.RejectCount)
					} else {
						reason = fmt.Sprintf("连续第 %d 轮打回仲裁：%s", t.RejectCount, reason)
					}
				}
			}
		} else if opts.ResetReject {
			t.RejectCount = 0
		}
		member, err := getProjectMemberTx(ctx, tx, projectID, toRoleID)
		if err != nil || member.Status != MemberActive {
			return ErrInactiveMember
		}
		var roleNodeID string
		_ = tx.QueryRowContext(ctx, `SELECT node_id FROM roles WHERE id = ?`, toRoleID).Scan(&roleNodeID)
		t.OwnerRoleID = toRoleID
		t.AssignedNodeID = NormalizeNodeID(roleNodeID)
		t.AssigneeReason = reason
		if prevOwner != toRoleID {
			t.NativeSessionID = ""
		}
		if t.Status == TaskWaitingHuman || t.Status == TaskFailed {
			t.Status = TaskPending
		}
		t.Revision++
		t.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET owner_role_id = ?, assigned_node_id = ?, assignee_reason = ?, native_session_id = ?, status = ?, reject_count = ?, revision = ?, updated_at = ? WHERE id = ?
		`, t.OwnerRoleID, t.AssignedNodeID, t.AssigneeReason, t.NativeSessionID, string(t.Status), t.RejectCount, t.Revision, formatTime(now), t.ID); err != nil {
			return err
		}
		if prevOwner != "" && prevOwner != toRoleID {
			if _, err := tx.ExecContext(ctx, `
				UPDATE inbox_messages SET status = ? WHERE project_id = ? AND task_id = ? AND target_role_id = ? AND status = ?
			`, string(InboxCanceled), projectID, t.ID, prevOwner, string(InboxPending)); err != nil {
				return err
			}
		}
		if t.Status != TaskWaitingHuman {
			var cancelErr error
			canceled, cancelErr = cancelPendingTaskDecisionsTx(ctx, tx, t.ID, fmt.Sprintf("任务 #%d 已重新派单", t.TaskNumber), "system:canceled", now)
			if cancelErr != nil {
				return cancelErr
			}
		}
		content := strings.TrimSpace(opts.InboxContentOverride)
		if content == "" {
			content = fmt.Sprintf("[任务交棒 #%d] %s", t.TaskNumber, t.Title)
			if reason != "" {
				content += "\n需要你处理：" + reason
			}
			if t.Description != "" {
				content += "\n\n" + t.Description
			}
		}
		msg, inserted, err := insertInboxTx(ctx, tx, InboxMessage{
			DedupKey:     fmt.Sprintf("assign:%s:r%d:%s", t.ID, t.Revision, toRoleID),
			ProjectID:    projectID,
			TaskID:       t.ID,
			TargetRoleID: toRoleID,
			FromActor:    "role:" + strings.TrimSpace(fromRoleID),
			Content:      content,
		}, now)
		if err != nil {
			return err
		}
		if inserted {
			inbox = &msg
		}
		updated = t
		return nil
	})
	return updated, inbox, canceled, err
}

func (s *Store) UpdateTaskWorkroomCardMsgID(ctx context.Context, taskID, cardMsgID string) error {
	taskID = strings.TrimSpace(taskID)
	cardMsgID = strings.TrimSpace(cardMsgID)
	if taskID == "" || cardMsgID == "" {
		return ErrInvalidArgument
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE tasks SET workroom_card_msg_id = ?, updated_at = ? WHERE id = ?
		`, cardMsgID, formatTime(s.nowUTC()), taskID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) FindTaskByWorkroomCardMsgID(ctx context.Context, projectID, cardMsgID string) (Task, error) {
	projectID = strings.TrimSpace(projectID)
	cardMsgID = strings.TrimSpace(cardMsgID)
	if projectID == "" || cardMsgID == "" {
		return Task{}, ErrNotFound
	}
	return queryOne(ctx, s, scanTaskRow, `
		SELECT `+taskSelectColumns+`
		FROM tasks
		WHERE project_id = ? AND workroom_card_msg_id = ?
		LIMIT 1
	`, projectID, cardMsgID)
}

func (s *Store) AppendMessage(ctx context.Context, m TeamMessage) (TeamMessage, bool, error) {
	var out TeamMessage
	var inserted bool
	now := s.nowUTC()
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var txErr error
		out, inserted, txErr = appendMessageTx(ctx, tx, m, now)
		return txErr
	})
	return out, inserted, err
}

func appendMessageTx(ctx context.Context, tx *sql.Tx, m TeamMessage, now time.Time) (TeamMessage, bool, error) {
	m.ProjectID = strings.TrimSpace(m.ProjectID)
	m.Target = strings.TrimSpace(m.Target)
	m.SenderType = strings.TrimSpace(m.SenderType)
	m.SenderID = strings.TrimSpace(m.SenderID)
	m.Kind = strings.TrimSpace(m.Kind)
	m.Body = strings.TrimSpace(m.Body)
	if m.ProjectID == "" || m.Target == "" || m.Body == "" {
		return TeamMessage{}, false, ErrInvalidArgument
	}
	if m.ID == "" {
		m.ID = NewID("msg")
	}
	if m.ShortID == "" {
		m.ShortID = NewShortMsgID()
	}
	if m.Kind == "" {
		m.Kind = "chat"
	}
	if m.AttachmentsJSON == "" {
		m.AttachmentsJSON = "[]"
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	if m.FeishuMsgID != "" {
		row := tx.QueryRowContext(ctx, `
			SELECT `+messageSelectColumns+`
			FROM messages WHERE project_id = ? AND feishu_msg_id = ?
			LIMIT 1
		`, m.ProjectID, m.FeishuMsgID)
		existing, scanErr := scanMessageRow(row)
		if scanErr == nil {
			return existing, false, nil
		}
		if !errors.Is(scanErr, sql.ErrNoRows) {
			return TeamMessage{}, false, scanErr
		}
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO messages (
			id, short_id, project_id, target, sender_type, sender_id, sender_name,
			kind, body, feishu_msg_id, source_msg_id, task_id, attachments_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, m.ID, m.ShortID, m.ProjectID, m.Target, m.SenderType, m.SenderID, m.SenderName,
		m.Kind, m.Body, m.FeishuMsgID, m.SourceMsgID, m.TaskID, m.AttachmentsJSON, formatTime(m.CreatedAt))
	if err != nil {
		return TeamMessage{}, false, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return TeamMessage{}, false, err
	}
	m.Seq = seq
	if m.SenderType == "agent" && m.SenderID != "" {
		if err := advanceReadCursorTx(ctx, tx, m.ProjectID, m.SenderID, m.Target, m.Seq, m.ShortID, formatTime(m.CreatedAt)); err != nil {
			return TeamMessage{}, false, err
		}
	}
	return m, true, nil
}

func (s *Store) UpdateMessageFeishuID(ctx context.Context, msgID, feishuMsgID string) error {
	msgID = strings.TrimSpace(msgID)
	feishuMsgID = strings.TrimSpace(feishuMsgID)
	if msgID == "" || feishuMsgID == "" {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE messages SET feishu_msg_id = ? WHERE id = ?
		`, feishuMsgID, msgID)
		return err
	})
}

func (s *Store) GetMessageByRef(ctx context.Context, projectID, ref string) (TeamMessage, error) {
	projectID = strings.TrimSpace(projectID)
	ref = strings.TrimSpace(ref)
	if projectID == "" || ref == "" {
		return TeamMessage{}, ErrNotFound
	}
	return queryOne(ctx, s, scanMessageRow, `
		SELECT `+messageSelectColumns+`
		FROM messages
		WHERE project_id = ? AND (short_id = ? OR feishu_msg_id = ? OR id = ?)
		ORDER BY seq ASC LIMIT 1
	`, projectID, ref, ref, ref)
}

type ListMessagesQuery struct {
	ProjectID string
	Target    string
	AfterSeq  int64
	AroundSeq int64
	Limit     int
	ChatOnly  bool
	Latest    bool
}

func (s *Store) ListMessages(ctx context.Context, q ListMessagesQuery) ([]TeamMessage, error) {
	q.ProjectID = strings.TrimSpace(q.ProjectID)
	q.Target = strings.TrimSpace(q.Target)
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 50
	}
	if q.AroundSeq > 0 {
		var out []TeamMessage
		err := s.WithTx(ctx, func(tx *sql.Tx) error {
			rev, err := queryListTx(ctx, tx, scanMessageRow, `
				SELECT `+messageSelectColumns+` FROM messages
				WHERE project_id = ? AND (? = '' OR target = ?) AND seq <= ?
				ORDER BY seq DESC LIMIT ?
			`, q.ProjectID, q.Target, q.Target, q.AroundSeq, q.Limit/2+1)
			if err != nil {
				return err
			}
			for i := len(rev) - 1; i >= 0; i-- {
				out = append(out, rev[i])
			}
			after, err := queryListTx(ctx, tx, scanMessageRow, `
				SELECT `+messageSelectColumns+` FROM messages
				WHERE project_id = ? AND (? = '' OR target = ?) AND seq > ?
				ORDER BY seq ASC LIMIT ?
			`, q.ProjectID, q.Target, q.Target, q.AroundSeq, q.Limit/2)
			if err != nil {
				return err
			}
			out = append(out, after...)
			return nil
		})
		return out, err
	}

	sqlStr := `SELECT ` + messageSelectColumns + ` FROM messages WHERE project_id = ? AND seq > ?`
	args := []any{q.ProjectID, q.AfterSeq}
	if q.Target != "" {
		sqlStr += ` AND target = ?`
		args = append(args, q.Target)
	}
	if q.ChatOnly {
		sqlStr += ` AND kind != 'system'`
	}
	if q.Latest && q.AfterSeq == 0 {
		sqlStr += ` ORDER BY seq DESC LIMIT ?`
		args = append(args, q.Limit)
		rev, err := queryList(ctx, s, scanMessageRow, sqlStr, args...)
		if err != nil {
			return nil, err
		}
		for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
			rev[i], rev[j] = rev[j], rev[i]
		}
		return rev, nil
	}
	sqlStr += ` ORDER BY seq ASC LIMIT ?`
	args = append(args, q.Limit)
	return queryList(ctx, s, scanMessageRow, sqlStr, args...)
}

func (s *Store) SearchMessages(ctx context.Context, projectID, target, query string, limit int) ([]TeamMessage, error) {
	projectID = strings.TrimSpace(projectID)
	target = strings.TrimSpace(target)
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, ErrInvalidArgument
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	like := "%" + strings.ToLower(query) + "%"
	sqlStr := `SELECT ` + messageSelectColumns + ` FROM messages WHERE project_id = ? AND (LOWER(body) LIKE ? OR LOWER(sender_name) LIKE ? OR LOWER(short_id) LIKE ?)`
	args := []any{projectID, like, like, like}
	if target != "" {
		sqlStr += ` AND target = ?`
		args = append(args, target)
	}
	sqlStr += ` ORDER BY seq DESC LIMIT ?`
	args = append(args, limit)
	return queryList(ctx, s, scanMessageRow, sqlStr, args...)
}

func (s *Store) GetReadCursor(ctx context.Context, projectID, roleID, target string) (ReadCursor, error) {
	var out ReadCursor
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var following, muted int
		var u string
		err := tx.QueryRowContext(ctx, `
			SELECT project_id, role_id, target, last_read_seq, last_read_msg_id, following, muted, updated_at
			FROM read_cursors WHERE project_id = ? AND role_id = ? AND target = ?
		`, strings.TrimSpace(projectID), strings.TrimSpace(roleID), strings.TrimSpace(target)).Scan(
			&out.ProjectID, &out.RoleID, &out.Target, &out.LastReadSeq, &out.LastReadMsgID, &following, &muted, &u,
		)
		if errors.Is(err, sql.ErrNoRows) {
			out = ReadCursor{
				ProjectID: projectID,
				RoleID:    roleID,
				Target:    target,
				Following: true,
			}
			return nil
		}
		if err != nil {
			return err
		}
		out.Following = following != 0
		out.Muted = muted != 0
		out.UpdatedAt = parseTime(u)
		return nil
	})
	return out, err
}

func (s *Store) AdvanceReadCursor(ctx context.Context, projectID, roleID, target string, seq int64, msgID string) error {
	nowStr := formatTime(s.nowUTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		return advanceReadCursorTx(ctx, tx, projectID, roleID, target, seq, msgID, nowStr)
	})
}

func advanceReadCursorTx(ctx context.Context, tx *sql.Tx, projectID, roleID, target string, seq int64, msgID, nowStr string) error {
	if projectID == "" || roleID == "" || target == "" || seq <= 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO read_cursors (project_id, role_id, target, last_read_seq, last_read_msg_id, following, muted, updated_at)
		VALUES (?, ?, ?, ?, ?, 1, 0, ?)
		ON CONFLICT(project_id, role_id, target) DO UPDATE SET
			last_read_seq = MAX(read_cursors.last_read_seq, excluded.last_read_seq),
			last_read_msg_id = CASE WHEN excluded.last_read_seq >= read_cursors.last_read_seq AND excluded.last_read_msg_id != '' THEN excluded.last_read_msg_id ELSE read_cursors.last_read_msg_id END,
			updated_at = excluded.updated_at
	`, projectID, roleID, target, seq, msgID, nowStr)
	return err
}

func (s *Store) SetTargetFollowing(ctx context.Context, projectID, roleID, target string, following bool) error {
	projectID = strings.TrimSpace(projectID)
	roleID = strings.TrimSpace(roleID)
	target = strings.TrimSpace(target)
	if projectID == "" || roleID == "" || target == "" {
		return ErrInvalidArgument
	}
	nowStr := formatTime(s.nowUTC())
	fInt := boolToInt(following)
	mInt := boolToInt(!following)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO read_cursors (project_id, role_id, target, last_read_seq, last_read_msg_id, following, muted, updated_at)
			VALUES (?, ?, ?, 0, '', ?, ?, ?)
			ON CONFLICT(project_id, role_id, target) DO UPDATE SET
				following = excluded.following,
				muted = excluded.muted,
				updated_at = excluded.updated_at
		`, projectID, roleID, target, fInt, mInt, nowStr)
		return err
	})
}

func (s *Store) ListTargetFollowers(ctx context.Context, projectID, target string) ([]string, error) {
	var out []string
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT pm.role_id
			FROM project_members pm
			LEFT JOIN read_cursors rc ON rc.project_id = pm.project_id AND rc.role_id = pm.role_id AND rc.target = ?
			WHERE pm.project_id = ? AND pm.status = ?
			  AND COALESCE(rc.following, 0) = 1 AND COALESCE(rc.muted, 0) = 0
		`, strings.TrimSpace(target), strings.TrimSpace(projectID), string(MemberActive))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rid string
			if err := rows.Scan(&rid); err != nil {
				return err
			}
			out = append(out, rid)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) ListUnreadSummaries(ctx context.Context, projectID, roleID string) ([]UnreadTargetSummary, error) {
	projectID = strings.TrimSpace(projectID)
	roleID = strings.TrimSpace(roleID)
	var out []UnreadTargetSummary
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT m.target,
			       COUNT(*) AS unread_count,
			       SUM(CASE WHEN m.kind != 'system' THEN 1 ELSE 0 END) AS chat_count,
			       SUM(CASE WHEN m.kind = 'system' THEN 1 ELSE 0 END) AS sys_count,
			       MAX(m.seq) AS latest_seq,
			       COALESCE(MAX(m.short_id), '') AS latest_short_id,
			       COALESCE(MAX(rc.following), 1) AS following
			FROM messages m
			LEFT JOIN read_cursors rc ON rc.project_id = m.project_id AND rc.role_id = ? AND rc.target = m.target
			WHERE m.project_id = ?
			  AND m.seq > COALESCE(rc.last_read_seq, 0)
			  AND NOT (m.sender_type IN ('agent', 'system') AND m.sender_id = ?)
			  AND COALESCE(rc.muted, 0) = 0
			GROUP BY m.target
			ORDER BY latest_seq DESC
		`, roleID, projectID, roleID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var u UnreadTargetSummary
			var fInt int
			if err := rows.Scan(&u.Target, &u.UnreadCount, &u.ChatCount, &u.SystemCount, &u.LatestSeq, &u.LatestShortID, &fInt); err != nil {
				return err
			}
			u.Following = fInt != 0
			out = append(out, u)
		}
		return rows.Err()
	})
	return out, err
}
