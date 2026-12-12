package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/modelcard"
)

type adminSingleChatDefaultsResponse struct {
	Settings config.SingleChatDefaultsSettings `json:"settings"`
}

type adminSingleChatDefaultsWriteRequest struct {
	DefaultAccessMode      *string `json:"defaultAccessMode"`
	DefaultReasoningEffort *string `json:"defaultReasoningEffort"`
}

type adminFeishuAppSingleChatConfig struct {
	GatewayID                string `json:"gatewayId,omitempty"`
	NodeID                   string `json:"nodeId"`
	NodeLockMode             string `json:"nodeLockMode"`
	Backend                  string `json:"backend"`
	CodexProfileID           string `json:"codexProfileId,omitempty"`
	ClaudeProfileID          string `json:"claudeProfileId,omitempty"`
	OpenCodeProfileID        string `json:"openCodeProfileId,omitempty"`
	AntigravityProfileID     string `json:"antigravityProfileId,omitempty"`
	DeepSeekProfileID        string `json:"deepSeekProfileId,omitempty"`
	RemoteModelSource        string `json:"remoteModelSource,omitempty"`
	RemoteLocalProfileName   string `json:"remoteLocalProfileName,omitempty"`
	RemoteHubProviderID      string `json:"remoteHubProviderId,omitempty"`
	RemoteHubModel           string `json:"remoteHubModel,omitempty"`
	DesiredAccessMode        string `json:"desiredAccessMode,omitempty"`
	DesiredReasoningEffort   string `json:"desiredReasoningEffort,omitempty"`
	EffectiveAccessMode      string `json:"effectiveAccessMode,omitempty"`
	EffectivePlanMode        bool   `json:"effectivePlanMode,omitempty"`
	AccessMappingNote        string `json:"accessMappingNote,omitempty"`
	EffectiveReasoningEffort string `json:"effectiveReasoningEffort,omitempty"`
	ReasoningMappingNote     string `json:"reasoningMappingNote,omitempty"`
}

type adminFeishuAppSingleChatConfigResponse struct {
	Config adminFeishuAppSingleChatConfig `json:"config"`
	Notes  []string                       `json:"notes,omitempty"`
}

type adminFeishuAppSingleChatConfigWriteRequest struct {
	NodeID                 *string `json:"nodeId"`
	NodeLockMode           *string `json:"nodeLockMode"`
	Backend                *string `json:"backend"`
	CodexProfileID         *string `json:"codexProfileId"`
	ClaudeProfileID        *string `json:"claudeProfileId"`
	OpenCodeProfileID      *string `json:"openCodeProfileId"`
	AntigravityProfileID   *string `json:"antigravityProfileId"`
	DeepSeekProfileID      *string `json:"deepSeekProfileId"`
	RemoteModelSource      *string `json:"remoteModelSource"`
	RemoteLocalProfileName *string `json:"remoteLocalProfileName"`
	RemoteHubProviderID    *string `json:"remoteHubProviderId"`
	RemoteHubModel         *string `json:"remoteHubModel"`
	DesiredAccessMode      *string `json:"desiredAccessMode"`
	DesiredReasoningEffort *string `json:"desiredReasoningEffort"`
}

func normalizeSingleChatDefaultsSettings(settings config.SingleChatDefaultsSettings) config.SingleChatDefaultsSettings {
	return config.SingleChatDefaultsSettings{
		DefaultAccessMode:      config.NormalizeSingleChatDefaultAccessMode(settings.DefaultAccessMode),
		DefaultReasoningEffort: config.NormalizeSingleChatDefaultReasoningEffort(settings.DefaultReasoningEffort),
	}
}

func isUnsetSingleChatDefaultToken(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "default", "backend_default", "model_default", "clear":
		return true
	default:
		return false
	}
}

func (a *App) handleAdminSingleChatDefaultsGet(w http.ResponseWriter, _ *http.Request) {
	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	a.adminConfigMu.Unlock()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, adminSingleChatDefaultsResponse{
		Settings: normalizeSingleChatDefaultsSettings(loaded.Config.SingleChatDefaults),
	})
}

func (a *App) handleAdminSingleChatDefaultsPut(w http.ResponseWriter, r *http.Request) {
	var req adminSingleChatDefaultsWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "请求格式不正确。",
			Details: err.Error(),
		})
		return
	}

	var nextAccessMode *string
	if req.DefaultAccessMode != nil {
		raw := strings.TrimSpace(*req.DefaultAccessMode)
		norm := config.NormalizeSingleChatDefaultAccessMode(raw)
		if !isUnsetSingleChatDefaultToken(raw) && norm == "" {
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "invalid_access_mode",
				Message: "不支持的默认权限模式。",
				Details: raw,
			})
			return
		}
		nextAccessMode = &norm
	}

	var nextReasoningEffort *string
	if req.DefaultReasoningEffort != nil {
		raw := strings.TrimSpace(*req.DefaultReasoningEffort)
		norm := config.NormalizeSingleChatDefaultReasoningEffort(raw)
		if !isUnsetSingleChatDefaultToken(raw) && norm == "" {
			writeAPIError(w, http.StatusBadRequest, apiError{
				Code:    "invalid_reasoning_effort",
				Message: "不支持的默认推理强度。",
				Details: raw,
			})
			return
		}
		nextReasoningEffort = &norm
	}

	a.adminConfigMu.Lock()
	defer a.adminConfigMu.Unlock()

	loaded, err := a.loadAdminConfig()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	updated := loaded.Config
	updated.SingleChatDefaults = normalizeSingleChatDefaultsSettings(updated.SingleChatDefaults)
	if nextAccessMode != nil {
		updated.SingleChatDefaults.DefaultAccessMode = *nextAccessMode
	}
	if nextReasoningEffort != nil {
		updated.SingleChatDefaults.DefaultReasoningEffort = *nextReasoningEffort
	}
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_write_failed",
			Message: "保存全局单聊默认配置失败。",
			Details: err.Error(),
		})
		return
	}
	a.applySingleChatDefaultsLockedOrSafe(updated.SingleChatDefaults)
	writeJSON(w, http.StatusOK, adminSingleChatDefaultsResponse{
		Settings: normalizeSingleChatDefaultsSettings(updated.SingleChatDefaults),
	})
}

func (a *App) handleAdminFeishuAppSingleChatConfigGet(w http.ResponseWriter, r *http.Request) {
	gatewayID := canonicalGatewayID(r.PathValue("id"))
	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	a.adminConfigMu.Unlock()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	if !a.feishuAppExists(loaded.Config, gatewayID) {
		writeAPIError(w, http.StatusNotFound, apiError{
			Code:    "feishu_app_not_found",
			Message: "feishu app not found",
			Details: gatewayID,
		})
		return
	}
	view, notes := a.buildBotSingleChatConfigView(gatewayID, loaded.Config)
	writeJSON(w, http.StatusOK, adminFeishuAppSingleChatConfigResponse{
		Config: view,
		Notes:  notes,
	})
}

func (a *App) handleAdminFeishuAppSingleChatConfigPut(w http.ResponseWriter, r *http.Request) {
	gatewayID := canonicalGatewayID(r.PathValue("id"))
	var req adminFeishuAppSingleChatConfigWriteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "请求格式不正确。",
			Details: err.Error(),
		})
		return
	}

	a.adminConfigMu.Lock()
	loaded, err := a.loadAdminConfig()
	a.adminConfigMu.Unlock()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_unavailable",
			Message: "failed to load config",
			Details: err.Error(),
		})
		return
	}
	if !a.feishuAppExists(loaded.Config, gatewayID) {
		writeAPIError(w, http.StatusNotFound, apiError{
			Code:    "feishu_app_not_found",
			Message: "feishu app not found",
			Details: gatewayID,
		})
		return
	}

	ctx := r.Context()
	if boundRole, bound, roleErr := a.boundTeamRoleForGateway(ctx, gatewayID); roleErr != nil {
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "role_lookup_failed",
			Message: "校验机器人团队角色绑定失败。",
			Details: roleErr.Error(),
		})
		return
	} else if bound {
		writeAPIError(w, http.StatusConflict, apiError{
			Code:    "gateway_bound_to_team_role",
			Message: fmt.Sprintf("该飞书机器人已绑定到团队角色（%s），无法修改单聊执行配置。", boundRole.Name),
			Details: boundRole.ID,
		})
		return
	}

	a.mu.Lock()
	busyReason := a.botSingleChatBusyReasonLocked(gatewayID)
	existingRec := a.lookupBotCapabilitySettingsLocked(gatewayID)
	a.mu.Unlock()
	if busyReason != "" {
		writeAPIError(w, http.StatusConflict, apiError{
			Code:    "bot_busy",
			Message: "当前机器人有正在运行的单聊对话，请等待本轮回复结束后再修改执行节点或后端。",
			Details: busyReason,
		})
		return
	}

	target, apiErr := resolveBotSingleChatMutationTarget(existingRec, req)
	if apiErr != nil {
		writeAPIError(w, http.StatusBadRequest, *apiErr)
		return
	}

	node, err := a.adminNodeOptions(ctx, target.nodeID)
	if err != nil {
		if errors.Is(err, team.ErrNotFound) {
			writeAPIError(w, http.StatusBadRequest, apiError{Code: "node_not_found", Message: fmt.Sprintf("指定的执行节点 %q 不存在。", target.nodeID)})
			return
		}
		writeAPIError(w, http.StatusInternalServerError, apiError{Code: "node_lookup_failed", Message: "读取节点信息失败。", Details: err.Error()})
		return
	}
	selection := node.ModelSelection(target.remoteModelSource, target.remoteLocalProfileName, target.remoteHubProviderID, func(id string) orchestrator.HubProviderCapabilities {
		mp, _ := config.FindModelProvider(loaded.Config.ModelProviders, id)
		return hubProviderCapabilities(mp)
	})
	if code, msg := selection.Validate(target.backend); code != "" {
		writeAPIError(w, http.StatusBadRequest, apiError{Code: code, Message: msg})
		return
	}

	a.mu.Lock()
	if busyReason := a.botSingleChatBusyReasonLocked(gatewayID); busyReason != "" {
		a.mu.Unlock()
		writeAPIError(w, http.StatusConflict, apiError{
			Code:    "bot_busy",
			Message: "当前机器人有正在运行的单聊对话，请等待本轮回复结束后再修改执行节点或后端。",
			Details: busyReason,
		})
		return
	}
	rec := a.lookupBotCapabilitySettingsLocked(gatewayID)
	prevNodeID := state.EffectiveBotNodeID(rec)
	rec = applyBotSingleChatMutationTarget(rec, gatewayID, target, req, time.Now().UTC())
	normalized, ok := state.NormalizeBotCapabilitySettingsRecord(rec)
	if !ok {
		a.mu.Unlock()
		writeAPIError(w, http.StatusBadRequest, apiError{
			Code:    "invalid_request",
			Message: "无效的机器人单聊配置。",
		})
		return
	}
	if err := a.persistBotCapabilitySettingsLocked(normalized); err != nil {
		a.mu.Unlock()
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "bot_capability_settings_save_failed",
			Message: "保存单聊执行配置失败。",
			Details: err.Error(),
		})
		return
	}
	if a.service != nil && state.EffectiveBotNodeID(normalized) != prevNodeID {
		cleared := a.service.ResetGatewaySingleChatSurfacesForNodeSwitch(gatewayID)
		clearTargets := make(map[string]bool, len(cleared))
		for _, sid := range cleared {
			clearTargets[sid] = true
		}
		a.syncSurfaceResumeStateLocked(clearTargets)
	}
	a.mu.Unlock()

	view, notes := a.buildBotSingleChatConfigView(gatewayID, loaded.Config)
	writeJSON(w, http.StatusOK, adminFeishuAppSingleChatConfigResponse{
		Config: view,
		Notes:  notes,
	})
}

type botSingleChatMutationTarget struct {
	nodeID                 string
	nodeLockMode           string
	hasNodeLockMode        bool
	backend                agentproto.Backend
	remoteModelSource      string
	remoteLocalProfileName string
	remoteHubProviderID    string
	remoteHubModel         string
	desiredAccessMode      string
	desiredReasoningEffort string
}

func resolveBotSingleChatMutationTarget(
	existing state.BotCapabilitySettingsRecord,
	req adminFeishuAppSingleChatConfigWriteRequest,
) (botSingleChatMutationTarget, *apiError) {
	target := botSingleChatMutationTarget{
		nodeID:                 state.EffectiveBotNodeID(existing),
		nodeLockMode:           existing.NodeLockMode,
		backend:                agentproto.NormalizeBackend(existing.Backend),
		remoteModelSource:      state.EffectiveBotRemoteModelSource(existing),
		remoteLocalProfileName: strings.TrimSpace(existing.RemoteLocalProfileName),
		remoteHubProviderID:    strings.TrimSpace(existing.RemoteHubProviderID),
		remoteHubModel:         strings.TrimSpace(existing.RemoteHubModel),
		desiredAccessMode:      existing.DesiredAccessMode,
		desiredReasoningEffort: existing.DesiredReasoningEffort,
	}

	if req.NodeID != nil {
		rawNode := strings.TrimSpace(*req.NodeID)
		if rawNode == "" {
			target.nodeID = team.LocalNodeID
		} else {
			target.nodeID = team.NormalizeNodeID(state.NormalizeBotNodeID(rawNode))
		}
	}

	if req.NodeLockMode != nil {
		rawLock := strings.TrimSpace(*req.NodeLockMode)
		if rawLock == "" {
			target.nodeLockMode = state.BotNodeLockModeFlexible
		} else {
			norm := state.NormalizeBotNodeLockMode(rawLock)
			if norm == "" {
				return botSingleChatMutationTarget{}, &apiError{
					Code:    "invalid_node_lock_mode",
					Message: "nodeLockMode 仅支持 flexible 或 pinned。",
					Details: rawLock,
				}
			}
			target.nodeLockMode = norm
		}
		target.hasNodeLockMode = true
	}

	if req.Backend != nil {
		rawBackend := strings.TrimSpace(*req.Backend)
		if rawBackend == "" {
			target.backend = agentproto.NormalizeBackend(existing.Backend)
		} else {
			parsed, ok := agentproto.ParseBackend(agentproto.Backend(rawBackend))
			if !ok {
				return botSingleChatMutationTarget{}, &apiError{
					Code:    "invalid_backend",
					Message: "请选择受支持的对话后端（codex / codex-live / claude / opencode / antigravity / deepseek）。",
					Details: rawBackend,
				}
			}
			target.backend = parsed
		}
	}

	if req.RemoteModelSource != nil {
		rawSource := strings.ToLower(strings.TrimSpace(*req.RemoteModelSource))
		if rawSource != "" && rawSource != team.ModelSourceNodeLocal && rawSource != team.ModelSourceHubDispatch {
			return botSingleChatMutationTarget{}, &apiError{
				Code:    "invalid_model_source",
				Message: "remoteModelSource 仅支持 node_local 或 hub_dispatch。",
				Details: rawSource,
			}
		}
		target.remoteModelSource = team.NormalizeModelSource(rawSource)
	}
	if target.nodeID == team.LocalNodeID || target.backend == agentproto.BackendCodexLive {
		target.remoteModelSource = team.ModelSourceNodeLocal
	}
	if target.backend == agentproto.BackendCodexLive {
		target.remoteLocalProfileName = ""
		target.remoteHubProviderID = ""
		target.remoteHubModel = ""
	}

	if req.RemoteLocalProfileName != nil && target.backend != agentproto.BackendCodexLive {
		target.remoteLocalProfileName = strings.TrimSpace(*req.RemoteLocalProfileName)
	}
	if req.RemoteHubProviderID != nil && target.backend != agentproto.BackendCodexLive {
		target.remoteHubProviderID = strings.TrimSpace(*req.RemoteHubProviderID)
	}
	if req.RemoteHubModel != nil && target.backend != agentproto.BackendCodexLive {
		target.remoteHubModel = strings.TrimSpace(*req.RemoteHubModel)
	}

	if req.DesiredAccessMode != nil {
		rawAccess := strings.TrimSpace(*req.DesiredAccessMode)
		if isUnsetSingleChatDefaultToken(rawAccess) {
			target.desiredAccessMode = ""
		} else {
			norm := state.NormalizeDesiredAccessMode(rawAccess)
			if norm == "" {
				return botSingleChatMutationTarget{}, &apiError{
					Code:    "invalid_access_mode",
					Message: "不支持的权限与审批模式。",
					Details: rawAccess,
				}
			}
			target.desiredAccessMode = norm
		}
	}

	if req.DesiredReasoningEffort != nil {
		rawEffort := strings.TrimSpace(*req.DesiredReasoningEffort)
		if isUnsetSingleChatDefaultToken(rawEffort) {
			target.desiredReasoningEffort = ""
		} else {
			norm := state.NormalizePreferredReasoningEffort(rawEffort)
			if norm == "" {
				return botSingleChatMutationTarget{}, &apiError{
					Code:    "invalid_reasoning_effort",
					Message: "不支持的推理强度。",
					Details: rawEffort,
				}
			}
			target.desiredReasoningEffort = norm
		}
	}

	return target, nil
}

func applyBotSingleChatMutationTarget(
	rec state.BotCapabilitySettingsRecord,
	gatewayID string,
	target botSingleChatMutationTarget,
	req adminFeishuAppSingleChatConfigWriteRequest,
	now time.Time,
) state.BotCapabilitySettingsRecord {
	rec.GatewayID = gatewayID
	rec.ProductMode = state.ProductModeNormal
	rec.Backend = target.backend
	rec.NodeID = target.nodeID
	if target.hasNodeLockMode {
		rec.NodeLockMode = target.nodeLockMode
	}
	if req.CodexProfileID != nil {
		rec.CodexProfileID = state.NormalizeDesiredCodexProfileID(*req.CodexProfileID)
	}
	if req.ClaudeProfileID != nil {
		rec.ClaudeProfileID = state.NormalizeDesiredClaudeProfileID(*req.ClaudeProfileID)
	}
	if req.OpenCodeProfileID != nil {
		rec.OpenCodeProfileID = state.NormalizeDesiredOpenCodeProfileID(*req.OpenCodeProfileID)
	}
	if req.AntigravityProfileID != nil {
		rec.AntigravityProfileID = state.NormalizeDesiredAntigravityProfileID(*req.AntigravityProfileID)
	}
	if req.DeepSeekProfileID != nil {
		rec.DeepSeekProfileID = state.NormalizeDesiredDeepSeekProfileID(*req.DeepSeekProfileID)
	}
	rec.RemoteModelSource = target.remoteModelSource
	if req.RemoteLocalProfileName != nil || target.backend == agentproto.BackendCodexLive {
		rec.RemoteLocalProfileName = target.remoteLocalProfileName
	}
	if req.RemoteHubProviderID != nil || target.backend == agentproto.BackendCodexLive {
		rec.RemoteHubProviderID = target.remoteHubProviderID
	}
	if req.RemoteHubModel != nil || target.backend == agentproto.BackendCodexLive {
		rec.RemoteHubModel = target.remoteHubModel
	}
	// Never clear DesiredAccessMode / DesiredReasoningEffort unless explicitly updated.
	rec.DesiredAccessMode = target.desiredAccessMode
	rec.DesiredReasoningEffort = target.desiredReasoningEffort
	rec.UpdatedAt = now
	return rec
}

func (a *App) persistBotCapabilitySettingsLocked(record state.BotCapabilitySettingsRecord) error {
	if a.botCapabilitySettingsState.store != nil {
		if err := a.botCapabilitySettingsState.store.Put(record); err != nil {
			return err
		}
		if a.service != nil {
			a.materializeBotCapabilitySettingsStateLocked()
		}
		return nil
	}
	if a.service == nil {
		return nil
	}
	existing := a.service.BotCapabilitySettings()
	key := state.BotCapabilitySettingsKey(record.GatewayID)
	replaced := false
	next := make([]state.BotCapabilitySettingsRecord, 0, len(existing)+1)
	for _, item := range existing {
		if state.BotCapabilitySettingsKey(item.GatewayID) == key {
			next = append(next, record)
			replaced = true
			continue
		}
		next = append(next, item)
	}
	if !replaced {
		next = append(next, record)
	}
	a.service.MaterializeBotCapabilitySettings(next)
	return nil
}

func (a *App) lookupBotCapabilitySettingsLocked(gatewayID string) state.BotCapabilitySettingsRecord {
	key := state.BotCapabilitySettingsKey(gatewayID)
	if key == "" {
		return state.BotCapabilitySettingsRecord{}
	}
	if a.botCapabilitySettingsState.store != nil {
		if rec, ok := a.botCapabilitySettingsState.store.Get(key); ok {
			return rec
		}
	}
	if a.service != nil {
		for _, rec := range a.service.BotCapabilitySettings() {
			if state.BotCapabilitySettingsKey(rec.GatewayID) == key {
				return rec
			}
		}
	}
	return state.BotCapabilitySettingsRecord{
		GatewayID:   gatewayID,
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}
}

func (a *App) feishuAppExists(cfg config.AppConfig, gatewayID string) bool {
	gatewayID = canonicalGatewayID(gatewayID)
	if gatewayID == "" {
		return false
	}
	if _, ok := findConfigFeishuApp(cfg, gatewayID); ok {
		return true
	}
	admin := a.snapshotAdminRuntime()
	if isRuntimeOnlyFeishuApp(admin, cfg, gatewayID) {
		return true
	}
	if _, ok := a.runtimeGatewayConfigFor(cfg, gatewayID); ok {
		return true
	}
	if _, ok := a.FeishuBotFacts(gatewayID); ok {
		return true
	}
	return false
}

func (a *App) boundTeamRoleForGateway(ctx context.Context, gatewayID string) (team.Role, bool, error) {
	gatewayID = canonicalGatewayID(gatewayID)
	if gatewayID == "" {
		return team.Role{}, false, nil
	}
	var store *team.Store
	if tr := a.activeTeamRuntime(); tr != nil && tr.Store != nil {
		store = tr.Store
	} else if opened, err := a.openNodesStoreForAdmin(); err == nil {
		store = opened
	}
	if store == nil {
		return team.Role{}, false, nil
	}
	role, err := store.GetRoleByGatewayID(ctx, gatewayID)
	if err != nil {
		if errors.Is(err, team.ErrNotFound) {
			return team.Role{}, false, nil
		}
		return team.Role{}, false, err
	}
	return role, true, nil
}

func (a *App) botSingleChatBusyReasonLocked(gatewayID string) string {
	gatewayID = canonicalGatewayID(gatewayID)
	if a == nil || a.service == nil || gatewayID == "" {
		return ""
	}
	for _, surface := range a.service.Surfaces() {
		if surface == nil || !matchSurfaceGateway(surface.GatewayID, surface.SurfaceSessionID, gatewayID) {
			continue
		}
		if reason := singleChatSurfaceBusyReason(surface); reason != "" {
			return reason
		}
	}
	for _, pending := range a.service.PendingRemoteTurns() {
		if a.remoteTurnBelongsToGatewayLocked(pending, gatewayID) {
			return "pending_remote_turn"
		}
	}
	for _, active := range a.service.ActiveRemoteTurns() {
		if a.remoteTurnBelongsToGatewayLocked(active, gatewayID) {
			return "active_remote_turn"
		}
	}
	return ""
}

func (a *App) remoteTurnBelongsToGatewayLocked(turn orchestrator.RemoteTurnStatus, gatewayID string) bool {
	if matchSurfaceGateway("", turn.SurfaceSessionID, gatewayID) {
		return true
	}
	if surface := a.service.Surface(turn.SurfaceSessionID); surface != nil {
		return matchSurfaceGateway(surface.GatewayID, surface.SurfaceSessionID, gatewayID)
	}
	return false
}

func singleChatSurfaceBusyReason(surface *state.SurfaceConsoleRecord) string {
	if surface == nil {
		return ""
	}
	if strings.TrimSpace(surface.ActiveQueueItemID) != "" {
		return "active_queue_item"
	}
	if len(surface.QueuedQueueItemIDs) != 0 {
		return "queued_inputs"
	}
	for _, item := range surface.QueueItems {
		if item == nil {
			continue
		}
		switch item.Status {
		case state.QueueItemRunning, state.QueueItemDispatching, state.QueueItemSteering, state.QueueItemShellCommanding:
			return "active_queue_item"
		}
	}
	if surface.PendingHeadless != nil {
		return "pending_headless"
	}
	if surface.Abandoning {
		return "surface_abandoning"
	}
	if surface.ReviewSession != nil &&
		(surface.ReviewSession.Phase == state.ReviewSessionPhasePending || surface.ReviewSession.Phase == state.ReviewSessionPhaseActive) {
		return "review_session"
	}
	if ep := surface.AutoContinue.Episode; ep != nil &&
		(ep.State == state.AutoContinueEpisodeScheduled || ep.State == state.AutoContinueEpisodeRunning) {
		return "auto_continue"
	}
	return ""
}

func (a *App) buildBotSingleChatConfigView(gatewayID string, cfg config.AppConfig) (adminFeishuAppSingleChatConfig, []string) {
	gatewayID = canonicalGatewayID(gatewayID)
	var rec state.BotCapabilitySettingsRecord
	if a != nil {
		a.mu.Lock()
		rec = a.lookupBotCapabilitySettingsLocked(gatewayID)
		a.mu.Unlock()
	}
	if norm, ok := state.NormalizeBotCapabilitySettingsRecord(rec); ok {
		rec = norm
	}

	nodeID := state.EffectiveBotNodeID(rec)
	nodeLockMode := state.EffectiveBotNodeLockMode(rec)
	backend := agentproto.NormalizeBackend(rec.Backend)
	remoteModelSource := state.EffectiveBotRemoteModelSource(rec)
	remoteLocalProfileName := ""
	remoteHubProviderID := ""
	remoteHubModel := ""
	if nodeID == team.LocalNodeID || backend == agentproto.BackendCodexLive {
		remoteModelSource = team.ModelSourceNodeLocal
	} else {
		if remoteModelSource == team.ModelSourceHubDispatch {
			remoteHubProviderID = strings.TrimSpace(rec.RemoteHubProviderID)
			remoteHubModel = strings.TrimSpace(rec.RemoteHubModel)
		} else {
			remoteLocalProfileName = strings.TrimSpace(rec.RemoteLocalProfileName)
		}
	}

	desiredAccess := state.NormalizeDesiredAccessMode(rec.DesiredAccessMode)
	desiredReasoning := state.NormalizePreferredReasoningEffort(rec.DesiredReasoningEffort)

	effAccess, effPlan, accessNote := state.ResolveEffectiveAccessMode(
		backend,
		desiredAccess,
		cfg.SingleChatDefaults.DefaultAccessMode,
	)

	modelName := a.resolveSingleChatBotModelName(cfg, nodeID, backend, rec, remoteModelSource)
	supportedEfforts := a.resolveSupportedReasoningEffortsForModel(backend, modelName)
	effReasoning, reasoningNote := state.ResolveEffectiveReasoningEffort(
		supportedEfforts,
		desiredReasoning,
		cfg.SingleChatDefaults.DefaultReasoningEffort,
	)

	var notes []string
	if accessNote != "" {
		notes = append(notes, accessNote)
	}
	if reasoningNote != "" {
		notes = append(notes, reasoningNote)
	}

	view := adminFeishuAppSingleChatConfig{
		GatewayID:                gatewayID,
		NodeID:                   nodeID,
		NodeLockMode:             nodeLockMode,
		Backend:                  string(backend),
		CodexProfileID:           rec.CodexProfileID,
		ClaudeProfileID:          rec.ClaudeProfileID,
		OpenCodeProfileID:        rec.OpenCodeProfileID,
		AntigravityProfileID:     rec.AntigravityProfileID,
		DeepSeekProfileID:        rec.DeepSeekProfileID,
		RemoteModelSource:        remoteModelSource,
		RemoteLocalProfileName:   remoteLocalProfileName,
		RemoteHubProviderID:      remoteHubProviderID,
		RemoteHubModel:           remoteHubModel,
		DesiredAccessMode:        desiredAccess,
		DesiredReasoningEffort:   desiredReasoning,
		EffectiveAccessMode:      effAccess,
		EffectivePlanMode:        effPlan,
		AccessMappingNote:        accessNote,
		EffectiveReasoningEffort: effReasoning,
		ReasoningMappingNote:     reasoningNote,
	}
	return view, notes
}

func (a *App) resolveSingleChatBotModelName(
	cfg config.AppConfig,
	nodeID string,
	backend agentproto.Backend,
	rec state.BotCapabilitySettingsRecord,
	remoteModelSource string,
) string {
	if nodeID != team.LocalNodeID {
		if remoteModelSource == team.ModelSourceHubDispatch {
			return strings.TrimSpace(rec.RemoteHubModel)
		}
		profileName := strings.TrimSpace(rec.RemoteLocalProfileName)
		if profileName != "" && a != nil {
			if model := a.lookupRemoteNodeLocalProfileModel(nodeID, string(backend), profileName); model != "" {
				return model
			}
		}
		return ""
	}

	switch backend {
	case agentproto.BackendCodexLive:
		if model := strings.TrimSpace(rec.CodexLivePromptOverride.Model); model != "" {
			return model
		}
	case agentproto.BackendCodex:
		profileID := state.NormalizeCodexProfileID(rec.CodexProfileID)
		for _, record := range config.NormalizeCodexAPIProfileRecords(cfg.Codex.Profiles) {
			if current, ok := config.CurrentCodexAPIProfile(record); ok && strings.EqualFold(strings.TrimSpace(current.ID), profileID) {
				if model := strings.TrimSpace(current.Model); model != "" {
					return model
				}
			}
		}
	case agentproto.BackendClaude:
		if prof, ok := config.ResolveClaudeProfile(cfg, rec.ClaudeProfileID); ok {
			if model := strings.TrimSpace(prof.Model); model != "" {
				return model
			}
		}
	case agentproto.BackendOpenCode:
		if prof, ok := config.ResolveOpenCodeProfile(cfg, rec.OpenCodeProfileID); ok {
			if model := strings.TrimSpace(prof.Model); model != "" {
				return model
			}
		}
	case agentproto.BackendAntigravity:
		if prof, ok := config.ResolveAntigravityProfile(cfg, rec.AntigravityProfileID); ok {
			if model := strings.TrimSpace(prof.Model); model != "" {
				return model
			}
		}
	case agentproto.BackendDeepSeek:
		if prof, ok := config.ResolveDeepSeekProfile(cfg, rec.DeepSeekProfileID); ok {
			if model := strings.TrimSpace(prof.Model); model != "" {
				return model
			}
		}
	}

	return strings.TrimSpace(rec.PromptOverride.Model)
}

func (a *App) lookupRemoteNodeLocalProfileModel(nodeID, backend, profileName string) string {
	store, err := a.openNodesStoreForAdmin()
	if err != nil || store == nil {
		return ""
	}
	n, err := store.GetNode(context.Background(), nodeID)
	if err != nil {
		return ""
	}
	_, detail := decodeNodeLocalProfilesDetail(n)
	for _, prof := range detail[backend] {
		if strings.EqualFold(strings.TrimSpace(prof.ID), profileName) || strings.EqualFold(strings.TrimSpace(prof.Name), profileName) {
			if m := strings.TrimSpace(prof.Model); m != "" {
				return m
			}
		}
	}
	return ""
}

func (a *App) resolveSupportedReasoningEffortsForModel(backend agentproto.Backend, modelName string) []string {
	if strings.TrimSpace(modelName) != "" {
		snap := modelcard.DefaultSnapshot()
		if a != nil {
			snap = a.modelCardSnapshot()
		}
		if lookup := modelcard.LookupInSnapshot(snap, modelName); lookup.Matched {
			if !lookup.Card.Reasoning {
				return nil
			}
			if len(lookup.Card.ReasoningEfforts) > 0 {
				return lookup.Card.ReasoningEfforts
			}
		}
	}
	return state.SupportedReasoningEffortsForBackend(backend)
}
