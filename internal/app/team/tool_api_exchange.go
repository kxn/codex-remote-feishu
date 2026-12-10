package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var (
	ErrExchangeQuota    = errors.New("exchange quota exceeded")
	ErrExchangeNotFound = errors.New("exchange object not found")
)

type ExchangePutInput struct {
	ProjectID      string
	TaskID         string
	UploaderNodeID string
	UploaderRoleID string
	Filename       string
	DisplayName    string
	SourcePath     string
	MimeType       string
	Scope          string
	Pinned         bool
	TTL            time.Duration
}

type ExchangeObjectView struct {
	ID          string    `json:"id"`
	URI         string    `json:"uri"`
	SHA256      string    `json:"sha256"`
	ProjectID   string    `json:"projectId,omitempty"`
	TaskID      string    `json:"taskId,omitempty"`
	Filename    string    `json:"filename,omitempty"`
	DisplayName string    `json:"displayName,omitempty"`
	SourcePath  string    `json:"sourcePath,omitempty"`
	MimeType    string    `json:"mimeType,omitempty"`
	SizeBytes   int64     `json:"sizeBytes"`
	Scope       string    `json:"scope"`
	Pinned      bool      `json:"pinned"`
	ExpiresAt   time.Time `json:"expiresAt,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

type ExchangeStatsView struct {
	Driver        string  `json:"driver"`
	UsedBytes     int64   `json:"usedBytes"`
	PhysicalBytes int64   `json:"physicalBytes"`
	ObjectCount   int     `json:"objectCount"`
	QuotaBytes    int64   `json:"quotaBytes"`
	WarnPercent   int     `json:"warnPercent"`
	Warning       bool    `json:"warning"`
	PercentUsed   float64 `json:"percentUsed"`
}

// ExchangeBackend decouples package team from concrete storage implementations in package exchange.
type ExchangeBackend interface {
	PutStream(ctx context.Context, in ExchangePutInput, r io.Reader) (*ExchangeObjectView, error)
	OpenStream(ctx context.Context, objectID string) (io.ReadCloser, *ExchangeObjectView, error)
	DeleteObject(ctx context.Context, objectID string) error
	PinObject(ctx context.Context, objectID string, pinned bool) (*ExchangeObjectView, error)
	ListObjects(ctx context.Context, projectID, scope string, limit int) ([]ExchangeObjectView, error)
	Stats(ctx context.Context) (*ExchangeStatsView, error)
}

// LocalPathExchangeBackend is optionally implemented when the CAS store resides
// on the local Hub filesystem so same-node callers can copy or read without HTTP transfer.
type LocalPathExchangeBackend interface {
	ResolveLocalPath(ctx context.Context, objectID string) (string, *ExchangeObjectView, error)
}

func (c *Coordinator) SetExchangeBackend(b ExchangeBackend) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.exchangeBackend = b
	c.mu.Unlock()
}

func (c *Coordinator) getExchangeBackend() ExchangeBackend {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.exchangeBackend
}

func registerExchangeToolRoutes(mux *http.ServeMux, withCaller func(func(http.ResponseWriter, *http.Request, callerContext)) http.HandlerFunc, coord *Coordinator) {
	mux.HandleFunc("POST /api/team/v1/exchange/put", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		backend := coord.getExchangeBackend()
		if backend == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "exchange_unavailable", "exchange storage is not enabled")
			return
		}
		var ttl time.Duration
		if rawTTL := strings.TrimSpace(r.URL.Query().Get("ttl_hours")); rawTTL != "" {
			if hrs, err := strconv.Atoi(rawTTL); err == nil && hrs > 0 {
				ttl = time.Duration(hrs) * time.Hour
			}
		}
		pinned := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("pinned")), "true")
		in := ExchangePutInput{
			ProjectID:      caller.Project.ID,
			TaskID:         caller.Auth.TaskID,
			UploaderNodeID: NormalizeNodeID(caller.Role.NodeID),
			UploaderRoleID: caller.Role.ID,
			Filename:       strings.TrimSpace(r.URL.Query().Get("filename")),
			DisplayName:    strings.TrimSpace(r.URL.Query().Get("display_name")),
			SourcePath:     strings.TrimSpace(r.URL.Query().Get("source_path")),
			MimeType:       strings.TrimSpace(r.Header.Get("Content-Type")),
			Scope:          strings.TrimSpace(r.URL.Query().Get("scope")),
			Pinned:         pinned,
			TTL:            ttl,
		}
		if in.Filename == "" {
			in.Filename = strings.TrimSpace(r.Header.Get("X-Filename"))
		}
		if in.DisplayName == "" {
			in.DisplayName = strings.TrimSpace(r.Header.Get("X-Display-Name"))
		}
		if in.SourcePath == "" {
			in.SourcePath = strings.TrimSpace(r.Header.Get("X-Source-Path"))
		}
		view, err := backend.PutStream(r.Context(), in, r.Body)
		if err != nil {
			if errors.Is(err, ErrExchangeQuota) {
				writeJSONError(w, http.StatusInsufficientStorage, "quota_exceeded", err.Error())
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "exchange_put_failed", err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "object": view})
	}))

	mux.HandleFunc("GET /api/team/v1/exchange/resolve/{id}", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		backend := coord.getExchangeBackend()
		if backend == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "exchange_unavailable", "exchange storage is not enabled")
			return
		}
		lpBackend, ok := backend.(LocalPathExchangeBackend)
		if !ok {
			rc, view, err := backend.OpenStream(r.Context(), r.PathValue("id"))
			if err != nil {
				if errors.Is(err, ErrExchangeNotFound) {
					writeJSONError(w, http.StatusNotFound, "not_found", err.Error())
					return
				}
				writeJSONError(w, http.StatusInternalServerError, "exchange_resolve_failed", err.Error())
				return
			}
			_ = rc.Close()
			writeJSONOK(w, map[string]any{"ok": true, "object": view, "localPath": ""})
			return
		}
		localPath, view, err := lpBackend.ResolveLocalPath(r.Context(), r.PathValue("id"))
		if err != nil {
			if errors.Is(err, ErrExchangeNotFound) {
				writeJSONError(w, http.StatusNotFound, "not_found", err.Error())
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "exchange_resolve_failed", err.Error())
			return
		}
		headerNode := strings.TrimSpace(r.Header.Get("X-Node-ID"))
		sameNode := NormalizeNodeID(caller.Role.NodeID) == LocalNodeID &&
			(headerNode == "" || NormalizeNodeID(headerNode) == LocalNodeID)
		if !sameNode {
			localPath = ""
		}
		writeJSONOK(w, map[string]any{"ok": true, "object": view, "localPath": localPath})
	}))

	mux.HandleFunc("GET /api/team/v1/exchange/get/{id}", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		backend := coord.getExchangeBackend()
		if backend == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "exchange_unavailable", "exchange storage is not enabled")
			return
		}
		rc, view, err := backend.OpenStream(r.Context(), r.PathValue("id"))
		if err != nil {
			if errors.Is(err, ErrExchangeNotFound) {
				writeJSONError(w, http.StatusNotFound, "not_found", err.Error())
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "exchange_get_failed", err.Error())
			return
		}
		defer rc.Close()
		if view.MimeType != "" {
			w.Header().Set("Content-Type", view.MimeType)
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", view.SizeBytes))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if view.Filename != "" {
			w.Header().Set("Content-Disposition", ContentDispositionHeader("attachment", view.Filename))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, rc)
	}))

	mux.HandleFunc("GET /api/team/v1/exchange/ls", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		backend := coord.getExchangeBackend()
		if backend == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "exchange_unavailable", "exchange storage is not enabled")
			return
		}
		scope := strings.TrimSpace(r.URL.Query().Get("scope"))
		limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
		items, err := backend.ListObjects(r.Context(), caller.Project.ID, scope, limit)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "exchange_list_failed", err.Error())
			return
		}
		writeJSONOK(w, map[string]any{"ok": true, "objects": items})
	}))

	mux.HandleFunc("DELETE /api/team/v1/exchange/rm/{id}", withCaller(func(w http.ResponseWriter, r *http.Request, _ callerContext) {
		backend := coord.getExchangeBackend()
		if backend == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "exchange_unavailable", "exchange storage is not enabled")
			return
		}
		if err := backend.DeleteObject(r.Context(), r.PathValue("id")); err != nil {
			if errors.Is(err, ErrExchangeNotFound) {
				writeJSONError(w, http.StatusNotFound, "not_found", err.Error())
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "exchange_rm_failed", err.Error())
			return
		}
		writeJSONOK(w, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/team/v1/exchange/pin/{id}", withCaller(func(w http.ResponseWriter, r *http.Request, _ callerContext) {
		backend := coord.getExchangeBackend()
		if backend == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "exchange_unavailable", "exchange storage is not enabled")
			return
		}
		var req struct {
			Pinned bool `json:"pinned"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		view, err := backend.PinObject(r.Context(), r.PathValue("id"), req.Pinned)
		if err != nil {
			if errors.Is(err, ErrExchangeNotFound) {
				writeJSONError(w, http.StatusNotFound, "not_found", err.Error())
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "exchange_pin_failed", err.Error())
			return
		}
		writeJSONOK(w, map[string]any{"ok": true, "object": view})
	}))

	mux.HandleFunc("GET /api/team/v1/exchange/stats", withCaller(func(w http.ResponseWriter, r *http.Request, _ callerContext) {
		backend := coord.getExchangeBackend()
		if backend == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "exchange_unavailable", "exchange storage is not enabled")
			return
		}
		st, err := backend.Stats(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "exchange_stats_failed", err.Error())
			return
		}
		writeJSONOK(w, map[string]any{"ok": true, "stats": st})
	}))
}
