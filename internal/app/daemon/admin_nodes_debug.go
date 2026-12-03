package daemon

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/node"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func (a *App) resolveRemoteNodeProviderForAdmin(w http.ResponseWriter, nodeID string) (*nodehub.Server, team.NodeProvider, bool) {
	nodeID = team.NormalizeNodeID(nodeID)
	if nodeID == team.LocalNodeID {
		return a.activeNodeHub(), nil, true
	}
	nh := a.activeNodeHub()
	if nh == nil {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{
			Code:    "node_hub_disabled",
			Message: "未启用多机节点服务。",
		})
		return nil, nil, false
	}
	if !nh.Registry().IsOnline(nodeID) {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{
			Code:    "node_offline",
			Message: "目标节点当前处于离线状态。",
		})
		return nil, nil, false
	}
	return nh, nodehub.NewRemoteNodeProvider(nodeID, nh.Registry(), nh.BaseURL()), true
}

func (a *App) localNodeDebugConfig() (node.NodeConfig, string) {
	paths := a.snapshotHeadlessRuntime().Paths
	stateDir := strings.TrimSpace(paths.StateDir)
	if stateDir == "" {
		if tr := a.activeTeamRuntime(); tr != nil && tr.Workspaces != nil {
			stateDir = tr.Workspaces.StateDir()
		}
	}
	version := strings.TrimSpace(a.serverIdentity.Version)
	return node.NodeConfig{
		NodeID:   team.LocalNodeID,
		StateDir: stateDir,
	}.Normalized(""), version
}

func (a *App) handleAdminNodeDoctor(w http.ResponseWriter, r *http.Request) {
	nodeID := team.NormalizeNodeID(r.PathValue("id"))
	_, provider, ok := a.resolveRemoteNodeProviderForAdmin(w, nodeID)
	if !ok {
		return
	}
	if nodeID == team.LocalNodeID {
		cfg, version := a.localNodeDebugConfig()
		rep := node.RunDoctor(r.Context(), cfg, version)
		writeJSON(w, http.StatusOK, map[string]any{"report": rep})
		return
	}
	rep, err := provider.Doctor(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, apiError{
			Code:    "node_doctor_failed",
			Message: "远端节点自检失败。",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"report": rep})
}

func (a *App) handleAdminNodeLogs(w http.ResponseWriter, r *http.Request) {
	nodeID := team.NormalizeNodeID(r.PathValue("id"))
	_, provider, ok := a.resolveRemoteNodeProviderForAdmin(w, nodeID)
	if !ok {
		return
	}
	linesLimit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("lines")))
	maxBytes, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("max_bytes")))
	req := team.LogTailRequest{
		RunID:    strings.TrimSpace(r.URL.Query().Get("run_id")),
		MaxLines: linesLimit,
		MaxBytes: maxBytes,
	}
	if nodeID == team.LocalNodeID {
		cfg, _ := a.localNodeDebugConfig()
		lines, err := node.TailLogs(cfg, req)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "node_logs_failed",
				Message: "读取本机节点日志失败。",
				Details: err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"nodeId": nodeID, "lines": lines})
		return
	}
	lines, err := provider.TailLogs(r.Context(), &req)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, apiError{
			Code:    "node_logs_failed",
			Message: "读取远端节点日志失败。",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodeId": nodeID, "lines": lines})
}

func (a *App) handleAdminNodeProcs(w http.ResponseWriter, r *http.Request) {
	nodeID := team.NormalizeNodeID(r.PathValue("id"))
	_, provider, ok := a.resolveRemoteNodeProviderForAdmin(w, nodeID)
	if !ok {
		return
	}
	if nodeID == team.LocalNodeID {
		procs := []team.ManagedProcInfo{}
		if tr := a.activeTeamRuntime(); tr != nil && tr.Store != nil {
			if runs, err := tr.Store.ListActiveRuns(r.Context(), ""); err == nil {
				for _, run := range runs {
					if team.NormalizeNodeID(run.NodeID) == team.LocalNodeID {
						procs = append(procs, team.ManagedProcInfo{
							RunID:     run.ID,
							RoleID:    run.RoleID,
							WorkDir:   run.WorktreePath,
							StartedAt: run.StartedAt,
						})
					}
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"nodeId": nodeID, "procs": procs})
		return
	}
	procs, err := provider.ListProcs(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, apiError{
			Code:    "node_procs_failed",
			Message: "获取远端节点运行中进程失败。",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodeId": nodeID, "procs": procs})
}

func (a *App) handleAdminNodeBundle(w http.ResponseWriter, r *http.Request) {
	nodeID := team.NormalizeNodeID(r.PathValue("id"))
	_, provider, ok := a.resolveRemoteNodeProviderForAdmin(w, nodeID)
	if !ok {
		return
	}
	var req struct {
		RunID string `json:"runId"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSONBody(r, &req); err != nil {
			writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid_request", Message: "请求格式不正确。", Details: err.Error()})
			return
		}
	}
	if nodeID == team.LocalNodeID {
		tr := a.activeTeamRuntime()
		if tr == nil || tr.Exchange == nil {
			writeAPIError(w, http.StatusServiceUnavailable, apiError{Code: "exchange_unavailable", Message: "文件交换区尚未启用。"})
			return
		}
		cfg, version := a.localNodeDebugConfig()
		ref, err := node.ExportRunBundleWithLocalExchange(r.Context(), cfg, version, strings.TrimSpace(req.RunID), tr.Exchange)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, apiError{
				Code:    "node_bundle_failed",
				Message: "生成本机诊断包失败。",
				Details: err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"bundle": ref})
		return
	}
	ref, err := provider.ExportRunBundle(r.Context(), strings.TrimSpace(req.RunID))
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, apiError{
			Code:    "node_bundle_failed",
			Message: "生成远端诊断包失败。",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bundle": ref})
}

func (a *App) handleAdminNodeUpgrade(w http.ResponseWriter, r *http.Request) {
	nodeID := team.NormalizeNodeID(r.PathValue("id"))
	if nodeID == team.LocalNodeID {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "use_local_upgrade_endpoint",
			Message: "本机后端升级请使用「对话后端 → 升级」入口。",
		})
		return
	}
	_, provider, ok := a.resolveRemoteNodeProviderForAdmin(w, nodeID)
	if !ok {
		return
	}
	var req team.HarnessUpgradeRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid_request", Message: "请求格式不正确。", Details: err.Error()})
		return
	}
	res, err := provider.UpgradeHarness(context.Background(), &req)
	if err != nil {
		if strings.Contains(err.Error(), node.ErrBackendBusy.Error()) {
			writeAPIError(w, http.StatusConflict, apiError{
				Code:    node.ErrBackendBusy.Error(),
				Message: "远端节点当前仍有该后端的活跃执行，请等待任务结束或停止后再升级。",
				Details: err.Error(),
			})
			return
		}
		writeAPIError(w, http.StatusBadGateway, apiError{
			Code:    "node_upgrade_failed",
			Message: "远端 Harness 升级失败。",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (a *App) handleAdminNodePortProxy(w http.ResponseWriter, r *http.Request) {
	nodeID := team.NormalizeNodeID(r.PathValue("id"))
	if nodeID == team.LocalNodeID {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "local_proxy_unsupported",
			Message: "本机预览请直接访问对应本地预览端口。",
		})
		return
	}
	nh, _, ok := a.resolveRemoteNodeProviderForAdmin(w, nodeID)
	if !ok {
		return
	}
	port, err := strconv.Atoi(strings.TrimSpace(r.PathValue("port")))
	if err != nil || port <= 0 || port > 65535 {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid_port", Message: "端口号无效。"})
		return
	}
	subPath := "/" + strings.TrimLeft(r.PathValue("rest"), "/")
	nh.ProxyNodeHTTP(r.Context(), nodeID, port, subPath, w, r)
}
