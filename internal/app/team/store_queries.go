package team

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const (
	roleSelectColumns     = `id, name, archetype, is_leader, reviewer_isolation, responsibilities, backend, model_profile, gateway_id, bot_app_id, bot_open_id, created_at, updated_at`
	memberSelectColumns   = `project_id, role_id, worktree_path, native_session_id, status, joined_at, session_turn_count, session_started_at, last_active_at`
	decisionSelectColumns = `id, project_id, task_id, requested_by_role_id, decision_kind, question, options_json, card_msg_id, status, decision, decided_by, decided_at`
	taskSelectColumns     = `id, task_number, project_id, parent_task_id, title, description, owner_role_id, assignee_reason, source_msg_id, thread_root_msg_id, workroom_card_msg_id, spec_version, revision, status, result_summary, created_at, updated_at`
)

func scanRoleRow(r rowScanner) (Role, error) {
	var role Role
	var isLeader, isolation int
	var createdAt, updatedAt string
	err := r.Scan(
		&role.ID, &role.Name, &role.Archetype, &isLeader, &isolation, &role.Responsibilities, &role.Backend,
		&role.ModelProfile, &role.GatewayID, &role.BotAppID, &role.BotOpenID,
		&createdAt, &updatedAt,
	)
	if err != nil {
		return Role{}, err
	}
	role.IsLeader = isLeader != 0
	role.ReviewerIsolation = isolation != 0
	role.CreatedAt = parseTime(createdAt)
	role.UpdatedAt = parseTime(updatedAt)
	return role, nil
}

func scanProjectMemberRow(r rowScanner) (ProjectMember, error) {
	var m ProjectMember
	var status, joined, sessionStarted, lastActive string
	err := r.Scan(
		&m.ProjectID, &m.RoleID, &m.WorktreePath, &m.NativeSessionID, &status, &joined,
		&m.SessionTurnCount, &sessionStarted, &lastActive,
	)
	if err != nil {
		return ProjectMember{}, err
	}
	m.Status = MemberStatus(status)
	m.JoinedAt = parseTime(joined)
	m.SessionStartedAt = parseTime(sessionStarted)
	m.LastActiveAt = parseTime(lastActive)
	return m, nil
}

func scanDecisionRow(r rowScanner) (HumanDecision, error) {
	var d HumanDecision
	var status, decidedAt string
	err := r.Scan(
		&d.ID, &d.ProjectID, &d.TaskID, &d.RequestedByRoleID, &d.DecisionKind, &d.Question,
		&d.OptionsJSON, &d.CardMsgID, &status, &d.Decision, &d.DecidedBy, &decidedAt,
	)
	if err != nil {
		return HumanDecision{}, err
	}
	if strings.TrimSpace(d.DecisionKind) == "" {
		d.DecisionKind = "decision"
	}
	d.Status = DecisionStatus(status)
	d.DecidedAt = parseTime(decidedAt)
	return d, nil
}

func scanTaskRow(r rowScanner) (Task, error) {
	var t Task
	var status, createdAt, updatedAt string
	err := r.Scan(
		&t.ID, &t.TaskNumber, &t.ProjectID, &t.ParentTaskID, &t.Title, &t.Description, &t.OwnerRoleID,
		&t.AssigneeReason, &t.SourceMsgID, &t.ThreadRootMsgID, &t.WorkroomCardMsgID, &t.SpecVersion, &t.Revision,
		&status, &t.ResultSummary, &createdAt, &updatedAt,
	)
	if err != nil {
		return Task{}, err
	}
	if t.Revision <= 0 {
		t.Revision = 1
	}
	t.Status = TaskStatus(status)
	t.CreatedAt = parseTime(createdAt)
	t.UpdatedAt = parseTime(updatedAt)
	return t, nil
}

func (s *Store) GetRoleByGatewayID(ctx context.Context, gatewayID string) (Role, error) {
	gatewayID = strings.TrimSpace(gatewayID)
	if gatewayID == "" {
		return Role{}, ErrNotFound
	}
	var out Role
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			SELECT `+roleSelectColumns+`
			FROM roles
			WHERE gateway_id = ?
			ORDER BY is_leader DESC, created_at ASC, id ASC
			LIMIT 1
		`, gatewayID)
		role, err := scanRoleRow(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = role
		return nil
	})
	return out, err
}

func (s *Store) GetRoleByBotOpenID(ctx context.Context, botOpenID string) (Role, error) {
	botOpenID = strings.TrimSpace(botOpenID)
	if botOpenID == "" {
		return Role{}, ErrNotFound
	}
	var out Role
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			SELECT `+roleSelectColumns+`
			FROM roles
			WHERE bot_open_id = ?
			ORDER BY is_leader DESC, created_at ASC, id ASC
			LIMIT 1
		`, botOpenID)
		role, err := scanRoleRow(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = role
		return nil
	})
	return out, err
}

func (s *Store) FindDefaultLeaderRole(ctx context.Context) (Role, error) {
	var out Role
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			SELECT `+roleSelectColumns+`
			FROM roles
			ORDER BY is_leader DESC,
			         CASE WHEN gateway_id != '' THEN 0 ELSE 1 END,
			         created_at ASC,
			         id ASC
			LIMIT 1
		`)
		role, err := scanRoleRow(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = role
		return nil
	})
	return out, err
}

func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	var out []Project
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, name, chat_id, leader_role_id, workspace_root, repo_origin,
			       participation_mode, doc_home_token, wiki_space_id, status, created_at, updated_at
			FROM projects
			ORDER BY created_at DESC, id ASC
		`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, scanErr := scanProject(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) UpdateProjectWorkspace(ctx context.Context, projectID, workspaceRoot, repoOrigin string) (Project, error) {
	projectID = strings.TrimSpace(projectID)
	workspaceRoot = strings.TrimSpace(workspaceRoot)
	repoOrigin = strings.TrimSpace(repoOrigin)
	if projectID == "" {
		return Project{}, ErrInvalidArgument
	}
	var updated Project
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		prev, err := getProjectTx(ctx, tx, projectID)
		if err != nil {
			return err
		}
		nowStr := formatTime(s.nowUTC())
		if _, err := tx.ExecContext(ctx, `
			UPDATE projects SET workspace_root = ?, repo_origin = ?, updated_at = ? WHERE id = ?
		`, workspaceRoot, repoOrigin, nowStr, projectID); err != nil {
			return err
		}
		if prev.WorkspaceRoot != workspaceRoot {
			// Force worktree/workspace path recomputation on next member run.
			if _, err := tx.ExecContext(ctx, `
				UPDATE project_members SET worktree_path = '' WHERE project_id = ?
			`, projectID); err != nil {
				return err
			}
		}
		updated, err = getProjectTx(ctx, tx, projectID)
		return err
	})
	return updated, err
}

func (s *Store) UpdateProjectDocHome(ctx context.Context, projectID, docHomeToken, wikiSpaceID string) (Project, error) {
	projectID = strings.TrimSpace(projectID)
	docHomeToken = strings.TrimSpace(docHomeToken)
	wikiSpaceID = strings.TrimSpace(wikiSpaceID)
	if projectID == "" {
		return Project{}, ErrInvalidArgument
	}
	var updated Project
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE projects SET doc_home_token = ?, wiki_space_id = ?, updated_at = ? WHERE id = ?
		`, docHomeToken, wikiSpaceID, formatTime(s.nowUTC()), projectID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		updated, err = getProjectTx(ctx, tx, projectID)
		return err
	})
	return updated, err
}

func (s *Store) ListProjectMembers(ctx context.Context, projectID string) ([]ProjectMember, error) {
	projectID = strings.TrimSpace(projectID)
	var out []ProjectMember
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT `+memberSelectColumns+`
			FROM project_members
			WHERE project_id = ?
			ORDER BY joined_at ASC, role_id ASC
		`, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m, scanErr := scanProjectMemberRow(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) ListTasks(ctx context.Context, projectID string) ([]Task, error) {
	projectID = strings.TrimSpace(projectID)
	var out []Task
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT `+taskSelectColumns+`
			FROM tasks
			WHERE project_id = ?
			ORDER BY CASE WHEN task_number > 0 THEN task_number ELSE 999999 END ASC, created_at ASC, id ASC
		`, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			t, scanErr := scanTaskRow(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, t)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) FindTaskByThreadRoot(ctx context.Context, projectID, threadRootMsgID string) (Task, error) {
	projectID = strings.TrimSpace(projectID)
	threadRootMsgID = strings.TrimSpace(threadRootMsgID)
	if projectID == "" || threadRootMsgID == "" {
		return Task{}, ErrNotFound
	}
	var out Task
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			SELECT `+taskSelectColumns+`
			FROM tasks
			WHERE project_id = ? AND thread_root_msg_id = ?
			ORDER BY updated_at DESC, id ASC
			LIMIT 1
		`, projectID, threadRootMsgID)
		t, err := scanTaskRow(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = t
		return nil
	})
	return out, err
}

func (s *Store) UpdateTaskThreadRoot(ctx context.Context, taskID, threadRootMsgID string) error {
	taskID = strings.TrimSpace(taskID)
	threadRootMsgID = strings.TrimSpace(threadRootMsgID)
	if taskID == "" || threadRootMsgID == "" {
		return ErrInvalidArgument
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE tasks SET thread_root_msg_id = ?, updated_at = ? WHERE id = ?
		`, threadRootMsgID, formatTime(s.nowUTC()), taskID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) GetDecision(ctx context.Context, decisionID string) (HumanDecision, error) {
	decisionID = strings.TrimSpace(decisionID)
	if decisionID == "" {
		return HumanDecision{}, ErrNotFound
	}
	var out HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			SELECT `+decisionSelectColumns+`
			FROM human_decisions WHERE id = ?
		`, decisionID)
		d, err := scanDecisionRow(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = d
		return nil
	})
	return out, err
}

func (s *Store) UpdateDecisionCardMsgID(ctx context.Context, decisionID, cardMsgID string) error {
	decisionID = strings.TrimSpace(decisionID)
	cardMsgID = strings.TrimSpace(cardMsgID)
	if decisionID == "" || cardMsgID == "" {
		return ErrInvalidArgument
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE human_decisions SET card_msg_id = ? WHERE id = ?
		`, cardMsgID, decisionID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) ListPendingDecisions(ctx context.Context, projectID string) ([]HumanDecision, error) {
	projectID = strings.TrimSpace(projectID)
	var out []HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT `+decisionSelectColumns+`
			FROM human_decisions
			WHERE project_id = ? AND status = ?
			ORDER BY rowid ASC
		`, projectID, string(DecisionPending))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, scanErr := scanDecisionRow(rows)
			if scanErr != nil {
				return scanErr
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) FindPendingDecisionByCardMsgID(ctx context.Context, projectID, cardMsgID string) (HumanDecision, error) {
	projectID = strings.TrimSpace(projectID)
	cardMsgID = strings.TrimSpace(cardMsgID)
	if projectID == "" || cardMsgID == "" {
		return HumanDecision{}, ErrNotFound
	}
	var out HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			SELECT `+decisionSelectColumns+`
			FROM human_decisions
			WHERE project_id = ? AND card_msg_id = ? AND status = ?
			LIMIT 1
		`, projectID, cardMsgID, string(DecisionPending))
		d, err := scanDecisionRow(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = d
		return nil
	})
	return out, err
}

func (s *Store) DeleteRole(ctx context.Context, roleID string) error {
	roleID = strings.TrimSpace(roleID)
	if roleID == "" {
		return ErrInvalidArgument
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM roles WHERE id = ?`, roleID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		var activeRuns int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM agent_runs
			WHERE role_id = ? AND status IN ('starting', 'running', 'stopping')
		`, roleID).Scan(&activeRuns); err != nil {
			return err
		}
		if activeRuns > 0 {
			return fmt.Errorf("%w: role has active runs", ErrInvalidArgument)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_members WHERE role_id = ?`, roleID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET leader_role_id = '' WHERE leader_role_id = ?`, roleID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM roles WHERE id = ?`, roleID)
		return err
	})
}
