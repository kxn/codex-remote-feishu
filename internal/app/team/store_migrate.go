package team

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"runtime"
	"strings"
)

func (s *Store) runMigrations(ctx context.Context, tx *sql.Tx) error {
	roleMigrations := []struct {
		col string
		def string
	}{
		{col: "archetype", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "reviewer_isolation", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "plan_before_edit", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "specialties", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "max_concurrency", def: "INTEGER NOT NULL DEFAULT 1"},
		{col: "system_prompt", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "direct_chat_enabled", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "node_id", def: "TEXT NOT NULL DEFAULT 'node:local'"},
		{col: "model_source", def: "TEXT NOT NULL DEFAULT 'node_local'"},
		{col: "local_profile_name", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "hub_provider_id", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "binding_generation", def: "INTEGER NOT NULL DEFAULT 1"},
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
		{col: "session_node_id", def: "TEXT NOT NULL DEFAULT 'node:local'"},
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
		{col: "parent_decision_id", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "escalation_hop", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "handler_role_id", def: "TEXT NOT NULL DEFAULT ''"},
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
		{col: "handbook_revision", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "handbook_content", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "handbook_hash", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "handbook_synced_at", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "primary_workspace_node_id", def: "TEXT NOT NULL DEFAULT 'node:local'"},
		{col: "git_relay_bare_dir", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "seed_object_id", def: "TEXT NOT NULL DEFAULT ''"},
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
		{col: "base_ref", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "native_session_id", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "reject_count", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "assigned_node_id", def: "TEXT NOT NULL DEFAULT 'node:local'"},
		{col: "blocked_reason", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "artifact_refs_json", def: "TEXT NOT NULL DEFAULT '[]'"},
	}
	for _, m := range taskMigrations {
		if err := ensureColumnTx(ctx, tx, "tasks", m.col, m.def); err != nil {
			return err
		}
	}

	runMigrations := []struct {
		col string
		def string
	}{
		{col: "node_id", def: "TEXT NOT NULL DEFAULT 'node:local'"},
		{col: "input_tokens", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "cached_input_tokens", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "output_tokens", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "reasoning_output_tokens", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "context_tokens", def: "INTEGER NOT NULL DEFAULT 0"},
		{col: "context_window", def: "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, m := range runMigrations {
		if err := ensureColumnTx(ctx, tx, "agent_runs", m.col, m.def); err != nil {
			return err
		}
	}
	exchangeMigrations := []struct {
		col string
		def string
	}{
		{col: "display_name", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "source_path", def: "TEXT NOT NULL DEFAULT ''"},
	}
	for _, m := range exchangeMigrations {
		if err := ensureColumnTx(ctx, tx, "exchange_objects", m.col, m.def); err != nil {
			return err
		}
	}
	nodeMigrations := []struct {
		col string
		def string
	}{
		{col: "boot_id", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "build_fingerprint", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "protocol_version", def: "INTEGER NOT NULL DEFAULT 1"},
		{col: "default_workspace_root", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "backends_detail_json", def: "TEXT NOT NULL DEFAULT '[]'"},
		{col: "local_profiles_detail_json", def: "TEXT NOT NULL DEFAULT '{}'"},
		{col: "install_mode", def: "TEXT NOT NULL DEFAULT ''"},
		{col: "executable_path", def: "TEXT NOT NULL DEFAULT ''"},
	}
	for _, m := range nodeMigrations {
		if err := ensureColumnTx(ctx, tx, "nodes", m.col, m.def); err != nil {
			return err
		}
	}
	if err := ensureLocalNodeRowTx(ctx, tx, formatTime(s.nowUTC())); err != nil {
		return err
	}
	return backfillTaskNumbersTx(ctx, tx)
}

func ensureLocalNodeRowTx(ctx context.Context, tx *sql.Tx, nowStr string) error {
	hostname, _ := os.Hostname()
	hostname = strings.TrimSpace(hostname)
	_, err := tx.ExecContext(ctx, `
		INSERT INTO nodes (
			id, display_name, is_local, os, arch, hostname, status, last_heartbeat_at, created_at, updated_at
		) VALUES (?, '本机节点 (Hub)', 1, ?, ?, ?, 'online', ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			is_local = 1,
			os = excluded.os,
			arch = excluded.arch,
			hostname = CASE WHEN excluded.hostname != '' THEN excluded.hostname ELSE nodes.hostname END,
			status = 'online',
			updated_at = excluded.updated_at
	`, LocalNodeID, runtime.GOOS, runtime.GOARCH, hostname, nowStr, nowStr, nowStr)
	return err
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
