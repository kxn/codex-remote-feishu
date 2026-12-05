package team

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

const exchangeSelectColumns = `id, sha256, driver, storage_key, project_id, task_id, uploader_node_id, uploader_role_id, filename, display_name, source_path, mime_type, size_bytes, scope, pinned, expires_at, created_at, deleted_at`

// SeedRetirementGrace begins when the last project releases its current seed.
const SeedRetirementGrace = 24 * time.Hour

func scanExchangeObject(r rowScanner) (ExchangeObject, error) {
	var o ExchangeObject
	var pinned int
	var expiresAt, createdAt, deletedAt string
	if err := r.Scan(
		&o.ID, &o.SHA256, &o.Driver, &o.StorageKey, &o.ProjectID, &o.TaskID,
		&o.UploaderNodeID, &o.UploaderRoleID, &o.Filename, &o.DisplayName, &o.SourcePath, &o.MimeType,
		&o.SizeBytes, &o.Scope, &pinned, &expiresAt, &createdAt, &deletedAt,
	); err != nil {
		return ExchangeObject{}, err
	}
	o.Pinned = pinned != 0
	o.ExpiresAt = parseTime(expiresAt)
	o.CreatedAt = parseTime(createdAt)
	o.DeletedAt = parseTime(deletedAt)
	return o, nil
}

func (s *Store) InsertExchangeObject(ctx context.Context, obj ExchangeObject) (ExchangeObject, error) {
	obj.SHA256 = strings.ToLower(strings.TrimSpace(obj.SHA256))
	obj.StorageKey = strings.TrimSpace(obj.StorageKey)
	if obj.SHA256 == "" || obj.StorageKey == "" {
		return ExchangeObject{}, ErrInvalidArgument
	}
	if strings.TrimSpace(obj.ID) == "" {
		obj.ID = NewID("obj")
	}
	if strings.TrimSpace(obj.Driver) == "" {
		obj.Driver = "local"
	}
	if strings.TrimSpace(obj.MimeType) == "" {
		obj.MimeType = "application/octet-stream"
	}
	if strings.TrimSpace(obj.Scope) == "" {
		obj.Scope = "artifact"
	}
	if obj.Pinned {
		obj.ExpiresAt = time.Time{}
	}
	if obj.CreatedAt.IsZero() {
		obj.CreatedAt = s.nowUTC()
	}
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO exchange_objects (
				id, sha256, driver, storage_key, project_id, task_id,
				uploader_node_id, uploader_role_id, filename, display_name, source_path, mime_type,
				size_bytes, scope, pinned, expires_at, created_at, deleted_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')
		`, obj.ID, obj.SHA256, obj.Driver, obj.StorageKey, strings.TrimSpace(obj.ProjectID), strings.TrimSpace(obj.TaskID),
			strings.TrimSpace(obj.UploaderNodeID), strings.TrimSpace(obj.UploaderRoleID), strings.TrimSpace(obj.Filename), strings.TrimSpace(obj.DisplayName), strings.TrimSpace(obj.SourcePath), obj.MimeType,
			obj.SizeBytes, obj.Scope, boolToInt(obj.Pinned), formatTime(obj.ExpiresAt), formatTime(obj.CreatedAt))
		return err
	})
	return obj, err
}

func (s *Store) GetExchangeObject(ctx context.Context, objectID string) (ExchangeObject, error) {
	return queryOne(ctx, s, scanExchangeObject, `
		SELECT `+exchangeSelectColumns+`
		FROM exchange_objects
		WHERE id = ? AND deleted_at = ''
	`, strings.TrimSpace(objectID))
}

func (s *Store) GetExchangeObjectAny(ctx context.Context, objectID string) (ExchangeObject, error) {
	return queryOne(ctx, s, scanExchangeObject, `
		SELECT `+exchangeSelectColumns+`
		FROM exchange_objects
		WHERE id = ?
	`, strings.TrimSpace(objectID))
}

func (s *Store) ExtendExchangeExpiry(ctx context.Context, objectID string, minExpiresAt time.Time) error {
	objectID = strings.TrimSpace(objectID)
	if objectID == "" || minExpiresAt.IsZero() {
		return nil
	}
	target := formatTime(minExpiresAt.UTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE exchange_objects
			SET expires_at = ?
			WHERE id = ? AND deleted_at = '' AND pinned = 0 AND expires_at != '' AND expires_at < ?
		`, target, objectID, target)
		return err
	})
}

func (s *Store) FindActiveExchangeBySHA256(ctx context.Context, sha string) (ExchangeObject, bool, error) {
	obj, err := queryOne(ctx, s, scanExchangeObject, `
		SELECT `+exchangeSelectColumns+`
		FROM exchange_objects
		WHERE sha256 = ? AND deleted_at = ''
		ORDER BY created_at DESC
		LIMIT 1
	`, strings.ToLower(strings.TrimSpace(sha)))
	if err == ErrNotFound {
		return ExchangeObject{}, false, nil
	}
	if err != nil {
		return ExchangeObject{}, false, err
	}
	return obj, true, nil
}

func (s *Store) ListExchangeObjects(ctx context.Context, projectID, scope string, limit int) ([]ExchangeObject, error) {
	if limit <= 0 {
		limit = 200
	}
	query := `SELECT ` + exchangeSelectColumns + ` FROM exchange_objects WHERE deleted_at = ''`
	var args []any
	if trimmed := strings.TrimSpace(projectID); trimmed != "" {
		query += ` AND project_id = ?`
		args = append(args, trimmed)
	}
	if trimmed := strings.TrimSpace(scope); trimmed != "" {
		query += ` AND scope = ?`
		args = append(args, trimmed)
	}
	query += ` ORDER BY created_at DESC, id ASC LIMIT ?`
	args = append(args, limit)
	return queryList(ctx, s, scanExchangeObject, query, args...)
}

func (s *Store) SoftDeleteExchangeObject(ctx context.Context, objectID string) (storageKey string, remainingRefs int, err error) {
	objectID = strings.TrimSpace(objectID)
	if objectID == "" {
		return "", 0, ErrInvalidArgument
	}
	nowStr := formatTime(s.nowUTC())
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		if qErr := tx.QueryRowContext(ctx, `
			SELECT storage_key FROM exchange_objects WHERE id = ? AND deleted_at = ''
		`, objectID).Scan(&storageKey); qErr != nil {
			if qErr == sql.ErrNoRows {
				return ErrNotFound
			}
			return qErr
		}
		if _, uErr := tx.ExecContext(ctx, `
			UPDATE exchange_objects SET deleted_at = ? WHERE id = ? AND deleted_at = ''
		`, nowStr, objectID); uErr != nil {
			return uErr
		}
		return tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM exchange_objects WHERE storage_key = ? AND deleted_at = ''
		`, storageKey).Scan(&remainingRefs)
	})
	return storageKey, remainingRefs, err
}

func (s *Store) SetExchangeObjectPinned(ctx context.Context, objectID string, pinned bool, newExpiresAt time.Time) (ExchangeObject, error) {
	objectID = strings.TrimSpace(objectID)
	if objectID == "" {
		return ExchangeObject{}, ErrInvalidArgument
	}
	expiresStr := ""
	if !pinned && !newExpiresAt.IsZero() {
		expiresStr = formatTime(newExpiresAt)
	}
	var updated ExchangeObject
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		res, uErr := tx.ExecContext(ctx, `
			UPDATE exchange_objects
			SET pinned = ?, expires_at = ?
			WHERE id = ? AND deleted_at = ''
		`, boolToInt(pinned), expiresStr, objectID)
		if uErr != nil {
			return uErr
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		var gErr error
		updated, gErr = queryOneTx(ctx, tx, scanExchangeObject, `
			SELECT `+exchangeSelectColumns+` FROM exchange_objects WHERE id = ?
		`, objectID)
		return gErr
	})
	return updated, err
}

func (s *Store) ExchangeUsageStats(ctx context.Context) (activeBytes int64, activeCount int, uniqueBlobBytes int64, err error) {
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(size_bytes), 0), COUNT(*)
		FROM exchange_objects
		WHERE deleted_at = ''
	`).Scan(&activeBytes, &activeCount); err != nil {
		return 0, 0, 0, err
	}
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(sz), 0)
		FROM (
			SELECT storage_key, MAX(size_bytes) AS sz
			FROM exchange_objects
			WHERE deleted_at = ''
			GROUP BY storage_key
		)
	`).Scan(&uniqueBlobBytes); err != nil {
		return 0, 0, 0, err
	}
	return activeBytes, activeCount, uniqueBlobBytes, nil
}

func (s *Store) CollectExpiredExchangeObjects(ctx context.Context, now time.Time, grace time.Duration) (softDeletedIDs []string, candidateKeys []string, err error) {
	now = now.UTC()
	nowStr := formatTime(now)
	graceCutoffStr := formatTime(now.Add(-grace))
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		rows, qErr := tx.QueryContext(ctx, `
			SELECT id, storage_key
			FROM exchange_objects
			WHERE deleted_at = ''
			  AND pinned = 0
			  AND expires_at != ''
			  AND expires_at <= ?
			  AND created_at <= ?
			  AND NOT EXISTS (
			      SELECT 1 FROM projects
			      WHERE projects.seed_object_id = exchange_objects.id
			  )
		`, nowStr, graceCutoffStr)
		if qErr != nil {
			return qErr
		}
		keySet := map[string]bool{}
		for rows.Next() {
			var id, key string
			if sErr := rows.Scan(&id, &key); sErr != nil {
				rows.Close()
				return sErr
			}
			softDeletedIDs = append(softDeletedIDs, id)
			keySet[key] = true
		}
		if rErr := rows.Err(); rErr != nil {
			rows.Close()
			return rErr
		}
		rows.Close()

		for _, id := range softDeletedIDs {
			if _, uErr := tx.ExecContext(ctx, `
				UPDATE exchange_objects SET deleted_at = ? WHERE id = ? AND deleted_at = ''
			`, nowStr, id); uErr != nil {
				return uErr
			}
		}

		// Also include previously soft-deleted blobs past the grace cutoff.
		oldRows, oErr := tx.QueryContext(ctx, `
			SELECT DISTINCT storage_key
			FROM exchange_objects
			WHERE deleted_at != '' AND deleted_at <= ?
		`, graceCutoffStr)
		if oErr != nil {
			return oErr
		}
		for oldRows.Next() {
			var k string
			if sErr := oldRows.Scan(&k); sErr != nil {
				oldRows.Close()
				return sErr
			}
			keySet[k] = true
		}
		if rErr := oldRows.Err(); rErr != nil {
			oldRows.Close()
			return rErr
		}
		oldRows.Close()

		for key := range keySet {
			var cnt int
			if cErr := tx.QueryRowContext(ctx, `
				SELECT COUNT(*) FROM exchange_objects WHERE storage_key = ? AND deleted_at = ''
			`, key).Scan(&cnt); cErr != nil {
				return cErr
			}
			if cnt == 0 {
				candidateKeys = append(candidateKeys, key)
			}
		}
		return nil
	})
	return softDeletedIDs, candidateKeys, err
}

func (s *Store) CountActiveRefsByStorageKey(ctx context.Context, storageKey string) (int, error) {
	var cnt int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM exchange_objects WHERE storage_key = ? AND deleted_at = ''
	`, strings.TrimSpace(storageKey)).Scan(&cnt)
	return cnt, err
}
