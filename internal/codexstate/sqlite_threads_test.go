package codexstate

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/sqlitecatalog"
	"github.com/kxn/codex-remote-feishu/internal/testutil"
)

func TestSQLiteThreadCatalogRecentThreadsReturnsSortedNonArchivedRows(t *testing.T) {
	dbPath := createThreadCatalogTestDB(t)
	catalog := NewSQLiteThreadCatalog(dbPath, SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}})

	threads, err := catalog.RecentThreads(2)
	if err != nil {
		t.Fatalf("recent threads: %v", err)
	}
	if len(threads) != 2 {
		t.Fatalf("expected 2 threads, got %#v", threads)
	}
	if threads[0].ThreadID != "thread-3" || threads[1].ThreadID != "thread-1" {
		t.Fatalf("unexpected recent thread order: %#v", threads)
	}
	if threads[0].Preview != "第三条消息" || threads[0].ExplicitModel != "gpt-5.5" || threads[0].ExplicitReasoningEffort != "high" {
		t.Fatalf("unexpected mapped metadata: %#v", threads[0])
	}
	if !threads[0].Loaded {
		t.Fatalf("expected persisted thread to be marked loaded, got %#v", threads[0])
	}
	if want := time.Unix(1775710200, 0).UTC(); !threads[0].LastUsedAt.Equal(want) {
		t.Fatalf("unexpected updated_at mapping: got %v want %v", threads[0].LastUsedAt, want)
	}
}

func TestSQLiteThreadCatalogThreadByIDReturnsSingleMappedThread(t *testing.T) {
	dbPath := createThreadCatalogTestDB(t)
	catalog := NewSQLiteThreadCatalog(dbPath, SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}})

	thread, err := catalog.ThreadByID("thread-1")
	if err != nil {
		t.Fatalf("thread by id: %v", err)
	}
	if thread == nil {
		t.Fatal("expected thread")
	}
	if thread.ThreadID != "thread-1" || thread.Name != "修复登录流程" || thread.Preview != "第一条消息" || thread.CWD != testutil.WorkspacePath("data", "dl", "droid") {
		t.Fatalf("unexpected thread mapping: %#v", thread)
	}
}

func TestSQLiteThreadCatalogPrefersRenamedNameColumn(t *testing.T) {
	dbPath := createThreadCatalogTestDB(t)
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`ALTER TABLE threads ADD COLUMN name TEXT`); err != nil {
		t.Fatalf("alter table add name: %v", err)
	}
	if _, err := db.Exec(`UPDATE threads SET name = '自定义重命名会话' WHERE id = 'thread-1'`); err != nil {
		t.Fatalf("update thread name: %v", err)
	}

	catalog := NewSQLiteThreadCatalog(dbPath, SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}})
	thread, err := catalog.ThreadByID("thread-1")
	if err != nil {
		t.Fatalf("thread by id: %v", err)
	}
	if thread == nil {
		t.Fatal("expected thread")
	}
	if thread.Name != "自定义重命名会话" {
		t.Fatalf("expected thread name %q, got %q", "自定义重命名会话", thread.Name)
	}

	recent, err := catalog.RecentThreads(10)
	if err != nil {
		t.Fatalf("recent threads: %v", err)
	}
	var found bool
	for _, th := range recent {
		if th.ThreadID == "thread-1" {
			found = true
			if th.Name != "自定义重命名会话" {
				t.Fatalf("expected recent thread name %q, got %q", "自定义重命名会话", th.Name)
			}
		}
	}
	if !found {
		t.Fatal("thread-1 not found in recent threads")
	}
}

func TestSQLiteThreadCatalogThreadByIDSkipsFilteredRows(t *testing.T) {
	dbPath := createThreadCatalogTestDB(t)
	catalog := NewSQLiteThreadCatalog(dbPath, SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}})

	for _, threadID := range []string{"thread-exec", "thread-subagent", "thread-probe", "thread-mcp", "thread-cron"} {
		thread, err := catalog.ThreadByID(threadID)
		if err != nil {
			t.Fatalf("thread by id %s: %v", threadID, err)
		}
		if thread != nil {
			t.Fatalf("expected filtered thread %s to stay hidden, got %#v", threadID, thread)
		}
	}
}

func TestSQLiteThreadCatalogThreadRolloutPathReturnsStoredPath(t *testing.T) {
	dbPath := createThreadCatalogTestDB(t)
	catalog := NewSQLiteThreadCatalog(dbPath, SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}})

	rolloutPath, err := catalog.ThreadRolloutPath("thread-1")
	if err != nil {
		t.Fatalf("thread rollout path: %v", err)
	}
	if rolloutPath != filepath.Join(testutil.WorkspacePath("data", "dl", "droid"), "thread-1.jsonl") {
		t.Fatalf("unexpected rollout path: %q", rolloutPath)
	}
}

func TestSQLiteThreadCatalogRecentWorkspacesReturnsAggregatedRows(t *testing.T) {
	dbPath := createThreadCatalogTestDB(t)
	catalog := NewSQLiteThreadCatalog(dbPath, SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}})

	workspaces, err := catalog.RecentWorkspaces(10)
	if err != nil {
		t.Fatalf("recent workspaces: %v", err)
	}
	if len(workspaces) != 2 {
		t.Fatalf("expected 2 workspaces, got %#v", workspaces)
	}
	if got := workspaces[testutil.WorkspacePath("data", "dl", "web")]; !got.Equal(time.Unix(1775710200, 0).UTC()) {
		t.Fatalf("unexpected web workspace timestamp: %v", got)
	}
	if got := workspaces[testutil.WorkspacePath("data", "dl", "droid")]; !got.Equal(time.Unix(1775710100, 0).UTC()) {
		t.Fatalf("unexpected droid workspace timestamp: %v", got)
	}
}

func TestIsSQLiteBusyError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{err: nil, want: false},
		{err: errors.New("database is locked"), want: true},
		{err: errors.New("SQLITE_BUSY: database table is locked"), want: true},
		{err: errors.New("permission denied"), want: false},
	} {
		if got := sqlitecatalog.IsBusyError(tc.err); got != tc.want {
			t.Fatalf("isSQLiteBusyError(%v)=%v want=%v", tc.err, got, tc.want)
		}
	}
}

func TestNewDefaultSQLiteThreadCatalogReturnsNilWhenStateFileMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows: os.UserHomeDir() reads USERPROFILE
	t.Setenv("CODEX_HOME", "")

	catalog, err := NewDefaultSQLiteThreadCatalog(SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatalf("new default catalog: %v", err)
	}
	if catalog != nil {
		t.Fatalf("expected nil catalog when state file is missing, got %#v", catalog)
	}
}

func TestDefaultSQLiteThreadCatalogHonorsCodexHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	homeCodexDir := filepath.Join(home, defaultCodexStateDir)
	if err := os.MkdirAll(homeCodexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	homeDB := filepath.Join(homeCodexDir, defaultCodexSQLiteFilename)
	seedSingleThreadCatalogDB(t, homeDB, "thread-from-home", testutil.WorkspacePath("data", "dl", "home-proj"))

	customCodexDir := filepath.Join(t.TempDir(), "custom-codex")
	if err := os.MkdirAll(customCodexDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Custom CODEX_HOME without state_5.sqlite must not fall back to $HOME/.codex.
	t.Setenv("CODEX_HOME", customCodexDir)
	missingCatalog, err := NewDefaultSQLiteThreadCatalog(SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatalf("new default catalog without sqlite in CODEX_HOME: %v", err)
	}
	if missingCatalog != nil {
		t.Fatalf("expected nil catalog when CODEX_HOME has no sqlite file, got %#v", missingCatalog)
	}

	// Populated custom CODEX_HOME reads its own state_5.sqlite instead of $HOME/.codex.
	customDB := filepath.Join(customCodexDir, defaultCodexSQLiteFilename)
	seedSingleThreadCatalogDB(t, customDB, "thread-from-custom", testutil.WorkspacePath("data", "dl", "custom-proj"))
	customCatalog, err := NewDefaultSQLiteThreadCatalog(SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}})
	if err != nil || customCatalog == nil {
		t.Fatalf("expected custom catalog, got catalog=%v err=%v", customCatalog, err)
	}
	threads, err := customCatalog.RecentThreads(10)
	if err != nil {
		t.Fatalf("custom recent threads: %v", err)
	}
	if len(threads) != 1 || threads[0].ThreadID != "thread-from-custom" {
		t.Fatalf("expected thread from CODEX_HOME, got %#v", threads)
	}

	// Unset CODEX_HOME falls back to $HOME/.codex/state_5.sqlite.
	t.Setenv("CODEX_HOME", "")
	fallbackCatalog, err := NewDefaultSQLiteThreadCatalog(SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}})
	if err != nil || fallbackCatalog == nil {
		t.Fatalf("expected fallback catalog, got catalog=%v err=%v", fallbackCatalog, err)
	}
	fallbackThreads, err := fallbackCatalog.RecentThreads(10)
	if err != nil {
		t.Fatalf("fallback recent threads: %v", err)
	}
	if len(fallbackThreads) != 1 || fallbackThreads[0].ThreadID != "thread-from-home" {
		t.Fatalf("expected thread from $HOME/.codex, got %#v", fallbackThreads)
	}

	// Non-directory CODEX_HOME must fail explicitly.
	nonDirFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(nonDirFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", nonDirFile)
	if _, err := NewDefaultSQLiteThreadCatalog(SQLiteThreadCatalogOptions{Logf: func(string, ...any) {}}); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("expected not-a-directory error for file CODEX_HOME, got %v", err)
	}
}

func seedSingleThreadCatalogDB(t *testing.T, dbPath, threadID, cwd string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open sqlite %s: %v", dbPath, err)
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
	if _, err := db.Exec(`
INSERT INTO threads (
	id, rollout_path, created_at, updated_at, source, model_provider, cwd, title, sandbox_policy, approval_mode,
	tokens_used, has_user_event, archived, cli_version, first_user_message, memory_mode, model, reasoning_effort, agent_role
) VALUES (?, ?, 0, 1775710100, 'cli', 'openai', ?, 'Title', 'workspace-write', 'never', 0, 0, 0, '', 'hello', 'enabled', 'gpt-5.5', 'medium', '')
`, threadID, filepath.Join(cwd, threadID+".jsonl"), cwd); err != nil {
		t.Fatalf("insert thread %s: %v", threadID, err)
	}
}

func createThreadCatalogTestDB(t *testing.T) string {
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
	insert := `
INSERT INTO threads (
	id, rollout_path, created_at, updated_at, source, model_provider, cwd, title, sandbox_policy, approval_mode,
	tokens_used, has_user_event, archived, cli_version, first_user_message, memory_mode, model, reasoning_effort, agent_role
) VALUES (?, ?, 0, ?, ?, 'openai', ?, ?, 'workspace-write', 'never', 0, 0, ?, '', ?, 'enabled', ?, ?, ?)
`
	rows := []struct {
		id        string
		updatedAt int64
		source    string
		cwd       string
		title     string
		archived  int
		preview   string
		model     string
		reasoning string
		agentRole string
	}{
		{id: "thread-1", updatedAt: 1775710100, source: "cli", cwd: testutil.WorkspacePath("data", "dl", "droid"), title: "修复登录流程", archived: 0, preview: "第一条消息", model: "gpt-5.5", reasoning: "xhigh"},
		{id: "thread-2", updatedAt: 1775710150, source: "cli", cwd: testutil.WorkspacePath("data", "dl", "archived"), title: "旧会话", archived: 1, preview: "已归档", model: "gpt-5.5", reasoning: "medium"},
		{id: "thread-3", updatedAt: 1775710200, source: "vscode", cwd: testutil.WorkspacePath("data", "dl", "web"), title: "整理样式", archived: 0, preview: "第三条消息", model: "gpt-5.5", reasoning: "high"},
		{id: "thread-exec", updatedAt: 1775710400, source: "exec", cwd: testutil.WorkspacePath("data", "dl", "_tmp-codex-thread-latency-hidden"), title: "Latency Probe", archived: 0, preview: "不该出现", model: "gpt-5.5", reasoning: "low"},
		{id: "thread-subagent", updatedAt: 1775710350, source: "cli", cwd: testutil.WorkspacePath("data", "dl", "workerproj"), title: "子代理", archived: 0, preview: "不该出现", model: "gpt-5.5", reasoning: "medium", agentRole: "worker"},
		{id: "thread-probe", updatedAt: 1775710300, source: "vscode", cwd: testutil.WorkspacePath("data", "dl", "_tmp-codex-appserver-hidden"), title: "APP_SERVER_LATENCY_PROBE", archived: 0, preview: "不该出现", model: "gpt-5.5", reasoning: "low"},
		{id: "thread-mcp", updatedAt: 1775710250, source: "mcp", cwd: testutil.WorkspacePath("data", "dl", "testgame"), title: "MCP 会话", archived: 0, preview: "不该出现", model: "gpt-5.5", reasoning: "medium"},
		{id: "thread-cron", updatedAt: 1775710500, source: "cli", cwd: testutil.WorkspacePath("tmp", "daemon-state", "cron-repos", "runs", "inst-cron-1", "worktree"), title: "Cron 会话", archived: 0, preview: "不该出现", model: "gpt-5.5", reasoning: "medium"},
		{id: "thread-team-ws", updatedAt: 1775710600, source: "vscode", cwd: testutil.WorkspacePath("data", "dl", ".local", "state", "codex-remote", "team-workspaces", "proj_1", "role_1"), title: "# AI 团队协作唤醒简报", archived: 0, preview: "不该出现", model: "gpt-5.5", reasoning: "medium"},
		{id: "thread-team-wt", updatedAt: 1775710650, source: "vscode", cwd: testutil.WorkspacePath("data", "dl", ".local", "state", "codex-remote", "team-worktrees", "proj_1", "role_1"), title: "# AI 团队协作唤醒简报", archived: 0, preview: "不该出现", model: "gpt-5.5", reasoning: "medium"},
	}
	for _, row := range rows {
		rolloutPath := filepath.Join(row.cwd, row.id+".jsonl")
		if _, err := db.Exec(insert, row.id, rolloutPath, row.updatedAt, row.source, row.cwd, row.title, row.archived, row.preview, row.model, row.reasoning, row.agentRole); err != nil {
			t.Fatalf("insert thread %s: %v", row.id, err)
		}
	}
	return dbPath
}
