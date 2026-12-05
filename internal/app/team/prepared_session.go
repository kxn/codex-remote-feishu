package team

import (
	"context"
	"database/sql"
)

// ClearPreparedTaskSession invalidates a native session rejected by the actual
// execution node before any model starts. Otherwise a failed first run after a
// directory migration would leave the old session associated with the new cwd.
// The captured session and current owner fence a late prepare from erasing a
// newer session or another role's work.
func (s *Store) ClearPreparedTaskSession(ctx context.Context, projectID, taskID, roleID, previousSession string) error {
	if previousSession == "" {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET native_session_id = '' WHERE id = ? AND project_id = ? AND owner_role_id = ? AND native_session_id = ?`, taskID, projectID, roleID, previousSession)
		return err
	})
}

// ClearPreparedMemberSession invalidates a serial role's native session when
// directory migration or workspace replacement rejects it before model launch.
func (s *Store) ClearPreparedMemberSession(ctx context.Context, projectID, roleID, previousSession string) error {
	if previousSession == "" {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE project_members SET native_session_id = '' WHERE project_id = ? AND role_id = ? AND native_session_id = ?`, projectID, roleID, previousSession)
		return err
	})
}
