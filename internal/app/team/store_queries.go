package team

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const (
	roleSelectColumns     = `id, name, archetype, is_leader, reviewer_isolation, plan_before_edit, specialties, max_concurrency, responsibilities, system_prompt, direct_chat_enabled, backend, model_profile, node_id, model_source, local_profile_name, hub_provider_id, binding_generation, gateway_id, bot_app_id, bot_open_id, created_at, updated_at`
	projectSelectColumns  = `id, name, chat_id, leader_role_id, workspace_root, repo_origin, primary_workspace_node_id, git_relay_bare_dir, seed_object_id, participation_mode, doc_home_token, wiki_space_id, status_card_msg_id, status_card_created_at, doc_tab_id, owner_open_id, handbook_revision, handbook_content, handbook_hash, handbook_synced_at, status, created_at, updated_at`
	memberSelectColumns   = `project_id, role_id, worktree_path, native_session_id, session_node_id, status, joined_at, session_turn_count, session_started_at, last_active_at`
	decisionSelectColumns = `id, project_id, task_id, requested_by_role_id, decision_kind, context, question, options_json, card_msg_id, target_user_open_id, status, parent_decision_id, escalation_hop, handler_role_id, decision, decided_by, decided_at`
	taskSelectColumns     = `id, task_number, project_id, parent_task_id, title, description, owner_role_id, assigned_node_id, blocked_reason, artifact_refs_json, assignee_reason, source_msg_id, thread_root_msg_id, workroom_card_msg_id, worktree_path, git_branch, base_ref, native_session_id, reject_count, spec_version, revision, status, result_summary, created_at, updated_at`
	agentRunSelectColumns = `id, project_id, role_id, task_id, node_id, carrier_instance_id, native_session_id, native_turn_id, worktree_path, spec_version, status, exit_reason, input_tokens, cached_input_tokens, output_tokens, reasoning_output_tokens, context_tokens, context_window, started_at, ended_at`
)

func scanRoleRow(r rowScanner) (Role, error) {
	var role Role
	var isLeader, isolation, planBeforeEdit, directChat int
	var createdAt, updatedAt string
	err := r.Scan(
		&role.ID, &role.Name, &role.Archetype, &isLeader, &isolation, &planBeforeEdit,
		&role.Specialties, &role.MaxConcurrency, &role.Responsibilities, &role.SystemPrompt, &directChat, &role.Backend,
		&role.ModelProfile, &role.NodeID, &role.ModelSource, &role.LocalProfileName, &role.HubProviderID, &role.BindingGeneration,
		&role.GatewayID, &role.BotAppID, &role.BotOpenID,
		&createdAt, &updatedAt,
	)
	if err != nil {
		return Role{}, err
	}
	role.IsLeader = isLeader != 0
	role.ReviewerIsolation = isolation != 0
	role.PlanBeforeEdit = planBeforeEdit != 0
	role.DirectChatEnabled = directChat != 0
	role.MaxConcurrency = NormalizeMaxConcurrency(role.MaxConcurrency)
	role.NodeID = NormalizeNodeID(role.NodeID)
	role.ModelSource = NormalizeModelSource(role.ModelSource)
	if role.BindingGeneration <= 0 {
		role.BindingGeneration = 1
	}
	role.CreatedAt = parseTime(createdAt)
	role.UpdatedAt = parseTime(updatedAt)
	return role, nil
}

func scanProjectMemberRow(r rowScanner) (ProjectMember, error) {
	var m ProjectMember
	var status, joined, sessionStarted, lastActive string
	err := r.Scan(
		&m.ProjectID, &m.RoleID, &m.WorktreePath, &m.NativeSessionID, &m.SessionNodeID, &status, &joined,
		&m.SessionTurnCount, &sessionStarted, &lastActive,
	)
	if err != nil {
		return ProjectMember{}, err
	}
	m.SessionNodeID = NormalizeNodeID(m.SessionNodeID)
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
		&d.ID, &d.ProjectID, &d.TaskID, &d.RequestedByRoleID, &d.DecisionKind, &d.Context, &d.Question,
		&d.OptionsJSON, &d.CardMsgID, &d.TargetUserOpenID, &status,
		&d.ParentDecisionID, &d.EscalationHop, &d.HandlerRoleID,
		&d.Decision, &d.DecidedBy, &decidedAt,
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
		&t.AssignedNodeID, &t.BlockedReason, &t.ArtifactRefsJSON,
		&t.AssigneeReason, &t.SourceMsgID, &t.ThreadRootMsgID, &t.WorkroomCardMsgID,
		&t.WorktreePath, &t.GitBranch, &t.BaseRef, &t.NativeSessionID, &t.RejectCount,
		&t.SpecVersion, &t.Revision,
		&status, &t.ResultSummary, &createdAt, &updatedAt,
	)
	if err != nil {
		return Task{}, err
	}
	if t.Revision <= 0 {
		t.Revision = 1
	}
	t.AssignedNodeID = NormalizeNodeID(t.AssignedNodeID)
	if strings.TrimSpace(t.ArtifactRefsJSON) == "" {
		t.ArtifactRefsJSON = "[]"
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
	return queryOne(ctx, s, scanRoleRow, `
		SELECT `+roleSelectColumns+`
		FROM roles
		WHERE gateway_id = ?
		ORDER BY is_leader DESC, created_at ASC, id ASC
		LIMIT 1
	`, gatewayID)
}

func (s *Store) GetRoleByBotOpenID(ctx context.Context, botOpenID string) (Role, error) {
	botOpenID = strings.TrimSpace(botOpenID)
	if botOpenID == "" {
		return Role{}, ErrNotFound
	}
	return queryOne(ctx, s, scanRoleRow, `
		SELECT `+roleSelectColumns+`
		FROM roles
		WHERE bot_open_id = ?
		ORDER BY is_leader DESC, created_at ASC, id ASC
		LIMIT 1
	`, botOpenID)
}

func (s *Store) FindDefaultLeaderRole(ctx context.Context) (Role, error) {
	return queryOne(ctx, s, scanRoleRow, `
		SELECT `+roleSelectColumns+`
		FROM roles
		ORDER BY is_leader DESC,
		         CASE WHEN gateway_id != '' THEN 0 ELSE 1 END,
		         created_at ASC,
		         id ASC
		LIMIT 1
	`)
}

func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	return queryList(ctx, s, scanProject, `
		SELECT `+projectSelectColumns+`
		FROM projects
		ORDER BY created_at DESC, id ASC
	`)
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
			// Force worktree/workspace path recomputation on next member/task run.
			if _, err := tx.ExecContext(ctx, `
				UPDATE project_members SET worktree_path = '' WHERE project_id = ?
			`, projectID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE tasks SET worktree_path = '' WHERE project_id = ?
			`, projectID); err != nil {
				return err
			}
		}
		updated, err = getProjectTx(ctx, tx, projectID)
		return err
	})
	return updated, err
}

func (s *Store) ListProjectMembers(ctx context.Context, projectID string) ([]ProjectMember, error) {
	return queryList(ctx, s, scanProjectMemberRow, `
		SELECT `+memberSelectColumns+`
		FROM project_members
		WHERE project_id = ?
		ORDER BY joined_at ASC, role_id ASC
	`, strings.TrimSpace(projectID))
}

func (s *Store) ListTasks(ctx context.Context, projectID string) ([]Task, error) {
	return queryList(ctx, s, scanTaskRow, `
		SELECT `+taskSelectColumns+`
		FROM tasks
		WHERE project_id = ?
		ORDER BY CASE WHEN task_number > 0 THEN task_number ELSE 999999 END ASC, created_at ASC, id ASC
	`, strings.TrimSpace(projectID))
}

func (s *Store) FindTaskByThreadRoot(ctx context.Context, projectID, threadRootMsgID string) (Task, error) {
	projectID = strings.TrimSpace(projectID)
	threadRootMsgID = strings.TrimSpace(threadRootMsgID)
	if projectID == "" || threadRootMsgID == "" {
		return Task{}, ErrNotFound
	}
	return queryOne(ctx, s, scanTaskRow, `
		SELECT `+taskSelectColumns+`
		FROM tasks
		WHERE project_id = ? AND thread_root_msg_id = ?
		ORDER BY updated_at DESC, id ASC
		LIMIT 1
	`, projectID, threadRootMsgID)
}

func (s *Store) GetDecision(ctx context.Context, decisionID string) (HumanDecision, error) {
	decisionID = strings.TrimSpace(decisionID)
	if decisionID == "" {
		return HumanDecision{}, ErrNotFound
	}
	return queryOne(ctx, s, scanDecisionRow, `
		SELECT `+decisionSelectColumns+`
		FROM human_decisions WHERE id = ?
	`, decisionID)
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
	return queryList(ctx, s, scanDecisionRow, `
		SELECT `+decisionSelectColumns+`
		FROM human_decisions
		WHERE project_id = ? AND status = ?
		ORDER BY rowid ASC
	`, strings.TrimSpace(projectID), string(DecisionPending))
}

func (s *Store) ListDecisions(ctx context.Context, projectID string) ([]HumanDecision, error) {
	return queryList(ctx, s, scanDecisionRow, `
		SELECT `+decisionSelectColumns+`
		FROM human_decisions
		WHERE project_id = ?
		ORDER BY CASE status WHEN 'pending' THEN 0 WHEN 'pending_leader' THEN 1 ELSE 2 END ASC, rowid DESC
	`, strings.TrimSpace(projectID))
}

func (s *Store) ListPendingLeaderDecisions(ctx context.Context, projectID string) ([]HumanDecision, error) {
	return queryList(ctx, s, scanDecisionRow, `
		SELECT `+decisionSelectColumns+`
		FROM human_decisions
		WHERE project_id = ? AND status = ?
		ORDER BY rowid ASC
	`, strings.TrimSpace(projectID), string(DecisionPendingLeader))
}

func (s *Store) FindPendingDecisionByCardMsgID(ctx context.Context, projectID, cardMsgID string) (HumanDecision, error) {
	projectID = strings.TrimSpace(projectID)
	cardMsgID = strings.TrimSpace(cardMsgID)
	if projectID == "" || cardMsgID == "" {
		return HumanDecision{}, ErrNotFound
	}
	return queryOne(ctx, s, scanDecisionRow, `
		SELECT `+decisionSelectColumns+`
		FROM human_decisions
		WHERE project_id = ? AND card_msg_id = ? AND status = ?
		LIMIT 1
	`, projectID, cardMsgID, string(DecisionPending))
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
		if _, _, err := cleanupRemovedRoleWorkTx(ctx, tx, "", roleID, "角色已删除，原待确认决策已取消", s.nowUTC()); err != nil {
			return err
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
