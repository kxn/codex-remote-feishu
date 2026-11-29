package daemon

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

type backendUpgradeStartHTTPRequest struct {
	KillExternal    bool                         `json:"killExternal"`
	ExternalTargets []relayruntime.ProcessTarget `json:"externalTargets"`
	ExpectedVersion string                       `json:"expectedVersion"`
}

func (a *App) handleBackendUpgradePreflight(w http.ResponseWriter, r *http.Request) {
	rawBackend := strings.TrimSpace(r.PathValue("backend"))
	backend, ok := backendupgrade.NormalizeBackend(rawBackend)
	if !ok {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_backend",
			Message: "unsupported backend: " + rawBackend,
		})
		return
	}

	result, err := a.preflightBackendUpgrade(r.Context(), backend, "", true)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "backend_upgrade_preflight_failed",
			Message: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *App) handleBackendUpgradeStart(w http.ResponseWriter, r *http.Request) {
	rawBackend := strings.TrimSpace(r.PathValue("backend"))
	backend, ok := backendupgrade.NormalizeBackend(rawBackend)
	if !ok {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_backend",
			Message: "unsupported backend: " + rawBackend,
		})
		return
	}

	var req backendUpgradeStartHTTPRequest
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "invalid_json",
				Message: "invalid JSON body",
				Details: err.Error(),
			})
			return
		}
	}

	snap, err := a.startBackendUpgrade(r.Context(), backendUpgradeStartRequest{
		Backend:         backend,
		KillExternal:    req.KillExternal,
		ExternalTargets: req.ExternalTargets,
		ExpectedVersion: strings.TrimSpace(req.ExpectedVersion),
	})
	if err != nil {
		msg := err.Error()
		status := http.StatusBadRequest
		code := "backend_upgrade_invalid"
		if strings.Contains(msg, "正在") ||
			strings.Contains(msg, "busy") ||
			strings.Contains(msg, "已有") ||
			strings.Contains(msg, "running") ||
			strings.Contains(msg, "确认升级失败") {
			status = http.StatusConflict
			code = "backend_upgrade_blocked"
		}
		writeAPIError(w, status, apiError{
			Code:    code,
			Message: msg,
		})
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":          true,
		"transaction": snap,
	})
}

func (a *App) handleBackendUpgradeStatus(w http.ResponseWriter, _ *http.Request) {
	active, last := a.backendUpgradeStatusSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"active": active,
		"last":   last,
	})
}
