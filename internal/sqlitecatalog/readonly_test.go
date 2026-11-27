package sqlitecatalog

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestOpenReadOnlyAndReadWithRetryBusyRecovery(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE items (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO items (id) VALUES ('one')`); err != nil {
		t.Fatalf("insert item: %v", err)
	}
	_ = db.Close()

	attempts := 0
	var count int
	err = ReadWithRetry(dbPath, "test query", ReadOptions{
		BusyTimeoutMS: -1,
		RetryCount:    3,
		Backoff:       func(int) time.Duration { return time.Millisecond },
		LogPrefix:     "test catalog",
	}, func(ro *sql.DB) error {
		attempts++
		if attempts == 1 {
			return errors.New("SQLITE_BUSY: database is locked")
		}
		return ro.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&count)
	})
	if err != nil {
		t.Fatalf("ReadWithRetry failed: %v", err)
	}
	if attempts != 2 || count != 1 {
		t.Fatalf("attempts=%d count=%d, want 2, 1", attempts, count)
	}
}

func TestUnixTimestampSecondsMillisNanos(t *testing.T) {
	if !UnixTimestamp(0).IsZero() || !UnixTimestamp(-5).IsZero() {
		t.Fatal("expected non-positive timestamps to return zero time")
	}
	sec := UnixTimestamp(1700000000)
	if !sec.Equal(time.Unix(1700000000, 0).UTC()) {
		t.Fatalf("seconds = %v", sec)
	}
	ms := UnixTimestamp(1700000000123)
	if !ms.Equal(time.UnixMilli(1700000000123).UTC()) {
		t.Fatalf("millis = %v", ms)
	}
	ns := UnixTimestamp(1700000000123456789)
	if !ns.Equal(time.Unix(0, 1700000000123456789).UTC()) {
		t.Fatalf("nanos = %v", ns)
	}
}

func TestAllowedWorkspacePathAndQueryLimit(t *testing.T) {
	for _, valid := range []string{"/workspace/repo", `C:\Users\dev\repo`, `c:/repos/app`, `\\server\share`, `//server/share`} {
		if !AllowedWorkspacePath(valid) {
			t.Fatalf("expected %q to be allowed", valid)
		}
	}
	for _, invalid := range []string{"", "   ", "relative/path", "./repo"} {
		if AllowedWorkspacePath(invalid) {
			t.Fatalf("expected %q to be rejected", invalid)
		}
	}
	if QueryLimit(0) != 50 || QueryLimit(10) != 40 || QueryLimit(1500) != 1500 {
		t.Fatalf("unexpected QueryLimit outputs: %d %d %d", QueryLimit(0), QueryLimit(10), QueryLimit(1500))
	}
}

func TestOpenReadOnlySupportsRelativePath(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "relative-catalog.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE items (id TEXT PRIMARY KEY); INSERT INTO items (id) VALUES ('rel-1')`); err != nil {
		t.Fatalf("seed sqlite: %v", err)
	}
	_ = db.Close()

	t.Chdir(dir)
	var id string
	err = ReadWithRetry("relative-catalog.db", "test", ReadOptions{}, func(roDB *sql.DB) error {
		return roDB.QueryRow(`SELECT id FROM items LIMIT 1`).Scan(&id)
	})
	if err != nil {
		t.Fatalf("ReadWithRetry(relative path): %v", err)
	}
	if id != "rel-1" {
		t.Fatalf("id = %q, want rel-1", id)
	}
}

func TestErrorClassifiers(t *testing.T) {
	if IsBusyError(nil) || !IsBusyError(errors.New("database table is locked")) || IsBusyError(errors.New("other")) {
		t.Fatal("unexpected IsBusyError classification")
	}
	if IsSchemaDriftError(nil) || !IsSchemaDriftError(errors.New("no such column: foo")) || IsSchemaDriftError(errors.New("other")) {
		t.Fatal("unexpected IsSchemaDriftError classification")
	}
}
