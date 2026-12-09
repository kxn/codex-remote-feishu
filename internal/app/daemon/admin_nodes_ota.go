package daemon

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type adminNodeSelfUpgradeRequest struct {
	Force bool `json:"force,omitempty"`
}

type adminNodeSelfUpgradeResponse struct {
	Accepted      bool   `json:"accepted"`
	TargetVersion string `json:"targetVersion,omitempty"`
	Message       string `json:"message,omitempty"`
}

func (a *App) handleAdminNodeSelfUpgrade(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(r.PathValue("id"))
	if rawID == "" {
		const prefix = "/api/admin/nodes/"
		const suffix = "/self-upgrade"
		if strings.HasPrefix(r.URL.Path, prefix) && strings.HasSuffix(r.URL.Path, suffix) {
			rawID = strings.Trim(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), suffix), "/")
		}
	}
	if rawID == "" {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "缺少节点 ID。",
		})
		return
	}
	nodeID := team.NormalizeNodeID(rawID)
	if nodeID == team.LocalNodeID {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "use_local_upgrade_endpoint",
			Message: "本机节点请使用宿主机自身升级入口。",
		})
		return
	}

	nh := a.activeNodeHub()
	if nh == nil {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{
			Code:    "node_hub_disabled",
			Message: "未启用 Hub 多机节点服务。",
		})
		return
	}
	store, err := a.openNodesStoreForAdmin()
	if err != nil || store == nil {
		details := ""
		if err != nil {
			details = err.Error()
		}
		writeAPIError(w, http.StatusServiceUnavailable, apiError{
			Code:    "nodes_store_unavailable",
			Message: "节点存储不可用。",
			Details: details,
		})
		return
	}

	nodeRec, err := store.GetNode(r.Context(), nodeID)
	if err != nil {
		if errors.Is(err, team.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, apiError{
				Code:    "node_not_found",
				Message: "未找到指定节点。",
			})
			return
		}
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "node_query_failed",
			Message: "读取节点信息失败。",
			Details: err.Error(),
		})
		return
	}
	if !nh.Registry().IsOnline(nodeID) {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{
			Code:    "node_offline",
			Message: "目标节点当前处于离线状态。",
		})
		return
	}

	var req adminNodeSelfUpgradeRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSONBody(r, &req); err != nil {
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "invalid_request",
				Message: "请求格式不正确。",
				Details: err.Error(),
			})
			return
		}
	}

	targetOS := strings.TrimSpace(nodeRec.OS)
	targetArch := strings.TrimSpace(nodeRec.Arch)
	if targetOS == "" || targetArch == "" {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "node_platform_unknown",
			Message: "节点未上报操作系统或架构信息，无法分发升级二进制。",
		})
		return
	}

	a.ensureNodeHubDistribution(nh)
	_, sha256Hex, err := nh.BinaryDistributor().ResolveBinary(r.Context(), targetOS, targetArch)
	if err != nil {
		switch {
		case errors.Is(err, nodehub.ErrUnsupportedPlatform):
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "unsupported_platform",
				Message: "节点平台不受支持。",
				Details: err.Error(),
			})
		case errors.Is(err, nodehub.ErrCrossOSBinaryUnavailable):
			writeAPIError(w, http.StatusNotFound, apiError{
				Code:    "cross_os_binary_unavailable",
				Message: "当前 Hub 缺少对应平台的同版本节点二进制。",
				Details: err.Error(),
			})
		default:
			writeAPIError(w, http.StatusBadGateway, apiError{
				Code:    "binary_resolve_failed",
				Message: "准备节点升级二进制失败。",
				Details: err.Error(),
			})
		}
		return
	}

	loaded := a.loadAdminConfigOrDefault()
	hubBaseURL := strings.TrimRight(resolvePairingHubBaseURL(xutil.FirstNonEmpty(
		strings.TrimSpace(loaded.Config.NodeHub.PublicBaseURL),
		strings.TrimSpace(nh.Settings().PublicBaseURL),
		nh.BaseURL(),
	), r.Host), "/")
	downloadURL := hubBaseURL + nodehub.BinaryDownloadPrefix + strings.ToLower(targetOS) + "/" + strings.ToLower(targetArch)
	hubVersion := xutil.FirstNonEmpty(strings.TrimSpace(a.currentBinaryVersion()), "dev")

	callCtx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	var rpcResp nodehub.NodeSelfUpgradeResponse
	err = nh.Registry().Call(callCtx, nodeID, nodehub.MethodNodeSelfUpgrade, nodehub.NodeSelfUpgradeRequest{
		TargetVersion: hubVersion,
		DownloadURL:   downloadURL,
		SHA256:        sha256Hex,
		Force:         req.Force,
	}, &rpcResp)
	if err != nil {
		var rpcErr *nodehub.RPCError
		if (errors.As(err, &rpcErr) && rpcErr.Code == "node_busy") || strings.Contains(err.Error(), "node_busy") {
			reason := err.Error()
			if rpcErr != nil && strings.TrimSpace(rpcErr.Message) != "" {
				reason = rpcErr.Message
			}
			writeAPIError(w, http.StatusConflict, apiError{
				Code:    "node_busy",
				Message: "节点当前仍有活跃任务或交互会话，请等待结束或开启强制升级后重试。",
				Details: parseNodeBusyDetails(reason),
			})
			return
		}
		if errors.Is(err, nodehub.ErrNodeOffline) {
			writeAPIError(w, http.StatusServiceUnavailable, apiError{
				Code:    "node_offline",
				Message: "目标节点当前处于离线状态。",
				Details: err.Error(),
			})
			return
		}
		writeAPIError(w, http.StatusBadGateway, apiError{
			Code:    "node_self_upgrade_failed",
			Message: "下发节点自升级指令失败。",
			Details: err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, adminNodeSelfUpgradeResponse{
		Accepted:      rpcResp.Accepted,
		TargetVersion: xutil.FirstNonEmpty(strings.TrimSpace(rpcResp.TargetVersion), hubVersion),
		Message:       rpcResp.Message,
	})
}

var (
	busyRunsPattern     = regexp.MustCompile(`(\d+)\s+active\s+run`)
	busySessionsPattern = regexp.MustCompile(`(\d+)\s+active\s+session`)
)

func parseNodeBusyDetails(reason string) map[string]any {
	details := map[string]any{
		"reason": strings.TrimSpace(reason),
	}
	if m := busyRunsPattern.FindStringSubmatch(reason); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			details["activeRuns"] = n
		}
	}
	if m := busySessionsPattern.FindStringSubmatch(reason); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			details["activeSessions"] = n
		}
	}
	return details
}
