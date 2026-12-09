package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/buildinfo"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type nodeUsageBotRef struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Pinned bool   `json:"pinned,omitempty"`
}

type nodeUsageRoleRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type nodeUsageSummary struct {
	SingleChatBots []nodeUsageBotRef  `json:"singleChatBots,omitempty"`
	TeamRoles      []nodeUsageRoleRef `json:"teamRoles,omitempty"`
	ActiveRuns     int                `json:"activeRuns,omitempty"`
	ActiveSessions int                `json:"activeSessions,omitempty"`
}

func (a *App) localNodeBuildFingerprint() string {
	if a == nil {
		return ""
	}
	a.localFingerprintOnce.Do(func() {
		binaryPath, err := a.currentBinaryPath()
		h := sha256.New()
		_, _ = io.WriteString(h, strings.TrimSpace(a.serverIdentity.Version))
		_, _ = io.WriteString(h, "|")
		_, _ = io.WriteString(h, string(buildinfo.CurrentFlavor()))
		_, _ = io.WriteString(h, "|")
		_, _ = io.WriteString(h, runtime.GOOS+"/"+runtime.GOARCH)
		if err == nil && strings.TrimSpace(binaryPath) != "" {
			if f, openErr := os.Open(binaryPath); openErr == nil {
				_, _ = io.Copy(h, f)
				_ = f.Close()
			}
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if len(sum) > 16 {
			sum = sum[:16]
		}
		a.localFingerprint = sum
	})
	return a.localFingerprint
}

func resolveLocalDefaultWorkspaceRoot() string {
	home, err := os.UserHomeDir()
	if err == nil && strings.TrimSpace(home) != "" {
		return filepath.Clean(home)
	}
	wd, wdErr := os.Getwd()
	if wdErr == nil && strings.TrimSpace(wd) != "" {
		return filepath.Clean(wd)
	}
	return "."
}

func (a *App) loadAdminConfigOrDefault() config.LoadedAppConfig {
	loaded, err := a.loadAdminConfig()
	if err == nil {
		return loaded
	}
	return config.LoadedAppConfig{Config: config.DefaultAppConfig()}
}

func (a *App) probeLocalNodeCapabilities(_ context.Context) team.NodeCapabilitySummary {
	loaded := a.loadAdminConfigOrDefault()
	cfg := loaded.Config
	currentBinary, _ := a.currentBinaryPath()
	baseEnv := a.effectiveHeadlessBaseEnv()

	backendsDetail := make([]team.NodeBackendCapability, 0, 5)
	installedBackends := make([]string, 0, 5)

	reqResp, reqErr := buildRuntimeRequirementsResponseForLoaded(loaded, currentBinary, baseEnv, true)
	if reqErr == nil && len(reqResp.Backends) > 0 {
		for _, info := range reqResp.Backends {
			item := team.NodeBackendCapability{
				Backend:    strings.TrimSpace(info.Backend),
				Installed:  info.Available,
				Version:    strings.TrimSpace(info.Version),
				Reason:     xutil.FirstNonEmpty(strings.TrimSpace(info.Error), strings.TrimSpace(info.Warning)),
				BinaryPath: xutil.FirstNonEmpty(strings.TrimSpace(info.RealPath), strings.TrimSpace(info.ResolvedPath)),
			}
			backendsDetail = append(backendsDetail, item)
			if item.Installed && item.Backend != "" {
				installedBackends = append(installedBackends, item.Backend)
			}
		}
	}

	localProfiles, localProfilesDetail := a.probeLocalNodeProfiles(cfg, baseEnv)
	hostname, _ := os.Hostname()
	now := time.Now().UTC()

	return team.NodeCapabilitySummary{
		NodeID:               team.LocalNodeID,
		Hostname:             strings.TrimSpace(hostname),
		OS:                   runtime.GOOS,
		Arch:                 runtime.GOARCH,
		AgentVersion:         strings.TrimSpace(a.serverIdentity.Version),
		BuildFingerprint:     a.localNodeBuildFingerprint(),
		ProtocolVersion:      nodehub.ProtocolVersion,
		DefaultWorkspaceRoot: resolveLocalDefaultWorkspaceRoot(),
		InstallMode:          "hub_local",
		ExecutablePath:       strings.TrimSpace(currentBinary),
		Backends:             installedBackends,
		LocalProfiles:        localProfiles,
		BackendsDetail:       backendsDetail,
		LocalProfilesDetail:  localProfilesDetail,
		Online:               true,
		LastHeartbeat:        now,
	}
}

func (a *App) probeLocalNodeProfiles(cfg config.AppConfig, baseEnv []string) (map[string][]string, map[string][]team.NodeLocalProfileSummary) {
	a.mu.Lock()
	codexList := a.materializeCodexProfileSummariesLocked(cfg)
	claudeNativeAvail, claudeNativeStatus := a.probeClaudeNativeAvailabilityLocked()
	openCodeNativeAvail, openCodeNativeStatus := a.probeOpenCodeNativeAvailabilityLocked()
	a.mu.Unlock()

	claudeList := materializeClaudeProfileRecordsWithNativeAvailability(
		cfg,
		claudeSystemReasoningEffortFromEnv(baseEnv),
		claudeNativeAvail,
		claudeNativeStatus,
	)
	openCodeList := materializeOpenCodeProfileSummariesWithNativeAvailability(cfg, openCodeNativeAvail, openCodeNativeStatus)
	agyAvail := resolveAntigravityAvailability(baseEnv, cfg.Antigravity.BinaryPath)
	agyList := buildAntigravityProfileSummaries(cfg, agyAvail)
	dsList := buildDeepSeekProfileSummaries(cfg, baseEnv)

	profiles := make(map[string][]string, 5)
	details := make(map[string][]team.NodeLocalProfileSummary, 5)

	appendProfile := func(backend string, item team.NodeLocalProfileSummary) {
		if item.ID == "" {
			item.ID = item.Name
		}
		if item.Name == "" {
			item.Name = item.ID
		}
		if item.ID == "" {
			return
		}
		details[backend] = append(details[backend], item)
		if item.Available {
			profiles[backend] = append(profiles[backend], item.ID)
		}
	}

	for _, p := range codexList {
		appendProfile(string(agentproto.BackendCodex), team.NodeLocalProfileSummary{
			ID:        strings.TrimSpace(p.ID),
			Name:      strings.TrimSpace(p.Name),
			Model:     strings.TrimSpace(p.Model),
			Available: p.Available,
			Reason:    strings.TrimSpace(p.StatusCode),
		})
	}
	for _, p := range claudeList {
		appendProfile(string(agentproto.BackendClaude), team.NodeLocalProfileSummary{
			ID:        strings.TrimSpace(p.ID),
			Name:      strings.TrimSpace(p.Name),
			Available: p.Available,
			Reason:    strings.TrimSpace(p.StatusCode),
		})
	}
	for _, p := range openCodeList {
		appendProfile(string(agentproto.BackendOpenCode), team.NodeLocalProfileSummary{
			ID:        strings.TrimSpace(p.ID),
			Name:      strings.TrimSpace(p.Name),
			Model:     strings.TrimSpace(p.Model),
			Available: p.Available,
			Reason:    strings.TrimSpace(p.StatusCode),
		})
	}
	for _, p := range agyList {
		appendProfile(string(agentproto.BackendAntigravity), team.NodeLocalProfileSummary{
			ID:        strings.TrimSpace(p.ID),
			Name:      strings.TrimSpace(p.Name),
			Model:     strings.TrimSpace(p.Model),
			Available: p.Available,
			Reason:    strings.TrimSpace(p.StatusCode),
		})
	}
	for _, p := range dsList {
		appendProfile(string(agentproto.BackendDeepSeek), team.NodeLocalProfileSummary{
			ID:        strings.TrimSpace(p.ID),
			Name:      strings.TrimSpace(p.Name),
			Model:     strings.TrimSpace(p.Model),
			Available: p.Available,
			Reason:    strings.TrimSpace(p.StatusCode),
		})
	}
	return profiles, details
}

func computeNodeCompatibility(
	n team.NodeRecord,
	hubVersion string,
	hubBuildFingerprint string,
	hubProtocol int,
) (team.NodeCompatibilityStatus, string) {
	if n.IsLocal || n.ID == team.LocalNodeID {
		return team.NodeCompatibilityCompatible, ""
	}
	if hubProtocol <= 0 {
		hubProtocol = nodehub.ProtocolVersion
	}
	nodeProto := n.ProtocolVersion
	if nodeProto <= 0 {
		nodeProto = 1
	}
	if nodeProto < nodehub.MinCompatibleProtocolVersion || nodeProto != hubProtocol {
		return team.NodeCompatibilityIncompatible, fmt.Sprintf(
			"节点协议版本（v%d）与 Hub（v%d）不兼容，请先执行节点自升级后再调度任务。",
			nodeProto, hubProtocol,
		)
	}
	nodeVer := strings.TrimSpace(n.AgentVersion)
	hubVer := strings.TrimSpace(hubVersion)
	nodeFP := strings.TrimSpace(n.BuildFingerprint)
	hubFP := strings.TrimSpace(hubBuildFingerprint)
	if hubVer != "" && nodeVer != "" && !strings.EqualFold(nodeVer, hubVer) {
		return team.NodeCompatibilityUpdateRecommended, fmt.Sprintf(
			"节点版本（%s）与 Hub（%s）不一致，建议同步升级。",
			nodeVer, hubVer,
		)
	}
	if hubVer != "" && nodeVer == "" {
		return team.NodeCompatibilityUpdateRecommended, fmt.Sprintf(
			"节点未上报版本号（Hub 版本 %s），建议同步升级。",
			hubVer,
		)
	}
	if hubFP != "" && nodeFP != "" && !strings.EqualFold(nodeFP, hubFP) &&
		strings.EqualFold(n.OS, runtime.GOOS) && strings.EqualFold(n.Arch, runtime.GOARCH) {
		return team.NodeCompatibilityUpdateRecommended, "同平台同版本号但构建指纹不一致，建议升级节点二进制。"
	}
	return team.NodeCompatibilityCompatible, ""
}

func (a *App) collectNodeUsageSummaries(ctx context.Context, store *team.Store) map[string]nodeUsageSummary {
	usage := map[string]nodeUsageSummary{}
	ensure := func(nodeID string) nodeUsageSummary {
		nodeID = team.NormalizeNodeID(nodeID)
		return usage[nodeID]
	}

	if store != nil {
		roles, err := store.ListRoles(ctx)
		if err == nil {
			for _, role := range roles {
				nid := team.NormalizeNodeID(role.NodeID)
				u := ensure(nid)
				u.TeamRoles = append(u.TeamRoles, nodeUsageRoleRef{
					ID:   role.ID,
					Name: role.Name,
				})
				usage[nid] = u
			}
			roleNodeByID := make(map[string]string, len(roles))
			for _, role := range roles {
				roleNodeByID[role.ID] = team.NormalizeNodeID(role.NodeID)
			}
			if projects, pErr := store.ListProjects(ctx); pErr == nil {
				for _, proj := range projects {
					runs, rErr := store.ListActiveRuns(ctx, proj.ID)
					if rErr != nil {
						continue
					}
					for _, run := range runs {
						nid := team.NormalizeNodeID(run.NodeID)
						if nid == "" || run.NodeID == "" {
							if rNode, ok := roleNodeByID[run.RoleID]; ok {
								nid = rNode
							}
						}
						nid = team.NormalizeNodeID(nid)
						u := ensure(nid)
						u.ActiveRuns++
						usage[nid] = u
					}
				}
			}
		}
	}

	botRefs := a.collectSingleChatBotUsageByNode(ctx, store)
	for nid, bots := range botRefs {
		u := ensure(nid)
		u.SingleChatBots = append(u.SingleChatBots, bots...)
		usage[nid] = u
	}

	for nid, count := range a.activeRemoteSessionCountByNode() {
		if count <= 0 {
			continue
		}
		u := ensure(nid)
		u.ActiveSessions += count
		usage[nid] = u
	}
	return usage
}

func (a *App) collectSingleChatBotUsageByNode(ctx context.Context, store *team.Store) map[string][]nodeUsageBotRef {
	result := map[string][]nodeUsageBotRef{}
	if a == nil {
		return result
	}
	boundGateways := map[string]bool{}
	if store != nil {
		if roles, err := store.ListRoles(ctx); err == nil {
			for _, role := range roles {
				if gw := canonicalGatewayID(role.GatewayID); gw != "" {
					boundGateways[gw] = true
				}
			}
		}
	}
	cfg := a.loadAdminConfigOrDefault().Config
	appNames := make(map[string]string, len(cfg.Feishu.Apps))
	for _, appCfg := range cfg.Feishu.Apps {
		gw := canonicalGatewayID(appCfg.ID)
		if gw != "" {
			appNames[gw] = xutil.FirstNonEmpty(strings.TrimSpace(appCfg.Name), gw)
		}
	}
	a.mu.Lock()
	settings := a.service.BotCapabilitySettings()
	a.mu.Unlock()
	seen := map[string]bool{}
	for _, rec := range settings {
		gw := canonicalGatewayID(rec.GatewayID)
		if gw == "" || boundGateways[gw] {
			continue
		}
		seen[gw] = true
		nid := state.EffectiveBotNodeID(rec)
		pinned := state.EffectiveBotNodeLockMode(rec) == state.BotNodeLockModePinned
		result[nid] = append(result[nid], nodeUsageBotRef{
			ID:     gw,
			Name:   xutil.FirstNonEmpty(appNames[gw], gw),
			Pinned: pinned,
		})
	}
	for _, appCfg := range cfg.Feishu.Apps {
		gw := canonicalGatewayID(appCfg.ID)
		if gw == "" || boundGateways[gw] || seen[gw] {
			continue
		}
		result[team.LocalNodeID] = append(result[team.LocalNodeID], nodeUsageBotRef{
			ID:   gw,
			Name: xutil.FirstNonEmpty(strings.TrimSpace(appCfg.Name), gw),
		})
	}
	return result
}

func decodeNodeBackendsDetail(n team.NodeRecord) []team.NodeBackendCapability {
	var detail []team.NodeBackendCapability
	if strings.TrimSpace(n.BackendsDetailJSON) != "" {
		_ = json.Unmarshal([]byte(n.BackendsDetailJSON), &detail)
	}
	if len(detail) > 0 {
		return detail
	}
	var names []string
	if strings.TrimSpace(n.BackendsJSON) != "" {
		_ = json.Unmarshal([]byte(n.BackendsJSON), &names)
	}
	if len(names) == 0 {
		return nil
	}
	detail = make([]team.NodeBackendCapability, 0, len(names))
	for _, b := range names {
		trimmed := strings.TrimSpace(b)
		if trimmed == "" {
			continue
		}
		detail = append(detail, team.NodeBackendCapability{
			Backend:   trimmed,
			Installed: true,
		})
	}
	return detail
}

func decodeNodeLocalProfilesDetail(n team.NodeRecord) (map[string][]string, map[string][]team.NodeLocalProfileSummary) {
	var profiles map[string][]string
	if strings.TrimSpace(n.LocalProfilesJSON) != "" {
		_ = json.Unmarshal([]byte(n.LocalProfilesJSON), &profiles)
	}
	var detail map[string][]team.NodeLocalProfileSummary
	if strings.TrimSpace(n.LocalProfilesDetailJSON) != "" {
		_ = json.Unmarshal([]byte(n.LocalProfilesDetailJSON), &detail)
	}
	return profiles, detail
}

func (a *App) isBackendInstalledOnNode(ctx context.Context, nodeID, backend string) (bool, string, error) {
	nodeID = team.NormalizeNodeID(nodeID)
	parsed, ok := agentproto.ParseBackend(agentproto.Backend(backend))
	if !ok {
		return false, fmt.Sprintf("不支持的对话后端：%s", backend), nil
	}
	targetBackend := string(parsed)
	if nodeID == team.LocalNodeID {
		capSummary := a.probeLocalNodeCapabilities(ctx)
		for _, item := range capSummary.BackendsDetail {
			if strings.EqualFold(strings.TrimSpace(item.Backend), targetBackend) {
				if item.Installed {
					return true, "", nil
				}
				reason := strings.TrimSpace(item.Reason)
				if reason == "" {
					reason = fmt.Sprintf("本机节点 node:local 未安装或未检测到 %s。", targetBackend)
				}
				return false, reason, nil
			}
		}
		for _, b := range capSummary.Backends {
			if strings.EqualFold(strings.TrimSpace(b), targetBackend) {
				return true, "", nil
			}
		}
		return false, fmt.Sprintf("本机节点 node:local 未安装或未检测到 %s。", targetBackend), nil
	}

	store, err := a.openNodesStoreForAdmin()
	if err != nil {
		return false, "", err
	}
	n, err := store.GetNode(ctx, nodeID)
	if err != nil {
		return false, "", err
	}
	detail := decodeNodeBackendsDetail(n)
	for _, item := range detail {
		if strings.EqualFold(strings.TrimSpace(item.Backend), targetBackend) {
			if item.Installed {
				return true, "", nil
			}
			reason := strings.TrimSpace(item.Reason)
			if reason == "" {
				reason = fmt.Sprintf("远端节点 %q 未安装或未检测到 %s。", nodeID, targetBackend)
			}
			return false, reason, nil
		}
	}
	return false, fmt.Sprintf("远端节点 %q 未安装或未上报可用后端 %s。", nodeID, targetBackend), nil
}

func (a *App) persistLocalNodeCapabilities(ctx context.Context, store *team.Store, capSummary team.NodeCapabilitySummary) {
	if store == nil {
		return
	}
	backendsJSON, _ := json.Marshal(capSummary.Backends)
	localProfilesJSON, _ := json.Marshal(capSummary.LocalProfiles)
	backendsDetailJSON, _ := json.Marshal(capSummary.BackendsDetail)
	localProfilesDetailJSON, _ := json.Marshal(capSummary.LocalProfilesDetail)
	_, _ = store.UpsertNode(ctx, team.NodeRecord{
		ID:                      team.LocalNodeID,
		DisplayName:             "本机节点",
		IsLocal:                 true,
		OS:                      capSummary.OS,
		Arch:                    capSummary.Arch,
		Hostname:                capSummary.Hostname,
		AgentVersion:            capSummary.AgentVersion,
		BuildFingerprint:        capSummary.BuildFingerprint,
		ProtocolVersion:         capSummary.ProtocolVersion,
		DefaultWorkspaceRoot:    capSummary.DefaultWorkspaceRoot,
		InstallMode:             capSummary.InstallMode,
		ExecutablePath:          capSummary.ExecutablePath,
		BackendsJSON:            string(backendsJSON),
		LocalProfilesJSON:       string(localProfilesJSON),
		BackendsDetailJSON:      string(backendsDetailJSON),
		LocalProfilesDetailJSON: string(localProfilesDetailJSON),
		Status:                  team.NodeOnline,
		LastHeartbeatAt:         capSummary.LastHeartbeat,
	})
}

func (a *App) handleAdminNodeProbe(w http.ResponseWriter, r *http.Request) {
	nodeID := team.NormalizeNodeID(r.PathValue("id"))
	store, err := a.openNodesStoreForAdmin()
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, apiError{
			Code:    "nodes_store_unavailable",
			Message: "节点存储不可用。",
			Details: err.Error(),
		})
		return
	}
	if nodeID == team.LocalNodeID {
		capSummary := a.probeLocalNodeCapabilities(r.Context())
		a.updateLocalNodeCapabilitiesCache(capSummary)
		a.persistLocalNodeCapabilities(r.Context(), store, capSummary)
	} else {
		_, provider, ok := a.resolveRemoteNodeProviderForAdmin(w, nodeID)
		if !ok {
			return
		}
		if _, docErr := provider.Doctor(r.Context()); docErr != nil {
			writeAPIError(w, http.StatusBadGateway, apiError{
				Code:    "node_probe_failed",
				Message: "远端节点探测失败。",
				Details: docErr.Error(),
			})
			return
		}
	}
	summaries, listErr := a.buildAdminNodeSummaries(r.Context(), store)
	if listErr != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "nodes_query_failed",
			Message: "刷新节点信息失败。",
			Details: listErr.Error(),
		})
		return
	}
	for _, s := range summaries {
		if s.ID == nodeID {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":   true,
				"node": s,
			})
			return
		}
	}
	if errors.Is(err, team.ErrNotFound) || nodeID != team.LocalNodeID {
		writeAPIError(w, http.StatusNotFound, apiError{
			Code:    "node_not_found",
			Message: "未找到指定节点。",
		})
		return
	}
	sort.Slice(summaries, func(i, j int) bool { return summaries[i].ID < summaries[j].ID })
	writeAPIError(w, http.StatusNotFound, apiError{
		Code:    "node_not_found",
		Message: "未找到指定节点。",
	})
}
