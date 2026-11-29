package team

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

func (s *Store) runMigrations(ctx context.Context, tx *sql.Tx) error {
	roleMigrations := []struct {
		col string
		def string
	}{
		{col: "archetype", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "reviewer_isolation", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "specialties", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "max_concurrency", def: "INTEGER NOT NULL DEFAULT 1"},
		{col: "system_prompt", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "direct_chat_enabled", def: "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, m := range roleMigrations {
		if err := ensureColumnTx(ctx, tx, "roles", m.col, m.def); err != nil {
			return err
		}
	}

	memberMigrations := []struct {
		col string
		def string
	}{
		{col: "session_turn_count", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "session_started_at", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "last_active_at", def: "TEXT NOT NULL DEFAULT ''"},
	}
	for _, m := range memberMigrations {
		if err := ensureColumnTx(ctx, tx, "project_members", m.col, m.def); err != nil {
			return err
		}
	}

	decisionMigrations := []struct {
		col string
		def string
	}{
		{col: "decision_kind", def: "TEXT NOT NULL DEFAULT 'decision'"},
		{col: "context", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "target_user_open_id", def: "TEXT NOT NULL DEFAULT ''"},
	}
	for _, m := range decisionMigrations {
		if err := ensureColumnTx(ctx, tx, "human_decisions", m.col, m.def); err != nil {
			return err
		}
	}

	projectMigrations := []struct {
		col string
		def string
	}{
		{col: "status_card_msg_id", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "status_card_created_at", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "doc_tab_id", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "owner_open_id", def: "TEXT NOT NULL DEFAULT ''"},
	}
	for _, m := range projectMigrations {
		if err := ensureColumnTx(ctx, tx, "projects", m.col, m.def); err != nil {
			return err
		}
	}

	taskMigrations := []struct {
		col string
		def string
	}{
		{col: "task_number", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "source_msg_id", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "workroom_card_msg_id", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "assignee_reason", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "revision", def: "INTEGER NOT NULL DEFAULT 1"},
		{col: "worktree_path", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "git_branch", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "native_session_id", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "reject_count", def: "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, m := range taskMigrations {
		if err := ensureColumnTx(ctx, tx, "tasks", m.col, m.def); err != nil {
			return err
		}
	}
	return backfillTaskNumbersTx(ctx, tx)
}

func backfillTaskNumbersTx(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, project_id FROM tasks
		WHERE task_number <= 0
		ORDER BY project_id ASC, created_at ASC, id ASC
	`)
	if err != nil {
		return err
	}
	type taskRef struct {
		id        string
		projectID string
	}
	var missing []taskRef
	for rows.Next() {
		var r taskRef
		if err := rows.Scan(&r.id, &r.projectID); err != nil {
			rows.Close()
			return err
		}
		missing = append(missing, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	maxByProject := map[string]int{}
	for _, item := range missing {
		nextNum, ok := maxByProject[item.projectID]
		if !ok {
			if err := tx.QueryRowContext(ctx, `
				SELECT COALESCE(MAX(task_number), 0) FROM tasks WHERE project_id = ?
			`, item.projectID).Scan(&nextNum); err != nil {
				return err
			}
		}
		nextNum++
		maxByProject[item.projectID] = nextNum
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET task_number = ? WHERE id = ?`, nextNum, item.id); err != nil {
			return err
		}
	}
	return nil
}

func ensureColumnTx(ctx context.Context, tx *sql.Tx, table, column, columnDef string) error {
	exists, err := tableHasColumnTx(ctx, tx, table, column)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s;", table, column, columnDef)
	if _, err := tx.ExecContext(ctx, stmt); err != nil {
		return fmt.Errorf("add column %s.%s: %w", table, column, err)
	}
	return nil
}

func tableHasColumnTx(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s);", table))
	if err != nil {
		return false, fmt.Errorf("inspect table %s: %w", table, err)
	}
	defer rows.Close()

	target := strings.ToLower(strings.TrimSpace(column))
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.ToLower(strings.TrimSpace(name)) == target {
			return true, nil
		}
	}
	return false, rows.Err()
}
