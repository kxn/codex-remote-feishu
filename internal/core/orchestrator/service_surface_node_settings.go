package orchestrator

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type NodeBackendInfo struct {
	Installed bool
	Version   string
	Reason    string
}

type NodeOptionInfo struct {
	ID                   string
	DisplayName          string
	OS                   string
	Online               bool
	DefaultWorkspaceRoot string
	Backends             []string
	BackendsDetail       map[string]NodeBackendInfo
	CompatibilityStatus  string
	CompatibilityReason  string
}

type NodeCatalogProvider interface {
	ListNodes() []NodeOptionInfo
	GetNode(nodeID string) (NodeOptionInfo, bool)
}

type RemoteDirectoryEntry struct {
	Name      string
	Path      string
	IsDir     bool
	SizeBytes int64
}

type RemoteDirectoryLister interface {
	ListRemoteDirectory(nodeID, dirPath string) (currentPath, parentPath string, entries []RemoteDirectoryEntry, err error)
}

type RemoteWorkspaceInfo struct {
	WorkspaceKey string
	LastUsedAt   time.Time
}

type RemoteThreadEntry struct {
	Backend agentproto.Backend
	Thread  state.ThreadRecord
}

type RemoteWorkspaceCatalogProvider interface {
	ListRemoteWorkspaces(nodeID string, backend agentproto.Backend) []RemoteWorkspaceInfo
	ListRemoteThreads(nodeID string, backend agentproto.Backend) []RemoteThreadEntry
}

type singleChatDefaultsCache struct {
	DefaultAccessMode      string
	DefaultReasoningEffort string
}

func (s *Service) SetNodeCatalogProvider(provider NodeCatalogProvider) {
	if s == nil {
		return
	}
	s.nodeCatalog = provider
}

func (s *Service) SetRemoteDirectoryLister(lister RemoteDirectoryLister) {
	if s == nil {
		return
	}
	s.remoteDirectoryLister = lister
}

func (s *Service) SetRemoteWorkspaceCatalogProvider(provider RemoteWorkspaceCatalogProvider) {
	if s == nil {
		return
	}
	s.remoteWorkspaceCatalog = provider
}

func (s *Service) SetSingleChatDefaults(defaultAccessMode, defaultReasoningEffort string) {
	if s == nil {
		return
	}
	s.singleChatDefaults = singleChatDefaultsCache{
		DefaultAccessMode:      state.NormalizeDesiredAccessMode(defaultAccessMode),
		DefaultReasoningEffort: state.NormalizePreferredReasoningEffort(defaultReasoningEffort),
	}
}

func (s *Service) surfaceBotSettingsRecord(surface *state.SurfaceConsoleRecord) (state.BotCapabilitySettingsRecord, bool) {
	if s == nil || s.root == nil || surface == nil || !state.SurfaceUsesBotCapabilitySettings(surface) {
		return state.BotCapabilitySettingsRecord{}, false
	}
	record, status := state.LookupSurfaceBotCapabilitySettings(s.root, surface)
	if status != state.BotCapabilitySettingsLookupValid {
		return state.BotCapabilitySettingsRecord{}, false
	}
	return record, true
}

func (s *Service) surfaceTargetNodeID(surface *state.SurfaceConsoleRecord) string {
	if surface == nil {
		return "node:local"
	}
	if record, ok := s.surfaceBotSettingsRecord(surface); ok {
		return state.EffectiveBotNodeID(record)
	}
	if nodeID, _, ok := state.ParseRemoteWorkspaceKey(surface.ClaimedWorkspaceKey); ok {
		return nodeID
	}
	if s != nil && s.root != nil {
		if inst := s.root.Instances[strings.TrimSpace(surface.AttachedInstanceID)]; inst != nil {
			if nid := state.NormalizeBotNodeID(inst.NodeID); nid != "" {
				return nid
			}
		}
	}
	return "node:local"
}

func (s *Service) surfaceNodeLockMode(surface *state.SurfaceConsoleRecord) string {
	if record, ok := s.surfaceBotSettingsRecord(surface); ok {
		return state.EffectiveBotNodeLockMode(record)
	}
	return state.BotNodeLockModeFlexible
}

func (s *Service) instanceMatchesSurfaceNode(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord) bool {
	if inst == nil {
		return false
	}
	targetNodeID := s.surfaceTargetNodeID(surface)
	instNodeID := state.NormalizeBotNodeID(inst.NodeID)
	if instNodeID == "" {
		if wkNode, _, ok := state.ParseRemoteWorkspaceKey(inst.WorkspaceKey); ok {
			instNodeID = wkNode
		} else {
			instNodeID = "node:local"
		}
	}
	return instNodeID == targetNodeID
}

func orderedSupportedBackends() []agentproto.Backend {
	return []agentproto.Backend{
		agentproto.BackendCodex,
		agentproto.BackendClaude,
		agentproto.BackendOpenCode,
		agentproto.BackendAntigravity,
		agentproto.BackendDeepSeek,
	}
}

func backendDisplayLabel(backend agentproto.Backend) string {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendClaude:
		return "Claude Code"
	case agentproto.BackendOpenCode:
		return "OpenCode"
	case agentproto.BackendAntigravity:
		return "Antigravity"
	case agentproto.BackendDeepSeek:
		return "DeepSeek Harness"
	default:
		return "Codex"
	}
}

func nodeOptionHasBackend(info NodeOptionInfo, backend agentproto.Backend) bool {
	target := string(agentproto.NormalizeBackend(backend))
	if detail, ok := info.BackendsDetail[target]; ok {
		return detail.Installed
	}
	for _, b := range info.Backends {
		if bParsed, ok := agentproto.ParseBackend(agentproto.Backend(strings.TrimSpace(b))); ok && string(bParsed) == target {
			return true
		}
	}
	return false
}

func (s *Service) nodeInstalledBackends(nodeID string) ([]agentproto.Backend, bool, NodeOptionInfo) {
	nodeID = state.NormalizeBotNodeID(nodeID)
	if nodeID == "" {
		nodeID = "node:local"
	}
	if s == nil || s.nodeCatalog == nil {
		return nil, false, NodeOptionInfo{}
	}
	info, ok := s.nodeCatalog.GetNode(nodeID)
	if !ok {
		return nil, false, NodeOptionInfo{}
	}
	// Treat a catalog entry that declares neither Backends nor BackendsDetail as unknown rather than empty.
	if len(info.Backends) == 0 && len(info.BackendsDetail) == 0 {
		return nil, false, info
	}
	installed := make([]agentproto.Backend, 0, 5)
	for _, b := range orderedSupportedBackends() {
		if nodeOptionHasBackend(info, b) {
			installed = append(installed, b)
		}
	}
	return installed, true, info
}

func (s *Service) validateBackendForTargetNode(surface *state.SurfaceConsoleRecord, backend agentproto.Backend) (string, bool) {
	targetNodeID := s.surfaceTargetNodeID(surface)
	installed, known, info := s.nodeInstalledBackends(targetNodeID)
	if !known {
		return "", true
	}
	normalized := agentproto.NormalizeBackend(backend)
	for _, b := range installed {
		if b == normalized {
			return "", true
		}
	}
	nodeLabel := xutil.FirstNonEmpty(strings.TrimSpace(info.DisplayName), targetNodeID)
	if len(installed) == 0 {
		return fmt.Sprintf("执行节点 %s 当前未检测到任何已安装的 Agent CLI，请先在该节点安装或运行探测。", nodeLabel), false
	}
	names := make([]string, 0, len(installed))
	for _, b := range installed {
		names = append(names, string(b))
	}
	return fmt.Sprintf("执行节点 %s 未安装或不可用 %s。当前节点可用 Agent：%s。", nodeLabel, backendDisplayLabel(normalized), strings.Join(names, " / ")), false
}

func (s *Service) modeCommandOptionsForSurface(surface *state.SurfaceConsoleRecord) (options []control.CommandCatalogFormFieldOption, filtered bool, nodeSummary string, emptyWarning string) {
	targetNodeID := s.surfaceTargetNodeID(surface)
	if s != nil && s.nodeCatalog != nil {
		if info, ok := s.nodeCatalog.GetNode(targetNodeID); ok {
			nodeLabel := xutil.FirstNonEmpty(strings.TrimSpace(info.DisplayName), targetNodeID)
			stateLabel := "在线"
			if !info.Online {
				stateLabel = "离线"
			}
			nodeSummary = fmt.Sprintf("%s (%s) · %s", nodeLabel, targetNodeID, stateLabel)
		}
	}
	installed, known, info := s.nodeInstalledBackends(targetNodeID)
	if !known {
		return nil, false, nodeSummary, ""
	}
	if len(installed) == 0 {
		nodeLabel := xutil.FirstNonEmpty(strings.TrimSpace(info.DisplayName), targetNodeID)
		return nil, true, nodeSummary, fmt.Sprintf("执行节点 %s 未检测到任何已安装的 Agent CLI；请先安装并在管理端探测，或先 `/node` 切换其他节点。", nodeLabel)
	}
	opts := make([]control.CommandCatalogFormFieldOption, 0, len(installed))
	for _, b := range installed {
		opts = append(opts, control.CommandCatalogFormFieldOption{
			Value: string(b),
			Label: string(b),
		})
	}
	return opts, true, nodeSummary, ""
}

func (s *Service) nodeCommandOptions() []control.CommandCatalogFormFieldOption {
	if s == nil || s.nodeCatalog == nil {
		return []control.CommandCatalogFormFieldOption{{
			Value: "node:local",
			Label: "本机 (node:local) · 在线",
		}}
	}
	nodes := s.nodeCatalog.ListNodes()
	opts := make([]control.CommandCatalogFormFieldOption, 0, len(nodes))
	for _, n := range nodes {
		nid := state.NormalizeBotNodeID(n.ID)
		if nid == "" {
			continue
		}
		label := xutil.FirstNonEmpty(strings.TrimSpace(n.DisplayName), nid)
		stateText := "在线"
		if !n.Online {
			stateText = "离线"
		}
		compatText := ""
		if isNodeIncompatibleStatus(n.CompatibilityStatus) {
			compatText = " · 版本不兼容"
		} else if strings.EqualFold(strings.TrimSpace(n.CompatibilityStatus), "update_recommended") {
			compatText = " · 建议升级"
		}
		backendsText := s.formatNodeBackendsShort(n)
		fullLabel := fmt.Sprintf("%s (%s) · %s%s", label, nid, stateText, compatText)
		if backendsText != "" {
			fullLabel += " [" + backendsText + "]"
		}
		opts = append(opts, control.CommandCatalogFormFieldOption{
			Value: nid,
			Label: fullLabel,
		})
	}
	return opts
}

func (s *Service) formatNodeBackendsShort(info NodeOptionInfo) string {
	var list []string
	for _, b := range orderedSupportedBackends() {
		if nodeOptionHasBackend(info, b) {
			list = append(list, string(b))
		}
	}
	return strings.Join(list, "/")
}

func (s *Service) nodeLockModeSummary(surface *state.SurfaceConsoleRecord) (lockLabel, backendsLabel string) {
	if s.surfaceNodeLockMode(surface) == state.BotNodeLockModePinned {
		lockLabel = "已在管理后台锁定节点（pinned），仅限在管理后台修改"
	} else {
		lockLabel = "允许通过 /node 在飞书动态切换（flexible）"
	}
	targetNodeID := s.surfaceTargetNodeID(surface)
	installed, known, _ := s.nodeInstalledBackends(targetNodeID)
	if known {
		if len(installed) == 0 {
			backendsLabel = "未检测到已安装 Agent CLI"
		} else {
			parts := make([]string, 0, len(installed))
			for _, b := range installed {
				parts = append(parts, string(b))
			}
			backendsLabel = strings.Join(parts, "、")
		}
	}
	return lockLabel, backendsLabel
}

func (s *Service) resolveTargetNodeForCommand(arg string) (NodeOptionInfo, bool) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return NodeOptionInfo{}, false
	}
	normalizedID := state.NormalizeBotNodeID(arg)
	if s == nil || s.nodeCatalog == nil {
		if normalizedID == "node:local" {
			return NodeOptionInfo{
				ID:          "node:local",
				DisplayName: "本机",
				Online:      true,
			}, true
		}
		return NodeOptionInfo{}, false
	}
	if info, ok := s.nodeCatalog.GetNode(normalizedID); ok {
		return info, true
	}
	nodes := s.nodeCatalog.ListNodes()
	var matched []NodeOptionInfo
	for _, n := range nodes {
		if strings.EqualFold(strings.TrimSpace(n.ID), normalizedID) ||
			strings.EqualFold(strings.TrimSpace(n.DisplayName), arg) {
			matched = append(matched, n)
		}
	}
	if len(matched) == 1 {
		return matched[0], true
	}
	return NodeOptionInfo{}, false
}

func (s *Service) handleNodeCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	if strings.EqualFold(parts[1], "upgrade") {
		return s.handleNodeUpgradeSubcommand(surface, action, parts[2:])
	}
	if s.surfaceNodeLockMode(surface) == state.BotNodeLockModePinned {
		msg := "当前机器人已在管理后台锁定节点（pinned），不能通过飞书 /node 切换。请到管理后台解除锁定或直接更改。"
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind:       "error",
				StatusText:       msg,
				FormDefaultValue: actionCommandArgumentText(action),
			})
		}
		return notice(surface, "node_switch_pinned", msg)
	}
	arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(action.Text), parts[0]))
	targetNode, ok := s.resolveTargetNodeForCommand(arg)
	if !ok {
		msg := fmt.Sprintf("找不到执行节点「%s」。请发送 `/node` 查看可用节点列表，或使用 `/node local` 切回本机。", arg)
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind:       "error",
				StatusText:       msg,
				FormDefaultValue: actionCommandArgumentText(action),
			})
		}
		return notice(surface, "node_not_found", msg)
	}
	targetNodeID := state.NormalizeBotNodeID(targetNode.ID)
	currentNodeID := s.surfaceTargetNodeID(surface)
	if targetNodeID == currentNodeID {
		label := xutil.FirstNonEmpty(strings.TrimSpace(targetNode.DisplayName), targetNodeID)
		msg := fmt.Sprintf("当前已绑定执行节点：%s (%s)。", label, targetNodeID)
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "info",
				StatusText: msg,
			})
		}
		return notice(surface, "node_current", msg)
	}
	inst := s.root.Instances[surface.AttachedInstanceID]
	if s.surfaceHasLiveRemoteWork(surface) || s.surfaceNeedsDelayedDetach(surface, inst) || surface.PendingHeadless != nil {
		msg := "当前仍有执行中的 turn、派发中的请求或启动中的会话，暂时不能切换节点。请等待完成、/stop，或先 /detach。"
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind: "error",
				StatusText: msg,
			})
		}
		return notice(surface, "node_switch_busy", msg)
	}

	events := s.discardDrafts(surface)
	pending := surface.PendingHeadless
	events = append(events, s.finalizeDetachedSurface(surface)...)
	if pending != nil {
		events = append(events, eventcontract.Event{
			Kind:             eventcontract.KindDaemonCommand,
			SurfaceSessionID: surface.SurfaceSessionID,
			DaemonCommand: &control.DaemonCommand{
				Kind:             control.DaemonCommandKillHeadless,
				SurfaceSessionID: surface.SurfaceSessionID,
				InstanceID:       pending.InstanceID,
				ThreadID:         pending.ThreadID,
				ThreadTitle:      pending.ThreadTitle,
				WorkspaceKey:     pending.WorkspaceKey,
				ThreadCWD:        pending.ThreadCWD,
			},
		})
	}

	currentBackend := s.surfaceBackend(surface)
	nextBackend := currentBackend
	autoSwitchedNote := ""
	installed, known, _ := s.nodeInstalledBackends(targetNodeID)
	if known {
		hasCurrent := false
		for _, b := range installed {
			if b == currentBackend {
				hasCurrent = true
				break
			}
		}
		if !hasCurrent {
			if len(installed) > 0 {
				nextBackend = installed[0]
				autoSwitchedNote = fmt.Sprintf("目标节点未安装 %s，已自动切换为该节点可用的 %s 模式。", backendDisplayLabel(currentBackend), backendDisplayLabel(nextBackend))
			} else {
				autoSwitchedNote = "目标节点暂未检测到任何已安装的 Agent CLI，请安装并探测后再选择工作区。"
			}
		}
	}

	if state.SurfaceUsesBotCapabilitySettings(surface) && s.surfaceCanWriteBotCapabilitySettings(surface) {
		s.applySurfaceCapabilitySettingsMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
			record.NodeID = targetNodeID
			if nextBackend != currentBackend {
				record.ProductMode = state.ProductModeNormal
				record.Backend = nextBackend
			}
		}, func(local *state.SurfaceConsoleRecord) {
			if nextBackend != currentBackend {
				s.setSurfaceDesiredContract(local, state.SurfaceBackendContract{
					ProductMode: state.ProductModeNormal,
					Backend:     nextBackend,
				})
			}
		})
	} else if nextBackend != currentBackend {
		s.setSurfaceDesiredContract(surface, state.SurfaceBackendContract{
			ProductMode: state.ProductModeNormal,
			Backend:     nextBackend,
		})
	}

	// Clear old workspace claim from another node so stale paths don't linger across nodes.
	surface.ClaimedWorkspaceKey = ""
	surface.PreparedThreadCWD = ""
	if surface.RouteMode != "" {
		surface.RouteMode = state.RouteModeUnbound
	}

	accessNote, reasoningNote := s.applyResolvedPreferencesToSurface(surface, nextBackend, true, true)
	nodeLabel := xutil.FirstNonEmpty(strings.TrimSpace(targetNode.DisplayName), targetNodeID)
	notes := []string{fmt.Sprintf("已切换执行节点至 %s (%s)。请使用 `/list` 选择该节点上的工作区或会话。", nodeLabel, targetNodeID)}
	if !targetNode.Online {
		notes = append(notes, "提示：该节点当前处于离线状态，恢复在线后即可发送消息。")
	} else if isNodeIncompatibleStatus(targetNode.CompatibilityStatus) {
		reason := xutil.FirstNonEmpty(strings.TrimSpace(targetNode.CompatibilityReason), "协议版本不兼容")
		notes = append(notes, fmt.Sprintf("提示：该节点当前版本与 Hub 不兼容（%s），无法读取工作区/会话或执行消息。请运行 `/node upgrade %s` 或在管理页「执行节点」中升级该节点。", reason, targetNodeID))
	}
	if autoSwitchedNote != "" {
		notes = append(notes, autoSwitchedNote)
	}
	if accessNote != "" {
		notes = append(notes, accessNote)
	}
	if reasoningNote != "" {
		notes = append(notes, reasoningNote)
	}
	statusText := strings.Join(notes, "\n")
	if commandCardOwnsInlineResult(action) {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			Sealed:     true,
			StatusKind: "success",
			StatusText: statusText,
		}, events...)
	}
	if isNodeIncompatibleStatus(targetNode.CompatibilityStatus) && surfaceFeishuRoomID(surface) == "" {
		return append(events, eventcontract.Event{
			Kind:             eventcontract.KindNotice,
			SurfaceSessionID: surface.SurfaceSessionID,
			Notice: &control.Notice{
				Code: "node_switched",
				Text: statusText,
				ActionButtons: []control.CommandCatalogButton{{
					Label:       "立即升级该节点",
					Kind:        control.CommandCatalogButtonAction,
					CommandText: "/node upgrade " + targetNodeID,
					Style:       "primary",
				}},
			},
		})
	}
	return append(events, notice(surface, "node_switched", statusText)...)
}

func (s *Service) updateDesiredPreferencesForSurface(surface *state.SurfaceConsoleRecord, desiredAccess *string, desiredReasoning *string) {
	if s == nil || s.root == nil || surface == nil || !state.SurfaceUsesBotCapabilitySettings(surface) || !s.surfaceCanWriteBotCapabilitySettings(surface) {
		return
	}
	key := state.BotCapabilitySettingsKey(surface.GatewayID)
	if key == "" {
		return
	}
	record, status := state.LookupSurfaceBotCapabilitySettings(s.root, surface)
	switch status {
	case state.BotCapabilitySettingsLookupValid:
	case state.BotCapabilitySettingsLookupAbsent:
		var ok bool
		record, ok = state.NormalizeBotCapabilitySettingsRecord(botCapabilitySettingsFromSurface(surface))
		if !ok {
			return
		}
	default:
		return
	}
	if desiredAccess != nil {
		record.DesiredAccessMode = state.NormalizeDesiredAccessMode(*desiredAccess)
	}
	if desiredReasoning != nil {
		record.DesiredReasoningEffort = state.NormalizePreferredReasoningEffort(*desiredReasoning)
	}
	record.UpdatedAt = s.now()
	if s.root.BotCapabilitySettings == nil {
		s.root.BotCapabilitySettings = map[string]state.BotCapabilitySettingsRecord{}
	}
	if norm, ok := state.NormalizeBotCapabilitySettingsRecord(record); ok {
		s.root.BotCapabilitySettings[key] = norm
	}
}

func (s *Service) resolveEffectivePreferencesForSurface(
	surface *state.SurfaceConsoleRecord,
	backend agentproto.Backend,
	record state.BotCapabilitySettingsRecord,
) (desiredAccess, effAccess string, effPlan bool, accessNote string, desiredReasoning, effReasoning, reasoningNote string, hasAccessPref, hasReasoningPref bool) {
	backend = agentproto.NormalizeBackend(backend)
	desiredAccess = state.NormalizeDesiredAccessMode(record.DesiredAccessMode)
	desiredReasoning = state.NormalizePreferredReasoningEffort(record.DesiredReasoningEffort)
	globalAccess := s.singleChatDefaults.DefaultAccessMode
	globalReasoning := s.singleChatDefaults.DefaultReasoningEffort

	if desiredAccess != "" || globalAccess != "" {
		hasAccessPref = true
		effAccess, effPlan, accessNote = state.ResolveEffectiveAccessMode(backend, desiredAccess, globalAccess)
	}
	if desiredReasoning != "" || globalReasoning != "" {
		hasReasoningPref = true
		supported := s.supportedReasoningEffortsForSurfacePreference(surface, backend)
		effReasoning, reasoningNote = state.ResolveEffectiveReasoningEffort(supported, desiredReasoning, globalReasoning)
	}
	return
}

func (s *Service) supportedReasoningEffortsForSurfacePreference(surface *state.SurfaceConsoleRecord, backend agentproto.Backend) []string {
	backend = agentproto.NormalizeBackend(backend)
	if surface != nil {
		inst := s.root.Instances[strings.TrimSpace(surface.AttachedInstanceID)]
		if catalogInst := s.modelCatalogInstanceForSurface(surface, inst, backend); catalogInst != nil && catalogInst.ModelCatalog != nil {
			currentModel := s.resolveNextPromptSummary(inst, surface, "", "", state.ModelConfigRecord{}).EffectiveModel
			if entry, ok := modelCatalogEntryForModel(catalogInst, currentModel); ok && len(entry.SupportedReasoningEfforts) > 0 {
				efforts := make([]string, 0, len(entry.SupportedReasoningEfforts))
				for _, opt := range entry.SupportedReasoningEfforts {
					if val := strings.TrimSpace(opt.ReasoningEffort); val != "" {
						efforts = append(efforts, val)
					}
				}
				if len(efforts) > 0 {
					return efforts
				}
			}
		}
	}
	return state.SupportedReasoningEffortsForBackend(backend)
}

func (s *Service) applyResolvedAccessOnlyToSurface(surface *state.SurfaceConsoleRecord, backend agentproto.Backend, forceAccess bool) string {
	if surface == nil {
		return ""
	}
	record, _ := s.surfaceBotSettingsRecord(surface)
	_, effAccess, effPlan, accessNote, _, _, _, hasAccessPref, _ := s.resolveEffectivePreferencesForSurface(surface, backend, record)
	if hasAccessPref && (forceAccess || strings.TrimSpace(surface.PromptOverride.AccessMode) == "") {
		if effAccess == state.AccessModeReadOnly {
			if backend == agentproto.BackendDeepSeek {
				surface.PromptOverride.AccessMode = "plan"
			} else {
				surface.PromptOverride.AccessMode = agentproto.AccessModeConfirm
				surface.PlanMode = state.PlanModeSettingOn
				surface.PlanModeOverrideSet = true
			}
		} else {
			if effPlan {
				surface.PromptOverride.AccessMode = agentproto.AccessModeConfirm
				surface.PlanMode = state.PlanModeSettingOn
				surface.PlanModeOverrideSet = true
			} else {
				surface.PlanMode = state.PlanModeSettingOff
				surface.PlanModeOverrideSet = false
				surface.PromptOverride.AccessMode = normalizeAccessModeForBackend(backend, effAccess)
			}
		}
	}
	return accessNote
}

func (s *Service) applyResolvedPreferencesToSurface(surface *state.SurfaceConsoleRecord, backend agentproto.Backend, forceAccess, forceReasoning bool) (string, string) {
	if surface == nil {
		return "", ""
	}
	accessNote := s.applyResolvedAccessOnlyToSurface(surface, backend, forceAccess)
	record, _ := s.surfaceBotSettingsRecord(surface)
	_, _, _, _, _, effReasoning, reasoningNote, _, hasReasoningPref := s.resolveEffectivePreferencesForSurface(surface, backend, record)
	if hasReasoningPref && (forceReasoning || strings.TrimSpace(surface.PromptOverride.ReasoningEffort) == "") {
		surface.PromptOverride.ReasoningEffort = effReasoning
	}
	return accessNote, reasoningNote
}

func (s *Service) populateDaemonCommandNodeAndPreferences(surface *state.SurfaceConsoleRecord, command *control.DaemonCommand) {
	if surface == nil || command == nil {
		return
	}
	nodeID := s.surfaceTargetNodeID(surface)
	command.NodeID = nodeID
	if wkNode, _, ok := state.ParseRemoteWorkspaceKey(command.WorkspaceKey); ok && wkNode != "node:local" {
		command.NodeID = wkNode
	}
	if rec, ok := s.surfaceBotSettingsRecord(surface); ok {
		command.RemoteModelSource = state.EffectiveBotRemoteModelSource(rec)
		command.RemoteLocalProfileName = strings.TrimSpace(rec.RemoteLocalProfileName)
		command.RemoteHubProviderID = strings.TrimSpace(rec.RemoteHubProviderID)
		command.RemoteHubModel = strings.TrimSpace(rec.RemoteHubModel)
		backend := agentproto.NormalizeBackend(command.Backend)
		if backend == "" {
			backend = s.surfaceBackend(surface)
		}
		desiredAccess, effAccess, effPlan, _, desiredReasoning, effReasoning, _, hasAccess, hasReasoning := s.resolveEffectivePreferencesForSurface(surface, backend, rec)
		command.DesiredAccessMode = desiredAccess
		command.DesiredReasoningEffort = desiredReasoning
		if hasAccess {
			command.EffectiveAccessMode = effAccess
			command.EffectivePlanMode = effPlan
		}
		if hasReasoning {
			command.EffectiveReasoningEffort = effReasoning
		}
	}
}

func (s *Service) checkRemoteNodeAvailableForDispatch(surface *state.SurfaceConsoleRecord) []eventcontract.Event {
	if s == nil || surface == nil || s.nodeCatalog == nil {
		return nil
	}
	targetNodeID := s.surfaceTargetNodeID(surface)
	if targetNodeID == "" || targetNodeID == "node:local" {
		return nil
	}
	info, ok := s.nodeCatalog.GetNode(targetNodeID)
	incompatible := ok && isNodeIncompatibleStatus(info.CompatibilityStatus)
	if ok && info.Online && !incompatible {
		return nil
	}
	nodeLabel := targetNodeID
	if ok {
		nodeLabel = xutil.FirstNonEmpty(strings.TrimSpace(info.DisplayName), targetNodeID)
	}
	code := "remote_node_offline"
	title := "远端执行节点离线"
	text := fmt.Sprintf("目标执行节点 %s (%s) 当前处于离线状态，无法执行消息。", nodeLabel, targetNodeID)
	if incompatible {
		code = "remote_node_incompatible"
		title = "远端执行节点版本不兼容"
		reason := xutil.FirstNonEmpty(strings.TrimSpace(info.CompatibilityReason), "节点版本与 Hub 不兼容，仅允许升级维护。")
		text = fmt.Sprintf("目标执行节点 %s (%s) 当前版本不兼容：%s\n请运行 `/node upgrade %s` 或在管理页「执行节点」中升级该节点。", nodeLabel, targetNodeID, reason, targetNodeID)
	}
	var buttons []control.CommandCatalogButton
	if incompatible && surfaceFeishuRoomID(surface) == "" {
		buttons = append(buttons, control.CommandCatalogButton{
			Label:       "立即升级该节点",
			Kind:        control.CommandCatalogButtonAction,
			CommandText: "/node upgrade " + targetNodeID,
			Style:       "primary",
		})
	}
	if s.surfaceNodeLockMode(surface) == state.BotNodeLockModeFlexible && surfaceFeishuRoomID(surface) == "" {
		text += "\n你可以点击下方按钮切换回本机节点继续使用。"
		style := "primary"
		if incompatible {
			style = "default"
		}
		buttons = append(buttons, control.CommandCatalogButton{
			Label:       "切回本机节点",
			Kind:        control.CommandCatalogButtonAction,
			CommandText: "/node local",
			Style:       style,
		})
	}
	return []eventcontract.Event{{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: surface.SurfaceSessionID,
		Notice: &control.Notice{
			Code:          code,
			Title:         title,
			Text:          text,
			ActionButtons: buttons,
		},
	}}
}

// Pure string path helpers for remote nodes (POSIX and Windows paths without touching Hub FS).

func remotePathIsWindows(p string) bool {
	trimmed := strings.TrimSpace(p)
	if len(trimmed) >= 2 && ((trimmed[0] >= 'A' && trimmed[0] <= 'Z') || (trimmed[0] >= 'a' && trimmed[0] <= 'z')) && trimmed[1] == ':' {
		return true
	}
	return strings.HasPrefix(trimmed, `\\`)
}

func remotePathNormalize(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	isWin := remotePathIsWindows(trimmed)
	slashed := strings.ReplaceAll(trimmed, `\`, "/")
	cleaned := path.Clean(slashed)
	if isWin {
		// Preserve "C:/" instead of "C:." when path.Clean handles "C:/"
		if len(cleaned) == 2 && cleaned[1] == ':' {
			cleaned += "/"
		}
		return strings.ReplaceAll(cleaned, "/", `\`)
	}
	return cleaned
}

func remotePathParent(p string) string {
	isWin := remotePathIsWindows(p)
	norm := remotePathNormalize(p)
	if norm == "" || norm == "/" {
		return norm
	}
	slashed := strings.ReplaceAll(norm, `\`, "/")
	if isWin && len(slashed) <= 3 && strings.HasSuffix(slashed, ":/") {
		return norm
	}
	parent := path.Dir(slashed)
	if isWin {
		if len(parent) == 2 && parent[1] == ':' {
			parent += "/"
		}
		return strings.ReplaceAll(parent, "/", `\`)
	}
	return parent
}

func remotePathJoin(base, elem string) string {
	base = strings.TrimSpace(base)
	elem = strings.TrimSpace(elem)
	if base == "" {
		return remotePathNormalize(elem)
	}
	if elem == "" {
		return remotePathNormalize(base)
	}
	isWin := remotePathIsWindows(base)
	joined := path.Join(strings.ReplaceAll(base, `\`, "/"), strings.ReplaceAll(elem, `\`, "/"))
	if isWin {
		if len(joined) == 2 && joined[1] == ':' {
			joined += "/"
		}
		return strings.ReplaceAll(joined, "/", `\`)
	}
	return joined
}

func remotePathBase(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	slashed := strings.ReplaceAll(trimmed, `\`, "/")
	return path.Base(slashed)
}

func isNodeIncompatibleStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "incompatible", "maintenance_upgrade_only":
		return true
	default:
		return false
	}
}

func remotePathWithinRoot(rootPath, targetPath string) bool {
	normRoot := strings.ReplaceAll(remotePathNormalize(rootPath), `\`, "/")
	normTarget := strings.ReplaceAll(remotePathNormalize(targetPath), `\`, "/")
	if normRoot == "" || normRoot == "/" {
		return strings.HasPrefix(normTarget, "/") || remotePathIsWindows(normTarget)
	}
	r := strings.TrimRight(normRoot, "/")
	t := strings.TrimRight(normTarget, "/")
	if remotePathIsWindows(rootPath) {
		r = strings.ToLower(r)
		t = strings.ToLower(t)
	}
	return t == r || strings.HasPrefix(t, r+"/")
}

func remoteSamePath(left, right string) bool {
	l := strings.ReplaceAll(remotePathNormalize(left), `\`, "/")
	r := strings.ReplaceAll(remotePathNormalize(right), `\`, "/")
	if remotePathIsWindows(left) || remotePathIsWindows(right) {
		return strings.EqualFold(l, r)
	}
	return l == r
}

func appendPreferenceNotes(base string, notes ...string) string {
	var nonEmpty []string
	if trimmed := strings.TrimSpace(base); trimmed != "" {
		nonEmpty = append(nonEmpty, trimmed)
	}
	for _, n := range notes {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			nonEmpty = append(nonEmpty, trimmed)
		}
	}
	return strings.Join(nonEmpty, "\n")
}

func normalizedBackendFromRecord(rec state.BotCapabilitySettingsRecord) agentproto.Backend {
	return agentproto.NormalizeBackend(rec.Backend)
}

func (s *Service) checkRemoteNodeBlockedForAction(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	switch action.Kind {
	case control.ActionTextMessage,
		control.ActionImageMessage,
		control.ActionFileMessage,
		control.ActionSubmitPromptSuggestion,
		control.ActionSendFile,
		control.ActionTargetPickerOpenPathPicker,
		control.ActionWorkspaceNewDir,
		control.ActionWorkspaceNewGit,
		control.ActionWorkspaceNewWorktree:
		return s.checkRemoteNodeAvailableForDispatch(surface)
	default:
		return nil
	}
}

func (s *Service) populateSnapshotNodeSummary(surface *state.SurfaceConsoleRecord, snapshot *control.Snapshot) {
	if s == nil || surface == nil || snapshot == nil {
		return
	}
	nodeID := s.surfaceTargetNodeID(surface)
	if s.nodeCatalog == nil && nodeID == "node:local" {
		return
	}
	snapshot.NodeID = nodeID
	snapshot.NodeLockMode = s.surfaceNodeLockMode(surface)
	if s.nodeCatalog != nil {
		if info, ok := s.nodeCatalog.GetNode(nodeID); ok {
			snapshot.NodeDisplayName = strings.TrimSpace(info.DisplayName)
			snapshot.NodeOnline = info.Online
			snapshot.NodeCompatibility = strings.TrimSpace(info.CompatibilityStatus)
			return
		}
	}
	if nodeID == "node:local" {
		snapshot.NodeDisplayName = "本机"
		snapshot.NodeOnline = true
		snapshot.NodeCompatibility = "compatible"
	}
}

type SurfaceRemoteActionContext struct {
	NodeID                   string
	Backend                  agentproto.Backend
	WorkspaceKey             string
	PathPickerRootPath       string
	PathPickerCurrentPath    string
	PathPickerSelectedPath   string
	PathPickerMode           string
	TargetPickerGitParentDir string
	TargetPickerLocalDirPath string
	TargetPickerHasActive    bool
}

func (s *Service) InspectSurfaceRemoteActionContext(surfaceID, gatewayID string) SurfaceRemoteActionContext {
	if s == nil || s.root == nil {
		return SurfaceRemoteActionContext{NodeID: "node:local"}
	}
	trimmedSurfaceID := strings.TrimSpace(surfaceID)
	surface := s.root.Surfaces[trimmedSurfaceID]
	if surface == nil {
		gwID := strings.TrimSpace(gatewayID)
		ref, ok := feishuidentity.ParseSurfaceRef(trimmedSurfaceID)
		if ok && gwID == "" {
			gwID = strings.TrimSpace(ref.GatewayID)
		}
		if ok && (ref.IsUser() || ref.IsChat()) && gwID != "" {
			if raw, exists := s.root.BotCapabilitySettings[state.BotCapabilitySettingsKey(gwID)]; exists {
				if norm, valid := state.NormalizeBotCapabilitySettingsRecord(raw); valid {
					return SurfaceRemoteActionContext{
						NodeID:  state.EffectiveBotNodeID(norm),
						Backend: state.BotCapabilitySettingsContract(norm).Backend,
					}
				}
			}
		}
		return SurfaceRemoteActionContext{NodeID: "node:local"}
	}
	info := SurfaceRemoteActionContext{
		NodeID:       s.surfaceTargetNodeID(surface),
		Backend:      s.surfaceBackend(surface),
		WorkspaceKey: s.surfaceCurrentWorkspaceKey(surface),
	}
	if inst := s.root.Instances[strings.TrimSpace(surface.AttachedInstanceID)]; inst != nil {
		if root := strings.TrimSpace(inst.WorkspaceRoot); root != "" && info.WorkspaceKey == "" {
			info.WorkspaceKey = root
		}
	}
	if picker := s.activePathPicker(surface); picker != nil {
		info.PathPickerRootPath = strings.TrimSpace(picker.RootPath)
		info.PathPickerCurrentPath = strings.TrimSpace(picker.CurrentPath)
		info.PathPickerSelectedPath = strings.TrimSpace(picker.SelectedPath)
		info.PathPickerMode = string(picker.Mode)
	}
	if tp := s.activeTargetPicker(surface); tp != nil {
		info.TargetPickerHasActive = true
		info.TargetPickerGitParentDir = strings.TrimSpace(tp.GitParentDir)
		info.TargetPickerLocalDirPath = strings.TrimSpace(tp.LocalDirectoryPath)
	}
	return info
}
