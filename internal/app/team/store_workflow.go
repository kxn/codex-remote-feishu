package team

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (s *Store) CreateRun(ctx context.Context, run AgentRun) (AgentRun, error) {
	run.ProjectID = strings.TrimSpace(run.ProjectID)
	run.RoleID = strings.TrimSpace(run.RoleID)
	if run.ProjectID == "" || run.RoleID == "" {
		return AgentRun{}, ErrInvalidArgument
	}
	run.NodeID = NormalizeNodeID(run.NodeID)
	if run.ID == "" {
		run.ID = NewID("run")
	}
	if run.Status == "" {
		run.Status = RunStarting
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = s.nowUTC()
	}
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var projStatus string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM projects WHERE id = ?`, run.ProjectID).Scan(&projStatus); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if ProjectStatus(projStatus) != ProjectActive {
			return fmt.Errorf("%w: project %s status is %s", ErrConflict, run.ProjectID, projStatus)
		}
		if run.TaskID != "" {
			tRow, tErr := getTaskTx(ctx, tx, run.TaskID)
			if tErr != nil {
				return tErr
			}
			if IsTerminalTaskStatus(tRow.Status) {
				return fmt.Errorf("%w: task %s status is %s", ErrConflict, run.TaskID, tRow.Status)
			}
			if run.SpecVersion > 0 && tRow.SpecVersion != run.SpecVersion {
				return fmt.Errorf("%w: task %s spec_version %d != %d", ErrConflict, run.TaskID, tRow.SpecVersion, run.SpecVersion)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_runs (
				id, project_id, role_id, task_id, node_id, carrier_instance_id,
				native_session_id, native_turn_id, worktree_path, spec_version,
				status, exit_reason, started_at, ended_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')
		`, run.ID, run.ProjectID, run.RoleID, run.TaskID, run.NodeID, run.CarrierInstanceID,
			run.NativeSessionID, run.NativeTurnID, run.WorktreePath, run.SpecVersion,
			string(run.Status), run.ExitReason, formatTime(run.StartedAt)); err != nil {
			return err
		}
		if run.TaskID != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE tasks SET status = ?, updated_at = ? WHERE id = ? AND status = ?
			`, string(TaskRunning), formatTime(s.nowUTC()), run.TaskID, string(TaskPending)); err != nil {
				return err
			}
		}
		return nil
	})
	return run, err
}

func (s *Store) MarkRunRunning(ctx context.Context, runID, sessionID, turnID string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE agent_runs
			SET status = ?,
			    native_session_id = CASE WHEN ? != '' THEN ? ELSE native_session_id END,
			    native_turn_id = CASE WHEN ? != '' THEN ? ELSE native_turn_id END
			WHERE id = ? AND status = ?
		`, string(RunRunning), sessionID, sessionID, turnID, turnID, strings.TrimSpace(runID), string(RunStarting))
		return err
	})
}

// UpdateRunRuntimeBinding persists discovered native thread/turn IDs while a run
// is starting or actively running so interruptions never lose session state.
func (s *Store) UpdateRunRuntimeBinding(ctx context.Context, runID, sessionID, turnID string) error {
	runID = strings.TrimSpace(runID)
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if runID == "" || (sessionID == "" && turnID == "") {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE agent_runs
			SET native_session_id = CASE WHEN ? != '' THEN ? ELSE native_session_id END,
			    native_turn_id = CASE WHEN ? != '' THEN ? ELSE native_turn_id END
			WHERE id = ? AND status IN ('starting', 'running')
		`, sessionID, sessionID, turnID, turnID, runID)
		return err
	})
}

func (s *Store) UpdateRunWorktree(ctx context.Context, runID, worktreePath string) error {
	runID = strings.TrimSpace(runID)
	worktreePath = strings.TrimSpace(worktreePath)
	if runID == "" || worktreePath == "" {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE agent_runs SET worktree_path = ? WHERE id = ?
		`, worktreePath, runID)
		return err
	})
}

func (s *Store) MarkRunStopping(ctx context.Context, runID, reason string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE agent_runs
			SET status = ?, exit_reason = CASE WHEN ? != '' THEN ? ELSE exit_reason END
			WHERE id = ? AND status IN ('starting', 'running')
		`, string(RunStopping), reason, reason, strings.TrimSpace(runID))
		return err
	})
}

func (s *Store) FinishRun(ctx context.Context, runID string, status RunStatus, sessionID, reason string) error {
	if !IsTerminalRunStatus(status) {
		return ErrInvalidArgument
	}
	nowStr := formatTime(s.nowUTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE agent_runs
			SET status = ?,
			    native_session_id = CASE WHEN ? != '' THEN ? ELSE native_session_id END,
			    exit_reason = CASE WHEN ? != '' THEN ? ELSE exit_reason END,
			    ended_at = ?
			WHERE id = ? AND status IN ('starting', 'running', 'stopping')
		`, string(status), sessionID, sessionID, reason, reason, nowStr, strings.TrimSpace(runID))
		return err
	})
}

func (s *Store) GetRun(ctx context.Context, runID string) (AgentRun, error) {
	return queryOne(ctx, s, scanAgentRun, `
		SELECT `+agentRunSelectColumns+`
		FROM agent_runs WHERE id = ?
	`, strings.TrimSpace(runID))
}

func (s *Store) ListActiveRuns(ctx context.Context, projectID string) ([]AgentRun, error) {
	query := `
		SELECT ` + agentRunSelectColumns + `
		FROM agent_runs
		WHERE status IN ('starting', 'running', 'stopping')
	`
	var args []any
	if strings.TrimSpace(projectID) != "" {
		query += ` AND project_id = ?`
		args = append(args, strings.TrimSpace(projectID))
	}
	query += ` ORDER BY started_at ASC`
	return queryList(ctx, s, scanAgentRun, query, args...)
}

func (s *Store) ListProjectRuns(ctx context.Context, projectID string, limit int) ([]AgentRun, error) {
	if limit <= 0 {
		limit = 60
	}
	if limit > 200 {
		limit = 200
	}
	return queryList(ctx, s, scanAgentRun, `
		SELECT `+agentRunSelectColumns+`
		FROM agent_runs
		WHERE project_id = ?
		ORDER BY started_at DESC, rowid DESC
		LIMIT ?
	`, strings.TrimSpace(projectID), limit)
}

func scanAgentRun(r rowScanner) (AgentRun, error) {
	var run AgentRun
	var status, startedAt, endedAt string
	err := r.Scan(
		&run.ID, &run.ProjectID, &run.RoleID, &run.TaskID, &run.NodeID, &run.CarrierInstanceID,
		&run.NativeSessionID, &run.NativeTurnID, &run.WorktreePath, &run.SpecVersion,
		&status, &run.ExitReason,
		&run.InputTokens, &run.CachedInputTokens, &run.OutputTokens,
		&run.ReasoningOutputTokens, &run.ContextTokens, &run.ContextWindow,
		&startedAt, &endedAt,
	)
	if err != nil {
		return AgentRun{}, err
	}
	run.NodeID = NormalizeNodeID(run.NodeID)
	run.Status = RunStatus(status)
	run.StartedAt = parseTime(startedAt)
	run.EndedAt = parseTime(endedAt)
	return run, nil
}

func (s *Store) UpdateTaskSpec(ctx context.Context, req UpdateTaskSpecRequest) (Task, []AgentRun, error) {
	updated, runs, _, err := s.updateTaskSpecWithDecisions(ctx, req)
	return updated, runs, err
}

func (s *Store) updateTaskSpecWithDecisions(ctx context.Context, req UpdateTaskSpecRequest) (Task, []AgentRun, []HumanDecision, error) {
	req.TaskID = strings.TrimSpace(req.TaskID)
	req.Description = strings.TrimSpace(req.Description)
	if req.TaskID == "" || req.Description == "" {
		return Task{}, nil, nil, ErrInvalidArgument
	}
	now := s.nowUTC()
	var updated Task
	var activeRuns []AgentRun
	var canceledDecisions []HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		t, err := getTaskTx(ctx, tx, req.TaskID)
		if err != nil {
			return err
		}
		if IsTerminalTaskStatus(t.Status) {
			return fmt.Errorf("%w: task already %s", ErrInvalidArgument, t.Status)
		}
		if title := strings.TrimSpace(req.Title); title != "" {
			t.Title = title
		}
		t.Description = req.Description
		t.SpecVersion++
		t.Revision++
		t.UpdatedAt = now

		rows, err := tx.QueryContext(ctx, `
			SELECT `+agentRunSelectColumns+`
			FROM agent_runs
			WHERE task_id = ? AND status IN ('starting', 'running', 'stopping')
		`, t.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			r, scanErr := scanAgentRun(rows)
			if scanErr != nil {
				rows.Close()
				return scanErr
			}
			activeRuns = append(activeRuns, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		if req.Restart || t.Status == "" {
			t.Status = TaskPending
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks
			SET title = ?, description = ?, spec_version = ?, revision = ?, status = ?, updated_at = ?
			WHERE id = ?
		`, t.Title, t.Description, t.SpecVersion, t.Revision, string(t.Status), formatTime(now), t.ID); err != nil {
			return err
		}
		if req.Restart {
			if _, err := tx.ExecContext(ctx, `
				UPDATE inbox_messages SET status = ? WHERE task_id = ? AND status = ?
			`, string(InboxCanceled), t.ID, string(InboxPending)); err != nil {
				return err
			}
		} else if len(activeRuns) > 0 {
			if _, err := tx.ExecContext(ctx, `
				UPDATE agent_runs SET spec_version = ?
				WHERE task_id = ? AND status IN ('starting', 'running', 'stopping')
			`, t.SpecVersion, t.ID); err != nil {
				return err
			}
		}
		canceledDecisions, err = cancelPendingTaskDecisionsTx(ctx, tx, t.ID, fmt.Sprintf("任务需求已更新至 v%d，原决策已取消", t.SpecVersion), "system:canceled", now)
		if err != nil {
			return err
		}
		if (req.Restart || len(activeRuns) == 0) && strings.TrimSpace(t.OwnerRoleID) != "" {
			content := fmt.Sprintf("[要求更新 v%d] %s\n\n%s", t.SpecVersion, t.Title, t.Description)
			if _, _, err := insertInboxTx(ctx, tx, InboxMessage{
				DedupKey:     fmt.Sprintf("spec:%s:v%d", t.ID, t.SpecVersion),
				ProjectID:    t.ProjectID,
				TaskID:       t.ID,
				TargetRoleID: t.OwnerRoleID,
				FromActor:    strings.TrimSpace(req.FromActor),
				SourceMsgID:  strings.TrimSpace(req.SourceMsgID),
				Content:      content,
			}, now); err != nil {
				return err
			}
		}
		updated = t
		return nil
	})
	return updated, activeRuns, canceledDecisions, err
}

func (s *Store) PublishArtifact(ctx context.Context, art Artifact) (Artifact, error) {
	art.ProjectID = strings.TrimSpace(art.ProjectID)
	art.AuthorRoleID = strings.TrimSpace(art.AuthorRoleID)
	art.Title = strings.TrimSpace(art.Title)
	art.DocToken = strings.TrimSpace(art.DocToken)
	if art.ProjectID == "" || art.AuthorRoleID == "" || art.Title == "" || !ValidArtifactKind(art.Kind) {
		return Artifact{}, ErrInvalidArgument
	}
	if art.ID == "" {
		art.ID = NewID("art")
	}
	if art.CreatedAt.IsZero() {
		art.CreatedAt = s.nowUTC()
	}
	var out Artifact
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var maxVer int
		var err error
		if art.DocToken != "" {
			err = tx.QueryRowContext(ctx, `
				SELECT COALESCE(MAX(version), 0) FROM artifacts WHERE project_id = ? AND doc_token = ?
			`, art.ProjectID, art.DocToken).Scan(&maxVer)
		} else {
			err = tx.QueryRowContext(ctx, `
				SELECT COALESCE(MAX(version), 0) FROM artifacts WHERE project_id = ? AND doc_token = '' AND title = ?
			`, art.ProjectID, art.Title).Scan(&maxVer)
		}
		if err != nil {
			return err
		}
		art.Version = maxVer + 1
		_, err = tx.ExecContext(ctx, `
			INSERT INTO artifacts (
				id, project_id, task_id, author_role_id, kind, title, version,
				external_url, doc_token, local_path, summary, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, art.ID, art.ProjectID, art.TaskID, art.AuthorRoleID, string(art.Kind), art.Title,
			art.Version, art.ExternalURL, art.DocToken, art.LocalPath, art.Summary, formatTime(art.CreatedAt))
		if err != nil {
			return err
		}
		out = art
		return nil
	})
	return out, err
}

func scanArtifactRow(r rowScanner) (Artifact, error) {
	var a Artifact
	var kind, c string
	if err := r.Scan(&a.ID, &a.ProjectID, &a.TaskID, &a.AuthorRoleID, &kind, &a.Title,
		&a.Version, &a.ExternalURL, &a.DocToken, &a.LocalPath, &a.Summary, &c); err != nil {
		return Artifact{}, err
	}
	a.Kind = ArtifactKind(kind)
	a.CreatedAt = parseTime(c)
	return a, nil
}

func (s *Store) ListArtifacts(ctx context.Context, projectID, taskID string) ([]Artifact, error) {
	query := `
		SELECT id, project_id, task_id, author_role_id, kind, title, version,
		       external_url, doc_token, local_path, summary, created_at
		FROM artifacts WHERE project_id = ?
	`
	args := []any{strings.TrimSpace(projectID)}
	if strings.TrimSpace(taskID) != "" {
		query += ` AND task_id = ?`
		args = append(args, strings.TrimSpace(taskID))
	}
	query += ` ORDER BY created_at DESC, version DESC`
	return queryList(ctx, s, scanArtifactRow, query, args...)
}

func (s *Store) PutMemory(ctx context.Context, mem Memory) (Memory, error) {
	mem.Key = strings.TrimSpace(mem.Key)
	mem.Content = strings.TrimSpace(mem.Content)
	mem.ScopeID = strings.TrimSpace(mem.ScopeID)
	if !ValidMemoryScope(mem.Scope) || mem.Key == "" || mem.Content == "" {
		return Memory{}, ErrInvalidArgument
	}
	if mem.Scope == MemoryScopeGlobal && mem.ScopeID == "" {
		mem.ScopeID = "global"
	}
	if mem.ID == "" {
		mem.ID = NewID("mem")
	}
	mem.Status = MemoryActive
	mem.UpdatedAt = s.nowUTC()
	var out Memory
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var maxVer int
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(MAX(version), 0) FROM memories WHERE scope = ? AND scope_id = ? AND key = ?
		`, string(mem.Scope), mem.ScopeID, mem.Key).Scan(&maxVer); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE memories SET status = ?, updated_at = ?
			WHERE scope = ? AND scope_id = ? AND key = ? AND status = ?
		`, string(MemorySuperseded), formatTime(mem.UpdatedAt),
			string(mem.Scope), mem.ScopeID, mem.Key, string(MemoryActive)); err != nil {
			return err
		}
		mem.Version = maxVer + 1
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO memories (id, scope, scope_id, key, content, source_msg_id, status, version, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, mem.ID, string(mem.Scope), mem.ScopeID, mem.Key, mem.Content, mem.SourceMsgID,
			string(mem.Status), mem.Version, formatTime(mem.UpdatedAt)); err != nil {
			return err
		}
		out = mem
		return nil
	})
	return out, err
}

func scanMemoryRow(r rowScanner) (Memory, error) {
	var m Memory
	var sc, st, u string
	if err := r.Scan(&m.ID, &sc, &m.ScopeID, &m.Key, &m.Content, &m.SourceMsgID, &st, &m.Version, &u); err != nil {
		return Memory{}, err
	}
	m.Scope = MemoryScope(sc)
	m.Status = MemoryStatus(st)
	m.UpdatedAt = parseTime(u)
	return m, nil
}

func (s *Store) ListActiveMemories(ctx context.Context, scope MemoryScope, scopeID, key string) ([]Memory, error) {
	query := `
		SELECT id, scope, scope_id, key, content, source_msg_id, status, version, updated_at
		FROM memories WHERE status = ?
	`
	args := []any{string(MemoryActive)}
	if scope != "" {
		query += ` AND scope = ?`
		args = append(args, string(scope))
	}
	if strings.TrimSpace(scopeID) != "" {
		query += ` AND scope_id = ?`
		args = append(args, strings.TrimSpace(scopeID))
	}
	if strings.TrimSpace(key) != "" {
		query += ` AND key = ?`
		args = append(args, strings.TrimSpace(key))
	}
	query += ` ORDER BY updated_at ASC, key ASC`
	return queryList(ctx, s, scanMemoryRow, query, args...)
}

func (s *Store) RevokeMemory(ctx context.Context, id string, scope MemoryScope, scopeID, key string) error {
	now := formatTime(s.nowUTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var res sql.Result
		var err error
		if strings.TrimSpace(id) != "" {
			res, err = tx.ExecContext(ctx, `
				UPDATE memories SET status = ?, updated_at = ? WHERE id = ? AND status = ?
			`, string(MemoryRevoked), now, strings.TrimSpace(id), string(MemoryActive))
		} else {
			if !ValidMemoryScope(scope) || strings.TrimSpace(key) == "" {
				return ErrInvalidArgument
			}
			if scope == MemoryScopeGlobal && strings.TrimSpace(scopeID) == "" {
				scopeID = "global"
			}
			res, err = tx.ExecContext(ctx, `
				UPDATE memories SET status = ?, updated_at = ?
				WHERE scope = ? AND scope_id = ? AND key = ? AND status = ?
			`, string(MemoryRevoked), now, string(scope), strings.TrimSpace(scopeID), strings.TrimSpace(key), string(MemoryActive))
		}
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) CreateDecision(ctx context.Context, dec HumanDecision, outboxItem OutboxItem) (HumanDecision, error) {
	dec.ProjectID = strings.TrimSpace(dec.ProjectID)
	dec.RequestedByRoleID = strings.TrimSpace(dec.RequestedByRoleID)
	dec.Question = strings.TrimSpace(dec.Question)
	if dec.ProjectID == "" || dec.RequestedByRoleID == "" || dec.Question == "" {
		return HumanDecision{}, ErrInvalidArgument
	}
	if dec.ID == "" {
		dec.ID = NewID("dec")
	}
	if strings.TrimSpace(dec.DecisionKind) == "" {
		dec.DecisionKind = "decision"
	} else {
		dec.DecisionKind = strings.TrimSpace(dec.DecisionKind)
	}
	if dec.OptionsJSON == "" {
		dec.OptionsJSON = "[]"
	}
	dec.Context = strings.TrimSpace(dec.Context)
	dec.TargetUserOpenID = strings.TrimSpace(dec.TargetUserOpenID)
	dec.ParentDecisionID = strings.TrimSpace(dec.ParentDecisionID)
	dec.HandlerRoleID = strings.TrimSpace(dec.HandlerRoleID)
	dec.Status = DecisionPending
	now := s.nowUTC()
	var out HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if dec.ParentDecisionID != "" {
			parent, pErr := queryOneTx(ctx, tx, scanDecisionRow, `
				SELECT `+decisionSelectColumns+`
				FROM human_decisions WHERE id = ?
			`, dec.ParentDecisionID)
			if pErr != nil {
				return pErr
			}
			if parent.ProjectID != dec.ProjectID || parent.Status != DecisionPendingLeader || parent.EscalationHop >= MaxDecisionEscalationHops {
				return ErrInvalidArgument
			}
			dec.EscalationHop = parent.EscalationHop + 1
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO human_decisions (
				id, project_id, task_id, requested_by_role_id, decision_kind, context, question, options_json,
				card_msg_id, target_user_open_id, status, parent_decision_id, escalation_hop, handler_role_id,
				decision, decided_by, decided_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', '')
		`, dec.ID, dec.ProjectID, dec.TaskID, dec.RequestedByRoleID, dec.DecisionKind, dec.Context, dec.Question,
			dec.OptionsJSON, dec.CardMsgID, dec.TargetUserOpenID, string(dec.Status),
			dec.ParentDecisionID, dec.EscalationHop, dec.HandlerRoleID); err != nil {
			return err
		}
		if dec.TaskID != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE tasks SET status = ?, updated_at = ? WHERE id = ? AND status NOT IN ('done', 'canceled', 'failed')
			`, string(TaskWaitingHuman), formatTime(now), dec.TaskID); err != nil {
				return err
			}
		}
		if _, err := insertOutboxTx(ctx, tx, outboxItem, now); err != nil {
			return err
		}
		out = dec
		return nil
	})
	return out, err
}

func (s *Store) ResolveDecision(ctx context.Context, decisionID, decisionText, decidedBy string) (HumanDecision, error) {
	decisionID = strings.TrimSpace(decisionID)
	decisionText = strings.TrimSpace(decisionText)
	if decisionID == "" || decisionText == "" {
		return HumanDecision{}, ErrInvalidArgument
	}
	now := s.nowUTC()
	var out HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		d, err := queryOneTx(ctx, tx, scanDecisionRow, `
			SELECT `+decisionSelectColumns+`
			FROM human_decisions WHERE id = ?
		`, decisionID)
		if err != nil {
			return err
		}
		if d.Status != DecisionPending {
			return fmt.Errorf("%w: decision already %s", ErrInvalidArgument, d.Status)
		}
		d.Status = DecisionDecided
		d.Decision = decisionText
		d.DecidedBy = strings.TrimSpace(decidedBy)
		d.DecidedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE human_decisions SET status = ?, decision = ?, decided_by = ?, decided_at = ? WHERE id = ?
		`, string(d.Status), d.Decision, d.DecidedBy, formatTime(now), d.ID); err != nil {
			return err
		}
		inboxTaskID := d.TaskID
		if d.TaskID != "" {
			if taskRow, tErr := getTaskTx(ctx, tx, d.TaskID); tErr != nil || IsTerminalTaskStatus(taskRow.Status) {
				inboxTaskID = ""
			} else {
				if taskRow.Status == TaskWaitingHuman {
					if _, err := tx.ExecContext(ctx, `
						UPDATE tasks SET status = ?, blocked_reason = CASE WHEN blocked_reason = 'waiting_leader_decision' THEN '' ELSE blocked_reason END, updated_at = ?
						WHERE id = ? AND status = ?
					`, string(TaskPending), formatTime(now), d.TaskID, string(TaskWaitingHuman)); err != nil {
						return err
					}
				}
				if strings.TrimSpace(taskRow.OwnerRoleID) != strings.TrimSpace(d.RequestedByRoleID) {
					inboxTaskID = ""
				}
			}
		}
		if strings.TrimSpace(d.ParentDecisionID) != "" {
			if parent, pErr := queryOneTx(ctx, tx, scanDecisionRow, `
				SELECT `+decisionSelectColumns+` FROM human_decisions WHERE id = ?
			`, strings.TrimSpace(d.ParentDecisionID)); pErr == nil && parent.Status == DecisionPendingLeader {
				if _, err := tx.ExecContext(ctx, `
					UPDATE human_decisions SET status = ?, decision = ?, decided_by = ?, decided_at = ? WHERE id = ?
				`, string(DecisionDecided), d.Decision, d.DecidedBy, formatTime(now), parent.ID); err != nil {
					return err
				}
				if parent.TaskID != "" && parent.TaskID != d.TaskID {
					if _, err := tx.ExecContext(ctx, `
						UPDATE tasks SET status = ?, blocked_reason = CASE WHEN blocked_reason = 'waiting_leader_decision' THEN '' ELSE blocked_reason END, updated_at = ?
						WHERE id = ? AND status = ?
					`, string(TaskPending), formatTime(now), parent.TaskID, string(TaskWaitingHuman)); err != nil {
						return err
					}
				}
			}
		}
		if _, _, err := insertInboxTx(ctx, tx, InboxMessage{
			DedupKey:     "decision_resolved:" + d.ID,
			ProjectID:    d.ProjectID,
			TaskID:       inboxTaskID,
			TargetRoleID: d.RequestedByRoleID,
			FromActor:    d.DecidedBy,
			Content:      fmt.Sprintf("[人类决策已确认] 问题：%s\n决定：%s", d.Question, d.Decision),
		}, now); err != nil {
			return err
		}
		if proj, pErr := getProjectTx(ctx, tx, d.ProjectID); pErr == nil {
			leaderID := strings.TrimSpace(proj.LeaderRoleID)
			if leaderID != "" && leaderID != strings.TrimSpace(d.RequestedByRoleID) {
				if _, _, err := insertInboxTx(ctx, tx, InboxMessage{
					DedupKey:     "decision_resolved:leader:" + d.ID,
					ProjectID:    d.ProjectID,
					TaskID:       "",
					TargetRoleID: leaderID,
					FromActor:    d.DecidedBy,
					Content:      fmt.Sprintf("[人类决策同步] 问题：%s\n决定：%s", d.Question, d.Decision),
				}, now); err != nil {
					return err
				}
			}
		}
		if _, _, err := appendMessageTx(ctx, tx, TeamMessage{
			ProjectID:  d.ProjectID,
			Target:     "#group",
			TaskID:     d.TaskID,
			SenderType: "system",
			SenderID:   "system:decision",
			SenderName: "系统",
			Kind:       "system",
			Body:       fmt.Sprintf("[人类决策已拍板] 问题：%s → 决定：%s", d.Question, d.Decision),
		}, now); err != nil {
			return err
		}
		out = d
		return nil
	})
	return out, err
}

func (s *Store) SupersedePendingProjectDecisions(ctx context.Context, projectID, excludeDecisionID, reason, decidedBy string) ([]HumanDecision, error) {
	projectID = strings.TrimSpace(projectID)
	excludeDecisionID = strings.TrimSpace(excludeDecisionID)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "已被新的决策卡取代"
	}
	decidedBy = strings.TrimSpace(decidedBy)
	if decidedBy == "" {
		decidedBy = "system:superseded"
	}
	if projectID == "" {
		return nil, ErrInvalidArgument
	}
	now := s.nowUTC()
	var superseded []HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := queryListTx(ctx, tx, scanDecisionRow, `
			SELECT `+decisionSelectColumns+`
			FROM human_decisions
			WHERE project_id = ? AND status = ? AND task_id = '' AND decision_kind != 'artifact_review' AND id != ?
			ORDER BY rowid ASC
		`, projectID, string(DecisionPending), excludeDecisionID)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE human_decisions
			SET status = ?, decision = ?, decided_by = ?, decided_at = ?
			WHERE project_id = ? AND status = ? AND task_id = '' AND decision_kind != 'artifact_review' AND id != ?
		`, string(DecisionDecided), reason, decidedBy, formatTime(now), projectID, string(DecisionPending), excludeDecisionID); err != nil {
			return err
		}
		for i := range rows {
			rows[i].Status = DecisionDecided
			rows[i].Decision = reason
			rows[i].DecidedBy = decidedBy
			rows[i].DecidedAt = now
		}
		superseded = rows
		return nil
	})
	return superseded, err
}

func (s *Store) RecoverOnStartup(ctx context.Context, now time.Time) (RecoveryReport, error) {
	if now.IsZero() {
		now = s.nowUTC()
	} else {
		now = now.UTC()
	}
	nowStr := formatTime(now)
	var rep RecoveryReport
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// Older gateways inherited the workroom owner's task when @-mentioning
		// a different role. Repair only verified Feishu replies before terminal
		// task cleanup, retaining the original envelope, status and dedup key.
		if _, err := tx.ExecContext(ctx, `
			UPDATE inbox_messages AS im SET task_id = ''
			WHERE im.status IN (?, ?) AND im.task_id != '' AND im.dedup_key LIKE 'feishu:%'
			AND im.source_msg_id != '' AND EXISTS (
				SELECT 1 FROM tasks t JOIN messages m ON m.task_id = t.id AND m.project_id = t.project_id
				WHERE t.id = im.task_id AND t.project_id = im.project_id AND t.owner_role_id != im.target_role_id
				AND m.sender_type = 'human' AND m.feishu_msg_id = im.source_msg_id
			)
		`, string(InboxPending), string(InboxClaimed)); err != nil {
			return err
		}

		if res, err := tx.ExecContext(ctx, `
			UPDATE tasks SET status = ?, updated_at = ?
			WHERE status = ? AND (
				EXISTS (
					SELECT 1 FROM agent_runs r
					WHERE r.task_id = tasks.id AND r.status IN ('starting', 'running', 'stopping')
				)
				OR EXISTS (
					SELECT 1 FROM inbox_messages im
					WHERE im.task_id = tasks.id AND im.status IN (?, ?)
				)
			)
		`, string(TaskPending), nowStr, string(TaskRunning), string(InboxClaimed), string(InboxPending)); err != nil {
			return err
		} else if n, err := res.RowsAffected(); err == nil {
			rep.RequeuedTasks = int(n)
		}

		if res, err := tx.ExecContext(ctx, `
			UPDATE agent_runs SET status = ?, exit_reason = 'daemon_restarted', ended_at = ?
			WHERE status IN ('starting', 'running', 'stopping')
		`, string(RunFailed), nowStr); err != nil {
			return err
		} else if n, err := res.RowsAffected(); err == nil {
			rep.FailedRuns = int(n)
		}

		if res, err := tx.ExecContext(ctx, `
			UPDATE inbox_messages SET status = ?
			WHERE status IN (?, ?) AND task_id != '' AND (
				NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = inbox_messages.task_id)
				OR EXISTS (SELECT 1 FROM tasks t WHERE t.id = inbox_messages.task_id AND t.status IN ('done', 'canceled', 'failed'))
			)
		`, string(InboxCanceled), string(InboxClaimed), string(InboxPending)); err != nil {
			return err
		} else if n, err := res.RowsAffected(); err == nil {
			rep.CanceledInbox = int(n)
		}

		if res, err := tx.ExecContext(ctx, `
			UPDATE inbox_messages SET status = ?, claimed_at = '' WHERE status = ?
		`, string(InboxPending), string(InboxClaimed)); err != nil {
			return err
		} else if n, err := res.RowsAffected(); err == nil {
			rep.RequeuedInbox = int(n)
		}

		if res, err := tx.ExecContext(ctx, `
			UPDATE outbox SET status = ?, last_error = 'interrupted_while_sending: delivery outcome uncertain; verify before resending', updated_at = ?
			WHERE status = ?
		`, string(OutboxFailed), nowStr, string(OutboxSending)); err != nil {
			return err
		} else if n, err := res.RowsAffected(); err == nil {
			rep.FailedSendingOutbox = int(n)
		}
		return nil
	})
	return rep, err
}
