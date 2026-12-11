package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type SessionRecyclePolicy struct {
	MaxTurns      int
	MaxAge        time.Duration
	MaxContextPct int
	ColdCacheGap  time.Duration
	ColdMinTokens int
}

// DefaultSessionRecyclePolicy aligns with Raft RFC 070: only recycle at wake
// when prompt cache has expired (idle >= 60m) AND retained context is large
// (>= 128k). Hot sessions stay alive and rely on mid-turn compaction.
func DefaultSessionRecyclePolicy() SessionRecyclePolicy {
	return SessionRecyclePolicy{
		ColdCacheGap:  60 * time.Minute,
		ColdMinTokens: 128_000,
	}
}

// WarmTaskCarrierController is optionally implemented alongside WarmCarrierController
// to evict a single task-isolated warm slot without touching sibling tasks.
type WarmTaskCarrierController interface {
	ReleaseWarmTask(projectID, roleID, taskID string)
}

// WarmCarrierController is optionally implemented by CarrierRuntime to tear down
// idle kept-alive carrier processes on session recycle, project pause, or shutdown.
type WarmCarrierController interface {
	ReleaseWarmRole(projectID, roleID string)
	ReleaseAllWarm()
}

// ErrCarrierCompacting indicates the active carrier slot is currently
// performing context compaction and should defer live turn/steer injection.
var ErrCarrierCompacting = errors.New("carrier is compacting")

// BusySteerController is optionally implemented by CarrierRuntime to inject
// follow-up user messages mid-turn for backends that support CommandTurnSteer.
type BusySteerController interface {
	SteerActiveTurn(ctx context.Context, projectID, roleID, prompt string) (bool, error)
}

// TaskAwareSteerController extends BusySteerController with task-level slot
// disambiguation and compaction checks for agent-to-agent mid-turn steering.
type TaskAwareSteerController interface {
	SteerActiveTurnForTask(ctx context.Context, projectID, roleID, taskID, prompt string) (bool, error)
}

func (s *Store) RecordMemberSessionTurn(ctx context.Context, projectID, roleID, sessionID string, at time.Time) error {
	return s.RecordMemberSessionTurnOnNode(ctx, projectID, roleID, sessionID, "", at)
}

func (s *Store) RecordMemberSessionTurnOnNode(ctx context.Context, projectID, roleID, sessionID, nodeID string, at time.Time) error {
	if s == nil {
		return nil
	}
	if at.IsZero() {
		at = s.nowUTC()
	}
	normNode := ""
	if strings.TrimSpace(nodeID) != "" {
		normNode = NormalizeNodeID(nodeID)
	}
	nowStr := formatTime(at.UTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		return recordMemberSessionTurnTx(ctx, tx, projectID, roleID, sessionID, normNode, nowStr)
	})
}

func recordMemberSessionTurnTx(ctx context.Context, tx *sql.Tx, projectID, roleID, sessionID, normNode, nowStr string) error {
	_, err := tx.ExecContext(ctx, `
			UPDATE project_members
			SET native_session_id = CASE WHEN ? != '' THEN ? ELSE native_session_id END,
			    session_node_id = CASE WHEN ? != '' THEN ? ELSE session_node_id END,
			    session_turn_count = session_turn_count + 1,
			    session_started_at = CASE WHEN session_started_at = '' THEN ? ELSE session_started_at END,
			    last_active_at = ?
			WHERE project_id = ? AND role_id = ?
		`, strings.TrimSpace(sessionID), strings.TrimSpace(sessionID), normNode, normNode, nowStr, nowStr, strings.TrimSpace(projectID), strings.TrimSpace(roleID))
	return err
}

func (s *Store) ClearMemberSession(ctx context.Context, projectID, roleID string) error {
	if s == nil {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE project_members
			SET native_session_id = '',
			    session_turn_count = 0,
			    session_started_at = ''
			WHERE project_id = ? AND role_id = ?
		`, strings.TrimSpace(projectID), strings.TrimSpace(roleID))
		return err
	})
}

// ClearRoleSessions invalidates native session IDs across all projects and non-terminal tasks
// for a role whose backend or node binding changed.
func (s *Store) ClearRoleSessions(ctx context.Context, roleID string) error {
	if s == nil || strings.TrimSpace(roleID) == "" {
		return nil
	}
	rid := strings.TrimSpace(roleID)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		return clearRoleSessionsTx(ctx, tx, rid)
	})
}

func clearRoleSessionsTx(ctx context.Context, tx *sql.Tx, roleID string) error {
	if _, err := tx.ExecContext(ctx, `
			UPDATE project_members
			SET native_session_id = '',
			    session_turn_count = 0,
			    session_started_at = ''
			WHERE role_id = ?
		`, roleID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
			UPDATE tasks
			SET native_session_id = ''
			WHERE owner_role_id = ?
			  AND status NOT IN ('done', 'failed', 'canceled')
		`, roleID)
	return err
}

// ShouldRecycleSessionWithUsage aligns with Raft RFC 070 wake_recycle:
// recycle when prompt cache has expired AND retained token volume is large,
// or when context pressure/turn/age hard caps are reached.
func ShouldRecycleSessionWithUsage(member ProjectMember, observedTokens, observedContextPct int, now time.Time, policy SessionRecyclePolicy) (bool, string) {
	if strings.TrimSpace(member.NativeSessionID) == "" {
		return false, ""
	}
	if policy.ColdCacheGap > 0 && policy.ColdMinTokens > 0 &&
		!member.LastActiveAt.IsZero() &&
		now.UTC().Sub(member.LastActiveAt.UTC()) >= policy.ColdCacheGap &&
		observedTokens >= policy.ColdMinTokens {
		return true, fmt.Sprintf("cold_cache_tokens:%d", observedTokens)
	}
	if policy.MaxContextPct > 0 && observedContextPct >= policy.MaxContextPct {
		return true, fmt.Sprintf("context_pct:%d", observedContextPct)
	}
	if policy.MaxTurns > 0 && member.SessionTurnCount >= policy.MaxTurns {
		return true, fmt.Sprintf("turn_threshold:%d", member.SessionTurnCount)
	}
	if policy.MaxAge > 0 && !member.SessionStartedAt.IsZero() && now.UTC().Sub(member.SessionStartedAt.UTC()) >= policy.MaxAge {
		return true, "session_age"
	}
	return false, ""
}

// CoalesceClaimedInbox merges up to 8 additional pending inbox messages for the
// same (projectID, targetRoleID, taskID) window into an already-claimed message.
func CoalesceClaimedInbox(ctx context.Context, store *Store, primary *InboxMessage, now time.Time) (int, error) {
	if store == nil || primary == nil {
		return 0, nil
	}
	if now.IsZero() {
		now = store.nowUTC()
	}
	var merged int
	err := store.WithTx(ctx, func(tx *sql.Tx) error {
		rows, qErr := tx.QueryContext(ctx, `
			SELECT id, dedup_key, project_id, task_id, target_role_id, from_actor,
			       source_msg_id, content, attachments_json, status, created_at, claimed_at
			FROM inbox_messages
			WHERE project_id = ? AND target_role_id = ? AND status = ? AND task_id = ? AND id != ?
			ORDER BY created_at ASC, id ASC
			LIMIT 8
		`, primary.ProjectID, primary.TargetRoleID, string(InboxPending), primary.TaskID, primary.ID)
		if qErr != nil {
			return qErr
		}
		var extras []InboxMessage
		for rows.Next() {
			m, scanErr := scanInboxMessage(rows)
			if scanErr != nil {
				rows.Close()
				return scanErr
			}
			extras = append(extras, m)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(extras) == 0 {
			return nil
		}
		var parts []string
		parts = append(parts, strings.TrimSpace(primary.Content))
		var mergedAttachments []json.RawMessage
		appendAttachments := func(raw string) {
			raw = strings.TrimSpace(raw)
			if raw == "" || raw == "[]" || raw == "null" {
				return
			}
			var items []json.RawMessage
			if json.Unmarshal([]byte(raw), &items) == nil && len(items) > 0 {
				mergedAttachments = append(mergedAttachments, items...)
			}
		}
		appendAttachments(primary.AttachmentsJSON)
		for _, ex := range extras {
			if strings.TrimSpace(ex.Content) != "" {
				parts = append(parts, strings.TrimSpace(ex.Content))
			}
			appendAttachments(ex.AttachmentsJSON)
			if _, uErr := tx.ExecContext(ctx, `
				UPDATE inbox_messages SET status = ?, claimed_at = ? WHERE id = ?
			`, string(InboxDone), formatTime(now.UTC()), ex.ID); uErr != nil {
				return uErr
			}
			merged++
		}
		mergedContent := strings.Join(parts, "\n\n---\n\n")
		mergedAttachmentsJSON := primary.AttachmentsJSON
		if len(mergedAttachments) > 0 {
			if b, mErr := json.Marshal(mergedAttachments); mErr == nil {
				mergedAttachmentsJSON = string(b)
			}
		}
		if strings.TrimSpace(mergedAttachmentsJSON) == "" {
			mergedAttachmentsJSON = "[]"
		}
		if _, uErr := tx.ExecContext(ctx, `
			UPDATE inbox_messages SET content = ?, attachments_json = ? WHERE id = ?
		`, mergedContent, mergedAttachmentsJSON, primary.ID); uErr != nil {
			return uErr
		}
		primary.Content = mergedContent
		primary.AttachmentsJSON = mergedAttachmentsJSON
		return nil
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return 0, nil
	}
	return merged, nil
}

// BuildWakeBriefingPanel builds a compact state digest on fresh/recycled/resumed-after-idle
// sessions so an agent immediately knows open tasks, unread rooms, and pending decisions.
func BuildWakeBriefingPanel(ctx context.Context, store *Store, projectID, roleID, reason string) string {
	if store == nil {
		return ""
	}
	tasks, _ := store.ListTasksFiltered(ctx, projectID, "", roleID)
	var ownedLines []string
	for _, t := range tasks {
		if IsTerminalTaskStatus(t.Status) {
			continue
		}
		ownedLines = append(ownedLines, fmt.Sprintf("- #%d (%s) [%s]: %s", t.TaskNumber, t.Status, t.ID, t.Title))
	}
	unread, _ := store.ListUnreadSummaries(ctx, projectID, roleID)
	decisions, _ := store.ListPendingDecisions(ctx, projectID)
	var myDecisions []string
	for _, d := range decisions {
		if d.RequestedByRoleID == roleID {
			myDecisions = append(myDecisions, fmt.Sprintf("- %s: %s", d.ID, compactLine(d.Question, 80)))
		}
	}
	if len(ownedLines) == 0 && len(unread) == 0 && len(myDecisions) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<wake-briefing reason=%q>\n", reason)
	if len(ownedLines) > 0 {
		b.WriteString("你名下未终结任务:\n")
		b.WriteString(strings.Join(ownedLines, "\n"))
		b.WriteByte('\n')
	}
	if len(unread) > 0 {
		b.WriteString("各房间未读动态:\n")
		b.WriteString(FormatUnreadDigest(unread))
		b.WriteByte('\n')
	}
	if len(myDecisions) > 0 {
		b.WriteString("等待人类确认的卡片:\n")
		b.WriteString(strings.Join(myDecisions, "\n"))
		b.WriteByte('\n')
	}
	b.WriteString("</wake-briefing>")
	return b.String()
}
