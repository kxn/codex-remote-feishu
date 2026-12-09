package daemon

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type adminNodesOnboardingCreateRequest struct {
	TargetOS    string `json:"targetOS,omitempty"`
	HintNodeID  string `json:"hintNodeId,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	TTLMinutes  int    `json:"ttlMinutes,omitempty"`
}

type adminNodeOnboardingSession struct {
	ID                string            `json:"id"`
	TargetOS          string            `json:"targetOS"`
	HintNodeID        string            `json:"hintNodeId,omitempty"`
	DisplayName       string            `json:"displayName,omitempty"`
	HubBaseURL        string            `json:"hubBaseURL"`
	OneLineCommand    string            `json:"oneLineCommand"`
	ManualPairCommand string            `json:"manualPairCommand"`
	LinuxCommand      string            `json:"linuxCommand,omitempty"`
	WindowsCommand    string            `json:"windowsCommand,omitempty"`
	Status            string            `json:"status"`
	PairedNodeID      string            `json:"pairedNodeId,omitempty"`
	Node              *adminNodeSummary `json:"node,omitempty"`
	ExpiresAt         time.Time         `json:"expiresAt"`
}

func (a *App) ensureNodeHubDistribution(nh *nodehub.Server) {
	if a == nil || nh == nil {
		return
	}
	stateDir := strings.TrimSpace(a.snapshotHeadlessRuntime().Paths.StateDir)
	if stateDir == "" {
		if tr := a.activeTeamRuntime(); tr != nil && tr.Workspaces != nil {
			stateDir = strings.TrimSpace(tr.Workspaces.StateDir())
		}
	}
	hubVersion := xutil.FirstNonEmpty(strings.TrimSpace(a.currentBinaryVersion()), "dev")
	var selfExeFn func() (string, error)
	if bin := strings.TrimSpace(a.headlessRuntime.BinaryPath); bin != "" {
		selfExeFn = func() (string, error) { return bin, nil }
	}
	nh.BinaryDistributor().ConfigureDefaults(nodehub.BinaryDistributorConfig{
		StateDir:         stateDir,
		HubVersion:       hubVersion,
		Repository:       strings.TrimSpace(os.Getenv(config.CodexRemoteRepoEnv)),
		ReleaseBaseURL:   strings.TrimSpace(os.Getenv(config.CodexRemoteBaseURLEnv)),
		SelfExecutableFn: selfExeFn,
	})
	nh.MountDistributionRoutes()
}

func (a *App) handleAdminNodesOnboardingCreate(w http.ResponseWriter, r *http.Request) {
	nh := a.activeNodeHub()
	if nh == nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "node_hub_disabled",
			Message: "未启用 Hub 多机节点服务（请先在配置中开启 nodeHub.enabled）。",
		})
		return
	}
	var req adminNodesOnboardingCreateRequest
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

	targetOS := strings.ToLower(strings.TrimSpace(req.TargetOS))
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	switch targetOS {
	case "linux", "darwin", "windows":
	default:
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_target_os",
			Message: "不支持的目标操作系统，仅支持 linux、darwin 或 windows。",
			Details: req.TargetOS,
		})
		return
	}

	ttl := nodehub.DefaultOnboardingSessionTTL
	if req.TTLMinutes > 0 {
		ttl = time.Duration(req.TTLMinutes) * time.Minute
	}

	a.ensureNodeHubDistribution(nh)
	sess, err := nh.Onboarding().CreateSession(nodehub.CreateOnboardingSessionOptions{
		TargetOS:    targetOS,
		HintNodeID:  req.HintNodeID,
		DisplayName: req.DisplayName,
		TTL:         ttl,
	})
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "onboarding_create_failed",
			Message: "创建节点引导会话失败。",
			Details: err.Error(),
		})
		return
	}

	loaded := a.loadAdminConfigOrDefault()
	hubBaseURL := resolvePairingHubBaseURL(xutil.FirstNonEmpty(
		strings.TrimSpace(loaded.Config.NodeHub.PublicBaseURL),
		strings.TrimSpace(nh.Settings().PublicBaseURL),
		nh.BaseURL(),
	), r.Host)
	writeJSON(w, http.StatusOK, buildAdminNodeOnboardingSessionView(sess, hubBaseURL, nil))
}

// handleAdminNodeOrOnboardingActionGet dispatches 5-segment GET /api/admin/nodes/{id}/{action}
// routes so /api/admin/nodes/onboarding/{sessionId} and /api/admin/nodes/{id}/(doctor|logs|procs)
// coexist without violating net/http ServeMux wildcard precedence.
func (a *App) handleAdminNodeOrOnboardingActionGet(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "onboarding" {
		a.handleAdminNodesOnboardingGet(w, r)
		return
	}
	switch strings.TrimSpace(r.PathValue("action")) {
	case "doctor":
		a.handleAdminNodeDoctor(w, r)
	case "logs":
		a.handleAdminNodeLogs(w, r)
	case "procs":
		a.handleAdminNodeProcs(w, r)
	default:
		handleUnknownAPIPath(w, r)
	}
}

func (a *App) handleAdminNodesOnboardingGet(w http.ResponseWriter, r *http.Request) {
	nh := a.activeNodeHub()
	if nh == nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "node_hub_disabled",
			Message: "未启用 Hub 多机节点服务（请先在配置中开启 nodeHub.enabled）。",
		})
		return
	}
	sessionID := ""
	if strings.TrimSpace(r.PathValue("id")) == "onboarding" {
		sessionID = strings.TrimSpace(r.PathValue("action"))
	} else {
		sessionID = strings.TrimSpace(r.PathValue("id"))
	}
	if sessionID == "" {
		const prefix = "/api/admin/nodes/onboarding/"
		if strings.HasPrefix(r.URL.Path, prefix) {
			sessionID = strings.Trim(strings.TrimPrefix(r.URL.Path, prefix), "/")
		}
	}
	if sessionID == "" {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "缺少引导会话 ID。",
		})
		return
	}

	sess, ok := nh.Onboarding().GetSession(sessionID)
	if !ok {
		writeAPIError(w, http.StatusNotFound, apiError{
			Code:    "onboarding_session_not_found",
			Message: "未找到对应的节点引导会话或会话已过期清理。",
		})
		return
	}

	var matchedNode *adminNodeSummary
	if sess.NodeID != "" {
		if nh.Registry().IsOnline(sess.NodeID) {
			if updated, marked := nh.Onboarding().MarkOnlineReady(sess.NodeID); marked {
				sess = updated
			}
		}
		if store, err := a.openNodesStoreForAdmin(); err == nil && store != nil {
			if summaries, err := a.buildAdminNodeSummaries(r.Context(), store); err == nil {
				for i := range summaries {
					if summaries[i].ID == sess.NodeID {
						copySummary := summaries[i]
						matchedNode = &copySummary
						break
					}
				}
			}
		}
	}

	loaded := a.loadAdminConfigOrDefault()
	hubBaseURL := resolvePairingHubBaseURL(xutil.FirstNonEmpty(
		strings.TrimSpace(loaded.Config.NodeHub.PublicBaseURL),
		strings.TrimSpace(nh.Settings().PublicBaseURL),
		nh.BaseURL(),
	), r.Host)
	writeJSON(w, http.StatusOK, buildAdminNodeOnboardingSessionView(sess, hubBaseURL, matchedNode))
}

func buildAdminNodeOnboardingSessionView(sess nodehub.OnboardingSession, hubBaseURL string, nodeSummary *adminNodeSummary) adminNodeOnboardingSession {
	trimmedHub := strings.TrimRight(strings.TrimSpace(hubBaseURL), "/")
	targetOS := strings.ToLower(strings.TrimSpace(sess.TargetOS))
	if targetOS == "" {
		targetOS = runtime.GOOS
	}

	escapedToken := url.QueryEscape(sess.Token)
	linuxCmd := fmt.Sprintf(`curl -fsSL "%s%s?token=%s" | sh`, trimmedHub, nodehub.BootstrapShellPath, escapedToken)
	windowsCmd := fmt.Sprintf(`irm "%s%s?token=%s" | iex`, trimmedHub, nodehub.BootstrapPS1Path, escapedToken)
	oneLine := linuxCmd
	if targetOS == "windows" {
		oneLine = windowsCmd
	}

	manualCmd := fmt.Sprintf("codex-remote node pair --hub %s --token %s", trimmedHub, sess.Token)
	if sess.HintNodeID != "" {
		manualCmd += fmt.Sprintf(" --node-id %s", sess.HintNodeID)
	}
	if sess.DisplayName != "" {
		manualCmd += fmt.Sprintf(" --name %q", sess.DisplayName)
	}

	return adminNodeOnboardingSession{
		ID:                sess.SessionID,
		TargetOS:          targetOS,
		HintNodeID:        sess.HintNodeID,
		DisplayName:       sess.DisplayName,
		HubBaseURL:        trimmedHub,
		OneLineCommand:    oneLine,
		ManualPairCommand: manualCmd,
		LinuxCommand:      linuxCmd,
		WindowsCommand:    windowsCmd,
		Status:            sess.Status,
		PairedNodeID:      sess.NodeID,
		Node:              nodeSummary,
		ExpiresAt:         sess.ExpiresAt,
	}
}
