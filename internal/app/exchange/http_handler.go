package exchange

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

const NodeExchangePrefix = "/api/node/v1/exchange/"

// MountNodeRoutes mounts authenticated LAN HTTP data-plane endpoints for Edge Nodes.
func MountNodeRoutes(mux *http.ServeMux, wrapAuth func(http.HandlerFunc) http.HandlerFunc, store ObjectStore) {
	if mux == nil || wrapAuth == nil || store == nil {
		return
	}
	mux.HandleFunc("PUT /api/node/v1/exchange/objects", wrapAuth(handlePutObject(store)))
	mux.HandleFunc("GET /api/node/v1/exchange/objects", wrapAuth(handleListObjects(store)))
	mux.HandleFunc("GET /api/node/v1/exchange/objects/{id}", wrapAuth(handleGetObject(store)))
	mux.HandleFunc("HEAD /api/node/v1/exchange/objects/{id}", wrapAuth(handleHeadObject(store)))
	mux.HandleFunc("DELETE /api/node/v1/exchange/objects/{id}", wrapAuth(handleDeleteObject(store)))
	mux.HandleFunc("POST /api/node/v1/exchange/objects/{id}/pin", wrapAuth(handlePinObject(store)))
	mux.HandleFunc("GET /api/node/v1/exchange/stats", wrapAuth(handleStats(store)))
	mux.HandleFunc("POST /api/node/v1/exchange/gc", wrapAuth(handleGC(store)))
}

func handlePutObject(store ObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var ttl time.Duration
		if rawTTL := strings.TrimSpace(r.Header.Get("X-TTL-Hours")); rawTTL != "" {
			if hours, err := strconv.Atoi(rawTTL); err == nil && hours > 0 {
				ttl = time.Duration(hours) * time.Hour
			}
		}
		pinned := strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Pinned")), "true") ||
			strings.TrimSpace(r.Header.Get("X-Pinned")) == "1"
		meta := PutMeta{
			ProjectID:      strings.TrimSpace(r.Header.Get("X-Project-ID")),
			TaskID:         strings.TrimSpace(r.Header.Get("X-Task-ID")),
			UploaderNodeID: strings.TrimSpace(r.Header.Get("X-Node-ID")),
			UploaderRoleID: strings.TrimSpace(r.Header.Get("X-Role-ID")),
			Filename:       strings.TrimSpace(r.Header.Get("X-Filename")),
			DisplayName:    strings.TrimSpace(r.Header.Get("X-Display-Name")),
			SourcePath:     strings.TrimSpace(r.Header.Get("X-Source-Path")),
			MimeType:       strings.TrimSpace(r.Header.Get("Content-Type")),
			Scope:          strings.TrimSpace(r.Header.Get("X-Scope")),
			Pinned:         pinned,
			TTL:            ttl,
			ExpectedSHA256: strings.TrimSpace(r.Header.Get("X-Content-SHA256")),
		}
		if meta.Filename == "" {
			meta.Filename = strings.TrimSpace(r.URL.Query().Get("filename"))
		}
		if meta.DisplayName == "" {
			meta.DisplayName = strings.TrimSpace(r.URL.Query().Get("display_name"))
		}
		if meta.SourcePath == "" {
			meta.SourcePath = strings.TrimSpace(r.URL.Query().Get("source_path"))
		}
		stored, err := store.Put(r.Context(), meta, r.Body)
		if err != nil {
			switch {
			case errors.Is(err, ErrQuotaExceeded):
				writeExchangeError(w, http.StatusInsufficientStorage, "quota_exceeded", err.Error())
			case errors.Is(err, ErrInvalidSHA256):
				writeExchangeError(w, http.StatusBadRequest, "sha256_mismatch", err.Error())
			default:
				writeExchangeError(w, http.StatusInternalServerError, "exchange_put_failed", err.Error())
			}
			return
		}
		writeExchangeJSON(w, http.StatusCreated, stored)
	}
}

func handleListObjects(store ObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		projectID := strings.TrimSpace(r.URL.Query().Get("project_id"))
		scope := strings.TrimSpace(r.URL.Query().Get("scope"))
		limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
		items, err := store.List(r.Context(), projectID, scope, limit)
		if err != nil {
			writeExchangeError(w, http.StatusInternalServerError, "exchange_list_failed", err.Error())
			return
		}
		writeExchangeJSON(w, http.StatusOK, map[string]any{"objects": items})
	}
}

func handleGetObject(store ObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rc, meta, err := store.Open(r.Context(), r.PathValue("id"))
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				writeExchangeError(w, http.StatusNotFound, "not_found", "exchange object not found")
				return
			}
			writeExchangeError(w, http.StatusInternalServerError, "exchange_get_failed", err.Error())
			return
		}
		defer rc.Close()
		setObjectHeaders(w, meta)
		_, _ = io.Copy(w, rc)
	}
}

func handleHeadObject(store ObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		meta, err := store.Head(r.Context(), r.PathValue("id"))
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		setObjectHeaders(w, meta)
		w.WriteHeader(http.StatusOK)
	}
}

func handleDeleteObject(store ObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := store.Delete(r.Context(), r.PathValue("id")); err != nil {
			if errors.Is(err, ErrNotFound) {
				writeExchangeError(w, http.StatusNotFound, "not_found", "exchange object not found")
				return
			}
			writeExchangeError(w, http.StatusInternalServerError, "exchange_delete_failed", err.Error())
			return
		}
		writeExchangeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func handlePinObject(store ObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Pinned bool `json:"pinned"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeExchangeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		meta, err := store.Pin(r.Context(), r.PathValue("id"), req.Pinned)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				writeExchangeError(w, http.StatusNotFound, "not_found", "exchange object not found")
				return
			}
			writeExchangeError(w, http.StatusInternalServerError, "exchange_pin_failed", err.Error())
			return
		}
		writeExchangeJSON(w, http.StatusOK, meta)
	}
}

func handleStats(store ObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stats, err := store.UsageStats(r.Context())
		if err != nil {
			writeExchangeError(w, http.StatusInternalServerError, "exchange_stats_failed", err.Error())
			return
		}
		writeExchangeJSON(w, http.StatusOK, stats)
	}
}

func handleGC(store ObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rep, err := store.RunGC(r.Context(), time.Now().UTC())
		if err != nil {
			writeExchangeError(w, http.StatusInternalServerError, "exchange_gc_failed", err.Error())
			return
		}
		writeExchangeJSON(w, http.StatusOK, rep)
	}
}

func setObjectHeaders(w http.ResponseWriter, meta *StoredObjectMeta) {
	if meta.MimeType != "" {
		w.Header().Set("Content-Type", meta.MimeType)
	}
	w.Header().Set("Content-Length", fmt.Sprintf("%d", meta.SizeBytes))
	w.Header().Set("X-Content-SHA256", meta.SHA256)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if meta.Filename != "" {
		w.Header().Set("Content-Disposition", team.ContentDispositionHeader("attachment", meta.Filename))
	}
}

func writeExchangeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeExchangeError(w http.ResponseWriter, status int, code, msg string) {
	writeExchangeJSON(w, status, map[string]any{"error": code, "message": msg})
}
