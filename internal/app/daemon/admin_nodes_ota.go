package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type adminNodeSelfUpgradeRequest struct {
	Force bool `json:"force,omitempty"`
}

type adminNodeSelfUpgradeResponse struct {
	Accepted        bool   `json:"accepted"`
	RequiresManual  bool   `json:"requiresManual,omitempty"`
	TargetVersion   string `json:"targetVersion,omitempty"`
	Message         string `json:"message,omitempty"`
	ManualCommand   string `json:"manualCommand,omitempty"`
	ManualCommandOS string `json:"manualCommandOS,omitempty"`
	HubBaseURL      string `json:"hubBaseURL,omitempty"`
}

type nodeSelfUpgradeOutcome struct {
	HTTPStatus      int
	ErrorCode       string
	ErrorMessage    string
	ErrorDetails    any
	Accepted        bool
	RequiresManual  bool
	Busy            bool
	TargetVersion   string
	Message         string
	ManualCommand   string
	ManualCommandOS string
	HubBaseURL      string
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

	outcome := a.executeRemoteNodeSelfUpgrade(r.Context(), rawID, req.Force, r.Host)
	if outcome.ErrorCode != "" {
		writeAPIError(w, outcome.HTTPStatus, apiError{
			Code:    outcome.ErrorCode,
			Message: outcome.ErrorMessage,
			Details: outcome.ErrorDetails,
		})
		return
	}
	writeJSON(w, http.StatusOK, adminNodeSelfUpgradeResponse{
		Accepted:        outcome.Accepted,
		RequiresManual:  outcome.RequiresManual,
		TargetVersion:   outcome.TargetVersion,
		Message:         outcome.Message,
		ManualCommand:   outcome.ManualCommand,
		ManualCommandOS: outcome.ManualCommandOS,
		HubBaseURL:      outcome.HubBaseURL,
	})
}

func (a *App) mintNodeManualUpgradeCommand(nh *nodehub.Server, nodeRec team.NodeRecord, requestHost string) (cmd, targetOS, hubBaseURL string) {
	if a == nil || nh == nil {
		return "", "", ""
	}
	a.ensureNodeHubDistribution(nh)
	sess, err := nh.Onboarding().CreateSession(nodehub.CreateOnboardingSessionOptions{
		TargetOS:    strings.ToLower(strings.TrimSpace(nodeRec.OS)),
		HintNodeID:  nodeRec.ID,
		DisplayName: nodeRec.DisplayName,
	})
	if err != nil {
		return "", "", ""
	}
	loaded := a.loadAdminConfigOrDefault()
	hubBaseURL = strings.TrimRight(resolvePairingHubBaseURL(xutil.FirstNonEmpty(
		strings.TrimSpace(loaded.Config.NodeHub.PublicBaseURL),
		strings.TrimSpace(nh.Settings().PublicBaseURL),
		nh.BaseURL(),
	), requestHost), "/")
	view := buildAdminNodeOnboardingSessionView(sess, hubBaseURL, nil)
	return view.OneLineCommand, view.TargetOS, view.HubBaseURL
}

func (a *App) executeRemoteNodeSelfUpgrade(ctx context.Context, rawID string, force bool, requestHost string) nodeSelfUpgradeOutcome {
	rawID = strings.TrimSpace(rawID)
	if rawID == "" {
		return nodeSelfUpgradeOutcome{
			HTTPStatus:   http.StatusBadRequest,
			ErrorCode:    "invalid_request",
			ErrorMessage: "缺少节点 ID。",
		}
	}
	nodeID := team.NormalizeNodeID(rawID)
	if nodeID == team.LocalNodeID {
		return nodeSelfUpgradeOutcome{
			HTTPStatus:   http.StatusBadRequest,
			ErrorCode:    "use_local_upgrade_endpoint",
			ErrorMessage: "本机节点请使用宿主机自身升级入口。",
		}
	}
	nh := a.activeNodeHub()
	if nh == nil {
		return nodeSelfUpgradeOutcome{
			HTTPStatus:   http.StatusServiceUnavailable,
			ErrorCode:    "node_hub_disabled",
			ErrorMessage: "未启用 Hub 多机节点服务。",
		}
	}
	store, err := a.openNodesStoreForAdmin()
	if err != nil || store == nil {
		details := ""
		if err != nil {
			details = err.Error()
		}
		return nodeSelfUpgradeOutcome{
			HTTPStatus:   http.StatusServiceUnavailable,
			ErrorCode:    "nodes_store_unavailable",
			ErrorMessage: "节点存储不可用。",
			ErrorDetails: details,
		}
	}
	nodeRec, err := store.GetNode(ctx, nodeID)
	if err != nil {
		if errors.Is(err, team.ErrNotFound) {
			return nodeSelfUpgradeOutcome{
				HTTPStatus:   http.StatusNotFound,
				ErrorCode:    "node_not_found",
				ErrorMessage: "未找到指定节点。",
			}
		}
		return nodeSelfUpgradeOutcome{
			HTTPStatus:   http.StatusInternalServerError,
			ErrorCode:    "node_query_failed",
			ErrorMessage: "读取节点信息失败。",
			ErrorDetails: err.Error(),
		}
	}
	hubVersion := xutil.FirstNonEmpty(strings.TrimSpace(a.currentBinaryVersion()), "dev")
	if !nh.Registry().IsOnline(nodeID) {
		manualCmd, manualOS, hubURL := a.mintNodeManualUpgradeCommand(nh, nodeRec, requestHost)
		var details any
		if manualCmd != "" {
			details = map[string]any{
				"manualCommand":   manualCmd,
				"manualCommandOS": manualOS,
				"hubBaseURL":      hubURL,
			}
		}
		return nodeSelfUpgradeOutcome{
			HTTPStatus:      http.StatusServiceUnavailable,
			ErrorCode:       "node_offline",
			ErrorMessage:    "目标节点当前处于离线状态。",
			ErrorDetails:    details,
			RequiresManual:  manualCmd != "",
			TargetVersion:   hubVersion,
			ManualCommand:   manualCmd,
			ManualCommandOS: manualOS,
			HubBaseURL:      hubURL,
		}
	}

	targetOS := strings.TrimSpace(nodeRec.OS)
	targetArch := strings.TrimSpace(nodeRec.Arch)
	if targetOS == "" || targetArch == "" {
		return nodeSelfUpgradeOutcome{
			HTTPStatus:   http.StatusBadRequest,
			ErrorCode:    "node_platform_unknown",
			ErrorMessage: "节点未上报操作系统或架构信息，无法分发升级二进制。",
		}
	}

	a.ensureNodeHubDistribution(nh)
	_, sha256Hex, err := nh.BinaryDistributor().ResolveBinary(ctx, targetOS, targetArch)
	if err != nil {
		switch {
		case errors.Is(err, nodehub.ErrUnsupportedPlatform):
			return nodeSelfUpgradeOutcome{
				HTTPStatus:   http.StatusBadRequest,
				ErrorCode:    "unsupported_platform",
				ErrorMessage: "节点平台不受支持。",
				ErrorDetails: err.Error(),
			}
		case errors.Is(err, nodehub.ErrCrossOSBinaryUnavailable):
			return nodeSelfUpgradeOutcome{
				HTTPStatus:   http.StatusNotFound,
				ErrorCode:    "cross_os_binary_unavailable",
				ErrorMessage: "当前 Hub 缺少对应平台的同版本节点二进制。",
				ErrorDetails: err.Error(),
			}
		default:
			return nodeSelfUpgradeOutcome{
				HTTPStatus:   http.StatusBadGateway,
				ErrorCode:    "binary_resolve_failed",
				ErrorMessage: "准备节点升级二进制失败。",
				ErrorDetails: err.Error(),
			}
		}
	}

	loaded := a.loadAdminConfigOrDefault()
	hubBaseURL := strings.TrimRight(resolvePairingHubBaseURL(xutil.FirstNonEmpty(
		strings.TrimSpace(loaded.Config.NodeHub.PublicBaseURL),
		strings.TrimSpace(nh.Settings().PublicBaseURL),
		nh.BaseURL(),
	), requestHost), "/")
	downloadURL := hubBaseURL + nodehub.BinaryDownloadPrefix + strings.ToLower(targetOS) + "/" + strings.ToLower(targetArch)

	callCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var rpcResp nodehub.NodeSelfUpgradeResponse
	err = nh.Registry().Call(callCtx, nodeID, nodehub.MethodNodeSelfUpgrade, nodehub.NodeSelfUpgradeRequest{
		TargetVersion: hubVersion,
		DownloadURL:   downloadURL,
		SHA256:        sha256Hex,
		Force:         force,
	}, &rpcResp)
	if err != nil {
		var rpcErr *nodehub.RPCError
		if (errors.As(err, &rpcErr) && rpcErr.Code == "node_busy") || strings.Contains(err.Error(), "node_busy") {
			reason := err.Error()
			if rpcErr != nil && strings.TrimSpace(rpcErr.Message) != "" {
				reason = rpcErr.Message
			}
			return nodeSelfUpgradeOutcome{
				HTTPStatus:    http.StatusConflict,
				ErrorCode:     "node_busy",
				ErrorMessage:  "节点当前仍有活跃任务或交互会话，请等待结束或开启强制升级后重试。",
				ErrorDetails:  parseNodeBusyDetails(reason),
				Busy:          true,
				TargetVersion: hubVersion,
			}
		}
		if errors.Is(err, nodehub.ErrNodeOffline) {
			manualCmd, manualOS, hubURL := a.mintNodeManualUpgradeCommand(nh, nodeRec, requestHost)
			var details any
			if manualCmd != "" {
				details = map[string]any{
					"manualCommand":   manualCmd,
					"manualCommandOS": manualOS,
					"hubBaseURL":      hubURL,
				}
			}
			return nodeSelfUpgradeOutcome{
				HTTPStatus:      http.StatusServiceUnavailable,
				ErrorCode:       "node_offline",
				ErrorMessage:    "目标节点当前处于离线状态。",
				ErrorDetails:    details,
				RequiresManual:  manualCmd != "",
				TargetVersion:   hubVersion,
				ManualCommand:   manualCmd,
				ManualCommandOS: manualOS,
				HubBaseURL:      hubURL,
			}
		}
		if isLegacySelfUpgradeMethodErr(err, nodeRec.ProtocolVersion) {
			manualCmd, manualOS, hubURL := a.mintNodeManualUpgradeCommand(nh, nodeRec, requestHost)
			return nodeSelfUpgradeOutcome{
				HTTPStatus:      http.StatusOK,
				Accepted:        false,
				RequiresManual:  true,
				TargetVersion:   hubVersion,
				ManualCommand:   manualCmd,
				ManualCommandOS: manualOS,
				HubBaseURL:      hubURL,
				Message:         "该节点当前运行旧版协议（未内置远端 OTA 能力），请先在目标机器执行一次下方一键升级命令；升级后即可直接从管理页或飞书一键 OTA 升级。",
			}
		}
		return nodeSelfUpgradeOutcome{
			HTTPStatus:   http.StatusBadGateway,
			ErrorCode:    "node_self_upgrade_failed",
			ErrorMessage: "下发节点自升级指令失败。",
			ErrorDetails: err.Error(),
		}
	}

	return nodeSelfUpgradeOutcome{
		HTTPStatus:    http.StatusOK,
		Accepted:      rpcResp.Accepted,
		TargetVersion: xutil.FirstNonEmpty(strings.TrimSpace(rpcResp.TargetVersion), hubVersion),
		Message:       rpcResp.Message,
	}
}

func isLegacySelfUpgradeMethodErr(err error, nodeProtocol int) bool {
	if err == nil {
		return false
	}
	var rpcErr *nodehub.RPCError
	if errors.As(err, &rpcErr) {
		switch strings.ToUpper(strings.TrimSpace(rpcErr.Code)) {
		case "UNKNOWN_METHOD", "NOT_IMPLEMENTED", "METHOD_NOT_FOUND":
			return true
		}
	}
	lower := strings.ToLower(err.Error())
	for _, needle := range []string{"unknown method", "unknown rpc", "not implemented", "unsupported method", "method not found"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return nodeProtocol > 0 && nodeProtocol < nodehub.MinCompatibleProtocolVersion
}

func (a *App) handleNodeSelfUpgradeDaemonCommandLocked(command control.DaemonCommand) []eventcontract.Event {
	nodeID := team.NormalizeNodeID(command.NodeID)
	a.mu.Unlock()
	outcome := a.executeRemoteNodeSelfUpgrade(context.Background(), nodeID, command.Force, "")
	a.mu.Lock()

	surfaceID := command.SurfaceSessionID
	mkNotice := func(code, title, text string, buttons []control.CommandCatalogButton) []eventcontract.Event {
		return []eventcontract.Event{{
			Kind:             eventcontract.KindNotice,
			GatewayID:        command.GatewayID,
			SurfaceSessionID: surfaceID,
			SourceMessageID:  command.SourceMessageID,
			Notice: &control.Notice{
				Code:          code,
				Title:         title,
				Text:          text,
				ActionButtons: buttons,
			},
		}}
	}

	if outcome.ErrorCode == "" && outcome.Accepted {
		targetVer := xutil.FirstNonEmpty(outcome.TargetVersion, "最新版本")
		return mkNotice(
			"node_self_upgrade_accepted",
			"已下发节点 OTA 升级",
			fmt.Sprintf("已向节点 `%s` 下发 OTA 升级至 `%s`，节点正在替换程序并重启，重连后会自动通知。", nodeID, targetVer),
			nil,
		)
	}
	if outcome.Busy {
		text := outcome.ErrorMessage
		if detailsMap, ok := outcome.ErrorDetails.(map[string]any); ok {
			if reason, ok := detailsMap["reason"].(string); ok && strings.TrimSpace(reason) != "" {
				text += "\n详情：" + reason
			}
		}
		return mkNotice(
			"node_self_upgrade_busy",
			"节点当前忙碌，未执行升级",
			text,
			[]control.CommandCatalogButton{{
				Label:       "强制升级（中断当前任务）",
				Kind:        control.CommandCatalogButtonAction,
				CommandText: fmt.Sprintf("/node upgrade %s --force", nodeID),
				Style:       "danger",
			}},
		)
	}
	if outcome.RequiresManual && strings.TrimSpace(outcome.ManualCommand) != "" {
		fenceLang := "sh"
		if strings.EqualFold(outcome.ManualCommandOS, "windows") {
			fenceLang = "powershell"
		}
		title := "请先在目标机器执行一次升级命令"
		intro := xutil.FirstNonEmpty(outcome.Message, outcome.ErrorMessage)
		if outcome.ErrorCode == "node_offline" {
			title = "节点离线：可手动执行升级命令"
			intro = fmt.Sprintf("节点 `%s` 当前处于离线状态。请在目标机器恢复在线后直接运行下面这条一次性安装/升级命令（若节点上线后版本兼容，后续也可直接 `/node upgrade %s`）：", nodeID, nodeID)
		} else {
			intro += fmt.Sprintf("\n升级完成重连后，后续即可直接在飞书运行 `/node upgrade %s` 或在管理页一键 OTA 升级。", nodeID)
		}
		text := fmt.Sprintf("%s\n\n```%s\n%s\n```", intro, fenceLang, outcome.ManualCommand)
		return mkNotice("node_self_upgrade_manual_required", title, text, nil)
	}
	errText := xutil.FirstNonEmpty(outcome.ErrorMessage, outcome.Message, "下发节点升级失败。")
	if s, ok := outcome.ErrorDetails.(string); ok && strings.TrimSpace(s) != "" {
		errText += "\n详情：" + s
	}
	return mkNotice(
		xutil.FirstNonEmpty(outcome.ErrorCode, "node_self_upgrade_failed"),
		"节点升级失败",
		errText,
		nil,
	)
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
