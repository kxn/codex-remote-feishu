package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

func cancelPendingTaskDecisionsTx(ctx context.Context, tx *sql.Tx, taskID, reason, decidedBy string, now time.Time) ([]HumanDecision, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" || tx == nil {
		return nil, nil
	}
	reason = firstNonEmptyTrimmed(reason, "任务状态已变更，原确认请求已取消")
	decidedBy = firstNonEmptyTrimmed(decidedBy, "system:canceled")
	rows, err := queryListTx(ctx, tx, scanDecisionRow, `
		SELECT `+decisionSelectColumns+`
		FROM human_decisions
		WHERE task_id = ? AND status IN (?, ?) AND decision_kind != 'artifact_review'
		ORDER BY rowid ASC
	`, taskID, string(DecisionPending), string(DecisionPendingLeader))
	if err != nil || len(rows) == 0 {
		return rows, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE human_decisions
		SET status = ?, decision = ?, decided_by = ?, decided_at = ?
		WHERE task_id = ? AND status IN (?, ?) AND decision_kind != 'artifact_review'
	`, string(DecisionCanceled), reason, decidedBy, formatTime(now), taskID, string(DecisionPending), string(DecisionPendingLeader)); err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].Status = DecisionCanceled
		rows[i].Decision = reason
		rows[i].DecidedBy = decidedBy
		rows[i].DecidedAt = now
	}
	return rows, nil
}

// CancelPendingTaskDecisions cancels any open blocking decisions bound to taskID
// so stale cards cannot hijack later bottom-of-group replies after task state moves on.
func (s *Store) CancelPendingTaskDecisions(ctx context.Context, taskID, reason, decidedBy string) ([]HumanDecision, error) {
	taskID = strings.TrimSpace(taskID)
	if s == nil || taskID == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.nowUTC()
	var canceled []HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var txErr error
		canceled, txErr = cancelPendingTaskDecisionsTx(ctx, tx, taskID, reason, decidedBy, now)
		return txErr
	})
	return canceled, err
}

// SupersedePendingTaskDecisions marks older pending blocking decisions of the
// same kind on the same task as superseded when a replacement decision card is posted.
func (s *Store) SupersedePendingTaskDecisions(ctx context.Context, projectID, taskID, decisionKind, excludeDecisionID, reason, decidedBy string) ([]HumanDecision, error) {
	projectID = strings.TrimSpace(projectID)
	taskID = strings.TrimSpace(taskID)
	decisionKind = firstNonEmptyTrimmed(decisionKind, "decision")
	excludeDecisionID = strings.TrimSpace(excludeDecisionID)
	reason = firstNonEmptyTrimmed(reason, "已被新的决策卡取代")
	decidedBy = firstNonEmptyTrimmed(decidedBy, "system:superseded")
	if s == nil || projectID == "" || taskID == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.nowUTC()
	var superseded []HumanDecision
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := queryListTx(ctx, tx, scanDecisionRow, `
			SELECT `+decisionSelectColumns+`
			FROM human_decisions
			WHERE project_id = ? AND task_id = ? AND status = ? AND decision_kind = ? AND id != ?
			ORDER BY rowid ASC
		`, projectID, taskID, string(DecisionPending), decisionKind, excludeDecisionID)
		if err != nil || len(rows) == 0 {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE human_decisions
			SET status = ?, decision = ?, decided_by = ?, decided_at = ?
			WHERE project_id = ? AND task_id = ? AND status = ? AND decision_kind = ? AND id != ?
		`, string(DecisionDecided), reason, decidedBy, formatTime(now), projectID, taskID, string(DecisionPending), decisionKind, excludeDecisionID); err != nil {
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

func enqueueCanceledDecisionCardPatches(ctx context.Context, store *Store, outbox *OutboxWorker, projectChatID, fallbackGatewayID string, canceled []HumanDecision) {
	if store == nil || strings.TrimSpace(projectChatID) == "" || len(canceled) == 0 {
		return
	}
	for _, oldDec := range canceled {
		if strings.TrimSpace(oldDec.CardMsgID) == "" {
			continue
		}
		enqueueResolvedDecisionCardPatch(ctx, store, outbox, projectChatID, fallbackGatewayID, oldDec)
	}
}

func (c *Coordinator) cancelAndPatchTaskDecisions(ctx context.Context, project Project, fallbackGatewayID, taskID, reason, decidedBy string) {
	if c == nil || c.store == nil || strings.TrimSpace(taskID) == "" {
		return
	}
	canceled, err := c.store.CancelPendingTaskDecisions(ctx, taskID, reason, decidedBy)
	if err != nil || len(canceled) == 0 {
		return
	}
	enqueueCanceledDecisionCardPatches(ctx, c.store, c.outbox, project.ChatID, fallbackGatewayID, canceled)
}

func looksLikeClarificationQuestion(replyText, optionsJSON string) bool {
	trimmed := strings.TrimSpace(replyText)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)

	var options []string
	if strings.TrimSpace(optionsJSON) != "" {
		_ = json.Unmarshal([]byte(optionsJSON), &options)
	}
	for _, opt := range options {
		optLower := strings.ToLower(strings.TrimSpace(opt))
		if optLower == "" {
			continue
		}
		if lower == optLower || strings.HasPrefix(lower, optLower+" ") || strings.HasPrefix(lower, optLower+"，") {
			return false
		}
	}

	decisionCues := []string{
		"同意", "批准", "推进", "确认执行", "就按", "就选", "选方案", "选a", "选b", "选c",
		"第1", "第2", "第3", "第一", "第二", "第三", "取消", "算了", "暂缓", "打回", "不行", "否定",
		"验收通过", "通过吧", "approve", "approved", "reject", "cancel", "proceed",
	}
	for _, cue := range decisionCues {
		if strings.Contains(lower, cue) {
			return false
		}
	}

	if strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "？") {
		return true
	}
	interrogativeCues := []string{
		"什么意思", "啥意思", "为什么", "为啥", "怎么回事", "谁做的", "哪个更快", "哪个更好", "有什么区别", "能解释",
	}
	for _, cue := range interrogativeCues {
		if strings.Contains(lower, cue) {
			return true
		}
	}
	return false
}
