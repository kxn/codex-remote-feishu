package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

func (s *Store) EnqueueOutbox(ctx context.Context, item OutboxItem) (OutboxItem, error) {
	var created OutboxItem
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		created, err = insertOutboxTx(ctx, tx, item, s.nowUTC())
		return err
	})
	return created, err
}

func insertOutboxTx(ctx context.Context, tx *sql.Tx, item OutboxItem, now time.Time) (OutboxItem, error) {
	item.GatewayID = strings.TrimSpace(item.GatewayID)
	item.ChatID = strings.TrimSpace(item.ChatID)
	item.ReplyToMsgID = strings.TrimSpace(item.ReplyToMsgID)
	item.ThreadID = strings.TrimSpace(item.ThreadID)
	if item.GatewayID == "" || item.ChatID == "" || item.MsgKind == "" || strings.TrimSpace(item.PayloadJSON) == "" {
		return OutboxItem{}, ErrInvalidArgument
	}
	if item.ID == "" {
		item.ID = NewID("outbox")
	}
	if item.Status == "" {
		item.Status = OutboxPending
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	item.UpdatedAt = now
	if item.NextRetryAt.IsZero() {
		item.NextRetryAt = now
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO outbox (
			id, gateway_id, chat_id, reply_to_msg_id, thread_id, msg_kind,
			payload_json, external_msg_id, status, attempts, next_retry_at,
			last_error, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, item.ID, item.GatewayID, item.ChatID, item.ReplyToMsgID, item.ThreadID, string(item.MsgKind),
		item.PayloadJSON, item.ExternalMsgID, string(item.Status), item.Attempts, formatTime(item.NextRetryAt),
		item.LastError, formatTime(item.CreatedAt), formatTime(item.UpdatedAt))
	return item, err
}

func (s *Store) ClaimDueOutbox(ctx context.Context, now time.Time, limit int) ([]OutboxItem, error) {
	if limit <= 0 {
		limit = 16
	}
	if now.IsZero() {
		now = s.nowUTC()
	} else {
		now = now.UTC()
	}
	nowStr := formatTime(now)
	var items []OutboxItem
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, gateway_id, chat_id, reply_to_msg_id, thread_id, msg_kind,
			       payload_json, external_msg_id, status, attempts, next_retry_at,
			       last_error, created_at, updated_at
			FROM outbox
			WHERE status = ? AND next_retry_at <= ?
			ORDER BY next_retry_at ASC, created_at ASC, rowid ASC
			LIMIT ?
		`, string(OutboxPending), nowStr, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanOutboxItem(rows)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range items {
			items[i].Status = OutboxSending
			items[i].Attempts++
			items[i].UpdatedAt = now
			if _, err := tx.ExecContext(ctx, `
				UPDATE outbox
				SET status = ?, attempts = ?, updated_at = ?
				WHERE id = ?
			`, string(OutboxSending), items[i].Attempts, nowStr, items[i].ID); err != nil {
				return err
			}
		}
		return nil
	})
	return items, err
}

func (s *Store) MarkOutboxSent(ctx context.Context, id, externalMsgID string, now time.Time) error {
	if now.IsZero() {
		now = s.nowUTC()
	} else {
		now = now.UTC()
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE outbox
			SET status = ?, external_msg_id = ?, last_error = '', updated_at = ?
			WHERE id = ?
		`, string(OutboxSent), strings.TrimSpace(externalMsgID), formatTime(now), strings.TrimSpace(id))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *Store) ScheduleOutboxRetryOrFail(ctx context.Context, id, errMsg string, retryable bool, now time.Time, maxAttempts int, baseBackoff time.Duration) (OutboxItem, error) {
	if now.IsZero() {
		now = s.nowUTC()
	} else {
		now = now.UTC()
	}
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if baseBackoff <= 0 {
		baseBackoff = time.Second
	}
	var updated OutboxItem
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		item, err := getOutboxTx(ctx, tx, id)
		if err != nil {
			return err
		}
		item.LastError = strings.TrimSpace(errMsg)
		item.UpdatedAt = now
		if !retryable || item.Attempts >= maxAttempts {
			item.Status = OutboxFailed
		} else {
			shift := item.Attempts - 1
			if shift < 0 {
				shift = 0
			}
			if shift > 10 {
				shift = 10
			}
			delay := baseBackoff * time.Duration(1<<shift)
			item.Status = OutboxPending
			item.NextRetryAt = now.Add(delay)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE outbox
			SET status = ?, next_retry_at = ?, last_error = ?, updated_at = ?
			WHERE id = ?
		`, string(item.Status), formatTime(item.NextRetryAt), item.LastError, formatTime(item.UpdatedAt), item.ID); err != nil {
			return err
		}
		updated = item
		return nil
	})
	return updated, err
}

func (s *Store) GetOutboxItem(ctx context.Context, id string) (OutboxItem, error) {
	return queryOne(ctx, s, scanOutboxItem, `
		SELECT id, gateway_id, chat_id, reply_to_msg_id, thread_id, msg_kind,
		       payload_json, external_msg_id, status, attempts, next_retry_at,
		       last_error, created_at, updated_at
		FROM outbox WHERE id = ?
	`, strings.TrimSpace(id))
}

// GetOutboxGatewayByExternalMsgID looks up the bot gateway that originally
// created externalMsgID so subsequent card PATCH calls use the same sender bot.
func (s *Store) GetOutboxGatewayByExternalMsgID(ctx context.Context, externalMsgID string) (string, error) {
	externalMsgID = strings.TrimSpace(externalMsgID)
	if externalMsgID == "" {
		return "", ErrNotFound
	}
	var gatewayID string
	err := s.db.QueryRowContext(ctx, `
		SELECT gateway_id FROM outbox
		WHERE external_msg_id = ? AND gateway_id != ''
		ORDER BY rowid DESC LIMIT 1
	`, externalMsgID).Scan(&gatewayID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return strings.TrimSpace(gatewayID), err
}

func getOutboxTx(ctx context.Context, tx *sql.Tx, id string) (OutboxItem, error) {
	return queryOneTx(ctx, tx, scanOutboxItem, `
		SELECT id, gateway_id, chat_id, reply_to_msg_id, thread_id, msg_kind,
		       payload_json, external_msg_id, status, attempts, next_retry_at,
		       last_error, created_at, updated_at
		FROM outbox WHERE id = ?
	`, strings.TrimSpace(id))
}

func scanOutboxItem(s rowScanner) (OutboxItem, error) {
	var item OutboxItem
	var msgKind, status, nextRetry, createdAt, updatedAt string
	err := s.Scan(
		&item.ID, &item.GatewayID, &item.ChatID, &item.ReplyToMsgID, &item.ThreadID, &msgKind,
		&item.PayloadJSON, &item.ExternalMsgID, &status, &item.Attempts, &nextRetry,
		&item.LastError, &createdAt, &updatedAt,
	)
	if err != nil {
		return OutboxItem{}, err
	}
	item.MsgKind = OutboxMsgKind(msgKind)
	item.Status = OutboxStatus(status)
	item.NextRetryAt = parseTime(nextRetry)
	item.CreatedAt = parseTime(createdAt)
	item.UpdatedAt = parseTime(updatedAt)
	return item, nil
}

// UpsertOrDedupePendingWorkroomAnchor updates an existing pending initial anchor
// card for the same task or reports handled if one is already sending, preventing
// duplicate task anchor cards in the Feishu group when workroom_card_msg_id is still empty.
func (s *Store) UpsertOrDedupePendingWorkroomAnchor(ctx context.Context, gatewayID, chatID, threadID, workroomTaskID, payloadJSON string) (bool, error) {
	gatewayID = strings.TrimSpace(gatewayID)
	chatID = strings.TrimSpace(chatID)
	threadID = strings.TrimSpace(threadID)
	workroomTaskID = strings.TrimSpace(workroomTaskID)
	payloadJSON = strings.TrimSpace(payloadJSON)
	if chatID == "" || workroomTaskID == "" || payloadJSON == "" {
		return false, nil
	}
	now := s.nowUTC()
	var handled bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, status, payload_json
			FROM outbox
			WHERE chat_id = ? AND msg_kind = ? AND status IN (?, ?)
			ORDER BY created_at DESC
		`, chatID, string(OutboxKindCard), string(OutboxPending), string(OutboxSending))
		if err != nil {
			return err
		}
		var pendingID string
		var sendingMatched bool
		for rows.Next() {
			var id, status, raw string
			if scanErr := rows.Scan(&id, &status, &raw); scanErr != nil {
				rows.Close()
				return scanErr
			}
			var decoded struct {
				WorkroomTaskID string `json:"workroomTaskId"`
			}
			if json.Unmarshal([]byte(raw), &decoded) == nil && strings.TrimSpace(decoded.WorkroomTaskID) == workroomTaskID {
				if status == string(OutboxSending) {
					sendingMatched = true
					break
				}
				if pendingID == "" && status == string(OutboxPending) {
					pendingID = id
				}
			}
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			rows.Close()
			return rowsErr
		}
		rows.Close()

		if sendingMatched {
			handled = true
			return nil
		}
		if pendingID != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE outbox
				SET gateway_id = ?, thread_id = ?, payload_json = ?, updated_at = ?
				WHERE id = ?
			`, gatewayID, threadID, payloadJSON, formatTime(now), pendingID); err != nil {
				return err
			}
			handled = true
		}
		return nil
	})
	return handled, err
}
