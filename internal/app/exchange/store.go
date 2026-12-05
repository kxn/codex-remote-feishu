package exchange

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

const URIPrfix = "exchange://"

var (
	ErrQuotaExceeded = errors.New("exchange: storage quota exceeded")
	ErrNotFound      = errors.New("exchange: object not found")
	ErrInvalidSHA256 = errors.New("exchange: content sha256 mismatch")
)

type PutMeta struct {
	ProjectID      string
	TaskID         string
	UploaderNodeID string
	UploaderRoleID string
	Filename       string
	DisplayName    string
	SourcePath     string
	MimeType       string
	Scope          string // "artifact" | "seed" | "debug_bundle" | "pinned"
	Pinned         bool
	TTL            time.Duration
	ExpectedSHA256 string
}

type StoredObjectMeta struct {
	team.ExchangeObject
	URI string `json:"uri"`
}

func FormatURI(objectID string) string {
	return URIPrfix + strings.TrimSpace(objectID)
}

func ParseObjectID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, URIPrfix) {
		return strings.TrimSpace(strings.TrimPrefix(trimmed, URIPrfix))
	}
	return trimmed
}

type StorageUsage struct {
	Driver        string  `json:"driver"`
	UsedBytes     int64   `json:"usedBytes"`
	PhysicalBytes int64   `json:"physicalBytes"`
	ObjectCount   int     `json:"objectCount"`
	QuotaBytes    int64   `json:"quotaBytes"`
	WarnPercent   int     `json:"warnPercent"`
	Warning       bool    `json:"warning"`
	PercentUsed   float64 `json:"percentUsed"`
}

type GCReport struct {
	SoftDeleted  int   `json:"softDeleted"`
	RemovedBlobs int   `json:"removedBlobs"`
	FreedBytes   int64 `json:"freedBytes"`
}

// ObjectStore defines the pluggable exchange backend contract.
// Phase 2 implements LocalCASStore ("local").
type ObjectStore interface {
	Driver() string
	Put(ctx context.Context, meta PutMeta, r io.Reader) (*StoredObjectMeta, error)
	Open(ctx context.Context, objectID string) (io.ReadCloser, *StoredObjectMeta, error)
	Head(ctx context.Context, objectID string) (*StoredObjectMeta, error)
	Delete(ctx context.Context, objectID string) error
	Pin(ctx context.Context, objectID string, pinned bool) (*StoredObjectMeta, error)
	List(ctx context.Context, projectID, scope string, limit int) ([]StoredObjectMeta, error)
	ExtendExpiryAtLeast(ctx context.Context, objectID string, minExpiresAt time.Time) error
	UsageStats(ctx context.Context) (*StorageUsage, error)
	RunGC(ctx context.Context, now time.Time) (*GCReport, error)
}

// DirectTransferStore is reserved for future pre-signed object stores (S3/OSS/Seafile).
type DirectTransferStore interface {
	ObjectStore
	PresignPut(ctx context.Context, meta PutMeta, ttl time.Duration) (string, map[string]string, error)
	PresignGet(ctx context.Context, objectID string, ttl time.Duration) (string, error)
}
