package team

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (s *Store) UpsertRole(ctx context.Context, role Role) (Role, error) {
	role.ID = strings.TrimSpace(role.ID)
	role.Name = strings.TrimSpace(role.Name)
	role.Backend = strings.TrimSpace(role.Backend)
	if role.ID == "" || role.Name == "" || role.Backend == "" {
		return Role{}, ErrInvalidArgument
	}
	now := s.nowUTC()
	if role.CreatedAt.IsZero() {
		role.CreatedAt = now
	}
	role.UpdatedAt = now
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO roles (
				id, name, is_leader, responsibilities, backend, model_profile,
				gateway_id, bot_app_id, bot_open_id, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				is_leader = excluded.is_leader,
				responsibilities = excluded.responsibilities,
				backend = excluded.backend,
				model_profile = excluded.model_profile,
				gateway_id = excluded.gateway_id,
				bot_app_id = excluded.bot_app_id,
				bot_open_id = excluded.bot_open_id,
				updated_at = excluded.updated_at
		`, role.ID, role.Name, boolToInt(role.IsLeader), role.Responsibilities, role.Backend,
			role.ModelProfile, role.GatewayID, role.BotAppID, role.BotOpenID,
			formatTime(role.CreatedAt), formatTime(role.UpdatedAt))
		return err
	})
	return role, err
}

func (s *Store) GetRole(ctx context.Context, roleID string) (Role, error) {
	var out Role
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = getRoleTx(ctx, tx, roleID)
		return err
	})
	return out, err
}

func getRoleTx(ctx context.Context, tx *sql.Tx, roleID string) (Role, error) {
	var role Role
	var isLeader int
	var createdAt, updatedAt string
	err := tx.QueryRowContext(ctx, `
		SELECT id, name, is_leader, responsibilities, backend, model_profile,
		       gateway_id, bot_app_id, bot_open_id, created_at, updated_at
		FROM roles WHERE id = ?
	`, strings.TrimSpace(roleID)).Scan(
		&role.ID, &role.Name, &isLeader, &role.Responsibilities, &role.Backend,
		&role.ModelProfile, &role.GatewayID, &role.BotAppID, &role.BotOpenID,
		&createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Role{}, ErrNotFound
	}
	if err != nil {
		return Role{}, err
	}
	role.IsLeader = isLeader != 0
	role.CreatedAt = parseTime(createdAt)
	role.UpdatedAt = parseTime(updatedAt)
	return role, nil
}

func (s *Store) ListRoles(ctx context.Context) ([]Role, error) {
	var out []Role
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, name, is_leader, responsibilities, backend, model_profile,
			       gateway_id, bot_app_id, bot_open_id, created_at, updated_at
			FROM roles ORDER BY is_leader DESC, name ASC, id ASC
		`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r Role
			var isLeader int
			var c, u string
			if err := rows.Scan(&r.ID, &r.Name, &isLeader, &r.Responsibilities, &r.Backend,
				&r.ModelProfile, &r.GatewayID, &r.BotAppID, &r.BotOpenID, &c, &u); err != nil {
				return err
			}
			r.IsLeader = isLeader != 0
			r.CreatedAt = parseTime(c)
			r.UpdatedAt = parseTime(u)
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) CreateProject(ctx context.Context, p Project) (Project, error) {
	p.Name = strings.TrimSpace(p.Name)
	p.ChatID = strings.TrimSpace(p.ChatID)
	if p.Name == "" || p.ChatID == "" {
		return Project{}, ErrInvalidArgument
	}
	if p.ID == "" {
		p.ID = NewID("proj")
	}
	if p.ParticipationMode == "" {
		p.ParticipationMode = "standard"
	}
	if p.Status == "" {
		p.Status = ProjectActive
	}
	now := s.nowUTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO projects (
				id, name, chat_id, leader_role_id, workspace_root, repo_origin,
				participation_mode, doc_home_token, wiki_space_id, status, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, p.ID, p.Name, p.ChatID, p.LeaderRoleID, p.WorkspaceRoot, p.RepoOrigin,
			p.ParticipationMode, p.DocHomeToken, p.WikiSpaceID, string(p.Status),
			formatTime(p.CreatedAt), formatTime(p.UpdatedAt))
		return err
	})
	return p, err
}

func (s *Store) GetProject(ctx context.Context, projectID string) (Project, error) {
	var out Project
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = getProjectTx(ctx, tx, projectID)
		return err
	})
	return out, err
}

func (s *Store) GetProjectByChatID(ctx context.Context, chatID string) (Project, error) {
	var out Project
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			SELECT id, name, chat_id, leader_role_id, workspace_root, repo_origin,
			       participation_mode, doc_home_token, wiki_space_id, status, created_at, updated_at
			FROM projects WHERE chat_id = ?
		`, strings.TrimSpace(chatID))
		var err error
		out, err = scanProject(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return out, err
}

func getProjectTx(ctx context.Context, tx *sql.Tx, projectID string) (Project, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT id, name, chat_id, leader_role_id, workspace_root, repo_origin,
		       participation_mode, doc_home_token, wiki_space_id, status, created_at, updated_at
		FROM projects WHERE id = ?
	`, strings.TrimSpace(projectID))
	p, err := scanProject(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, ErrNotFound
	}
	return p, err
}

func scanProject(r rowScanner) (Project, error) {
	var p Project
	var status, c, u string
	err := r.Scan(
		&p.ID, &p.Name, &p.ChatID, &p.LeaderRoleID, &p.WorkspaceRoot, &p.RepoOrigin,
		&p.ParticipationMode, &p.DocHomeToken, &p.WikiSpaceID, &status, &c, &u,
	)
	if err != nil {
		return Project{}, err
	}
	p.Status = ProjectStatus(status)
	p.CreatedAt = parseTime(c)
	p.UpdatedAt = parseTime(u)
	return p, nil
}

func (s *Store) UpdateProjectStatus(ctx context.Context, projectID string, status ProjectStatus) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE projects SET status = ?, updated_at = ? WHERE id = ?
		`, string(status), formatTime(s.nowUTC()), strings.TrimSpace(projectID))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) UpsertProjectMember(ctx context.Context, m ProjectMember) (ProjectMember, error) {
	m.ProjectID = strings.TrimSpace(m.ProjectID)
	m.RoleID = strings.TrimSpace(m.RoleID)
	if m.ProjectID == "" || m.RoleID == "" {
		return ProjectMember{}, ErrInvalidArgument
	}
	if m.Status == "" {
		m.Status = MemberActive
	}
	if m.JoinedAt.IsZero() {
		m.JoinedAt = s.nowUTC()
	}
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO project_members (project_id, role_id, worktree_path, native_session_id, status, joined_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(project_id, role_id) DO UPDATE SET
				worktree_path = CASE WHEN excluded.worktree_path != '' THEN excluded.worktree_path ELSE project_members.worktree_path END,
				native_session_id = CASE WHEN excluded.native_session_id != '' THEN excluded.native_session_id ELSE project_members.native_session_id END,
				status = excluded.status
		`, m.ProjectID, m.RoleID, m.WorktreePath, m.NativeSessionID, string(m.Status), formatTime(m.JoinedAt))
		return err
	})
	return m, err
}

func (s *Store) GetProjectMember(ctx context.Context, projectID, roleID string) (ProjectMember, error) {
	var out ProjectMember
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = getProjectMemberTx(ctx, tx, projectID, roleID)
		return err
	})
	return out, err
}

func getProjectMemberTx(ctx context.Context, tx *sql.Tx, projectID, roleID string) (ProjectMember, error) {
	var m ProjectMember
	var status, joined string
	err := tx.QueryRowContext(ctx, `
		SELECT project_id, role_id, worktree_path, native_session_id, status, joined_at
		FROM project_members WHERE project_id = ? AND role_id = ?
	`, strings.TrimSpace(projectID), strings.TrimSpace(roleID)).Scan(
		&m.ProjectID, &m.RoleID, &m.WorktreePath, &m.NativeSessionID, &status, &joined,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectMember{}, ErrNotFound
	}
	if err != nil {
		return ProjectMember{}, err
	}
	m.Status = MemberStatus(status)
	m.JoinedAt = parseTime(joined)
	return m, nil
}

func (s *Store) UpdateMemberSessionAndWorktree(ctx context.Context, projectID, roleID, sessionID, worktreePath string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE project_members
			SET native_session_id = CASE WHEN ? != '' THEN ? ELSE native_session_id END,
			    worktree_path = CASE WHEN ? != '' THEN ? ELSE worktree_path END
			WHERE project_id = ? AND role_id = ?
		`, sessionID, sessionID, worktreePath, worktreePath, strings.TrimSpace(projectID), strings.TrimSpace(roleID))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) DelegateTask(ctx context.Context, req DelegateTaskRequest) (Task, InboxMessage, error) {
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.Title = strings.TrimSpace(req.Title)
	req.OwnerRoleID = strings.TrimSpace(req.OwnerRoleID)
	if req.ProjectID == "" || req.Title == "" || req.OwnerRoleID == "" {
		return Task{}, InboxMessage{}, ErrInvalidArgument
	}
	now := s.nowUTC()
	var task Task
	var inbox InboxMessage
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		project, err := getProjectTx(ctx, tx, req.ProjectID)
		if err != nil {
			return err
		}
		if project.Status != ProjectActive {
			return ErrInactiveProject
		}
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
		task = Task{
			ID:              NewID("task"),
			ProjectID:       req.ProjectID,
			ParentTaskID:    strings.TrimSpace(req.ParentTaskID),
			Title:           req.Title,
			Description:     strings.TrimSpace(req.Description),
			OwnerRoleID:     req.OwnerRoleID,
			ThreadRootMsgID: strings.TrimSpace(req.ThreadRootMsgID),
			SpecVersion:     1,
			Status:          TaskPending,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO tasks (
				id, project_id, parent_task_id, title, description, owner_role_id,
				thread_root_msg_id, spec_version, status, result_summary, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)
		`, task.ID, task.ProjectID, task.ParentTaskID, task.Title, task.Description, task.OwnerRoleID,
			task.ThreadRootMsgID, task.SpecVersion, string(task.Status), formatTime(now), formatTime(now)); err != nil {
			return err
		}
		dedup := strings.TrimSpace(req.DedupKey)
		if dedup == "" {
			dedup = "delegate:" + task.ID + ":v1"
		}
		content := task.Title
		if task.Description != "" {
			content = fmt.Sprintf("%s\n\n%s", task.Title, task.Description)
		}
		var inserted bool
		inbox, inserted, err = insertInboxTx(ctx, tx, InboxMessage{
			DedupKey:     dedup,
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
		if !inserted {
			return ErrDuplicateDedup
		}
		return nil
	})
	return task, inbox, err
}

func (s *Store) GetTask(ctx context.Context, taskID string) (Task, error) {
	var out Task
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = getTaskTx(ctx, tx, taskID)
		return err
	})
	return out, err
}

func getTaskTx(ctx context.Context, tx *sql.Tx, taskID string) (Task, error) {
	var t Task
	var status, c, u string
	err := tx.QueryRowContext(ctx, `
		SELECT id, project_id, parent_task_id, title, description, owner_role_id,
		       thread_root_msg_id, spec_version, status, result_summary, created_at, updated_at
		FROM tasks WHERE id = ?
	`, strings.TrimSpace(taskID)).Scan(
		&t.ID, &t.ProjectID, &t.ParentTaskID, &t.Title, &t.Description, &t.OwnerRoleID,
		&t.ThreadRootMsgID, &t.SpecVersion, &status, &t.ResultSummary, &c, &u,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, err
	}
	t.Status = TaskStatus(status)
	t.CreatedAt = parseTime(c)
	t.UpdatedAt = parseTime(u)
	return t, nil
}

func (s *Store) UpdateTaskStatus(ctx context.Context, taskID string, status TaskStatus, summary string) (Task, error) {
	if !ValidTaskStatus(status) {
		return Task{}, ErrInvalidArgument
	}
	var updated Task
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		t, err := getTaskTx(ctx, tx, taskID)
		if err != nil {
			return err
		}
		now := s.nowUTC()
		t.Status = status
		if strings.TrimSpace(summary) != "" {
			t.ResultSummary = strings.TrimSpace(summary)
		}
		t.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET status = ?, result_summary = ?, updated_at = ? WHERE id = ?
		`, string(t.Status), t.ResultSummary, formatTime(now), t.ID); err != nil {
			return err
		}
		if IsTerminalTaskStatus(t.Status) {
			if _, err := tx.ExecContext(ctx, `
				UPDATE inbox_messages SET status = ? WHERE task_id = ? AND status = ?
			`, string(InboxCanceled), t.ID, string(InboxPending)); err != nil {
				return err
			}
		}
		updated = t
		return nil
	})
	return updated, err
}

func (s *Store) EnqueueInbox(ctx context.Context, msg InboxMessage) (InboxMessage, bool, error) {
	var out InboxMessage
	var inserted bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, inserted, err = insertInboxTx(ctx, tx, msg, s.nowUTC())
		return err
	})
	return out, inserted, err
}

func insertInboxTx(ctx context.Context, tx *sql.Tx, msg InboxMessage, now time.Time) (InboxMessage, bool, error) {
	msg.DedupKey = strings.TrimSpace(msg.DedupKey)
	msg.ProjectID = strings.TrimSpace(msg.ProjectID)
	msg.TargetRoleID = strings.TrimSpace(msg.TargetRoleID)
	if msg.DedupKey == "" || msg.ProjectID == "" || msg.TargetRoleID == "" || strings.TrimSpace(msg.Content) == "" {
		return InboxMessage{}, false, ErrInvalidArgument
	}
	if msg.ID == "" {
		msg.ID = NewID("inbox")
	}
	if msg.AttachmentsJSON == "" {
		msg.AttachmentsJSON = "[]"
	}
	msg.Status = InboxPending
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = now
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO inbox_messages (
			id, dedup_key, project_id, task_id, target_role_id, from_actor,
			source_msg_id, content, attachments_json, status, created_at, claimed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')
		ON CONFLICT(dedup_key) DO NOTHING
	`, msg.ID, msg.DedupKey, msg.ProjectID, msg.TaskID, msg.TargetRoleID,
		msg.FromActor, msg.SourceMsgID, msg.Content, msg.AttachmentsJSON,
		string(msg.Status), formatTime(msg.CreatedAt))
	if err != nil {
		return InboxMessage{}, false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return InboxMessage{}, false, err
	}
	if affected == 0 {
		row := tx.QueryRowContext(ctx, `
			SELECT id, dedup_key, project_id, task_id, target_role_id, from_actor,
			       source_msg_id, content, attachments_json, status, created_at, claimed_at
			FROM inbox_messages WHERE dedup_key = ?
		`, msg.DedupKey)
		existing, err := scanInboxMessage(row)
		return existing, false, err
	}
	return msg, true, nil
}

func (s *Store) ClaimNextInbox(ctx context.Context, now time.Time) (*InboxMessage, error) {
	if now.IsZero() {
		now = s.nowUTC()
	} else {
		now = now.UTC()
	}
	var claimed *InboxMessage
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			SELECT im.id, im.dedup_key, im.project_id, im.task_id, im.target_role_id,
			       im.from_actor, im.source_msg_id, im.content, im.attachments_json,
			       im.status, im.created_at, im.claimed_at
			FROM inbox_messages im
			JOIN projects p ON p.id = im.project_id
			JOIN project_members pm ON pm.project_id = im.project_id AND pm.role_id = im.target_role_id
			LEFT JOIN tasks t ON t.id = im.task_id
			WHERE im.status = ?
			  AND p.status = ?
			  AND pm.status = ?
			  AND (im.task_id = '' OR (t.id IS NOT NULL AND t.status NOT IN ('waiting_human', 'done', 'canceled', 'failed')))
			  AND NOT EXISTS (
			      SELECT 1 FROM agent_runs r
			      WHERE r.project_id = im.project_id
			        AND r.role_id = im.target_role_id
			        AND r.status IN ('starting', 'running', 'stopping')
			  )
			ORDER BY im.created_at ASC, im.id ASC
			LIMIT 1
		`, string(InboxPending), string(ProjectActive), string(MemberActive))
		msg, err := scanInboxMessage(row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		nowStr := formatTime(now)
		if _, err := tx.ExecContext(ctx, `
			UPDATE inbox_messages SET status = ?, claimed_at = ? WHERE id = ?
		`, string(InboxClaimed), nowStr, msg.ID); err != nil {
			return err
		}
		msg.Status = InboxClaimed
		msg.ClaimedAt = now
		claimed = &msg
		return nil
	})
	return claimed, err
}

func (s *Store) MarkInboxDone(ctx context.Context, inboxID string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE inbox_messages SET status = ? WHERE id = ?`, string(InboxDone), strings.TrimSpace(inboxID))
		return err
	})
}

func (s *Store) RequeueInbox(ctx context.Context, inboxID string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE inbox_messages SET status = ?, claimed_at = '' WHERE id = ?`, string(InboxPending), strings.TrimSpace(inboxID))
		return err
	})
}

func (s *Store) GetInboxMessage(ctx context.Context, inboxID string) (InboxMessage, error) {
	var out InboxMessage
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			SELECT id, dedup_key, project_id, task_id, target_role_id, from_actor,
			       source_msg_id, content, attachments_json, status, created_at, claimed_at
			FROM inbox_messages WHERE id = ?
		`, strings.TrimSpace(inboxID))
		var err error
		out, err = scanInboxMessage(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return out, err
}

func scanInboxMessage(r rowScanner) (InboxMessage, error) {
	var m InboxMessage
	var status, createdAt, claimedAt string
	err := r.Scan(
		&m.ID, &m.DedupKey, &m.ProjectID, &m.TaskID, &m.TargetRoleID, &m.FromActor,
		&m.SourceMsgID, &m.Content, &m.AttachmentsJSON, &status, &createdAt, &claimedAt,
	)
	if err != nil {
		return InboxMessage{}, err
	}
	m.Status = InboxStatus(status)
	m.CreatedAt = parseTime(createdAt)
	m.ClaimedAt = parseTime(claimedAt)
	return m, nil
}
