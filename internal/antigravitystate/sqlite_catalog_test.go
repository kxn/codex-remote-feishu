package antigravitystate

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func createTestSummariesDB(t *testing.T, dbPath string, ddl string, execSQL func(*sql.DB)) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL;`); err != nil {
		t.Fatalf("enable wal: %v", err)
	}
	if _, err := db.Exec(ddl); err != nil {
		t.Fatalf("exec ddl: %v", err)
	}
	if execSQL != nil {
		execSQL(db)
	}
}

const realSummariesDDL = `
CREATE TABLE conversation_summaries (
	conversation_id TEXT PRIMARY KEY,
	title TEXT NOT NULL DEFAULT "",
	preview TEXT NOT NULL DEFAULT "",
	step_count INTEGER NOT NULL DEFAULT 0,
	last_modified_time DATETIME NOT NULL,
	workspace_uris TEXT NOT NULL,
	parent_conversation_id TEXT NOT NULL DEFAULT "",
	nesting_depth INTEGER NOT NULL DEFAULT 0,
	killed NUMERIC NOT NULL DEFAULT false,
	app_data_dir TEXT NOT NULL DEFAULT ""
);`

func TestSQLiteThreadCatalogReadOnlyQueriesAndFilters(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "conversation_summaries.db")
	createTestSummariesDB(t, dbPath, realSummariesDDL, func(db *sql.DB) {
		rows := []struct {
			id, title, preview string
			steps              int
			modified, uris     string
			parent             string
			depth, killed      int
			appDir             string
		}{
			// Valid top-level CLI session with title
			{"sess-cli-1", "CLI Task", "Preview fallback", 12, "2026-11-26 22:20:44.228319448+00:00", `["file:///tmp/ws-alpha"]`, "", 0, 0, "antigravity-cli"},
			// Valid IDE session without title -> should fallback to preview & URL-decode path
			{"sess-ide-2", "", "Web UI Audit", 81, "2026-11-25 10:00:00+00:00", `["file:///tmp/my%20ws"]`, "", 0, 0, "antigravity"},
			// Windows file URI format
			{"sess-win-3", "Win Session", "", 5, "2026-11-24T08:00:00Z", `["file:///C:/Projects/demo"]`, "", 0, 0, "antigravity-cli"},
			// Filtered: subagent via parent_conversation_id
			{"sess-sub-parent", "Subagent", "", 9, "2026-11-26 23:00:00+00:00", `["file:///tmp/ws-alpha"]`, "sess-cli-1", 0, 0, "antigravity-cli"},
			// Filtered: subagent via nesting_depth
			{"sess-sub-depth", "Nested", "", 9, "2026-11-26 23:00:00+00:00", `["file:///tmp/ws-alpha"]`, "", 1, 0, "antigravity-cli"},
			// Filtered: killed session
			{"sess-killed", "Killed", "", 9, "2026-11-26 23:00:00+00:00", `["file:///tmp/ws-alpha"]`, "", 0, 1, "antigravity-cli"},
			// Filtered: zero steps
			{"sess-empty", "Empty", "", 0, "0001-01-01 00:00:00+00:00", `["file:///tmp/ws-alpha"]`, "", 0, 0, "antigravity-cli"},
			// Filtered: empty workspace_uris
			{"sess-no-ws", "No WS", "", 3, "2026-11-26 23:00:00+00:00", `[]`, "", 0, 0, "antigravity-cli"},
			// Filtered: internal AI team workspace
			{"sess-team-ws", "AI 团队协作唤醒简报", "", 5, "2026-11-26 23:30:00+00:00", `["file:///data/dl/.local/state/codex-remote/team-workspaces/proj_1/role_1"]`, "", 0, 0, "antigravity-cli"},
		}
		for _, r := range rows {
			if _, err := db.Exec(`
INSERT INTO conversation_summaries
(conversation_id, title, preview, step_count, last_modified_time, workspace_uris, parent_conversation_id, nesting_depth, killed, app_data_dir)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				r.id, r.title, r.preview, r.steps, r.modified, r.uris, r.parent, r.depth, r.killed, r.appDir); err != nil {
				t.Fatalf("insert row %s: %v", r.id, err)
			}
		}
	})

	catalog := NewSQLiteThreadCatalog(dbPath, SQLiteThreadCatalogOptions{Logf: t.Logf})
	threads, err := catalog.RecentThreads(10)
	if err != nil {
		t.Fatalf("RecentThreads: %v", err)
	}
	if len(threads) != 3 {
		t.Fatalf("expected 3 top-level threads, got %d: %+v", len(threads), threads)
	}
	if threads[0].ThreadID != "sess-cli-1" || threads[0].Name != "CLI Task" || threads[0].CWD != "/tmp/ws-alpha" {
		t.Fatalf("unexpected thread[0]: %+v", threads[0])
	}
	if threads[1].ThreadID != "sess-ide-2" || threads[1].Name != "Web UI Audit" || threads[1].CWD != "/tmp/my ws" {
		t.Fatalf("unexpected thread[1]: %+v", threads[1])
	}
	if threads[2].ThreadID != "sess-win-3" || threads[2].CWD != "C:/Projects/demo" {
		t.Fatalf("unexpected thread[2]: %+v", threads[2])
	}
	wantT0 := time.Date(2026, 11, 26, 22, 20, 44, 228319448, time.UTC)
	if !threads[0].LastUsedAt.Equal(wantT0) {
		t.Fatalf("LastUsedAt = %v, want %v", threads[0].LastUsedAt, wantT0)
	}

	workspaces, err := catalog.RecentWorkspaces(10)
	if err != nil {
		t.Fatalf("RecentWorkspaces: %v", err)
	}
	if len(workspaces) != 3 || !workspaces["/tmp/ws-alpha"].Equal(wantT0) {
		t.Fatalf("unexpected workspaces: %+v", workspaces)
	}

	found, err := catalog.ThreadByID("sess-ide-2")
	if err != nil || found == nil || found.Name != "Web UI Audit" {
		t.Fatalf("ThreadByID(sess-ide-2) = %+v, err=%v", found, err)
	}
	filteredOut, err := catalog.ThreadByID("sess-sub-parent")
	if err != nil || filteredOut != nil {
		t.Fatalf("ThreadByID(sess-sub-parent) should be filtered out, got %+v, err=%v", filteredOut, err)
	}
}

func TestDefaultSQLiteThreadCatalogMissingAndFallbackAndSchemaDrift(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(AntigravityStateDBEnv, "")

	missing, err := NewDefaultSQLiteThreadCatalog("", SQLiteThreadCatalogOptions{Logf: t.Logf})
	if err != nil || missing != nil {
		t.Fatalf("expected (nil, nil) for missing db, got (%v, %v)", missing, err)
	}

	driftDB := filepath.Join(t.TempDir(), "drift.db")
	createTestSummariesDB(t, driftDB, `CREATE TABLE something_else (id TEXT);`, nil)
	var logs []string
	driftCatalog := NewSQLiteThreadCatalog(driftDB, SQLiteThreadCatalogOptions{
		Logf: func(format string, args ...any) {
			logs = append(logs, format)
		},
	})
	threads, err := driftCatalog.RecentThreads(5)
	if err != nil || len(threads) != 0 {
		t.Fatalf("expected graceful empty degradation on schema drift, got (%v, %v)", threads, err)
	}
	_, err = driftCatalog.RecentWorkspaces(5)
	if err != nil {
		t.Fatalf("RecentWorkspaces schema drift err=%v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected warning logged once on schema drift, got %d", len(logs))
	}
	if !strings.Contains(logs[0], "schema mismatch") {
		t.Fatalf("unexpected log message: %q", logs[0])
	}
}
