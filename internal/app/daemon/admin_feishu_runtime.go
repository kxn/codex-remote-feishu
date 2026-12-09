package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (a *App) adminFeishuApps(loaded config.LoadedAppConfig) ([]adminFeishuAppSummary, error) {
	admin := a.snapshotAdminRuntime()
	runtimeApps := effectiveFeishuApps(loaded.Config, admin.services)
	pendingApply := a.snapshotFeishuRuntimeApplyPending()
	runtimeMap := make(map[string]config.FeishuAppConfig, len(runtimeApps))
	for _, app := range runtimeApps {
		runtimeMap[canonicalGatewayID(app.ID)] = app
	}
	statuses := make(map[string]feishu.GatewayStatus)
	for _, status := range gatewayStatuses(a.gateway) {
		statuses[canonicalGatewayID(status.GatewayID)] = status
	}

	teamBindings := a.feishuTeamRoleBindings()
	summaries := make([]adminFeishuAppSummary, 0, len(loaded.Config.Feishu.Apps)+1)
	seen := map[string]bool{}
	for _, app := range loaded.Config.Feishu.Apps {
		gatewayID := canonicalGatewayID(app.ID)
		runtimeApp, ok := runtimeMap[gatewayID]
		if !ok {
			runtimeApp = app
		}
		readOnly, reason := feishuAppReadOnly(admin, gatewayID)
		summary := buildFeishuAppSummary(gatewayID, app, runtimeApp, statuses[gatewayID], true, false, readOnly, reason)
		summary.Name = xutil.FirstNonEmpty(a.feishuFactAppName(gatewayID), summary.Name)
		if pending, ok := pendingApply[gatewayID]; ok {
			summary = applyFeishuRuntimePending(summary, pending)
		}
		summary.TeamRole = teamBindings[gatewayID]
		if summary.TeamRole == nil {
			scCfg, _ := a.buildBotSingleChatConfigView(gatewayID, loaded.Config)
			summary.SingleChatConfig = &scCfg
		}
		summaries = append(summaries, summary)
		seen[gatewayID] = true
	}

	if admin.envOverrideActive {
		gatewayID := canonicalGatewayID(admin.envOverrideGatewayID)
		if !seen[gatewayID] {
			if runtimeApp, ok := runtimeMap[gatewayID]; ok {
				readOnly, reason := feishuAppReadOnly(admin, gatewayID)
				summary := buildFeishuAppSummary(gatewayID, config.FeishuAppConfig{}, runtimeApp, statuses[gatewayID], false, true, readOnly, reason)
				summary.Name = xutil.FirstNonEmpty(a.feishuFactAppName(gatewayID), summary.Name)
				if pending, ok := pendingApply[gatewayID]; ok {
					summary = applyFeishuRuntimePending(summary, pending)
				}
				summary.TeamRole = teamBindings[gatewayID]
				if summary.TeamRole == nil {
					scCfg, _ := a.buildBotSingleChatConfigView(gatewayID, loaded.Config)
					summary.SingleChatConfig = &scCfg
				}
				summaries = append(summaries, summary)
				seen[gatewayID] = true
			}
		}
	}

	for gatewayID, pending := range pendingApply {
		if seen[gatewayID] {
			continue
		}
		summary := pendingFeishuAppSummary(gatewayID, pending)
		if status, ok := statuses[gatewayID]; ok && status.GatewayID != "" {
			statusCopy := status
			summary.Name = xutil.FirstNonEmpty(strings.TrimSpace(status.Name), summary.Name)
			summary.Name = xutil.FirstNonEmpty(a.feishuFactAppName(gatewayID), summary.Name)
			summary.Enabled = !status.Disabled
			summary.Status = &statusCopy
		}
		summary = applyFeishuRuntimePending(summary, pending)
		summary.TeamRole = teamBindings[canonicalGatewayID(gatewayID)]
		if summary.TeamRole == nil {
			scCfg, _ := a.buildBotSingleChatConfigView(gatewayID, loaded.Config)
			summary.SingleChatConfig = &scCfg
		}
		summaries = append(summaries, summary)
	}
	return summaries, nil
}

func (a *App) feishuTeamRoleBindings() map[string]*adminFeishuTeamRoleBinding {
	tr := a.activeTeamRuntime()
	if tr == nil || tr.Store == nil {
		return nil
	}
	roles, err := tr.Store.ListRoles(context.Background())
	if err != nil || len(roles) == 0 {
		return nil
	}
	bindings := make(map[string]*adminFeishuTeamRoleBinding, len(roles))
	nh := a.activeNodeHub()
	nodeNames := map[string]string{team.LocalNodeID: "本机"}
	if nodes, nodesErr := tr.Store.ListNodes(context.Background()); nodesErr == nil {
		for _, n := range nodes {
			nid := team.NormalizeNodeID(n.ID)
			if nid == "" {
				continue
			}
			nodeNames[nid] = xutil.FirstNonEmpty(strings.TrimSpace(n.DisplayName), nid)
		}
	}
	for _, role := range roles {
		gw := canonicalGatewayID(role.GatewayID)
		if gw == "" {
			continue
		}
		nodeID := team.NormalizeNodeID(role.NodeID)
		online := true
		if nodeID != team.LocalNodeID {
			online = nh != nil && nh.Registry().IsOnline(nodeID)
		}
		nodeOnline := online
		bindings[gw] = &adminFeishuTeamRoleBinding{
			RoleID:            role.ID,
			RoleName:          strings.TrimSpace(role.Name),
			IsLeader:          role.IsLeader,
			DirectChatEnabled: role.DirectChatEnabled,
			NodeID:            nodeID,
			NodeDisplayName:   xutil.FirstNonEmpty(nodeNames[nodeID], nodeID),
			NodeOnline:        &nodeOnline,
		}
	}
	return bindings
}

func (a *App) adminFeishuAppSummary(loaded config.LoadedAppConfig, gatewayID string) (adminFeishuAppSummary, bool, error) {
	apps, err := a.adminFeishuApps(loaded)
	if err != nil {
		return adminFeishuAppSummary{}, false, err
	}
	for _, app := range apps {
		if canonicalGatewayID(app.ID) == canonicalGatewayID(gatewayID) {
			return app, true, nil
		}
	}
	return adminFeishuAppSummary{}, false, nil
}

func buildFeishuAppSummary(gatewayID string, persisted config.FeishuAppConfig, runtime config.FeishuAppConfig, status feishu.GatewayStatus, persistedConfig bool, runtimeOnly bool, readOnly bool, reason string) adminFeishuAppSummary {
	summary := adminFeishuAppSummary{
		ID:              gatewayID,
		Name:            xutil.FirstNonEmpty(strings.TrimSpace(runtime.Name), strings.TrimSpace(persisted.Name), gatewayID),
		AppID:           xutil.FirstNonEmpty(strings.TrimSpace(runtime.AppID), strings.TrimSpace(persisted.AppID)),
		ConsoleLinks:    buildFeishuAppConsoleLinks(xutil.FirstNonEmpty(strings.TrimSpace(runtime.AppID), strings.TrimSpace(persisted.AppID))),
		HasSecret:       strings.TrimSpace(xutil.FirstNonEmpty(strings.TrimSpace(runtime.AppSecret), strings.TrimSpace(persisted.AppSecret))) != "",
		Enabled:         runtime.Enabled == nil || *runtime.Enabled,
		VerifiedAt:      persisted.VerifiedAt,
		Persisted:       persistedConfig,
		RuntimeOnly:     runtimeOnly,
		RuntimeOverride: readOnly,
		ReadOnly:        readOnly,
		ReadOnlyReason:  reason,
	}
	if status.GatewayID != "" {
		statusCopy := status
		summary.Status = &statusCopy
	}
	return summary
}

func feishuAppReadOnly(admin adminRuntimeState, gatewayID string) (bool, string) {
	if !admin.envOverrideActive {
		return false, ""
	}
	if canonicalGatewayID(admin.envOverrideGatewayID) != canonicalGatewayID(gatewayID) {
		return false, ""
	}
	return true, "managed by FEISHU_APP_ID/FEISHU_APP_SECRET runtime override"
}

func isRuntimeOnlyFeishuApp(admin adminRuntimeState, cfg config.AppConfig, gatewayID string) bool {
	if indexOfConfigFeishuApp(cfg.Feishu.Apps, gatewayID) >= 0 {
		return false
	}
	return admin.envOverrideActive && canonicalGatewayID(admin.envOverrideGatewayID) == canonicalGatewayID(gatewayID)
}

func (a *App) snapshotAdminRuntime() adminRuntimeState {
	return a.admin
}

func (a *App) gatewayRuntimeHooks() gatewayRuntimeHooks {
	if a == nil {
		return gatewayRuntimeHooks{}
	}
	return gatewayRuntimeHooks{
		PrimaryGatewayForChat: a.feishuPrimaryGatewayForChat,
		BotOpenIDForGateway:   a.feishuFactBotOpenID,
	}
}

func (a *App) runtimeGatewayApps(cfg config.AppConfig) []feishu.GatewayAppConfig {
	if a == nil {
		return nil
	}
	admin := a.snapshotAdminRuntime()
	return buildRuntimeGatewayApps(cfg, admin.services, a.headlessRuntime.Paths, a.gatewayRuntimeHooks())
}

func (a *App) gatewayController() (feishu.GatewayController, error) {
	controller, ok := a.gateway.(feishu.GatewayController)
	if !ok {
		return nil, errors.New("gateway controller not available")
	}
	return controller, nil
}

func (a *App) runtimeGatewayConfigFor(cfg config.AppConfig, gatewayID string) (feishu.GatewayAppConfig, bool) {
	for _, app := range a.runtimeGatewayApps(cfg) {
		if canonicalGatewayID(app.GatewayID) == canonicalGatewayID(gatewayID) {
			return app, true
		}
	}
	return feishu.GatewayAppConfig{}, false
}

func (a *App) applyRuntimeFeishuConfig(cfg config.AppConfig, gatewayID string) error {
	a.feishuApplyMu.Lock()
	defer a.feishuApplyMu.Unlock()

	controller, err := a.gatewayController()
	if err != nil {
		return err
	}
	if runtimeCfg, ok := a.runtimeGatewayConfigFor(cfg, gatewayID); ok {
		transition, err := a.planFeishuBotIdentityTransition(gatewayID, runtimeCfg.AppID)
		if err != nil {
			return err
		}
		if transition.Kind == feishuBotIdentityReplace {
			if err := controller.RemoveApp(context.Background(), gatewayID); err != nil {
				return err
			}
		}
		if err := a.commitFeishuBotIdentityTransition(transition); err != nil {
			return err
		}
		if err := controller.UpsertApp(context.Background(), runtimeCfg); err != nil {
			return err
		}
		a.clearFeishuRuntimeApplyPending(gatewayID)
		return nil
	}
	transition, err := a.planFeishuBotIdentityTransition(gatewayID, "")
	if err != nil {
		return err
	}
	if err := controller.RemoveApp(context.Background(), gatewayID); err != nil {
		return err
	}
	if err := a.commitFeishuBotIdentityTransition(transition); err != nil {
		return err
	}
	a.clearFeishuPermissionGaps(gatewayID)
	a.clearFeishuRuntimeApplyPending(gatewayID)
	return nil
}

func (a *App) applyRuntimeFeishuConfigs(cfg config.AppConfig) error {
	gatewayIDs := map[string]bool{}
	for _, runtimeCfg := range a.runtimeGatewayApps(cfg) {
		if gatewayID := canonicalGatewayID(runtimeCfg.GatewayID); gatewayID != "" {
			gatewayIDs[gatewayID] = true
		}
	}
	a.mu.Lock()
	if a.feishuBotIdentityState.store != nil {
		for gatewayID := range a.feishuBotIdentityState.store.Entries() {
			gatewayIDs[canonicalGatewayID(gatewayID)] = true
		}
	}
	a.mu.Unlock()
	ordered := make([]string, 0, len(gatewayIDs))
	for gatewayID := range gatewayIDs {
		if gatewayID != "" {
			ordered = append(ordered, gatewayID)
		}
	}
	sort.Strings(ordered)
	for _, gatewayID := range ordered {
		if err := a.applyRuntimeFeishuConfig(cfg, gatewayID); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) markFeishuAppVerified(path, gatewayID string, verifiedAt time.Time) error {
	a.adminConfigMu.Lock()
	defer a.adminConfigMu.Unlock()
	loaded, err := a.loadAdminConfig()
	if err != nil {
		return err
	}
	index := indexOfConfigFeishuApp(loaded.Config.Feishu.Apps, gatewayID)
	if index < 0 {
		return nil
	}
	updated := loaded.Config
	value := verifiedAt.UTC()
	updated.Feishu.Apps[index].VerifiedAt = &value
	return config.WriteAppConfig(path, updated)
}

func (a *App) setFeishuAppEnabled(gatewayID string, enabled *bool) (config.LoadedAppConfig, config.LoadedAppConfig, error) {
	a.adminConfigMu.Lock()
	defer a.adminConfigMu.Unlock()

	loaded, err := a.loadAdminConfig()
	if err != nil {
		return config.LoadedAppConfig{}, config.LoadedAppConfig{}, err
	}
	admin := a.snapshotAdminRuntime()
	if readOnly, reason := feishuAppReadOnly(admin, gatewayID); readOnly {
		return config.LoadedAppConfig{}, config.LoadedAppConfig{}, fmt.Errorf("runtime_override_read_only:%s", reason)
	}

	updated := loaded.Config
	index := indexOfConfigFeishuApp(updated.Feishu.Apps, gatewayID)
	if index < 0 {
		return config.LoadedAppConfig{}, config.LoadedAppConfig{}, fmt.Errorf("feishu_app_not_found:%s", gatewayID)
	}
	if enabled != nil {
		updated.Feishu.Apps[index].Enabled = daemonBoolPtr(*enabled)
	}
	if err := config.WriteAppConfig(loaded.Path, updated); err != nil {
		return config.LoadedAppConfig{}, config.LoadedAppConfig{}, err
	}
	return loaded, config.LoadedAppConfig{Path: loaded.Path, Config: updated}, nil
}

func (a *App) writeFeishuMutationError(w http.ResponseWriter, gatewayID string, err error) {
	switch {
	case strings.HasPrefix(err.Error(), "runtime_override_read_only:"):
		writeAPIError(w, http.StatusConflict, apiError{
			Code:    "runtime_override_read_only",
			Message: "the runtime override app cannot be edited from web config",
			Details: strings.TrimPrefix(err.Error(), "runtime_override_read_only:"),
		})
	case strings.HasPrefix(err.Error(), "feishu_app_not_found:"):
		writeAPIError(w, http.StatusNotFound, apiError{
			Code:    "feishu_app_not_found",
			Message: "feishu app not found",
			Details: gatewayID,
		})
	default:
		writeAPIError(w, http.StatusInternalServerError, apiError{
			Code:    "config_write_failed",
			Message: "failed to update feishu app config",
			Details: err.Error(),
		})
	}
}
