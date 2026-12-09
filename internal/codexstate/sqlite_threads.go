package codexstate

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/sqlitecatalog"
)

const (
	defaultCodexStateDir       = ".codex"
	defaultCodexSQLiteFilename = "state_5.sqlite"
	internalProbeThreadPrefix  = "_tmp-codex-thread-latency-"
	internalProbeAppPrefix     = "_tmp-codex-appserver-"
	cronRepoRunPathPattern     = "%/cron-repos/runs/%"
	teamWorkspacePathPattern   = "%/team-workspaces/%"
	teamWorktreePathPattern    = "%/team-worktrees/%"
	teamWorkspaceWinPattern    = "%\\team-workspaces\\%"
	teamWorktreeWinPattern     = "%\\team-worktrees\\%"
)

type SQLiteThreadCatalogOptions struct {
	Logf func(string, ...any)
}

type SQLiteThreadCatalog struct {
	path string
	logf func(string, ...any)
}

func NewDefaultSQLiteThreadCatalog(opts SQLiteThreadCatalogOptions) (*SQLiteThreadCatalog, error) {
	path, err := DefaultSQLiteStatePath()
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	switch {
	case err == nil && !info.IsDir():
		return NewSQLiteThreadCatalog(path, opts), nil
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	default:
		return nil, fmt.Errorf("codex sqlite path is a directory: %s", path)
	}
}

// DefaultCodexHomeDir resolves the Codex state root directory, honoring
// CODEX_HOME when set and otherwise falling back to $HOME/.codex.
func DefaultCodexHomeDir() (string, error) {
	if codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); codexHome != "" {
		if info, err := os.Stat(codexHome); err == nil && !info.IsDir() {
			return "", fmt.Errorf("CODEX_HOME %q is not a directory", codexHome)
		}
		return filepath.Clean(codexHome), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, defaultCodexStateDir), nil
}

func DefaultSQLiteStatePath() (string, error) {
	codexHome, err := DefaultCodexHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(codexHome, defaultCodexSQLiteFilename), nil
}

func NewSQLiteThreadCatalog(path string, opts SQLiteThreadCatalogOptions) *SQLiteThreadCatalog {
	logf := opts.Logf
	if logf == nil {
		logf = log.Printf
	}
	return &SQLiteThreadCatalog{
		path: strings.TrimSpace(path),
		logf: logf,
	}
}

func (c *SQLiteThreadCatalog) RecentThreads(limit int) ([]state.ThreadRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	var threads []state.ThreadRecord
	err := c.readWithRetry("query recent threads", func(db *sql.DB) error {
		nameColumn, err := desktopNameColumn(db)
		if err != nil {
			return err
		}
		rows, err := db.Query(`
SELECT id, title, cwd, updated_at, archived, model, reasoning_effort, first_user_message, `+nameColumn+`
FROM threads
WHERE archived = 0
  AND source IN ('cli', 'vscode')
  AND COALESCE(agent_role, '') = ''
  AND cwd NOT LIKE '%/_tmp-codex-thread-latency-%'
  AND cwd NOT LIKE '%/_tmp-codex-appserver-%'
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
ORDER BY updated_at DESC, id DESC
LIMIT ?
`, cronRepoRunPathPattern, teamWorkspacePathPattern, teamWorktreePathPattern, teamWorkspaceWinPattern, teamWorktreeWinPattern, limit)
		if err != nil {
			return err
		}
		defer rows.Close()

		local := make([]state.ThreadRecord, 0, limit)
		for rows.Next() {
			thread, err := scanPersistedThread(rows)
			if err != nil {
				return err
			}
			if thread == nil {
				continue
			}
			local = append(local, *thread)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		threads = local
		return nil
	})
	if err != nil {
		c.logError("query recent threads", err)
		return nil, err
	}
	return threads, nil
}

func (c *SQLiteThreadCatalog) RecentWorkspaces(limit int) (map[string]time.Time, error) {
	if limit <= 0 {
		limit = 200
	}
	var workspaces map[string]time.Time
	err := c.readWithRetry("query recent workspaces", func(db *sql.DB) error {
		rows, err := db.Query(`
SELECT cwd, MAX(updated_at) AS updated_at
FROM threads
WHERE archived = 0
  AND source IN ('cli', 'vscode')
  AND COALESCE(agent_role, '') = ''
  AND cwd NOT LIKE '%/_tmp-codex-thread-latency-%'
  AND cwd NOT LIKE '%/_tmp-codex-appserver-%'
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
GROUP BY cwd
ORDER BY updated_at DESC, cwd ASC
LIMIT ?
`, cronRepoRunPathPattern, teamWorkspacePathPattern, teamWorktreePathPattern, teamWorkspaceWinPattern, teamWorktreeWinPattern, limit)
		if err != nil {
			return err
		}
		defer rows.Close()

		local := map[string]time.Time{}
		for rows.Next() {
			var cwd string
			var updatedAt int64
			if err := rows.Scan(&cwd, &updatedAt); err != nil {
				return err
			}
			cwd = state.ResolveWorkspaceKey(cwd)
			if cwd == "" || internalProbeWorkspace(cwd) || state.IsInternalTeamWorkspacePath(cwd) {
				continue
			}
			lastUsedAt := sqlitecatalog.UnixTimestamp(updatedAt)
			if current, ok := local[cwd]; !ok || lastUsedAt.After(current) {
				local[cwd] = lastUsedAt
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		workspaces = local
		return nil
	})
	if err != nil {
		c.logError("query recent workspaces", err)
		return nil, err
	}
	return workspaces, nil
}

func (c *SQLiteThreadCatalog) ThreadByID(threadID string) (*state.ThreadRecord, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil, nil
	}
	var thread *state.ThreadRecord
	err := c.readWithRetry("query thread by id", func(db *sql.DB) error {
		nameColumn, err := desktopNameColumn(db)
		if err != nil {
			return err
		}
		row := db.QueryRow(`
SELECT id, title, cwd, updated_at, archived, model, reasoning_effort, first_user_message, `+nameColumn+`
FROM threads
WHERE id = ?
  AND archived = 0
  AND source IN ('cli', 'vscode')
  AND COALESCE(agent_role, '') = ''
  AND cwd NOT LIKE '%/_tmp-codex-thread-latency-%'
  AND cwd NOT LIKE '%/_tmp-codex-appserver-%'
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
LIMIT 1
`, threadID, cronRepoRunPathPattern, teamWorkspacePathPattern, teamWorktreePathPattern, teamWorkspaceWinPattern, teamWorktreeWinPattern)
		record, err := scanPersistedThread(row)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			thread = nil
			return nil
		case err != nil:
			return err
		default:
			thread = record
			return nil
		}
	})
	if err != nil {
		c.logError("query thread by id", err)
		return nil, err
	}
	return thread, nil
}

func (c *SQLiteThreadCatalog) ThreadRolloutPath(threadID string) (string, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return "", nil
	}
	var rolloutPath string
	err := c.readWithRetry("query thread rollout path", func(db *sql.DB) error {
		row := db.QueryRow(`
SELECT rollout_path
FROM threads
WHERE id = ?
  AND archived = 0
  AND source IN ('cli', 'vscode')
  AND COALESCE(agent_role, '') = ''
  AND cwd NOT LIKE '%/_tmp-codex-thread-latency-%'
  AND cwd NOT LIKE '%/_tmp-codex-appserver-%'
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
  AND cwd NOT LIKE ?
LIMIT 1
`, threadID, cronRepoRunPathPattern, teamWorkspacePathPattern, teamWorktreePathPattern, teamWorkspaceWinPattern, teamWorktreeWinPattern)
		var raw string
		switch err := row.Scan(&raw); {
		case errors.Is(err, sql.ErrNoRows):
			rolloutPath = ""
			return nil
		case err != nil:
			return err
		default:
			rolloutPath = strings.TrimSpace(raw)
			return nil
		}
	})
	if err != nil {
		c.logError("query thread rollout path", err)
		return "", err
	}
	return rolloutPath, nil
}

func (c *SQLiteThreadCatalog) logError(scope string, err error) {
	if c == nil || c.logf == nil || err == nil {
		return
	}
	c.logf("codex sqlite thread catalog %s failed: %v", strings.TrimSpace(scope), err)
}

func (c *SQLiteThreadCatalog) readWithRetry(scope string, fn func(*sql.DB) error) error {
	if c == nil || strings.TrimSpace(c.path) == "" {
		if c == nil {
			return fmt.Errorf("missing codex sqlite thread catalog")
		}
		return fmt.Errorf("missing codex sqlite path")
	}
	return sqlitecatalog.ReadWithRetry(c.path, scope, sqlitecatalog.ReadOptions{
		LogPrefix: "codex sqlite thread catalog",
		Logf:      c.logf,
	}, fn)
}

type rowScanner interface {
	Scan(dest ...any) error
}

// Older Codex databases do not have name. Probe on each read so an app upgrade
// can add it without restarting Remote; all access remains read-only.
func desktopNameColumn(db *sql.DB) (string, error) {
	var exists bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('threads') WHERE lower(name) = 'name')").Scan(&exists); err != nil {
		return "", err
	}
	if exists {
		return "name", nil
	}
	return "NULL", nil
}

func scanPersistedThread(scanner rowScanner) (*state.ThreadRecord, error) {
	var (
		threadID         string
		title            string
		cwd              string
		updatedAt        int64
		archived         int64
		model            sql.NullString
		reasoningEffort  sql.NullString
		firstUserMessage sql.NullString
		desktopName      sql.NullString
	)
	if err := scanner.Scan(
		&threadID,
		&title,
		&cwd,
		&updatedAt,
		&archived,
		&model,
		&reasoningEffort,
		&firstUserMessage,
		&desktopName,
	); err != nil {
		return nil, err
	}
	threadID = strings.TrimSpace(threadID)
	if threadID == "" || archived != 0 {
		return nil, nil
	}
	cwd = strings.TrimSpace(cwd)
	if internalProbeWorkspace(cwd) || state.IsInternalTeamWorkspacePath(cwd) {
		return nil, nil
	}
	preview := strings.TrimSpace(firstUserMessage.String)
	title = strings.TrimSpace(title)
	if preview == "" {
		preview = title
	}
	name := strings.TrimSpace(desktopName.String)
	if name == "" {
		name = title
	}
	return &state.ThreadRecord{
		ThreadID:                threadID,
		Name:                    name,
		PersistedName:           strings.TrimSpace(desktopName.String),
		Preview:                 preview,
		FirstUserMessage:        preview,
		CWD:                     cwd,
		ExplicitModel:           strings.TrimSpace(model.String),
		ExplicitReasoningEffort: strings.TrimSpace(reasoningEffort.String),
		Loaded:                  true,
		LastUsedAt:              sqlitecatalog.UnixTimestamp(updatedAt),
	}, nil
}

func internalProbeWorkspace(cwd string) bool {
	if state.IsInternalProbeWorkspacePath(cwd) {
		return true
	}
	base := filepath.Base(filepath.Clean(strings.TrimSpace(cwd)))
	switch {
	case strings.HasPrefix(base, internalProbeThreadPrefix):
		return true
	case strings.HasPrefix(base, internalProbeAppPrefix):
		return true
	default:
		return false
	}
}
