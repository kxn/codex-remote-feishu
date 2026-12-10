package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func workroomTargetForTaskNumber(taskNumber int) string {
	if taskNumber > 0 {
		return fmt.Sprintf("#group:#%d", taskNumber)
	}
	return "#group"
}

func formatEscalationInboxBody(dec HumanDecision, taskNumber int, taskTitle, requesterLabel string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[成员上报待裁定 %s]\n", dec.ID)
	if taskNumber > 0 {
		fmt.Fprintf(&b, "- 关联任务: #%d %s\n", taskNumber, strings.TrimSpace(taskTitle))
	} else if dec.TaskID != "" {
		fmt.Fprintf(&b, "- 关联任务: %s\n", dec.TaskID)
	}
	fmt.Fprintf(&b, "- 上报成员: %s (`%s`)\n", firstNonEmptyTrimmed(requesterLabel, dec.RequestedByRoleID), dec.RequestedByRoleID)
	fmt.Fprintf(&b, "- 类型: %s\n", firstNonEmptyTrimmed(dec.DecisionKind, "decision"))
	fmt.Fprintf(&b, "- 问题: %s\n", dec.Question)
	if strings.TrimSpace(dec.Context) != "" {
		fmt.Fprintf(&b, "- 背景: %s\n", strings.TrimSpace(dec.Context))
	}
	var opts []string
	if strings.TrimSpace(dec.OptionsJSON) != "" {
		_ = json.Unmarshal([]byte(dec.OptionsJSON), &opts)
	}
	if len(opts) > 0 {
		fmt.Fprintf(&b, "- 建议选项: %s\n", strings.Join(opts, " | "))
	}
	b.WriteString("\n请选择一条出口处理：\n")
	fmt.Fprintf(&b, "1) 若属内部技术/流程问题或需要打回修正：`teamctl decision resolve --id %s --decision \"<你的明确裁定>\"`\n", dec.ID)
	fmt.Fprintf(&b, "2) 若确实需要人类拍板：`teamctl decision ask --from %s --question \"<人话问题>\" --context \"<背景与代价>\" --option \"方案A\" --option \"方案B\"`", dec.ID)
	return b.String()
}

// CreateLeaderEscalation records a hop-1 escalation from a non-leader worker to the project's Leader,
// suspends the bound task (if any), and notifies the Leader instead of posting a direct Feishu human card.
func (s *Store) CreateLeaderEscalation(ctx context.Context, dec HumanDecision, leaderRoleID, requesterName string) (HumanDecision, *InboxMessage, bool, error) {
	dec.ProjectID = strings.TrimSpace(dec.ProjectID)
	dec.TaskID = strings.TrimSpace(dec.TaskID)
	dec.RequestedByRoleID = strings.TrimSpace(dec.RequestedByRoleID)
	dec.Question = strings.TrimSpace(dec.Question)
	leaderRoleID = strings.TrimSpace(leaderRoleID)
	if dec.ProjectID == "" || dec.RequestedByRoleID == "" || dec.Question == "" || leaderRoleID == "" {
		return HumanDecision{}, nil, false, ErrInvalidArgument
	}
	if leaderRoleID == dec.RequestedByRoleID {
		return HumanDecision{}, nil, false, ErrInvalidArgument
	}
	if dec.ID == "" {
		dec.ID = NewID("dec")
	}
	dec.DecisionKind = firstNonEmptyTrimmed(dec.DecisionKind, "decision")
	if strings.TrimSpace(dec.OptionsJSON) == "" {
		dec.OptionsJSON = "[]"
	}
	dec.Context = strings.TrimSpace(dec.Context)
	dec.Status = DecisionPendingLeader
	dec.EscalationHop = 1
	dec.HandlerRoleID = leaderRoleID

	now := s.nowUTC()
	var out HumanDecision
	var inboxPtr *InboxMessage
	var deduped bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if dec.TaskID != "" {
			existing, findErr := queryOneTx(ctx, tx, scanDecisionRow, `
				SELECT `+decisionSelectColumns+`
				FROM human_decisions
				WHERE project_id = ? AND task_id = ? AND requested_by_role_id = ? AND status = ?
				ORDER BY rowid DESC LIMIT 1
			`, dec.ProjectID, dec.TaskID, dec.RequestedByRoleID, string(DecisionPendingLeader))
			if findErr == nil {
				out = existing
				deduped = true
				return nil
			}
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO human_decisions (
				id, project_id, task_id, requested_by_role_id, decision_kind, context, question, options_json,
				card_msg_id, target_user_open_id, status, parent_decision_id, escalation_hop, handler_role_id,
				decision, decided_by, decided_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', '', ?, '', ?, ?, '', '', '')
		`, dec.ID, dec.ProjectID, dec.TaskID, dec.RequestedByRoleID, dec.DecisionKind, dec.Context, dec.Question,
			dec.OptionsJSON, string(dec.Status), dec.EscalationHop, dec.HandlerRoleID); err != nil {
			return err
		}

		var taskNumber int
		var taskTitle string
		if dec.TaskID != "" {
			if taskRow, tErr := getTaskTx(ctx, tx, dec.TaskID); tErr == nil {
				taskNumber = taskRow.TaskNumber
				taskTitle = taskRow.Title
				if !IsTerminalTaskStatus(taskRow.Status) && taskRow.Status != TaskFailed {
					if _, err := tx.ExecContext(ctx, `
						UPDATE tasks SET status = ?, blocked_reason = 'waiting_leader_decision', updated_at = ?
						WHERE id = ? AND status NOT IN ('done', 'canceled', 'failed')
					`, string(TaskWaitingHuman), formatTime(now), dec.TaskID); err != nil {
						return err
					}
				}
			}
		}

		msg, inserted, err := insertInboxTx(ctx, tx, InboxMessage{
			DedupKey:     "escalation_ask:" + dec.ID,
			ProjectID:    dec.ProjectID,
			TaskID:       "",
			TargetRoleID: leaderRoleID,
			FromActor:    "role:" + dec.RequestedByRoleID,
			Content:      formatEscalationInboxBody(dec, taskNumber, taskTitle, requesterName),
		}, now)
		if err != nil {
			return err
		}
		if inserted {
			inboxPtr = &msg
		}

		target := workroomTargetForTaskNumber(taskNumber)
		requesterLabel := firstNonEmptyTrimmed(requesterName, dec.RequestedByRoleID)
		if _, _, err := appendMessageTx(ctx, tx, TeamMessage{
			ProjectID:  dec.ProjectID,
			Target:     target,
			TaskID:     dec.TaskID,
			SenderType: "system",
			SenderID:   "system:escalation",
			SenderName: "系统",
			Kind:       "system",
			Body:       fmt.Sprintf("`%s` 发起上报 `%s` 给负责人裁定：%s", requesterLabel, dec.ID, dec.Question),
		}, now); err != nil {
			return err
		}

		out = dec
		return nil
	})
	return out, inboxPtr, deduped, err
}

// ResolveLeaderEscalation resolves a pending_leader escalation internally without involving humans,
// unlocks the suspended task back to pending, and wakes the requesting worker.
func (s *Store) ResolveLeaderEscalation(ctx context.Context, decisionID, decisionText, decidedByRoleID, decidedByName string) (HumanDecision, *InboxMessage, error) {
	decisionID = strings.TrimSpace(decisionID)
	decisionText = strings.TrimSpace(decisionText)
	decidedByRoleID = strings.TrimSpace(decidedByRoleID)
	if decisionID == "" || decisionText == "" || decidedByRoleID == "" {
		return HumanDecision{}, nil, ErrInvalidArgument
	}
	now := s.nowUTC()
	var out HumanDecision
	var inboxPtr *InboxMessage
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		d, err := queryOneTx(ctx, tx, scanDecisionRow, `
			SELECT `+decisionSelectColumns+`
			FROM human_decisions WHERE id = ?
		`, decisionID)
		if err != nil {
			return err
		}
		if d.Status != DecisionPendingLeader {
			return fmt.Errorf("%w: escalation status is %s, want %s", ErrConflict, d.Status, DecisionPendingLeader)
		}
		proj, pErr := getProjectTx(ctx, tx, d.ProjectID)
		if pErr != nil {
			return pErr
		}
		expectedHandler := firstNonEmptyTrimmed(d.HandlerRoleID, proj.LeaderRoleID)
		if expectedHandler != "" && expectedHandler != decidedByRoleID && strings.TrimSpace(proj.LeaderRoleID) != decidedByRoleID {
			return ErrForbidden
		}

		d.Status = DecisionDecided
		d.Decision = decisionText
		d.DecidedBy = "role:" + decidedByRoleID
		d.DecidedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE human_decisions SET status = ?, decision = ?, decided_by = ?, decided_at = ? WHERE id = ?
		`, string(d.Status), d.Decision, d.DecidedBy, formatTime(now), d.ID); err != nil {
			return err
		}

		inboxTaskID := d.TaskID
		var taskNumber int
		if d.TaskID != "" {
			if taskRow, tErr := getTaskTx(ctx, tx, d.TaskID); tErr != nil || IsTerminalTaskStatus(taskRow.Status) {
				inboxTaskID = ""
			} else {
				taskNumber = taskRow.TaskNumber
				if taskRow.Status == TaskWaitingHuman {
					if _, err := tx.ExecContext(ctx, `
						UPDATE tasks
						SET status = ?, blocked_reason = CASE WHEN blocked_reason = 'waiting_leader_decision' THEN '' ELSE blocked_reason END, updated_at = ?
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

		msg, inserted, err := insertInboxTx(ctx, tx, InboxMessage{
			DedupKey:     "escalation_resolved:" + d.ID,
			ProjectID:    d.ProjectID,
			TaskID:       inboxTaskID,
			TargetRoleID: d.RequestedByRoleID,
			FromActor:    d.DecidedBy,
			Content:      fmt.Sprintf("[负责人裁定已确认 %s] 问题：%s\n裁定：%s", d.ID, d.Question, d.Decision),
		}, now)
		if err != nil {
			return err
		}
		if inserted {
			inboxPtr = &msg
		}

		leaderLabel := firstNonEmptyTrimmed(decidedByName, decidedByRoleID)
		if _, _, err := appendMessageTx(ctx, tx, TeamMessage{
			ProjectID:  d.ProjectID,
			Target:     workroomTargetForTaskNumber(taskNumber),
			TaskID:     d.TaskID,
			SenderType: "system",
			SenderID:   "system:escalation",
			SenderName: "系统",
			Kind:       "system",
			Body:       fmt.Sprintf("负责人 `%s` 已裁定上报 `%s`：%s", leaderLabel, d.ID, d.Decision),
		}, now); err != nil {
			return err
		}

		out = d
		return nil
	})
	return out, inboxPtr, err
}

func (c *Coordinator) checkStaleLeaderEscalations(ctx context.Context, now time.Time) {
	if c == nil || c.store == nil {
		return
	}
	projects, err := c.store.ListProjects(ctx)
	if err != nil {
		return
	}
	for _, proj := range projects {
		if proj.Status != ProjectActive {
			continue
		}
		pending, err := c.store.ListPendingLeaderDecisions(ctx, proj.ID)
		if err != nil || len(pending) == 0 {
			continue
		}
		activeRuns, _ := c.store.ListActiveRuns(ctx, proj.ID)
		for _, dec := range pending {
			leaderID := firstNonEmptyTrimmed(dec.HandlerRoleID, proj.LeaderRoleID)
			if leaderID == "" {
				continue
			}
			leaderBusy := false
			for _, run := range activeRuns {
				if run.RoleID == leaderID {
					leaderBusy = true
					break
				}
			}
			if leaderBusy || c.store.CountPendingInboxForRole(ctx, proj.ID, leaderID) > 0 {
				continue
			}
			if c.crashBreaker != nil {
				if blocked, reason := c.crashBreaker.IsBlockedAt(proj.ID, leaderID, now); blocked {
					if c.shouldPostEscalationBlockNotice(dec.ID, now) {
						c.postGuardFeishuNotice(ctx, proj.ID, leaderID,
							fmt.Sprintf("⚠️ 有待裁定的成员上报 `%s`（%s），但负责人当前处于熔断/停机状态（%s），请人类介入或发送 `/resume` 恢复负责人。", dec.ID, dec.Question, reason),
							true)
					}
					continue
				}
			}
			_, inserted, enqErr := c.store.EnqueueInbox(ctx, InboxMessage{
				DedupKey:     "escalation-nudge:" + dec.ID,
				ProjectID:    proj.ID,
				TaskID:       "",
				TargetRoleID: leaderID,
				FromActor:    "system:escalation-guard",
				Content:      fmt.Sprintf("[待裁定提醒] 上报 `%s`（%s）仍在等待你处理，请尽快执行 `teamctl decision resolve` 或 `teamctl decision ask --from %s`。", dec.ID, dec.Question, dec.ID),
			})
			if enqErr == nil && inserted {
				c.Wake()
			}
		}
	}
}

func (c *Coordinator) shouldPostEscalationBlockNotice(decisionID string, now time.Time) bool {
	if c == nil || decisionID == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.escalationBlockNotices == nil {
		c.escalationBlockNotices = map[string]time.Time{}
	}
	if last, ok := c.escalationBlockNotices[decisionID]; ok && now.Sub(last) < 5*time.Minute {
		return false
	}
	c.escalationBlockNotices[decisionID] = now
	return true
}
