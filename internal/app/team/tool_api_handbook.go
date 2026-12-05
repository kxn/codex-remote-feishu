package team

import (
	"encoding/json"
	"net/http"
	"strings"
)

func registerHandbookToolRoutes(mux *http.ServeMux, withCaller func(func(http.ResponseWriter, *http.Request, callerContext)) http.HandlerFunc, coord *Coordinator) {
	mux.HandleFunc("GET /api/team/v1/handbook", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleHandbookGet(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/handbook/presets", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		writeJSONOK(w, map[string]any{
			"ok":      true,
			"presets": ListHandbookPresets(),
		})
	}))
	mux.HandleFunc("POST /api/team/v1/handbook", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleHandbookSet(w, r, coord, caller)
	}))
}

func handleHandbookGet(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	refresh := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("refresh")), "1") ||
		strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("refresh")), "true")
	proj, syncRes, err := coord.SyncProjectHandbook(r.Context(), caller.Auth.ProjectID, refresh)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "handbook_sync_failed", err.Error())
		return
	}
	writeJSONOK(w, map[string]any{
		"ok":             true,
		"projectId":      proj.ID,
		"revision":       proj.HandbookRevision,
		"content":        proj.HandbookContent,
		"hash":           proj.HandbookHash,
		"syncedAt":       formatTime(proj.HandbookSyncedAt),
		"changed":        syncRes.Changed,
		"degradedReason": syncRes.DegradedReason,
	})
}

func handleHandbookSet(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	if !caller.Role.IsLeader {
		writeJSONError(w, http.StatusForbidden, "leader_required", "only leader can update shared project handbook; ask the project leader to update it")
		return
	}
	var body struct {
		Preset  string `json:"preset"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", "invalid json")
		return
	}
	content := strings.TrimSpace(body.Content)
	if presetID := strings.TrimSpace(body.Preset); presetID != "" {
		preset, ok := LookupHandbookPreset(presetID)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "unknown_preset", "unknown handbook preset (want fine|standard|result)")
			return
		}
		if content == "" {
			content = preset.Template
		}
	}
	if content == "" {
		writeJSONError(w, http.StatusBadRequest, "missing_content", "missing preset or content")
		return
	}
	res, err := coord.WriteProjectHandbook(r.Context(), caller.Auth.ProjectID, content)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "handbook_write_failed", err.Error())
		return
	}
	writeJSONOK(w, map[string]any{
		"ok":                 true,
		"projectId":          res.Project.ID,
		"revision":           res.Revision,
		"hash":               res.Hash,
		"content":            res.Project.HandbookContent,
		"savedLocally":       res.SavedLocally,
		"announcementSynced": res.AnnouncementSynced,
		"warning":            res.Warning,
	})
}
