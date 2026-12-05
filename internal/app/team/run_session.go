package team

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

func previousRunSessionNode(member ProjectMember, task *Task, isolated bool) string {
	if isolated && task != nil {
		return NormalizeNodeID(task.AssignedNodeID)
	}
	return NormalizeNodeID(member.SessionNodeID)
}

func previousRunWorkspace(member ProjectMember, task *Task, isolated bool, nodeID string) string {
	if isolated && task != nil && NormalizeNodeID(task.AssignedNodeID) == nodeID {
		return task.WorktreePath
	}
	if NormalizeNodeID(member.SessionNodeID) == nodeID {
		return member.WorktreePath
	}
	return ""
}

func (s *Store) LastRunWorkspaceOnNode(ctx context.Context, projectID, roleID, nodeID, excludeRunID string) (string, error) {
	var path string
	err := s.db.QueryRowContext(ctx, `SELECT worktree_path FROM agent_runs WHERE project_id = ? AND role_id = ? AND node_id = ? AND id <> ? AND worktree_path <> '' ORDER BY started_at DESC LIMIT 1`, projectID, roleID, NormalizeNodeID(nodeID), excludeRunID).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return path, err
}

// RecordCompletedRunSession fences late completion against role moves, backend
// changes and task reassignment in the same transaction as the session write.
func (s *Store) RecordCompletedRunSession(ctx context.Context, run AgentRun, backend string, isolated bool, sessionID string, at time.Time, workspaceIdentity string) error {
	return s.recordRunSession(ctx, run, backend, isolated, sessionID, at, workspaceIdentity, true)
}

// RecordInterruptedRunSession preserves a resumable native session without
// inflating session_turn_count on a failed turn.
func (s *Store) RecordInterruptedRunSession(ctx context.Context, run AgentRun, backend string, isolated bool, sessionID string, at time.Time, workspaceIdentity string) error {
	return s.recordRunSession(ctx, run, backend, isolated, sessionID, at, workspaceIdentity, false)
}

func (s *Store) recordRunSession(ctx context.Context, run AgentRun, backend string, isolated bool, sessionID string, at time.Time, workspaceIdentity string, countTurn bool) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		role, err := getRoleTx(ctx, tx, run.RoleID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if NormalizeNodeID(role.NodeID) != NormalizeNodeID(run.NodeID) || !strings.EqualFold(role.Backend, backend) {
			return nil
		}
		project, err := getProjectTx(ctx, tx, run.ProjectID)
		if err != nil {
			return err
		}
		if workspaceIdentity != ProjectWorkspaceIdentity(project) {
			return nil
		}
		if isolated && run.TaskID != "" {
			task, err := getTaskTx(ctx, tx, run.TaskID)
			if err != nil {
				return err
			}
			if task.OwnerRoleID != run.RoleID || strings.TrimSpace(sessionID) == "" {
				return nil
			}
			return updateTaskSessionTx(ctx, tx, run.TaskID, sessionID, NormalizeNodeID(run.NodeID))
		}
		if countTurn {
			return recordMemberSessionTurnTx(ctx, tx, run.ProjectID, run.RoleID, sessionID, NormalizeNodeID(run.NodeID), formatTime(at.UTC()))
		}
		return recordMemberSessionOnlyTx(ctx, tx, run.ProjectID, run.RoleID, sessionID, NormalizeNodeID(run.NodeID), formatTime(at.UTC()))
	})
}

func recordMemberSessionOnlyTx(ctx context.Context, tx *sql.Tx, projectID, roleID, sessionID, normNode, nowStr string) error {
	_, err := tx.ExecContext(ctx, `
			UPDATE project_members
			SET native_session_id = CASE WHEN ? != '' THEN ? ELSE native_session_id END,
			    session_node_id = CASE WHEN ? != '' THEN ? ELSE session_node_id END,
			    last_active_at = ?
			WHERE project_id = ? AND role_id = ?
		`, strings.TrimSpace(sessionID), strings.TrimSpace(sessionID), normNode, normNode, nowStr, strings.TrimSpace(projectID), strings.TrimSpace(roleID))
	return err
}

func ProjectWorkspaceIdentity(project Project) string {
	return strings.Join([]string{project.WorkspaceRoot, NormalizeNodeID(project.PrimaryWorkspaceNodeID), project.RepoOrigin}, "\x00")
}
