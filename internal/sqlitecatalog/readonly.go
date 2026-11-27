package sqlitecatalog

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

const (
	// DefaultRetryCount is the default number of attempts for transient SQLITE_BUSY reads.
	DefaultRetryCount = 3
	// DefaultBusyTimeoutMS is the default SQLite busy_timeout pragma applied to read-only connections.
	DefaultBusyTimeoutMS = 2000
)

// ReadOptions configures read-only SQLite opening and busy-retry behavior.
type ReadOptions struct {
	BusyTimeoutMS int
	RetryCount    int
	Backoff       func(attempt int) time.Duration
	LogPrefix     string
	Logf          func(string, ...any)
}

// DefaultRetryBackoff returns the shared transient SQLITE_BUSY backoff schedule.
func DefaultRetryBackoff(attempt int) time.Duration {
	switch attempt {
	case 0:
		return 15 * time.Millisecond
	case 1:
		return 35 * time.Millisecond
	default:
		return 60 * time.Millisecond
	}
}

// OpenReadOnly opens dbPath with SQLite read-only URI mode and an optional busy_timeout pragma.
// A zero busyTimeoutMS uses DefaultBusyTimeoutMS; a negative value omits the pragma.
func OpenReadOnly(dbPath string, busyTimeoutMS int) (*sql.DB, error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		return nil, fmt.Errorf("missing sqlite path")
	}
	cleaned := filepath.Clean(dbPath)
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	path := filepath.ToSlash(cleaned)
	if vol := filepath.VolumeName(cleaned); vol != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	query := url.Values{}
	query.Set("mode", "ro")
	if busyTimeoutMS == 0 {
		busyTimeoutMS = DefaultBusyTimeoutMS
	}
	if busyTimeoutMS > 0 {
		query.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMS))
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     path,
		RawQuery: query.Encode(),
	}).String()
	return sql.Open("sqlite", dsn)
}

// ReadWithRetry runs fn against a short-lived read-only SQLite handle, retrying on SQLITE_BUSY.
func ReadWithRetry(dbPath, scope string, opts ReadOptions, fn func(*sql.DB) error) error {
	scope = strings.TrimSpace(scope)
	retryCount := opts.RetryCount
	if retryCount <= 0 {
		retryCount = DefaultRetryCount
	}
	backoff := opts.Backoff
	if backoff == nil {
		backoff = DefaultRetryBackoff
	}
	logPrefix := strings.TrimSpace(opts.LogPrefix)
	if logPrefix == "" {
		logPrefix = "sqlite catalog"
	}

	var lastErr error
	for attempt := 0; attempt < retryCount; attempt++ {
		db, err := OpenReadOnly(dbPath, opts.BusyTimeoutMS)
		if err != nil {
			lastErr = err
		} else {
			runErr := fn(db)
			closeErr := db.Close()
			if runErr != nil {
				lastErr = runErr
			} else if closeErr != nil {
				lastErr = closeErr
			} else {
				if attempt > 0 && opts.Logf != nil {
					opts.Logf("%s %s recovered after busy retry (%d)", logPrefix, scope, attempt)
				}
				return nil
			}
		}
		if !IsBusyError(lastErr) || attempt+1 >= retryCount {
			return lastErr
		}
		if opts.Logf != nil {
			opts.Logf("%s %s busy, retrying (%d/%d): %v", logPrefix, scope, attempt+1, retryCount-1, lastErr)
		}
		time.Sleep(backoff(attempt))
	}
	return lastErr
}

// IsBusyError reports whether err reflects transient SQLite database locking.
func IsBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked") ||
		strings.Contains(msg, "sqlite_busy")
}

// IsSchemaDriftError reports whether err reflects missing tables or columns due to upstream schema drift.
func IsSchemaDriftError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such table") ||
		strings.Contains(msg, "no such column") ||
		strings.Contains(msg, "has no column named")
}

// UnixTimestamp converts seconds, milliseconds, or nanoseconds since the Unix epoch into UTC time.
func UnixTimestamp(value int64) time.Time {
	switch {
	case value <= 0:
		return time.Time{}
	case value >= 1_000_000_000_000_000_000:
		return time.Unix(0, value).UTC()
	case value >= 1_000_000_000_000:
		return time.UnixMilli(value).UTC()
	default:
		return time.Unix(value, 0).UTC()
	}
}

// AllowedWorkspacePath reports whether value is an absolute POSIX, Windows drive, or UNC path.
func AllowedWorkspacePath(value string) bool {
	value = strings.TrimSpace(value)
	switch {
	case value == "":
		return false
	case filepath.IsAbs(value):
		return true
	case strings.HasPrefix(value, "/"):
		return true
	case isWindowsDrivePath(value):
		return true
	case strings.HasPrefix(value, `\\`):
		return true
	case strings.HasPrefix(value, `//`):
		return true
	default:
		return false
	}
}

func isWindowsDrivePath(value string) bool {
	if len(value) < 2 || value[1] != ':' {
		return false
	}
	drive := value[0]
	return (drive >= 'a' && drive <= 'z') || (drive >= 'A' && drive <= 'Z')
}

// QueryLimit computes an over-fetch SQL LIMIT for filtered read-only queries.
func QueryLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 1000 {
		return limit
	}
	return limit * 4
}
