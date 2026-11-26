package daemon

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/kxn/codex-remote-feishu/internal/antigravitystate"
	"github.com/kxn/codex-remote-feishu/internal/codexstate"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/threadcatalogcontract"
	"github.com/kxn/codex-remote-feishu/internal/opencodestate"
)

func TestDaemonPersistedThreadCatalogDoesNotExposeCodexRowsToOpenCode(t *testing.T) {
	dbPath := createDaemonCodexThreadCatalogTestDB(t)
	catalog := &daemonPersistedThreadCatalog{
		codex: codexstate.NewSQLiteThreadCatalog(dbPath, codexstate.SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}}),
	}

	codexThreads, err := catalog.RecentThreadsForBackend(agentproto.BackendCodex, 10)
	if err != nil {
		t.Fatalf("codex recent threads: %v", err)
	}
	if len(codexThreads) != 1 || codexThreads[0].ThreadID != "codex-thread-1" {
		t.Fatalf("expected codex catalog to contain fixture thread, got %#v", codexThreads)
	}

	opencodeThreads, err := catalog.RecentThreadsForBackend(agentproto.BackendOpenCode, 10)
	if err != nil {
		t.Fatalf("opencode recent threads: %v", err)
	}
	if len(opencodeThreads) != 0 {
		t.Fatalf("opencode must not read codex persisted threads, got %#v", opencodeThreads)
	}
	opencodeWorkspaces, err := catalog.RecentWorkspacesForBackend(agentproto.BackendOpenCode, 10)
	if err != nil {
		t.Fatalf("opencode recent workspaces: %v", err)
	}
	if len(opencodeWorkspaces) != 0 {
		t.Fatalf("opencode must not read codex persisted workspaces, got %#v", opencodeWorkspaces)
	}
	thread, err := catalog.ThreadByIDForBackend(agentproto.BackendOpenCode, "codex-thread-1")
	if err != nil {
		t.Fatalf("opencode thread by id: %v", err)
	}
	if thread != nil {
		t.Fatalf("opencode must not resolve codex persisted thread by id, got %#v", thread)
	}
}

func TestDaemonPersistedThreadCatalogExposesOpenCodeRowsOnlyToOpenCode(t *testing.T) {
	dbPath := createDaemonOpenCodeThreadCatalogTestDB(t)
	catalog := &daemonPersistedThreadCatalog{
		opencode: opencodestate.NewSQLiteThreadCatalog(dbPath, opencodestate.SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}}),
	}

	opencodeThreads, err := catalog.RecentThreadsForBackend(agentproto.BackendOpenCode, 10)
	if err != nil {
		t.Fatalf("opencode recent threads: %v", err)
	}
	if len(opencodeThreads) != 1 || opencodeThreads[0].ThreadID != "opencode-session-1" {
		t.Fatalf("expected opencode catalog to contain fixture session, got %#v", opencodeThreads)
	}

	codexThreads, err := catalog.RecentThreadsForBackend(agentproto.BackendCodex, 10)
	if err != nil {
		t.Fatalf("codex recent threads: %v", err)
	}
	if len(codexThreads) != 0 {
		t.Fatalf("codex must not read opencode persisted threads, got %#v", codexThreads)
	}

	opencodeWorkspaces, err := catalog.RecentWorkspacesForBackend(agentproto.BackendOpenCode, 10)
	if err != nil {
		t.Fatalf("opencode recent workspaces: %v", err)
	}
	if len(opencodeWorkspaces) != 1 {
		t.Fatalf("expected opencode workspaces, got %#v", opencodeWorkspaces)
	}
	thread, err := catalog.ThreadByIDForBackend(agentproto.BackendOpenCode, "opencode-session-1")
	if err != nil {
		t.Fatalf("opencode thread by id: %v", err)
	}
	if thread == nil || thread.ThreadID != "opencode-session-1" {
		t.Fatalf("expected opencode thread by id, got %#v", thread)
	}
}

func createDaemonCodexThreadCatalogTestDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state_5.sqlite")
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open test sqlite: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`
CREATE TABLE threads (
	id TEXT PRIMARY KEY,
	rollout_path TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	source TEXT NOT NULL,
	model_provider TEXT NOT NULL,
	cwd TEXT NOT NULL,
	title TEXT NOT NULL,
	sandbox_policy TEXT NOT NULL,
	approval_mode TEXT NOT NULL,
	tokens_used INTEGER NOT NULL DEFAULT 0,
	has_user_event INTEGER NOT NULL DEFAULT 0,
	archived INTEGER NOT NULL DEFAULT 0,
	archived_at INTEGER,
	git_sha TEXT,
	git_branch TEXT,
	git_origin_url TEXT,
	cli_version TEXT NOT NULL DEFAULT '',
	first_user_message TEXT NOT NULL DEFAULT '',
	agent_nickname TEXT,
	agent_role TEXT,
	memory_mode TEXT NOT NULL DEFAULT 'enabled',
	model TEXT,
	reasoning_effort TEXT,
	agent_path TEXT
)`); err != nil {
		t.Fatalf("create threads table: %v", err)
	}
	workspace := filepath.Join(t.TempDir(), "repo")
	if _, err := db.Exec(`
INSERT INTO threads (
	id, rollout_path, created_at, updated_at, source, model_provider, cwd, title, sandbox_policy, approval_mode,
	tokens_used, has_user_event, archived, cli_version, first_user_message, memory_mode, model, reasoning_effort, agent_role
) VALUES (?, ?, 0, 1775710100, 'cli', 'openai', ?, 'Codex fixture', 'workspace-write', 'never', 0, 0, 0, '', 'fixture preview', 'enabled', 'gpt-5.5', 'high', '')
`, "codex-thread-1", filepath.Join(workspace, "codex-thread-1.jsonl"), workspace); err != nil {
		t.Fatalf("insert thread: %v", err)
	}
	return dbPath
}

func createDaemonOpenCodeThreadCatalogTestDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "opencode.db")
	workspace := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open test sqlite: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`
CREATE TABLE project (
	id TEXT PRIMARY KEY,
	worktree TEXT NOT NULL,
	name TEXT,
	time_created INTEGER NOT NULL,
	time_updated INTEGER NOT NULL,
	sandboxes TEXT NOT NULL DEFAULT '[]'
);
CREATE TABLE session (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL,
	workspace_id TEXT,
	parent_id TEXT,
	slug TEXT NOT NULL,
	directory TEXT NOT NULL,
	path TEXT,
	title TEXT NOT NULL,
	version TEXT NOT NULL,
	metadata TEXT,
	model TEXT,
	time_created INTEGER NOT NULL,
	time_updated INTEGER NOT NULL,
	time_archived INTEGER
);
INSERT INTO project (id, worktree, name, time_created, time_updated)
VALUES ('proj-opencode', ?, 'OpenCode', 1700000000000, 1700000000000);
INSERT INTO session (id, project_id, parent_id, slug, directory, title, version, time_created, time_updated, time_archived)
VALUES ('opencode-session-1', 'proj-opencode', NULL, 'one', ?, 'OpenCode session', '1.0.0', 1700000000000, 1700000000000, NULL);
`, workspace, workspace); err != nil {
		t.Fatalf("create opencode schema: %v", err)
	}
	return dbPath
}

func TestDaemonPersistedThreadCatalogReadsDesktopNamesByID(t *testing.T) {
	dbPath := createDaemonCodexThreadCatalogTestDB(t)
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("ALTER TABLE threads ADD COLUMN NaMe TEXT"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE threads SET name = '桌面新名' WHERE id = 'codex-thread-1'"); err != nil {
		t.Fatal(err)
	}
	var catalog threadcatalogcontract.ExplicitThreadNameCatalog = &daemonPersistedThreadCatalog{
		codex: codexstate.NewSQLiteThreadCatalog(dbPath, codexstate.SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}}),
	}
	names, err := catalog.ExplicitThreadNames([]string{"codex-thread-1", "not-found"})
	if err != nil || len(names) != 1 || names["codex-thread-1"] != "桌面新名" {
		t.Fatalf("daemon catalog must expose fresh batch names: %v, %v", names, err)
	}
}

func TestDaemonPersistedThreadCatalogExposesAntigravityRowsOnlyToAntigravity(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "conversation_summaries.db")
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open test sqlite: %v", err)
	}
	defer db.Close()
	workspace := filepath.ToSlash(filepath.Join(t.TempDir(), "agy-repo"))
	if _, err := db.Exec(`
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
);
INSERT INTO conversation_summaries (conversation_id, title, preview, step_count, last_modified_time, workspace_uris, parent_conversation_id, nesting_depth, killed, app_data_dir)
VALUES ('agy-sess-1', 'Agy Task', 'Preview text', 4, '2026-11-27 06:00:00+00:00', ?, '', 0, 0, 'antigravity-cli');
`, `["file://`+workspace+`"]`); err != nil {
		t.Fatalf("create antigravity schema: %v", err)
	}

	catalog := &daemonPersistedThreadCatalog{
		antigravity: antigravitystate.NewSQLiteThreadCatalog(dbPath, antigravitystate.SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}}),
	}
	agyThreads, err := catalog.RecentThreadsForBackend(agentproto.BackendAntigravity, 10)
	if err != nil || len(agyThreads) != 1 || agyThreads[0].ThreadID != "agy-sess-1" {
		t.Fatalf("RecentThreadsForBackend(antigravity) = %#v err=%v", agyThreads, err)
	}
	agyWorkspaces, err := catalog.RecentWorkspacesForBackend(agentproto.BackendAntigravity, 10)
	if err != nil || len(agyWorkspaces) != 1 {
		t.Fatalf("RecentWorkspacesForBackend(antigravity) = %#v err=%v", agyWorkspaces, err)
	}
	thread, err := catalog.ThreadByIDForBackend(agentproto.BackendAntigravity, "agy-sess-1")
	if err != nil || thread == nil || thread.ThreadID != "agy-sess-1" {
		t.Fatalf("ThreadByIDForBackend(antigravity) = %#v err=%v", thread, err)
	}
	if other, err := catalog.RecentThreadsForBackend(agentproto.BackendOpenCode, 10); err != nil || len(other) != 0 {
		t.Fatalf("opencode must not read antigravity threads, got %#v err=%v", other, err)
	}
}

func TestNewDaemonPersistedThreadCatalogUsesConfiguredAntigravityStateDBPath(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv(antigravitystate.AntigravityStateDBEnv, "")

	dbPath := filepath.Join(t.TempDir(), "custom_summaries.db")
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open test sqlite: %v", err)
	}
	workspace := filepath.ToSlash(filepath.Join(t.TempDir(), "agy-custom-repo"))
	if _, err := db.Exec(`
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
);
INSERT INTO conversation_summaries (conversation_id, title, preview, step_count, last_modified_time, workspace_uris, parent_conversation_id, nesting_depth, killed, app_data_dir)
VALUES ('agy-custom-1', 'Custom DB Task', 'Custom preview', 2, '2026-11-27 07:00:00+00:00', ?, '', 0, 0, 'antigravity-cli');
`, `["file://`+workspace+`"]`); err != nil {
		_ = db.Close()
		t.Fatalf("create antigravity schema: %v", err)
	}
	_ = db.Close()

	catalog, err := newDaemonPersistedThreadCatalog(dbPath, func(string, ...any) {})
	if err != nil {
		t.Fatalf("newDaemonPersistedThreadCatalog: %v", err)
	}
	threads, err := catalog.RecentThreadsForBackend(agentproto.BackendAntigravity, 10)
	if err != nil || len(threads) != 1 || threads[0].ThreadID != "agy-custom-1" {
		t.Fatalf("expected custom stateDbPath row, got %#v err=%v", threads, err)
	}
}
