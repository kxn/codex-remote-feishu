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

// RecordCompletedRunSession fences late completion against role moves, backend
// changes and task reassignment in the same transaction as the session write.
func (s *Store) RecordCompletedRunSession(ctx context.Context, run AgentRun, backend string, isolated bool, sessionID string, at time.Time, workspaceIdentity string) error {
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
		return recordMemberSessionTurnTx(ctx, tx, run.ProjectID, run.RoleID, sessionID, NormalizeNodeID(run.NodeID), formatTime(at.UTC()))
	})
}

func ProjectWorkspaceIdentity(project Project) string {
	return strings.Join([]string{project.WorkspaceRoot, NormalizeNodeID(project.PrimaryWorkspaceNodeID), project.RepoOrigin}, "\x00")
}
