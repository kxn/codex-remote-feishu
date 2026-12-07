package antigravitystate

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/sqlitecatalog"
)

const (
	// AntigravityStateDBEnv overrides the path to Antigravity's read-only conversation summaries SQLite DB.
	AntigravityStateDBEnv = "CODEX_REMOTE_ANTIGRAVITY_STATE_DB"

	defaultGeminiDirName           = ".gemini"
	defaultAntigravityCLIDirName   = "antigravity-cli"
	defaultAntigravityAppDirName   = "antigravity"
	defaultSummariesSQLiteFilename = "conversation_summaries.db"
)

// SQLiteThreadCatalogOptions configures read-only access to Antigravity's local conversation index.
type SQLiteThreadCatalogOptions struct {
	Logf func(string, ...any)
}

// SQLiteThreadCatalog reads Antigravity conversation metadata from conversation_summaries.db in read-only mode.
type SQLiteThreadCatalog struct {
	path string
	logf func(string, ...any)

	mu           sync.Mutex
	schemaWarned bool
}

// NewDefaultSQLiteThreadCatalog opens a read-only catalog if an Antigravity summaries DB exists on disk.
// Missing DB files return (nil, nil) so daemon startup and other backends remain unaffected.
func NewDefaultSQLiteThreadCatalog(configuredPath string, opts SQLiteThreadCatalogOptions) (*SQLiteThreadCatalog, error) {
	path, ok, err := DefaultSQLiteStatePath(configuredPath)
	if err != nil || !ok {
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
		return nil, fmt.Errorf("antigravity sqlite path is a directory: %s", path)
	}
}

// DefaultSQLiteStatePath resolves the read-only conversation_summaries.db location.
func DefaultSQLiteStatePath(configuredPath string) (string, bool, error) {
	if raw := strings.TrimSpace(os.Getenv(AntigravityStateDBEnv)); raw != "" {
		return normalizeConfiguredDBPath(raw)
	}
	if raw := strings.TrimSpace(configuredPath); raw != "" {
		return normalizeConfiguredDBPath(raw)
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", false, err
	}
	cliPath := filepath.Join(home, defaultGeminiDirName, defaultAntigravityCLIDirName, defaultSummariesSQLiteFilename)
	if info, statErr := os.Stat(cliPath); statErr == nil && !info.IsDir() {
		return cliPath, true, nil
	}
	appPath := filepath.Join(home, defaultGeminiDirName, defaultAntigravityAppDirName, defaultSummariesSQLiteFilename)
	if info, statErr := os.Stat(appPath); statErr == nil && !info.IsDir() {
		return appPath, true, nil
	}
	return cliPath, true, nil
}

func normalizeConfiguredDBPath(raw string) (string, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == ":memory:" {
		return "", false, nil
	}
	if strings.HasPrefix(raw, "~"+string(filepath.Separator)) || strings.HasPrefix(raw, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", false, err
		}
		raw = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(raw, "~/"), `~\`))
	}
	return filepath.Clean(raw), true, nil
}

// NewSQLiteThreadCatalog returns a read-only catalog pointing at the supplied SQLite file.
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

// RecentThreads returns top-level non-empty Antigravity conversations ordered by recency.
func (c *SQLiteThreadCatalog) RecentThreads(limit int) ([]state.ThreadRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	queryLimit := sqlitecatalog.QueryLimit(limit)
	var threads []state.ThreadRecord
	err := c.readWithRetry("query recent threads", func(db *sql.DB) error {
		rows, err := db.Query(`
SELECT conversation_id,
       COALESCE(NULLIF(TRIM(title), ''), NULLIF(TRIM(preview), ''), ''),
       last_modified_time,
       workspace_uris
FROM conversation_summaries
WHERE TRIM(COALESCE(parent_conversation_id, '')) = ''
  AND nesting_depth = 0
  AND killed = 0
  AND step_count > 0
  AND TRIM(COALESCE(workspace_uris, '')) NOT IN ('', '[]')
ORDER BY last_modified_time DESC, conversation_id DESC
LIMIT ?
`, queryLimit)
		if err != nil {
			return err
		}
		defer rows.Close()

		local := make([]state.ThreadRecord, 0, limit)
		for rows.Next() {
			thread, scanErr := scanPersistedThread(rows)
			if scanErr != nil {
				return scanErr
			}
			if thread == nil {
				continue
			}
			local = append(local, *thread)
			if len(local) >= limit {
				break
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		threads = local
		return nil
	})
	if err != nil {
		if c.handleSchemaDriftError("query recent threads", err) {
			return nil, nil
		}
		c.logError("query recent threads", err)
		return nil, err
	}
	return threads, nil
}

// RecentWorkspaces returns recently active workspace directories indexed by Antigravity.
func (c *SQLiteThreadCatalog) RecentWorkspaces(limit int) (map[string]time.Time, error) {
	if limit <= 0 {
		limit = 200
	}
	queryLimit := sqlitecatalog.QueryLimit(limit)
	var workspaces map[string]time.Time
	err := c.readWithRetry("query recent workspaces", func(db *sql.DB) error {
		rows, err := db.Query(`
SELECT last_modified_time, workspace_uris
FROM conversation_summaries
WHERE TRIM(COALESCE(parent_conversation_id, '')) = ''
  AND nesting_depth = 0
  AND killed = 0
  AND step_count > 0
  AND TRIM(COALESCE(workspace_uris, '')) NOT IN ('', '[]')
ORDER BY last_modified_time DESC, conversation_id DESC
LIMIT ?
`, queryLimit)
		if err != nil {
			return err
		}
		defer rows.Close()

		local := map[string]time.Time{}
		for rows.Next() {
			var rawModified any
			var workspaceURIs string
			if err := rows.Scan(&rawModified, &workspaceURIs); err != nil {
				return err
			}
			workspaceKey := resolveAntigravityWorkspaceKey(workspaceURIs)
			if workspaceKey == "" || state.IsInternalTeamWorkspacePath(workspaceKey) || state.IsInternalProbeWorkspacePath(workspaceKey) {
				continue
			}
			lastUsedAt := parseAntigravityTimestamp(rawModified)
			if current, ok := local[workspaceKey]; !ok || lastUsedAt.After(current) {
				local[workspaceKey] = lastUsedAt
			}
			if len(local) >= limit {
				break
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		workspaces = local
		return nil
	})
	if err != nil {
		if c.handleSchemaDriftError("query recent workspaces", err) {
			return nil, nil
		}
		c.logError("query recent workspaces", err)
		return nil, err
	}
	return workspaces, nil
}

// ThreadByID looks up a single conversation by ID if it qualifies as a resumable top-level thread.
func (c *SQLiteThreadCatalog) ThreadByID(threadID string) (*state.ThreadRecord, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil, nil
	}
	var thread *state.ThreadRecord
	err := c.readWithRetry("query thread by id", func(db *sql.DB) error {
		row := db.QueryRow(`
SELECT conversation_id,
       COALESCE(NULLIF(TRIM(title), ''), NULLIF(TRIM(preview), ''), ''),
       last_modified_time,
       workspace_uris
FROM conversation_summaries
WHERE conversation_id = ?
  AND TRIM(COALESCE(parent_conversation_id, '')) = ''
  AND nesting_depth = 0
  AND killed = 0
  AND step_count > 0
  AND TRIM(COALESCE(workspace_uris, '')) NOT IN ('', '[]')
LIMIT 1
`, threadID)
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
		if c.handleSchemaDriftError("query thread by id", err) {
			return nil, nil
		}
		c.logError("query thread by id", err)
		return nil, err
	}
	return thread, nil
}

func (c *SQLiteThreadCatalog) readWithRetry(scope string, fn func(*sql.DB) error) error {
	if c == nil {
		return fmt.Errorf("missing antigravity sqlite thread catalog")
	}
	if strings.TrimSpace(c.path) == "" {
		return fmt.Errorf("missing antigravity sqlite path")
	}
	return sqlitecatalog.ReadWithRetry(c.path, scope, sqlitecatalog.ReadOptions{
		BusyTimeoutMS: sqlitecatalog.DefaultBusyTimeoutMS,
		LogPrefix:     "antigravity sqlite thread catalog",
		Logf:          c.logf,
	}, fn)
}

func (c *SQLiteThreadCatalog) handleSchemaDriftError(scope string, err error) bool {
	if !sqlitecatalog.IsSchemaDriftError(err) {
		return false
	}
	c.mu.Lock()
	warned := c.schemaWarned
	c.schemaWarned = true
	c.mu.Unlock()
	if !warned && c.logf != nil {
		c.logf("antigravity sqlite thread catalog %s schema mismatch (degrading to empty): %v", strings.TrimSpace(scope), err)
	}
	return true
}

func (c *SQLiteThreadCatalog) logError(scope string, err error) {
	if c == nil || c.logf == nil || err == nil {
		return
	}
	c.logf("antigravity sqlite thread catalog %s failed: %v", strings.TrimSpace(scope), err)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanPersistedThread(scanner rowScanner) (*state.ThreadRecord, error) {
	var (
		threadID      string
		title         string
		rawModified   any
		workspaceURIs string
	)
	if err := scanner.Scan(&threadID, &title, &rawModified, &workspaceURIs); err != nil {
		return nil, err
	}
	threadID = strings.TrimSpace(threadID)
	workspaceKey := resolveAntigravityWorkspaceKey(workspaceURIs)
	if threadID == "" || workspaceKey == "" || state.IsInternalTeamWorkspacePath(workspaceKey) || state.IsInternalProbeWorkspacePath(workspaceKey) {
		return nil, nil
	}
	title = strings.TrimSpace(title)
	return &state.ThreadRecord{
		ThreadID:      threadID,
		Name:          title,
		Preview:       title,
		WorkspaceKey:  workspaceKey,
		CWD:           workspaceKey,
		State:         string(agentproto.ThreadRuntimeStatusTypeNotLoaded),
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded},
		Loaded:        false,
		Archived:      false,
		LastUsedAt:    parseAntigravityTimestamp(rawModified),
	}, nil
}

func resolveAntigravityWorkspaceKey(rawJSON string) string {
	rawJSON = strings.TrimSpace(rawJSON)
	if rawJSON == "" || rawJSON == "[]" {
		return ""
	}
	var uris []string
	if err := json.Unmarshal([]byte(rawJSON), &uris); err != nil {
		return ""
	}
	for _, entry := range uris {
		if path := parseAntigravityWorkspaceURI(entry); path != "" {
			if key := state.ResolveWorkspaceKey(path); key != "" {
				return key
			}
		}
	}
	return ""
}

func parseAntigravityWorkspaceURI(rawURI string) string {
	rawURI = strings.TrimSpace(rawURI)
	if rawURI == "" {
		return ""
	}
	if !strings.Contains(rawURI, "://") {
		if sqlitecatalog.AllowedWorkspacePath(rawURI) {
			return rawURI
		}
		return ""
	}
	parsed, err := url.Parse(rawURI)
	if err != nil || !strings.EqualFold(parsed.Scheme, "file") {
		return ""
	}
	pathPart := parsed.Path
	if host := strings.TrimSpace(parsed.Host); host != "" && !strings.EqualFold(host, "localhost") {
		unc := "//" + host + pathPart
		if sqlitecatalog.AllowedWorkspacePath(unc) {
			return filepath.FromSlash(unc)
		}
		return ""
	}
	if len(pathPart) >= 4 && pathPart[0] == '/' && state.IsWindowsVolumePath(pathPart[1:]) {
		pathPart = pathPart[1:]
	}
	if !sqlitecatalog.AllowedWorkspacePath(pathPart) {
		return ""
	}
	return pathPart
}

func parseAntigravityTimestamp(value any) time.Time {
	switch typed := value.(type) {
	case nil:
		return time.Time{}
	case time.Time:
		if typed.Year() <= 1 {
			return time.Time{}
		}
		return typed.UTC()
	case int64:
		return sqlitecatalog.UnixTimestamp(typed)
	case float64:
		return sqlitecatalog.UnixTimestamp(int64(typed))
	case []byte:
		return parseAntigravityTimestampString(string(typed))
	case string:
		return parseAntigravityTimestampString(typed)
	default:
		return parseAntigravityTimestampString(fmt.Sprint(typed))
	}
}

func parseAntigravityTimestampString(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return sqlitecatalog.UnixTimestamp(n)
	}
	layouts := []string{
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		time.RFC3339,
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, raw); err == nil {
			if parsed.Year() <= 1 {
				return time.Time{}
			}
			return parsed.UTC()
		}
	}
	return time.Time{}
}
