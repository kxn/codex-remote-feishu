package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/surfaceresume"
	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type adminNodeSummary struct {
	ID                   string                                    `json:"id"`
	DisplayName          string                                    `json:"displayName,omitempty"`
	IsLocal              bool                                      `json:"isLocal"`
	OS                   string                                    `json:"os,omitempty"`
	Arch                 string                                    `json:"arch,omitempty"`
	Hostname             string                                    `json:"hostname,omitempty"`
	AgentVersion         string                                    `json:"agentVersion,omitempty"`
	BootID               string                                    `json:"bootId,omitempty"`
	BuildFingerprint     string                                    `json:"buildFingerprint,omitempty"`
	ProtocolVersion      int                                       `json:"protocolVersion,omitempty"`
	DefaultWorkspaceRoot string                                    `json:"defaultWorkspaceRoot,omitempty"`
	InstallMode          string                                    `json:"installMode,omitempty"`
	ExecutablePath       string                                    `json:"executablePath,omitempty"`
	Compatibility        team.NodeCompatibilityStatus              `json:"compatibility,omitempty"`
	CompatibilityReason  string                                    `json:"compatibilityReason,omitempty"`
	Backends             []string                                  `json:"backends,omitempty"`
	LocalProfiles        map[string][]string                       `json:"localProfiles,omitempty"`
	BackendsDetail       []team.NodeBackendCapability              `json:"backendsDetail,omitempty"`
	LocalProfilesDetail  map[string][]team.NodeLocalProfileSummary `json:"localProfilesDetail,omitempty"`
	Usage                *nodeUsageSummary                         `json:"usage,omitempty"`
	Status               team.NodeStatus                           `json:"status"`
	Online               bool                                      `json:"online"`
	LastHeartbeatAt      *time.Time                                `json:"lastHeartbeatAt,omitempty"`
	UpdatedAt            time.Time                                 `json:"updatedAt"`
}

type adminNodesListResponse struct {
	NodeHubEnabled      bool               `json:"nodeHubEnabled"`
	HubVersion          string             `json:"hubVersion,omitempty"`
	HubBuildFingerprint string             `json:"hubBuildFingerprint,omitempty"`
	HubProtocolVersion  int                `json:"hubProtocolVersion,omitempty"`
	ListenAddr          string             `json:"listenAddr,omitempty"`
	BaseURL             string             `json:"baseURL,omitempty"`
	Nodes               []adminNodeSummary `json:"nodes"`
}

type adminNodesPairingTokenRequest struct {
	HintNodeID  string `json:"hintNodeId,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	TTLMinutes  int    `json:"ttlMinutes,omitempty"`
}

type adminNodesPairingTokenResponse struct {
	Token      string    `json:"token"`
	ExpiresAt  time.Time `json:"expiresAt"`
	HubBaseURL string    `json:"hubBaseURL"`
	Command    string    `json:"command"`
}

func (a *App) openNodesStoreForAdmin() (*team.Store, error) {
	if a == nil {
		return nil, fmt.Errorf("app is nil")
	}
	if tr := a.activeTeamRuntime(); tr != nil && tr.Store != nil {
		return tr.Store, nil
	}
	a.nodeStoreMu.Lock()
	defer a.nodeStoreMu.Unlock()
	if a.nodeStore != nil {
		return a.nodeStore, nil
	}
	stateDir := strings.TrimSpace(a.snapshotHeadlessRuntime().Paths.StateDir)
	if stateDir == "" {
		return nil, fmt.Errorf("state dir unavailable for node store")
	}
	store, err := team.OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		return nil, err
	}
	a.nodeStore = store
	return store, nil
}

func (a *App) closeNodeStore() {
	if a == nil {
		return
	}
	a.clearSingleChatExchange()
	a.nodeStoreMu.Lock()
	store := a.nodeStore
	a.nodeStore = nil
	a.nodeStoreMu.Unlock()
	if store != nil {
		_ = store.Close()
	}
}

func (a *App) ConfigureNodeHub(cfg config.NodeHubSettings) error {
	if a == nil {
		return nil
	}
	if !cfg.Enabled {
		a.nodeHubMu.Lock()
		prev := a.nodeHub
		a.nodeHub = nil
		a.nodeHubMu.Unlock()
		if prev != nil {
			shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = prev.Shutdown(shutCtx)
			cancel()
		}
		return nil
	}

	var store *team.Store
	tr := a.activeTeamRuntime()
	if tr != nil {
		store = tr.Store
	} else {
		store, _ = a.openNodesStoreForAdmin()
	}
	// Construct new server before shutting down previous one so invalid configs never take down the active Hub.
	srv, err := nodehub.NewServer(cfg, store, http.HandlerFunc(a.serveTeamToolHTTP))
	if err != nil {
		return err
	}

	a.nodeHubMu.Lock()
	prev := a.nodeHub
	serveCtx := a.nodeHubServeCtx
	a.nodeHubMu.Unlock()
	if prev != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = prev.Shutdown(shutCtx)
		cancel()
	}

	a.nodeHubMu.Lock()
	a.nodeHub = srv
	a.nodeHubMu.Unlock()
	srv.Registry().SetHubIdentity(strings.TrimSpace(a.serverIdentity.Version), a.localNodeBuildFingerprint())
	a.ensureNodeHubDistribution(srv)
	srv.Registry().SetRestartHandler(func(ev nodehub.NodeRestartEvent) {
		prevFP, newFP := "", ""
		if ev.VersionChanged {
			prevFP, newFP = "prev", "curr"
		}
		go a.handleNodeRestartNotice(ev.NodeID, ev.DisplayName, ev.CurrentBootID, ev.PreviousVersion, ev.CurrentVersion, prevFP, newFP)
	})
	a.ensureNodeHubExchange(srv)
	a.attachNodeHubRemoteSingleChat(srv)
	if tr != nil {
		a.attachNodeHubToTeamRuntime(tr)
	} else {
		srv.Registry().SetNodeLifecycleHooks(
			func(nodeID string) {
				srv.Onboarding().MarkOnlineReady(nodeID)
			},
			nil,
		)
	}
	if serveCtx != nil && serveCtx.Err() == nil {
		if bindErr := srv.Bind(); bindErr != nil {
			a.nodeHubMu.Lock()
			if a.nodeHub == srv {
				a.nodeHub = nil
			}
			a.nodeHubMu.Unlock()
			return bindErr
		}
		go func() {
			if serveErr := srv.Serve(serveCtx); serveErr != nil && serveErr != http.ErrServerClosed {
				log.Printf("nodeHub serve stopped: %v", serveErr)
			}
		}()
	}
	return nil
}

func (a *App) attachNodeHubToTeamRuntime(tr *TeamRuntime) {
	if a == nil || tr == nil {
		return
	}
	nh := a.activeNodeHub()
	if nh == nil {
		return
	}
	if tr.Exchange != nil {
		nh.AttachExchangeRoutes(func(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
			exchange.MountNodeRoutes(mux, wrap, tr.Exchange)
		})
	}
	stateDir := strings.TrimSpace(a.snapshotHeadlessRuntime().Paths.StateDir)
	if stateDir == "" && tr.Workspaces != nil {
		stateDir = strings.TrimSpace(tr.Workspaces.StateDir())
	}
	if stateDir != "" && (nh.Settings().GitRelay.Enabled == nil || *nh.Settings().GitRelay.Enabled) {
		relay := nodehub.NewGitRelay(filepath.Join(stateDir, "git-relay"), false)
		nh.AttachGitRelay(relay)
	}
	if tr.Carrier != nil {
		nh.Registry().SetRunStreamHandler(tr.Carrier.HandleRemoteStreamEvent)
	}
	nh.Registry().SetNodeLifecycleHooks(
		func(nodeID string) {
			nh.Onboarding().MarkOnlineReady(nodeID)
			if tr.Coordinator != nil {
				tr.Coordinator.WakeWaitingNode(context.Background(), nodeID)
			}
		},
		func(nodeID string, runIDs []string) {
			if tr.Carrier != nil {
				tr.Carrier.HandleRemoteNodeOffline(nodeID, runIDs)
			}
		},
	)
	if tr.Coordinator != nil {
		tr.Coordinator.SetNodeOnlineChecker(func(nodeID string) bool {
			return nh.Registry().IsOnline(nodeID)
		})
		tr.Coordinator.SetRemoteProviderLookup(func(nodeID string) team.NodeProvider {
			return nodehub.NewRemoteNodeProvider(nodeID, nh.Registry(), nh.BaseURL())
		})
		tr.Coordinator.SetWorkspaceBinder(a.bindProjectWorkspace)
		tr.Coordinator.SetWorkspaceGitEnabler(a.enableProjectGitWorkspace)
	}
}

func (a *App) activeNodeHub() *nodehub.Server {
	if a == nil {
		return nil
	}
	a.nodeHubMu.RLock()
	defer a.nodeHubMu.RUnlock()
	return a.nodeHub
}

func (a *App) buildAdminNodeSummaries(ctx context.Context, store *team.Store) ([]adminNodeSummary, error) {
	if store == nil {
		var err error
		store, err = a.openNodesStoreForAdmin()
		if err != nil {
			localCap := a.probeLocalNodeCapabilities(ctx)
			usage := a.collectNodeUsageSummaries(ctx, nil)
			var uPtr *nodeUsageSummary
			if u, ok := usage[team.LocalNodeID]; ok {
				copyU := u
				uPtr = &copyU
			}
			hb := localCap.LastHeartbeat
			return []adminNodeSummary{{
				ID:                   team.LocalNodeID,
				DisplayName:          "本机节点",
				IsLocal:              true,
				OS:                   localCap.OS,
				Arch:                 localCap.Arch,
				Hostname:             localCap.Hostname,
				AgentVersion:         localCap.AgentVersion,
				BuildFingerprint:     localCap.BuildFingerprint,
				ProtocolVersion:      localCap.ProtocolVersion,
				DefaultWorkspaceRoot: localCap.DefaultWorkspaceRoot,
				InstallMode:          localCap.InstallMode,
				ExecutablePath:       localCap.ExecutablePath,
				Compatibility:        team.NodeCompatibilityCompatible,
				Backends:             localCap.Backends,
				LocalProfiles:        localCap.LocalProfiles,
				BackendsDetail:       localCap.BackendsDetail,
				LocalProfilesDetail:  localCap.LocalProfilesDetail,
				Usage:                uPtr,
				Status:               team.NodeOnline,
				Online:               true,
				LastHeartbeatAt:      &hb,
				UpdatedAt:            hb,
			}}, nil
		}
	}
	records, err := store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	nh := a.activeNodeHub()
	localCap := a.probeLocalNodeCapabilities(ctx)
	hubVersion := localCap.AgentVersion
	hubFingerprint := localCap.BuildFingerprint
	hubProtocol := nodehub.ProtocolVersion
	usageByNode := a.collectNodeUsageSummaries(ctx, store)

	out := make([]adminNodeSummary, 0, len(records))
	for _, n := range records {
		isLocal := n.IsLocal || n.ID == team.LocalNodeID
		if isLocal {
			var uPtr *nodeUsageSummary
			if u, ok := usageByNode[team.LocalNodeID]; ok {
				copyU := u
				uPtr = &copyU
			}
			hb := localCap.LastHeartbeat
			updatedAt := n.UpdatedAt
			if updatedAt.IsZero() {
				updatedAt = hb
			}
			displayName := xutil.FirstNonEmpty(strings.TrimSpace(n.DisplayName), "本机节点")
			out = append(out, adminNodeSummary{
				ID:                   team.LocalNodeID,
				DisplayName:          displayName,
				IsLocal:              true,
				OS:                   localCap.OS,
				Arch:                 localCap.Arch,
				Hostname:             localCap.Hostname,
				AgentVersion:         localCap.AgentVersion,
				BootID:               n.BootID,
				BuildFingerprint:     localCap.BuildFingerprint,
				ProtocolVersion:      localCap.ProtocolVersion,
				DefaultWorkspaceRoot: localCap.DefaultWorkspaceRoot,
				InstallMode:          xutil.FirstNonEmpty(n.InstallMode, localCap.InstallMode),
				ExecutablePath:       localCap.ExecutablePath,
				Compatibility:        team.NodeCompatibilityCompatible,
				Backends:             localCap.Backends,
				LocalProfiles:        localCap.LocalProfiles,
				BackendsDetail:       localCap.BackendsDetail,
				LocalProfilesDetail:  localCap.LocalProfilesDetail,
				Usage:                uPtr,
				Status:               team.NodeOnline,
				Online:               true,
				LastHeartbeatAt:      &hb,
				UpdatedAt:            updatedAt,
			})
			continue
		}

		var backends []string
		_ = json.Unmarshal([]byte(n.BackendsJSON), &backends)
		backendsDetail := decodeNodeBackendsDetail(n)
		localProfiles, localProfilesDetail := decodeNodeLocalProfilesDetail(n)

		online := false
		if nh != nil {
			online = nh.Registry().IsOnline(n.ID)
		} else if n.Status == team.NodeOnline {
			online = true
		}
		status := n.Status
		if online {
			status = team.NodeOnline
		} else if status == "" {
			status = team.NodeOffline
		}
		var hbPtr *time.Time
		if !n.LastHeartbeatAt.IsZero() {
			t := n.LastHeartbeatAt
			hbPtr = &t
		}
		compat, compatReason := computeNodeCompatibility(n, hubVersion, hubFingerprint, hubProtocol)
		var uPtr *nodeUsageSummary
		if u, ok := usageByNode[n.ID]; ok {
			copyU := u
			uPtr = &copyU
		}
		out = append(out, adminNodeSummary{
			ID:                   n.ID,
			DisplayName:          n.DisplayName,
			IsLocal:              false,
			OS:                   n.OS,
			Arch:                 n.Arch,
			Hostname:             n.Hostname,
			AgentVersion:         n.AgentVersion,
			BootID:               n.BootID,
			BuildFingerprint:     n.BuildFingerprint,
			ProtocolVersion:      n.ProtocolVersion,
			DefaultWorkspaceRoot: n.DefaultWorkspaceRoot,
			InstallMode:          n.InstallMode,
			ExecutablePath:       n.ExecutablePath,
			Compatibility:        compat,
			CompatibilityReason:  compatReason,
			Backends:             backends,
			LocalProfiles:        localProfiles,
			BackendsDetail:       backendsDetail,
			LocalProfilesDetail:  localProfilesDetail,
			Usage:                uPtr,
			Status:               status,
			Online:               online,
			LastHeartbeatAt:      hbPtr,
			UpdatedAt:            n.UpdatedAt,
		})
	}
	return out, nil
}

func (a *App) handleAdminNodesList(w http.ResponseWriter, r *http.Request) {
	store, err := a.openNodesStoreForAdmin()
	if err != nil {
		// Fall back cleanly to live local probe if team.db cannot be opened yet.
		store = nil
	}
	nodes, err := a.buildAdminNodeSummaries(r.Context(), store)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "nodes_query_failed",
			Message: "读取节点列表失败。",
			Details: err.Error(),
		})
		return
	}
	nh := a.activeNodeHub()
	loaded := a.loadAdminConfigOrDefault()
	resp := adminNodesListResponse{
		NodeHubEnabled:      nh != nil,
		HubVersion:          strings.TrimSpace(a.serverIdentity.Version),
		HubBuildFingerprint: a.localNodeBuildFingerprint(),
		HubProtocolVersion:  nodehub.ProtocolVersion,
		Nodes:               nodes,
	}
	if nh != nil {
		resp.ListenAddr = nh.Addr()
		resp.BaseURL = resolvePairingHubBaseURL(xutil.FirstNonEmpty(strings.TrimSpace(loaded.Config.NodeHub.PublicBaseURL), nh.BaseURL()), r.Host)
	} else if pub := strings.TrimSpace(loaded.Config.NodeHub.PublicBaseURL); pub != "" {
		resp.BaseURL = strings.TrimRight(pub, "/")
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *App) handleAdminNodesPairingToken(w http.ResponseWriter, r *http.Request) {
	nh := a.activeNodeHub()
	if nh == nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "node_hub_disabled",
			Message: "未启用 Hub 多机节点服务（请先在配置中开启 nodeHub.enabled）。",
		})
		return
	}
	var req adminNodesPairingTokenRequest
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
	ttl := nodehub.DefaultPairingTokenTTL
	if req.TTLMinutes > 0 {
		ttl = time.Duration(req.TTLMinutes) * time.Minute
	}
	rec, err := nh.Pairing().Issue(ttl, req.HintNodeID, req.DisplayName)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "pairing_issue_failed",
			Message: "生成节点配对令牌失败。",
			Details: err.Error(),
		})
		return
	}
	loaded := a.loadAdminConfigOrDefault()
	baseURL := resolvePairingHubBaseURL(xutil.FirstNonEmpty(strings.TrimSpace(loaded.Config.NodeHub.PublicBaseURL), nh.BaseURL()), r.Host)
	cmd := fmt.Sprintf("codex-remote node pair --hub %s --token %s", baseURL, rec.Token)
	if rec.HintNodeID != "" {
		cmd += fmt.Sprintf(" --node-id %s", rec.HintNodeID)
	}
	writeJSON(w, http.StatusOK, adminNodesPairingTokenResponse{
		Token:      rec.Token,
		ExpiresAt:  rec.ExpiresAt,
		HubBaseURL: baseURL,
		Command:    cmd,
	})
}

func resolvePairingHubBaseURL(rawBaseURL, reqHost string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawBaseURL))
	if err != nil {
		return rawBaseURL
	}
	baseHost := strings.TrimSpace(parsed.Hostname())
	if ip := net.ParseIP(baseHost); ip != nil && ip.IsUnspecified() {
		hostOnly := strings.TrimSpace(reqHost)
		if h, _, splitErr := net.SplitHostPort(hostOnly); splitErr == nil {
			hostOnly = h
		} else {
			hostOnly = strings.Trim(hostOnly, "[]")
		}
		if hostOnly != "" {
			if reqIP := net.ParseIP(hostOnly); reqIP == nil || !reqIP.IsUnspecified() {
				if port := parsed.Port(); port != "" {
					parsed.Host = net.JoinHostPort(hostOnly, port)
				} else {
					parsed.Host = hostOnly
				}
				return strings.TrimRight(parsed.String(), "/")
			}
		}
	}
	return rawBaseURL
}

func (a *App) handleAdminNodeDelete(w http.ResponseWriter, r *http.Request) {
	store, storeErr := a.openNodesStoreForAdmin()
	if storeErr != nil {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{
			Code:    "nodes_store_unavailable",
			Message: "节点存储不可用。",
			Details: storeErr.Error(),
		})
		return
	}
	nodeID := strings.TrimSpace(r.PathValue("id"))
	if nodeID == "" {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid_request", Message: "缺少节点 ID。"})
		return
	}
	if nodeID == team.LocalNodeID {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "cannot_delete_local_node", Message: "内置本机节点 node:local 不可删除。"})
		return
	}
	err := store.DeleteNode(r.Context(), nodeID)
	switch {
	case errors.Is(err, team.ErrConflict):
		writeAPIError(w, http.StatusConflict, apiError{
			Code:    "node_in_use",
			Message: "该节点仍绑定了团队角色，请先解绑或迁移对应角色后再删除。",
			Details: err.Error(),
		})
	case errors.Is(err, team.ErrNotFound):
		writeAPIError(w, http.StatusNotFound, apiError{Code: "node_not_found", Message: "未找到指定节点。"})
	case errors.Is(err, team.ErrForbidden):
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "cannot_delete_local_node", Message: err.Error()})
	case err != nil:
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "node_delete_failed",
			Message: "删除节点失败。",
			Details: err.Error(),
		})
	default:
		if nh := a.activeNodeHub(); nh != nil {
			nh.Registry().Disconnect(nodeID)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (a *App) handleAdminExchangeStats(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	if tr.Exchange == nil {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{Code: "exchange_unavailable", Message: "文件交换区尚未启用。"})
		return
	}
	stats, err := tr.Exchange.UsageStats(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{Code: "exchange_stats_failed", Message: "获取存储用量失败。", Details: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (a *App) handleAdminExchangeGC(w http.ResponseWriter, r *http.Request) {
	tr, ok := a.requireTeamRuntime(w)
	if !ok {
		return
	}
	if tr.Exchange == nil {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{Code: "exchange_unavailable", Message: "文件交换区尚未启用。"})
		return
	}
	rep, err := tr.Exchange.RunGC(r.Context(), time.Now().UTC())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{Code: "exchange_gc_failed", Message: "清理过期交换对象失败。", Details: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func surfaceHasActiveFreeSessionState(surface *state.SurfaceConsoleRecord) bool {
	if surface == nil {
		return false
	}
	return strings.TrimSpace(surface.ClaimedWorkspaceKey) != "" ||
		strings.TrimSpace(surface.AttachedInstanceID) != "" ||
		strings.TrimSpace(surface.SelectedThreadID) != "" ||
		strings.TrimSpace(surface.PreparedThreadCWD) != "" ||
		strings.TrimSpace(surface.ActiveQueueItemID) != "" ||
		len(surface.QueuedQueueItemIDs) > 0 ||
		len(surface.QueueItems) > 0 ||
		len(surface.StagedImages) > 0 ||
		len(surface.StagedFiles) > 0 ||
		surface.PendingHeadless != nil ||
		surface.PendingTextInput != nil ||
		len(surface.PendingRequests) > 0 ||
		surface.ReviewSession != nil
}

func (a *App) inspectSingleChatGatewayState(gatewayID string) (int, []string) {
	gatewayID = canonicalGatewayID(gatewayID)
	if a == nil || gatewayID == "" {
		return 0, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	surfaces := map[string]bool{}
	workspacesSet := map[string]bool{}
	if a.surfaceResumeRuntime.store != nil {
		for surfaceID, entry := range a.surfaceResumeRuntime.store.Entries() {
			if matchSurfaceGateway(entry.GatewayID, surfaceID, gatewayID) {
				surfaces[surfaceID] = true
				if cwd := strings.TrimSpace(entry.ResumeThreadCWD); cwd != "" {
					workspacesSet[cwd] = true
				} else if wk := strings.TrimSpace(entry.ResumeWorkspaceKey); wk != "" {
					workspacesSet[wk] = true
				}
			}
		}
	}
	if a.service != nil {
		for _, surfaceID := range a.service.GatewaySurfaceIDs(gatewayID) {
			surface := a.service.Surface(surfaceID)
			if surfaceHasActiveFreeSessionState(surface) {
				surfaces[surfaceID] = true
				if ws := strings.TrimSpace(surface.ClaimedWorkspaceKey); ws != "" {
					workspacesSet[ws] = true
				}
			}
		}
	}
	workspaces := make([]string, 0, len(workspacesSet))
	for ws := range workspacesSet {
		workspaces = append(workspaces, ws)
	}
	sort.Strings(workspaces)
	return len(surfaces), workspaces
}

func (a *App) reconcileBoundTeamRoleGateways(ctx context.Context, store *team.Store) error {
	if a == nil || store == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	roles, err := store.ListRoles(ctx)
	if err != nil {
		return fmt.Errorf("list team roles for gateway reconciliation: %w", err)
	}
	seen := make(map[string]bool, len(roles))
	gateways := make([]string, 0, len(roles))
	for _, role := range roles {
		gatewayID := canonicalGatewayID(role.GatewayID)
		if gatewayID == "" || seen[gatewayID] {
			continue
		}
		seen[gatewayID] = true
		gateways = append(gateways, gatewayID)
	}
	sort.Strings(gateways)
	var errs []error
	for _, gatewayID := range gateways {
		if err := a.resetSingleChatGatewayState(gatewayID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (a *App) collectExclusiveManagedHeadlessForGatewayLocked(gatewayID string) []managedHeadlessStopTarget {
	if a == nil || a.service == nil || gatewayID == "" {
		return nil
	}
	surfaces := a.service.Surfaces()
	gatewaySurfaces := make([]*state.SurfaceConsoleRecord, 0)
	otherInstances := make(map[string]bool)
	for _, surface := range surfaces {
		if surface == nil {
			continue
		}
		if matchSurfaceGateway(surface.GatewayID, surface.SurfaceSessionID, gatewayID) {
			gatewaySurfaces = append(gatewaySurfaces, surface)
			continue
		}
		if instID := strings.TrimSpace(surface.AttachedInstanceID); instID != "" {
			otherInstances[instID] = true
		}
		if surface.PendingHeadless != nil {
			if instID := strings.TrimSpace(surface.PendingHeadless.InstanceID); instID != "" {
				otherInstances[instID] = true
			}
		}
	}
	if len(gatewaySurfaces) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	targets := make([]managedHeadlessStopTarget, 0)
	addCandidate := func(instID string) {
		instID = strings.TrimSpace(instID)
		if instID == "" || seen[instID] || otherInstances[instID] {
			return
		}
		inst := a.service.Instance(instID)
		if a.isRemoteSession(instID) || (inst != nil && a.isRemoteNodeIDValue(inst.NodeID)) {
			return
		}
		proc := a.managedHeadlessRuntime.Processes[instID]
		isManagedHeadless := proc != nil || (inst != nil && inst.Managed && state.IsInstanceSource(inst.Source, state.InstanceSourceHeadless))
		if !isManagedHeadless {
			return
		}
		pid := 0
		if inst != nil && inst.PID > 0 {
			pid = inst.PID
		}
		if pid <= 0 && proc != nil {
			pid = proc.PID
		}
		seen[instID] = true
		targets = append(targets, managedHeadlessStopTarget{
			InstanceID: instID,
			PID:        pid,
		})
	}
	for _, surface := range gatewaySurfaces {
		addCandidate(surface.AttachedInstanceID)
		if surface.PendingHeadless != nil {
			addCandidate(surface.PendingHeadless.InstanceID)
		}
	}
	return targets
}

func (a *App) resetSingleChatGatewayState(gatewayID string) error {
	gatewayID = canonicalGatewayID(gatewayID)
	if a == nil || gatewayID == "" {
		return nil
	}
	stopTargets, remoteIDs, removedCount, err := a.resetSingleChatGatewayStateLocked(gatewayID)
	if err != nil {
		return err
	}
	stopped := a.stopManagedHeadlessTargetsWithoutResumeSync(stopTargets)
	for _, remoteID := range remoteIDs {
		a.killRemoteSingleChatSession(remoteID, "gateway_reset")
		stopped++
	}
	if removedCount > 0 || stopped > 0 {
		log.Printf("reset legacy single-chat gateway state: gateway=%s removed_surfaces=%d stopped_headless=%d", gatewayID, removedCount, stopped)
	}
	return nil
}

func (a *App) resetSingleChatGatewayStateLocked(gatewayID string) ([]managedHeadlessStopTarget, []string, int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	stopTargets := a.collectExclusiveManagedHeadlessForGatewayLocked(gatewayID)
	remoteIDs := a.collectExclusiveRemoteSingleChatForGatewayLocked(gatewayID)
	removedSurfaceIDs := make([]string, 0)
	if a.surfaceResumeRuntime.store != nil {
		entries := a.surfaceResumeRuntime.store.Entries()
		changed := false
		for surfaceID, entry := range entries {
			if matchSurfaceGateway(entry.GatewayID, surfaceID, gatewayID) {
				removedSurfaceIDs = append(removedSurfaceIDs, surfaceID)
				delete(entries, surfaceID)
				changed = true
			}
		}
		if changed {
			if err := a.surfaceResumeRuntime.store.ReplaceAll(entries); err != nil {
				return nil, nil, 0, fmt.Errorf("clear surface resume state for gateway %s: %w", gatewayID, err)
			}
		}
	}
	if a.botCapabilitySettingsState.store != nil {
		settings := a.botCapabilitySettingsState.store.Entries()
		filtered := make([]state.BotCapabilitySettingsRecord, 0, len(settings))
		changed := false
		for _, rec := range settings {
			if state.BotCapabilitySettingsKey(rec.GatewayID) != state.BotCapabilitySettingsKey(gatewayID) {
				filtered = append(filtered, rec)
			} else {
				changed = true
			}
		}
		if changed {
			if err := a.botCapabilitySettingsState.store.ReplaceAll(filtered); err != nil {
				return nil, nil, 0, fmt.Errorf("clear bot capability settings for gateway %s: %w", gatewayID, err)
			}
		}
	}
	if a.feishuRoomState.store != nil {
		rooms := a.feishuRoomState.store.Entries()
		roomRecords := make([]state.FeishuRoomStateRecord, 0, len(rooms))
		changed := false
		for _, record := range rooms {
			if canonicalGatewayID(record.PrimaryGatewayID) == gatewayID {
				record.PrimaryGatewayID = ""
				record.PrimaryUpdatedBy = ""
				record.PrimaryUpdatedAt = time.Time{}
				changed = true
			}
			if record.WorkspaceKey != "" || record.WorkspaceResetGeneration != 0 || record.PrimaryGatewayID != "" {
				roomRecords = append(roomRecords, record)
			} else {
				changed = true
			}
		}
		if changed {
			if err := a.feishuRoomState.store.ReplaceAll(roomRecords); err != nil {
				return nil, nil, 0, fmt.Errorf("clear room primary state for gateway %s: %w", gatewayID, err)
			}
		}
	}
	if a.service != nil {
		removedSurfaceIDs = append(removedSurfaceIDs, a.service.PurgeGatewayIdentityState(gatewayID)...)
	}
	a.refreshFeishuPrimaryGatewaySnapshotLocked()
	a.purgeSingleChatGatewayRuntimeStateLocked(gatewayID, removedSurfaceIDs)
	uniqueRemoved := make(map[string]struct{}, len(removedSurfaceIDs))
	for _, surfaceID := range removedSurfaceIDs {
		if trimmed := strings.TrimSpace(surfaceID); trimmed != "" {
			uniqueRemoved[trimmed] = struct{}{}
		}
	}
	return stopTargets, remoteIDs, len(uniqueRemoved), nil
}

func (a *App) purgeSingleChatGatewayRuntimeStateLocked(gatewayID string, surfaceIDs []string) {
	surfaceSet := make(map[string]bool, len(surfaceIDs))
	addSurface := func(surfaceID string) {
		surfaceID = strings.TrimSpace(surfaceID)
		if surfaceID == "" {
			return
		}
		if matchSurfaceGateway("", surfaceID, gatewayID) {
			surfaceSet[surfaceID] = true
		}
	}
	for _, surfaceID := range surfaceIDs {
		addSurface(surfaceID)
	}
	for surfaceID := range a.surfaceResumeRuntime.recovery {
		addSurface(surfaceID)
	}
	for surfaceID := range a.pendingGlobalRuntimeNotices {
		addSurface(surfaceID)
	}
	for surfaceID := range a.recentGlobalRuntimeNotices {
		addSurface(surfaceID)
	}
	for _, pending := range a.pendingThreadHistoryReads {
		addSurface(pending.SurfaceSessionID)
	}
	for _, pending := range a.pendingMCPOAuthLogins {
		addSurface(pending.SurfaceSessionID)
	}
	for _, surfaceID := range a.surfaceResumeRuntime.workspaceContextRoots {
		addSurface(surfaceID)
	}
	for key := range a.gitWorkspaceImports {
		surfaceID, _, _ := strings.Cut(key, "::")
		addSurface(surfaceID)
	}
	for key := range a.gitWorkspaceWorktrees {
		surfaceID, _, _ := strings.Cut(key, "::")
		addSurface(surfaceID)
	}
	for key := range a.feishuRuntime.attentionRequests {
		for surfaceID := range surfaceSet {
			if strings.HasPrefix(key, surfaceID+"::") {
				delete(a.feishuRuntime.attentionRequests, key)
				break
			}
		}
	}
	for surfaceID := range surfaceSet {
		delete(a.surfaceResumeRuntime.recovery, surfaceID)
		a.purgeGlobalRuntimeNoticesLocked(surfaceID)
	}
	for key, pending := range a.pendingThreadHistoryReads {
		if surfaceSet[strings.TrimSpace(pending.SurfaceSessionID)] {
			delete(a.pendingThreadHistoryReads, key)
		}
	}
	for key, pending := range a.pendingMCPOAuthLogins {
		if surfaceSet[strings.TrimSpace(pending.SurfaceSessionID)] {
			delete(a.pendingMCPOAuthLogins, key)
		}
	}
	for workspaceRoot, surfaceID := range a.surfaceResumeRuntime.workspaceContextRoots {
		if surfaceSet[strings.TrimSpace(surfaceID)] {
			delete(a.surfaceResumeRuntime.workspaceContextRoots, workspaceRoot)
		}
	}
	for key, runtime := range a.gitWorkspaceImports {
		surfaceID, _, _ := strings.Cut(key, "::")
		if !surfaceSet[strings.TrimSpace(surfaceID)] {
			continue
		}
		if runtime != nil && runtime.cancel != nil {
			runtime.cancelled = true
			runtime.cancel()
		}
		delete(a.gitWorkspaceImports, key)
	}
	for key, runtime := range a.gitWorkspaceWorktrees {
		surfaceID, _, _ := strings.Cut(key, "::")
		if !surfaceSet[strings.TrimSpace(surfaceID)] {
			continue
		}
		if runtime != nil && runtime.cancel != nil {
			runtime.cancelled = true
			runtime.cancel()
		}
		delete(a.gitWorkspaceWorktrees, key)
	}
}

func matchSurfaceGateway(entryGatewayID, surfaceID, targetGatewayID string) bool {
	if canonicalGatewayID(entryGatewayID) == targetGatewayID {
		return true
	}
	ref, ok := feishuidentity.ParseSurfaceRef(surfaceID)
	return ok && canonicalGatewayID(ref.GatewayID) == targetGatewayID
}

// Keep blank import check happy if surfaceresume type is referenced via store methods.
var _ = (*surfaceresume.Store)(nil)
