package team

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// UpdateProjectHandbook persists the latest synchronized project handbook
// (sourced from Feishu group announcement or written via teamctl handbook set).
func (s *Store) UpdateProjectHandbook(ctx context.Context, projectID string, revision int, content, hash string, syncedAt time.Time) error {
	projectID = strings.TrimSpace(projectID)
	if s == nil || projectID == "" {
		return nil
	}
	if syncedAt.IsZero() {
		syncedAt = s.nowUTC()
	}
	nowStr := formatTime(s.nowUTC())
	syncStr := formatTime(syncedAt.UTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE projects
			SET handbook_revision = ?,
			    handbook_content = ?,
			    handbook_hash = ?,
			    handbook_synced_at = ?,
			    updated_at = ?
			WHERE id = ?
		`, revision, strings.TrimSpace(content), strings.TrimSpace(hash), syncStr, nowStr, projectID)
		return err
	})
}
