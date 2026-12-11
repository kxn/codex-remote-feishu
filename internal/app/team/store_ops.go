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
	role.Archetype = strings.TrimSpace(role.Archetype)
	role.Specialties = strings.TrimSpace(role.Specialties)
	role.SystemPrompt = strings.TrimSpace(role.SystemPrompt)
	role.MaxConcurrency = NormalizeMaxConcurrency(role.MaxConcurrency)
	role.Backend = strings.TrimSpace(role.Backend)
	role.NodeID = NormalizeNodeID(role.NodeID)
	role.ModelSource = NormalizeModelSource(role.ModelSource)
	role.LocalProfileName = strings.TrimSpace(role.LocalProfileName)
	role.HubProviderID = strings.TrimSpace(role.HubProviderID)
	if role.BindingGeneration <= 0 {
		role.BindingGeneration = 1
	}
	if role.ID == "" || role.Name == "" || role.Backend == "" {
		return Role{}, ErrInvalidArgument
	}
	now := s.nowUTC()
	if role.CreatedAt.IsZero() {
		role.CreatedAt = now
	}
	role.UpdatedAt = now
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		previous, lookupErr := getRoleTx(ctx, tx, role.ID)
		if lookupErr != nil && !errors.Is(lookupErr, ErrNotFound) {
			return lookupErr
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO roles (
				id, name, archetype, is_leader, reviewer_isolation, plan_before_edit, specialties, max_concurrency,
				responsibilities, system_prompt, direct_chat_enabled, backend, model_profile,
				node_id, model_source, local_profile_name, hub_provider_id, binding_generation,
				gateway_id, bot_app_id, bot_open_id, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				archetype = excluded.archetype,
				is_leader = excluded.is_leader,
				reviewer_isolation = excluded.reviewer_isolation,
				plan_before_edit = excluded.plan_before_edit,
				specialties = excluded.specialties,
				max_concurrency = excluded.max_concurrency,
				responsibilities = excluded.responsibilities,
				system_prompt = excluded.system_prompt,
				direct_chat_enabled = excluded.direct_chat_enabled,
				backend = excluded.backend,
				model_profile = excluded.model_profile,
				node_id = excluded.node_id,
				model_source = excluded.model_source,
				local_profile_name = excluded.local_profile_name,
				hub_provider_id = excluded.hub_provider_id,
				binding_generation = excluded.binding_generation,
				gateway_id = excluded.gateway_id,
				bot_app_id = CASE WHEN excluded.bot_app_id != '' THEN excluded.bot_app_id ELSE roles.bot_app_id END,
				bot_open_id = CASE WHEN excluded.bot_open_id != '' THEN excluded.bot_open_id ELSE roles.bot_open_id END,
				updated_at = excluded.updated_at
		`, role.ID, role.Name, role.Archetype, boolToInt(role.IsLeader), boolToInt(role.ReviewerIsolation), boolToInt(role.PlanBeforeEdit),
			role.Specialties, role.MaxConcurrency, role.Responsibilities, role.SystemPrompt, boolToInt(role.DirectChatEnabled),
			role.Backend, role.ModelProfile,
			role.NodeID, role.ModelSource, role.LocalProfileName, role.HubProviderID, role.BindingGeneration,
			role.GatewayID, role.BotAppID, role.BotOpenID,
			formatTime(role.CreatedAt), formatTime(role.UpdatedAt))
		if err == nil && lookupErr == nil &&
			(NormalizeNodeID(previous.NodeID) != role.NodeID || !strings.EqualFold(previous.Backend, role.Backend)) {
			return clearRoleSessionsTx(ctx, tx, role.ID)
		}
		return err
	})
	return role, err
}

func (s *Store) SyncRoleBotIdentity(ctx context.Context, gatewayID, botAppID, botOpenID string) error {
	gatewayID = strings.TrimSpace(gatewayID)
	botAppID = strings.TrimSpace(botAppID)
	botOpenID = strings.TrimSpace(botOpenID)
	if s == nil || gatewayID == "" || (botAppID == "" && botOpenID == "") {
		return nil
	}
	nowStr := formatTime(s.nowUTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE roles
			SET bot_app_id = CASE WHEN ? != '' THEN ? ELSE bot_app_id END,
			    bot_open_id = CASE WHEN ? != '' THEN ? ELSE bot_open_id END,
			    updated_at = ?
			WHERE gateway_id = ?
			  AND ((? != '' AND bot_app_id != ?) OR (? != '' AND bot_open_id != ?))
		`, botAppID, botAppID, botOpenID, botOpenID, nowStr, gatewayID, botAppID, botAppID, botOpenID, botOpenID)
		return err
	})
}

func (s *Store) GetRole(ctx context.Context, roleID string) (Role, error) {
	return queryOne(ctx, s, scanRoleRow, `SELECT `+roleSelectColumns+` FROM roles WHERE id = ?`, strings.TrimSpace(roleID))
}

func (s *Store) ListRoles(ctx context.Context) ([]Role, error) {
	return queryList(ctx, s, scanRoleRow, `
		SELECT `+roleSelectColumns+`
		FROM roles ORDER BY is_leader DESC, name ASC, id ASC
	`)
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
	p.PrimaryWorkspaceNodeID = NormalizeNodeID(p.PrimaryWorkspaceNodeID)
	p.GitRelayBareDir = strings.TrimSpace(p.GitRelayBareDir)
	p.SeedObjectID = strings.TrimSpace(p.SeedObjectID)
	now := s.nowUTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO projects (
				id, name, chat_id, leader_role_id, workspace_root, repo_origin,
				primary_workspace_node_id, git_relay_bare_dir, seed_object_id,
				participation_mode, doc_home_token, wiki_space_id,
				status_card_msg_id, status_card_created_at, doc_tab_id, owner_open_id,
				handbook_revision, handbook_content, handbook_hash, handbook_synced_at,
				status, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, p.ID, p.Name, p.ChatID, p.LeaderRoleID, p.WorkspaceRoot, p.RepoOrigin,
			p.PrimaryWorkspaceNodeID, p.GitRelayBareDir, p.SeedObjectID,
			p.ParticipationMode, p.DocHomeToken, p.WikiSpaceID,
			p.StatusCardMsgID, formatTime(p.StatusCardCreatedAt), p.DocTabID, p.OwnerOpenID,
			p.HandbookRevision, p.HandbookContent, p.HandbookHash, formatTime(p.HandbookSyncedAt),
			string(p.Status), formatTime(p.CreatedAt), formatTime(p.UpdatedAt))
		return err
	})
	return p, err
}

func (s *Store) GetProject(ctx context.Context, projectID string) (Project, error) {
	return queryOne(ctx, s, scanProject, `
		SELECT `+projectSelectColumns+`
		FROM projects WHERE id = ?
	`, strings.TrimSpace(projectID))
}

func (s *Store) GetProjectByChatID(ctx context.Context, chatID string) (Project, error) {
	return queryOne(ctx, s, scanProject, `
		SELECT `+projectSelectColumns+`
		FROM projects WHERE chat_id = ?
	`, strings.TrimSpace(chatID))
}

func getProjectTx(ctx context.Context, tx *sql.Tx, projectID string) (Project, error) {
	return queryOneTx(ctx, tx, scanProject, `
		SELECT `+projectSelectColumns+`
		FROM projects WHERE id = ?
	`, strings.TrimSpace(projectID))
}

func scanProject(r rowScanner) (Project, error) {
	var p Project
	var statusCardCreatedAt, handbookSyncedAt, status, c, u string
	err := r.Scan(
		&p.ID, &p.Name, &p.ChatID, &p.LeaderRoleID, &p.WorkspaceRoot, &p.RepoOrigin,
		&p.PrimaryWorkspaceNodeID, &p.GitRelayBareDir, &p.SeedObjectID,
		&p.ParticipationMode, &p.DocHomeToken, &p.WikiSpaceID,
		&p.StatusCardMsgID, &statusCardCreatedAt, &p.DocTabID, &p.OwnerOpenID,
		&p.HandbookRevision, &p.HandbookContent, &p.HandbookHash, &handbookSyncedAt,
		&status, &c, &u,
	)
	if err != nil {
		return Project{}, err
	}
	p.PrimaryWorkspaceNodeID = NormalizeNodeID(p.PrimaryWorkspaceNodeID)
	p.StatusCardCreatedAt = parseTime(statusCardCreatedAt)
	p.HandbookSyncedAt = parseTime(handbookSyncedAt)
	p.Status = ProjectStatus(status)
	p.CreatedAt = parseTime(c)
	p.UpdatedAt = parseTime(u)
	return p, nil
}

func (s *Store) UpdateProjectOwnerOpenID(ctx context.Context, projectID, openID string) error {
	projectID = strings.TrimSpace(projectID)
	openID = strings.TrimSpace(openID)
	if s == nil || projectID == "" || openID == "" {
		return nil
	}
	nowStr := formatTime(s.nowUTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE projects SET owner_open_id = ?, updated_at = ?
			WHERE id = ? AND owner_open_id != ?
		`, openID, nowStr, projectID, openID)
		return err
	})
}

func (s *Store) UpdateProjectStatusCard(ctx context.Context, projectID, msgID string, createdAt time.Time) error {
	projectID = strings.TrimSpace(projectID)
	msgID = strings.TrimSpace(msgID)
	if s == nil || projectID == "" {
		return nil
	}
	nowStr := formatTime(s.nowUTC())
	createdStr := ""
	if msgID != "" {
		if createdAt.IsZero() {
			createdAt = s.nowUTC()
		}
		createdStr = formatTime(createdAt.UTC())
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE projects SET status_card_msg_id = ?, status_card_created_at = ?, updated_at = ?
			WHERE id = ?
		`, msgID, createdStr, nowStr, projectID)
		return err
	})
}

func (s *Store) UpdateProjectDocTabID(ctx context.Context, projectID, tabID string) error {
	projectID = strings.TrimSpace(projectID)
	tabID = strings.TrimSpace(tabID)
	if s == nil || projectID == "" || tabID == "" {
		return nil
	}
	nowStr := formatTime(s.nowUTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE projects SET doc_tab_id = ?, updated_at = ?
			WHERE id = ? AND doc_tab_id != ?
		`, tabID, nowStr, projectID, tabID)
		return err
	})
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
	m.SessionNodeID = NormalizeNodeID(m.SessionNodeID)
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
			INSERT INTO project_members (project_id, role_id, worktree_path, native_session_id, session_node_id, status, joined_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(project_id, role_id) DO UPDATE SET
				worktree_path = CASE WHEN excluded.worktree_path != '' THEN excluded.worktree_path ELSE project_members.worktree_path END,
				native_session_id = CASE WHEN excluded.native_session_id != '' THEN excluded.native_session_id ELSE project_members.native_session_id END,
				session_node_id = excluded.session_node_id,
				status = excluded.status
		`, m.ProjectID, m.RoleID, m.WorktreePath, m.NativeSessionID, m.SessionNodeID, string(m.Status), formatTime(m.JoinedAt))
		return err
	})
	return m, err
}

func (s *Store) GetProjectMember(ctx context.Context, projectID, roleID string) (ProjectMember, error) {
	return queryOne(ctx, s, scanProjectMemberRow, `
		SELECT `+memberSelectColumns+`
		FROM project_members WHERE project_id = ? AND role_id = ?
	`, strings.TrimSpace(projectID), strings.TrimSpace(roleID))
}

func getProjectMemberTx(ctx context.Context, tx *sql.Tx, projectID, roleID string) (ProjectMember, error) {
	return queryOneTx(ctx, tx, scanProjectMemberRow, `
		SELECT `+memberSelectColumns+`
		FROM project_members WHERE project_id = ? AND role_id = ?
	`, strings.TrimSpace(projectID), strings.TrimSpace(roleID))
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

func (s *Store) UpdateTaskWorkspace(ctx context.Context, taskID, worktreePath, gitBranch string) error {
	taskID = strings.TrimSpace(taskID)
	worktreePath = strings.TrimSpace(worktreePath)
	gitBranch = strings.TrimSpace(gitBranch)
	if taskID == "" {
		return ErrInvalidArgument
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE tasks
			SET worktree_path = CASE WHEN ? != '' THEN ? ELSE worktree_path END,
			    git_branch = CASE WHEN ? != '' THEN ? ELSE git_branch END
			WHERE id = ?
		`, worktreePath, worktreePath, gitBranch, gitBranch, taskID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) ClearTaskWorktreePath(ctx context.Context, taskID string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return ErrInvalidArgument
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE tasks SET worktree_path = '' WHERE id = ?`, taskID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) UpdateTaskSession(ctx context.Context, taskID, sessionID string) error {
	return s.UpdateTaskSessionOnNode(ctx, taskID, sessionID, "")
}

func (s *Store) UpdateTaskSessionOnNode(ctx context.Context, taskID, sessionID, nodeID string) error {
	taskID = strings.TrimSpace(taskID)
	sessionID = strings.TrimSpace(sessionID)
	if taskID == "" || sessionID == "" {
		return nil
	}
	normNode := ""
	if strings.TrimSpace(nodeID) != "" {
		normNode = NormalizeNodeID(nodeID)
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		return updateTaskSessionTx(ctx, tx, taskID, sessionID, normNode)
	})
}

func (s *Store) ClearTaskSession(ctx context.Context, taskID string) error {
	if s == nil {
		return nil
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET native_session_id = '' WHERE id = ?`, taskID)
		return err
	})
}

func updateTaskSessionTx(ctx context.Context, tx *sql.Tx, taskID, sessionID, normNode string) error {
	res, err := tx.ExecContext(ctx, `
			UPDATE tasks
			SET native_session_id = ?,
			    assigned_node_id = CASE WHEN ? != '' THEN ? ELSE assigned_node_id END
			WHERE id = ?
		`, sessionID, normNode, normNode, taskID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return nil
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
		taskNum, err := nextTaskNumberTx(ctx, tx, req.ProjectID)
		if err != nil {
			return err
		}
		assignedNodeID := LocalNodeID
		if rRow, rErr := getRoleTx(ctx, tx, req.OwnerRoleID); rErr == nil {
			assignedNodeID = NormalizeNodeID(rRow.NodeID)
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
	return queryOne(ctx, s, scanTaskRow, `SELECT `+taskSelectColumns+` FROM tasks WHERE id = ?`, strings.TrimSpace(taskID))
}

func getTaskTx(ctx context.Context, tx *sql.Tx, taskID string) (Task, error) {
	return queryOneTx(ctx, tx, scanTaskRow, `SELECT `+taskSelectColumns+` FROM tasks WHERE id = ?`, strings.TrimSpace(taskID))
}

func (s *Store) UpdateTaskStatus(ctx context.Context, taskID string, status TaskStatus, summary string) (Task, error) {
	updated, _, err := s.updateTaskStatusWithCanceledDecisions(ctx, taskID, status, summary)
	return updated, err
}

func (s *Store) updateTaskStatusWithCanceledDecisions(ctx context.Context, taskID string, status TaskStatus, summary string) (Task, []HumanDecision, error) {
	if !ValidTaskStatus(status) {
		return Task{}, nil, ErrInvalidArgument
	}
	var updated Task
	var canceled []HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		t, err := getTaskTx(ctx, tx, taskID)
		if err != nil {
			return err
		}
		if IsTerminalTaskStatus(t.Status) && status != t.Status {
			return fmt.Errorf("%w: cannot transition terminal task #%d from %s to %s", ErrConflict, t.TaskNumber, t.Status, status)
		}
		now := s.nowUTC()
		if t.Status == TaskReview && (status == TaskRunning || status == TaskPending) {
			t.RejectCount++
		}
		t.Status = status
		if strings.TrimSpace(summary) != "" {
			t.ResultSummary = strings.TrimSpace(summary)
		}
		t.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET status = ?, result_summary = ?, reject_count = ?, updated_at = ? WHERE id = ?
		`, string(t.Status), t.ResultSummary, t.RejectCount, formatTime(now), t.ID); err != nil {
			return err
		}
		if status != TaskWaitingHuman {
			reason := fmt.Sprintf("任务 #%d 状态已更新为 %s", t.TaskNumber, status)
			var cancelErr error
			canceled, cancelErr = cancelPendingTaskDecisionsTx(ctx, tx, t.ID, reason, "system:canceled", now)
			if cancelErr != nil {
				return cancelErr
			}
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
	return updated, canceled, err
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

type InboxClaimFilter struct {
	SkipRolePairs [][2]string
	SkipInboxIDs  []string
}

func (s *Store) ClaimNextInbox(ctx context.Context, now time.Time) (*InboxMessage, error) {
	return s.ClaimNextInboxFiltered(ctx, now, InboxClaimFilter{})
}

func (s *Store) ClaimNextInboxFiltered(ctx context.Context, now time.Time, filter InboxClaimFilter) (*InboxMessage, error) {
	if now.IsZero() {
		now = s.nowUTC()
	} else {
		now = now.UTC()
	}
	var claimed *InboxMessage
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		query := `
			SELECT im.id, im.dedup_key, im.project_id, im.task_id, im.target_role_id,
			       im.from_actor, im.source_msg_id, im.content, im.attachments_json,
			       im.status, im.created_at, im.claimed_at
			FROM inbox_messages im
			JOIN projects p ON p.id = im.project_id
			JOIN project_members pm ON pm.project_id = im.project_id AND pm.role_id = im.target_role_id
			JOIN roles ro ON ro.id = im.target_role_id
			LEFT JOIN tasks t ON t.id = im.task_id
			WHERE im.status = ?
			  AND p.status = ?
			  AND pm.status = ?
			  AND (im.task_id = '' OR (t.id IS NOT NULL AND t.status NOT IN ('waiting_human', 'done', 'canceled', 'failed')))
			  AND (
			      SELECT COUNT(*) FROM agent_runs r
			      WHERE r.project_id = im.project_id
			        AND r.role_id = im.target_role_id
			        AND r.status IN ('starting', 'running', 'stopping')
			  ) < (
			      CASE
			          WHEN im.task_id = '' THEN 1
			          WHEN COALESCE(ro.max_concurrency, 1) > ? THEN ?
			          WHEN COALESCE(ro.max_concurrency, 1) > 1 THEN ro.max_concurrency
			          ELSE 1
			      END
			  )
			  AND NOT EXISTS (
			      SELECT 1 FROM agent_runs r2
			      WHERE r2.project_id = im.project_id
			        AND r2.role_id = im.target_role_id
			        AND r2.task_id = im.task_id
			        AND r2.status IN ('starting', 'running', 'stopping')
			  )
			  AND (im.task_id = '' OR NOT EXISTS (
			      SELECT 1 FROM agent_runs r3
			      WHERE r3.project_id = im.project_id
			        AND r3.task_id = im.task_id
			        AND r3.status IN ('starting', 'running', 'stopping')
			  ))
			  AND NOT EXISTS (
			      SELECT 1 FROM agent_runs r4
			      WHERE r4.project_id = im.project_id
			        AND r4.role_id = im.target_role_id
			        AND r4.task_id = ''
			        AND r4.status IN ('starting', 'running', 'stopping')
			  )`
		args := []any{string(InboxPending), string(ProjectActive), string(MemberActive), MaxRoleConcurrencyLimit, MaxRoleConcurrencyLimit}
		for _, pair := range filter.SkipRolePairs {
			pID := strings.TrimSpace(pair[0])
			rID := strings.TrimSpace(pair[1])
			if pID != "" && rID != "" {
				query += ` AND NOT (im.project_id = ? AND im.target_role_id = ?)`
				args = append(args, pID, rID)
			}
		}
		var cleanInboxIDs []string
		for _, id := range filter.SkipInboxIDs {
			if id = strings.TrimSpace(id); id != "" {
				cleanInboxIDs = append(cleanInboxIDs, id)
			}
		}
		if len(cleanInboxIDs) > 0 {
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(cleanInboxIDs)), ",")
			query += ` AND im.id NOT IN (` + placeholders + `)`
			for _, id := range cleanInboxIDs {
				args = append(args, id)
			}
		}
		query += `
			ORDER BY im.created_at ASC, im.id ASC
			LIMIT 1
		`
		row := tx.QueryRowContext(ctx, query, args...)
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
	inboxID = strings.TrimSpace(inboxID)
	if inboxID == "" {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE inbox_messages SET status = ?, claimed_at = ''
			WHERE id = ? AND task_id != '' AND (
				NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = inbox_messages.task_id)
				OR EXISTS (SELECT 1 FROM tasks t WHERE t.id = inbox_messages.task_id AND t.status IN ('done', 'canceled', 'failed'))
			)
		`, string(InboxCanceled), inboxID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE inbox_messages SET status = ?, claimed_at = '' WHERE id = ?`, string(InboxPending), inboxID)
		return err
	})
}

func (s *Store) CancelPendingProjectInbox(ctx context.Context, projectID string) (int64, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return 0, nil
	}
	var affected int64
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE inbox_messages SET status = ? WHERE project_id = ? AND status = ?`, string(InboxCanceled), projectID, string(InboxPending))
		if err != nil {
			return err
		}
		affected, _ = res.RowsAffected()
		return nil
	})
	return affected, err
}

func (s *Store) CancelPendingTaskInbox(ctx context.Context, projectID, taskID string) (int64, error) {
	projectID = strings.TrimSpace(projectID)
	taskID = strings.TrimSpace(taskID)
	if projectID == "" || taskID == "" {
		return 0, nil
	}
	var affected int64
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE inbox_messages SET status = ? WHERE project_id = ? AND task_id = ? AND status = ?`, string(InboxCanceled), projectID, taskID, string(InboxPending))
		if err != nil {
			return err
		}
		affected, _ = res.RowsAffected()
		return nil
	})
	return affected, err
}

func (s *Store) CancelPendingTaskInboxForRole(ctx context.Context, projectID, taskID, targetRoleID string) (int64, error) {
	projectID = strings.TrimSpace(projectID)
	taskID = strings.TrimSpace(taskID)
	targetRoleID = strings.TrimSpace(targetRoleID)
	if projectID == "" || taskID == "" || targetRoleID == "" {
		return 0, nil
	}
	var affected int64
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE inbox_messages SET status = ? WHERE project_id = ? AND task_id = ? AND target_role_id = ? AND status = ?`, string(InboxCanceled), projectID, taskID, targetRoleID, string(InboxPending))
		if err != nil {
			return err
		}
		affected, _ = res.RowsAffected()
		return nil
	})
	return affected, err
}

func (s *Store) GetInboxMessage(ctx context.Context, inboxID string) (InboxMessage, error) {
	return queryOne(ctx, s, scanInboxMessage, `
		SELECT id, dedup_key, project_id, task_id, target_role_id, from_actor,
		       source_msg_id, content, attachments_json, status, created_at, claimed_at
		FROM inbox_messages WHERE id = ?
	`, strings.TrimSpace(inboxID))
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
