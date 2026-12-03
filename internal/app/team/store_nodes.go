package team

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const nodeSelectColumns = `id, display_name, is_local, os, arch, hostname, agent_version, secret_hash, backends_json, local_profiles_json, status, last_heartbeat_at, created_at, updated_at`

func getRoleTx(ctx context.Context, tx *sql.Tx, roleID string) (Role, error) {
	return queryOneTx(ctx, tx, scanRoleRow, `SELECT `+roleSelectColumns+` FROM roles WHERE id = ?`, strings.TrimSpace(roleID))
}

func scanNodeRow(r rowScanner) (NodeRecord, error) {
	var n NodeRecord
	var isLocal int
	var status, lastHB, createdAt, updatedAt string
	err := r.Scan(
		&n.ID, &n.DisplayName, &isLocal, &n.OS, &n.Arch, &n.Hostname, &n.AgentVersion,
		&n.SecretHash, &n.BackendsJSON, &n.LocalProfilesJSON, &status, &lastHB, &createdAt, &updatedAt,
	)
	if err != nil {
		return NodeRecord{}, err
	}
	n.IsLocal = isLocal != 0 || n.ID == LocalNodeID
	n.Status = NodeStatus(status)
	if n.BackendsJSON == "" {
		n.BackendsJSON = "[]"
	}
	if n.LocalProfilesJSON == "" {
		n.LocalProfilesJSON = "{}"
	}
	n.LastHeartbeatAt = parseTime(lastHB)
	n.CreatedAt = parseTime(createdAt)
	n.UpdatedAt = parseTime(updatedAt)
	return n, nil
}

func (s *Store) UpsertNode(ctx context.Context, node NodeRecord) (NodeRecord, error) {
	node.ID = strings.TrimSpace(node.ID)
	if node.ID == "" {
		return NodeRecord{}, ErrInvalidArgument
	}
	node.DisplayName = strings.TrimSpace(node.DisplayName)
	node.OS = strings.TrimSpace(node.OS)
	node.Arch = strings.TrimSpace(node.Arch)
	node.Hostname = strings.TrimSpace(node.Hostname)
	node.AgentVersion = strings.TrimSpace(node.AgentVersion)
	node.SecretHash = strings.TrimSpace(node.SecretHash)
	if strings.TrimSpace(node.BackendsJSON) == "" {
		node.BackendsJSON = "[]"
	}
	if strings.TrimSpace(node.LocalProfilesJSON) == "" {
		node.LocalProfilesJSON = "{}"
	}
	if node.Status == "" {
		node.Status = NodeOffline
	}
	if node.ID == LocalNodeID {
		node.IsLocal = true
		node.Status = NodeOnline
	}
	now := s.nowUTC()
	if node.CreatedAt.IsZero() {
		node.CreatedAt = now
	}
	node.UpdatedAt = now
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO nodes (
				id, display_name, is_local, os, arch, hostname, agent_version,
				secret_hash, backends_json, local_profiles_json, status, last_heartbeat_at,
				created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				display_name = CASE WHEN excluded.display_name != '' THEN excluded.display_name ELSE nodes.display_name END,
				is_local = excluded.is_local,
				os = CASE WHEN excluded.os != '' THEN excluded.os ELSE nodes.os END,
				arch = CASE WHEN excluded.arch != '' THEN excluded.arch ELSE nodes.arch END,
				hostname = CASE WHEN excluded.hostname != '' THEN excluded.hostname ELSE nodes.hostname END,
				agent_version = CASE WHEN excluded.agent_version != '' THEN excluded.agent_version ELSE nodes.agent_version END,
				secret_hash = CASE WHEN excluded.secret_hash != '' THEN excluded.secret_hash ELSE nodes.secret_hash END,
				backends_json = excluded.backends_json,
				local_profiles_json = excluded.local_profiles_json,
				status = excluded.status,
				last_heartbeat_at = CASE WHEN excluded.last_heartbeat_at != '' THEN excluded.last_heartbeat_at ELSE nodes.last_heartbeat_at END,
				updated_at = excluded.updated_at
		`, node.ID, node.DisplayName, boolToInt(node.IsLocal), node.OS, node.Arch, node.Hostname, node.AgentVersion,
			node.SecretHash, node.BackendsJSON, node.LocalProfilesJSON, string(node.Status), formatTime(node.LastHeartbeatAt),
			formatTime(node.CreatedAt), formatTime(node.UpdatedAt))
		return err
	})
	if err != nil {
		return NodeRecord{}, err
	}
	return s.GetNode(ctx, node.ID)
}

func (s *Store) GetNode(ctx context.Context, nodeID string) (NodeRecord, error) {
	return queryOne(ctx, s, scanNodeRow, `SELECT `+nodeSelectColumns+` FROM nodes WHERE id = ?`, strings.TrimSpace(nodeID))
}

func (s *Store) ListNodes(ctx context.Context) ([]NodeRecord, error) {
	return queryList(ctx, s, scanNodeRow, `
		SELECT `+nodeSelectColumns+`
		FROM nodes
		ORDER BY is_local DESC, id ASC
	`)
}

func (s *Store) UpdateNodeHeartbeat(ctx context.Context, nodeID, backendsJSON, localProfilesJSON, agentVersion string, heartbeatAt time.Time) error {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return ErrInvalidArgument
	}
	if heartbeatAt.IsZero() {
		heartbeatAt = s.nowUTC()
	}
	nowStr := formatTime(s.nowUTC())
	hbStr := formatTime(heartbeatAt)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE nodes
			SET status = ?,
			    last_heartbeat_at = ?,
			    backends_json = CASE WHEN ? != '' THEN ? ELSE backends_json END,
			    local_profiles_json = CASE WHEN ? != '' THEN ? ELSE local_profiles_json END,
			    agent_version = CASE WHEN ? != '' THEN ? ELSE agent_version END,
			    updated_at = ?
			WHERE id = ? AND status != ?
		`, string(NodeOnline), hbStr,
			strings.TrimSpace(backendsJSON), strings.TrimSpace(backendsJSON),
			strings.TrimSpace(localProfilesJSON), strings.TrimSpace(localProfilesJSON),
			strings.TrimSpace(agentVersion), strings.TrimSpace(agentVersion),
			nowStr, nodeID, string(NodeDisabled))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			var status string
			if qErr := tx.QueryRowContext(ctx, `SELECT status FROM nodes WHERE id = ?`, nodeID).Scan(&status); qErr != nil {
				if errors.Is(qErr, sql.ErrNoRows) {
					return ErrNotFound
				}
				return qErr
			}
			return ErrForbidden
		}
		return nil
	})
}

func (s *Store) MarkNodeStatus(ctx context.Context, nodeID string, status NodeStatus) error {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return ErrInvalidArgument
	}
	if nodeID == LocalNodeID && status != NodeOnline {
		return fmt.Errorf("%w: cannot set local node status to %s", ErrForbidden, status)
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE nodes SET status = ?, updated_at = ? WHERE id = ?
		`, string(status), formatTime(s.nowUTC()), nodeID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) MarkStaleNodesOffline(ctx context.Context, cutoff time.Time) ([]string, error) {
	cutoffStr := formatTime(cutoff)
	nowStr := formatTime(s.nowUTC())
	var marked []string
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id FROM nodes
			WHERE is_local = 0 AND status = ? AND (last_heartbeat_at = '' OR last_heartbeat_at < ?)
		`, string(NodeOnline), cutoffStr)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if scanErr := rows.Scan(&id); scanErr != nil {
				rows.Close()
				return scanErr
			}
			marked = append(marked, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(marked) == 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE nodes
			SET status = ?, updated_at = ?
			WHERE is_local = 0 AND status = ? AND (last_heartbeat_at = '' OR last_heartbeat_at < ?)
		`, string(NodeOffline), nowStr, string(NodeOnline), cutoffStr)
		return err
	})
	return marked, err
}

func (s *Store) DeleteNode(ctx context.Context, nodeID string) error {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return ErrInvalidArgument
	}
	if nodeID == LocalNodeID {
		return fmt.Errorf("%w: cannot delete built-in local node", ErrForbidden)
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var roleCount int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM roles WHERE node_id = ?`, nodeID).Scan(&roleCount); err != nil {
			return err
		}
		if roleCount > 0 {
			return fmt.Errorf("%w: node %s is still bound to %d role(s)", ErrConflict, nodeID, roleCount)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM nodes WHERE id = ? AND is_local = 0`, nodeID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) VerifyNodeSecret(ctx context.Context, nodeID, candidateHash string) (NodeRecord, bool, error) {
	node, err := s.GetNode(ctx, nodeID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return NodeRecord{}, false, nil
		}
		return NodeRecord{}, false, err
	}
	if node.IsLocal || node.Status == NodeDisabled || node.SecretHash == "" || candidateHash == "" {
		return NodeRecord{}, false, nil
	}
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(node.SecretHash)), []byte(strings.ToLower(candidateHash))) != 1 {
		return NodeRecord{}, false, nil
	}
	return node, true, nil
}

func (s *Store) CountRolesByNodeID(ctx context.Context, nodeID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM roles WHERE node_id = ?`, NormalizeNodeID(nodeID)).Scan(&count)
	return count, err
}

func scanProjectNodeWorkspace(r rowScanner) (ProjectNodeWorkspace, error) {
	var w ProjectNodeWorkspace
	var updatedAt string
	if err := r.Scan(&w.ProjectID, &w.NodeID, &w.WorkspaceKind, &w.LocalRootPath, &w.LastVerifiedSHA, &w.SyncStatus, &updatedAt); err != nil {
		return ProjectNodeWorkspace{}, err
	}
	w.UpdatedAt = parseTime(updatedAt)
	return w, nil
}

func (s *Store) UpsertProjectNodeWorkspace(ctx context.Context, w ProjectNodeWorkspace) (ProjectNodeWorkspace, error) {
	w.ProjectID = strings.TrimSpace(w.ProjectID)
	w.NodeID = NormalizeNodeID(w.NodeID)
	w.WorkspaceKind = strings.TrimSpace(w.WorkspaceKind)
	if w.WorkspaceKind == "" {
		w.WorkspaceKind = "git"
	}
	if strings.TrimSpace(w.SyncStatus) == "" {
		w.SyncStatus = "ready"
	}
	if w.ProjectID == "" {
		return ProjectNodeWorkspace{}, ErrInvalidArgument
	}
	w.UpdatedAt = s.nowUTC()
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO project_node_workspaces (
				project_id, node_id, workspace_kind, local_root_path, last_verified_sha, sync_status, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(project_id, node_id) DO UPDATE SET
				workspace_kind = excluded.workspace_kind,
				local_root_path = excluded.local_root_path,
				last_verified_sha = CASE WHEN excluded.last_verified_sha != '' THEN excluded.last_verified_sha ELSE project_node_workspaces.last_verified_sha END,
				sync_status = excluded.sync_status,
				updated_at = excluded.updated_at
		`, w.ProjectID, w.NodeID, w.WorkspaceKind, strings.TrimSpace(w.LocalRootPath), strings.TrimSpace(w.LastVerifiedSHA), w.SyncStatus, formatTime(w.UpdatedAt))
		return err
	})
	if err != nil {
		return ProjectNodeWorkspace{}, err
	}
	return s.GetProjectNodeWorkspace(ctx, w.ProjectID, w.NodeID)
}

func (s *Store) GetProjectNodeWorkspace(ctx context.Context, projectID, nodeID string) (ProjectNodeWorkspace, error) {
	return queryOne(ctx, s, scanProjectNodeWorkspace, `
		SELECT project_id, node_id, workspace_kind, local_root_path, last_verified_sha, sync_status, updated_at
		FROM project_node_workspaces
		WHERE project_id = ? AND node_id = ?
	`, strings.TrimSpace(projectID), NormalizeNodeID(nodeID))
}

func (s *Store) ListProjectNodeWorkspaces(ctx context.Context, projectID string) ([]ProjectNodeWorkspace, error) {
	return queryList(ctx, s, scanProjectNodeWorkspace, `
		SELECT project_id, node_id, workspace_kind, local_root_path, last_verified_sha, sync_status, updated_at
		FROM project_node_workspaces
		WHERE project_id = ?
		ORDER BY node_id ASC
	`, strings.TrimSpace(projectID))
}

func (s *Store) UpdateTaskWaitingNode(ctx context.Context, taskID, nodeID, reason string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil
	}
	nowStr := formatTime(s.nowUTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE tasks
			SET status = ?, assigned_node_id = ?, blocked_reason = ?, updated_at = ?
			WHERE id = ? AND status NOT IN ('done', 'canceled', 'failed')
		`, string(TaskWaitingNode), NormalizeNodeID(nodeID), strings.TrimSpace(reason), nowStr, taskID)
		return err
	})
}

func (s *Store) RequeueWaitingNodeTasks(ctx context.Context, nodeID string) (int, error) {
	nodeID = NormalizeNodeID(nodeID)
	nowStr := formatTime(s.nowUTC())
	var moved int
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE tasks
			SET status = ?, blocked_reason = '', updated_at = ?
			WHERE status = ? AND assigned_node_id = ?
		`, string(TaskPending), nowStr, string(TaskWaitingNode), nodeID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil {
			moved = int(n)
		}
		return nil
	})
	return moved, err
}
