package orchestrator

import (
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func clearAutoWhipRuntime(surface *state.SurfaceConsoleRecord) {
	if surface == nil {
		return
	}
	surface.AutoWhip = state.AutoWhipRuntimeRecord{}
}

func clearAutoContinueRuntime(surface *state.SurfaceConsoleRecord) {
	if surface == nil {
		return
	}
	enabled := surface.AutoContinue.Enabled
	surface.AutoContinue = state.AutoContinueRuntimeRecord{Enabled: enabled}
}

type surfaceModeSelection struct {
	ProductMode state.ProductMode
	Backend     agentproto.Backend
}

func parseSurfaceModeSelection(value string) (surfaceModeSelection, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "normal", string(agentproto.BackendCodex):
		return surfaceModeSelection{
			ProductMode: state.ProductModeNormal,
			Backend:     agentproto.BackendCodex,
		}, true
	case string(agentproto.BackendClaude):
		return surfaceModeSelection{
			ProductMode: state.ProductModeNormal,
			Backend:     agentproto.BackendClaude,
		}, true
	case string(agentproto.BackendOpenCode):
		return surfaceModeSelection{
			ProductMode: state.ProductModeNormal,
			Backend:     agentproto.BackendOpenCode,
		}, true
	case string(agentproto.BackendAntigravity), "agy":
		return surfaceModeSelection{
			ProductMode: state.ProductModeNormal,
			Backend:     agentproto.BackendAntigravity,
		}, true
	default:
		if state.IsVSCodeProductModeToken(value) {
			return surfaceModeSelection{
				ProductMode: state.ProductModeVSCode,
				Backend:     agentproto.BackendCodex,
			}, true
		}
		return surfaceModeSelection{}, false
	}
}

func parseSurfaceVerbosity(value string) (state.SurfaceVerbosity, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "quiet":
		return state.SurfaceVerbosityQuiet, true
	case "normal":
		return state.SurfaceVerbosityNormal, true
	case "verbose":
		return state.SurfaceVerbosityVerbose, true
	case "chatty":
		return state.SurfaceVerbosityChatty, true
	default:
		return "", false
	}
}

func parsePlanMode(value string) (state.PlanModeSetting, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "on":
		return state.PlanModeSettingOn, true
	case "off":
		return state.PlanModeSettingOff, true
	default:
		return "", false
	}
}

func setSurfacePlanModeOverride(surface *state.SurfaceConsoleRecord, value state.PlanModeSetting) {
	if surface == nil {
		return
	}
	surface.PlanMode = state.NormalizePlanModeSetting(value)
	surface.PlanModeOverrideSet = true
}

func clearSurfacePlanModeOverride(surface *state.SurfaceConsoleRecord) {
	if surface == nil {
		return
	}
	surface.PlanMode = state.PlanModeSettingOff
	surface.PlanModeOverrideSet = false
}

func (s *Service) setLifecyclePlanModeOverride(surface *state.SurfaceConsoleRecord, value state.PlanModeSetting) bool {
	if surface == nil {
		return false
	}
	setSurfacePlanModeOverride(surface, value)
	return true
}

func (s *Service) clearLifecyclePlanModeOverride(surface *state.SurfaceConsoleRecord) bool {
	if surface == nil {
		return false
	}
	clearSurfacePlanModeOverride(surface)
	return true
}

func (s *Service) resolveClaudeProfileSelection(value string) (state.ClaudeProfileRecord, bool) {
	targetID := state.NormalizeClaudeProfileID(value)
	for _, profile := range s.ClaudeProfiles() {
		if strings.EqualFold(strings.TrimSpace(profile.ID), targetID) {
			return profile, true
		}
	}
	return state.ClaudeProfileRecord{}, false
}

func commandCardOwnsInlineResult(action control.Action) bool {
	return action.Inbound != nil && strings.TrimSpace(action.Inbound.CardDaemonLifecycleID) != ""
}

func actionCommandArgumentText(action control.Action) string {
	text := strings.TrimSpace(action.Text)
	if text == "" {
		return ""
	}
	idx := strings.IndexAny(text, " \t")
	if idx < 0 || idx+1 >= len(text) {
		return ""
	}
	return strings.TrimSpace(text[idx+1:])
}

func (s *Service) buildCommandConfigViewForAction(surface *state.SurfaceConsoleRecord, action control.Action, cardState control.FeishuCatalogConfigView) control.FeishuCatalogView {
	flow, ok := control.ResolveFeishuConfigFlowDefinitionFromAction(action)
	if !ok {
		return control.FeishuCatalogView{}
	}
	return s.buildConfigCommandViewState(surface, flow, mergeConfigCardStateFromAction(flow, action, cardState))
}

func (s *Service) openConfigCommandPageForAction(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	view := s.buildCommandConfigViewForAction(surface, action, control.FeishuCatalogConfigView{
		FormCursor:       action.Cursor,
		FormDefaultValue: actionCommandArgumentText(action),
	})
	if view.Config == nil {
		return nil
	}
	events := []eventcontract.Event{s.configPageEventFromCatalogView(surface, view)}
	if strings.TrimSpace(view.Config.CommandID) == control.FeishuCommandModel {
		events = append(events, s.modelCatalogRefreshEvents(surface)...)
	}
	return events
}

func (s *Service) inlineCommandCardEvents(surface *state.SurfaceConsoleRecord, action control.Action, cardState control.FeishuCatalogConfigView, extra ...eventcontract.Event) []eventcontract.Event {
	view := s.buildCommandConfigViewForAction(surface, action, cardState)
	events := []eventcontract.Event{s.configPageEventFromCatalogView(surface, view)}
	return append(events, extra...)
}

func (s *Service) handleModeCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	currentMode := s.normalizeSurfaceProductMode(surface)
	currentBackend := s.surfaceBackend(surface)
	currentAlias := state.SurfaceModeAlias(currentMode, currentBackend)
	currentWorkspaceKey := normalizeWorkspaceClaimKey(s.surfaceCurrentWorkspaceKey(surface))
	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	if len(parts) != 2 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：/mode 查看当前状态；/mode codex|claude|opencode|antigravity|vscode（`agy`/`normal` 仍兼容）。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	target, ok := parseSurfaceModeSelection(parts[1])
	if !ok {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：/mode 查看当前状态；/mode codex|claude|opencode|antigravity|vscode（`agy`/`normal` 仍兼容）。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	targetAlias := state.SurfaceModeAlias(target.ProductMode, target.Backend)
	if target.ProductMode == currentMode && target.Backend == currentBackend {
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "info",
				StatusText: fmt.Sprintf("当前已处于 %s 模式。", currentAlias),
			})
		}
		return notice(surface, "surface_mode_current", fmt.Sprintf("当前已处于 %s 模式。", currentAlias))
	}
	inst := s.root.Instances[surface.AttachedInstanceID]
	if s.surfaceHasLiveRemoteWork(surface) || s.surfaceNeedsDelayedDetach(surface, inst) {
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind: "error",
				StatusText: "当前仍有执行中的 turn、派发中的请求或排队消息，暂时不能切换模式。请等待完成、/stop，或先 /detach。",
			})
		}
		return notice(surface, "surface_mode_busy", "当前仍有执行中的 turn、派发中的请求或排队消息，暂时不能切换模式。请等待完成、/stop，或先 /detach。")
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
	switch {
	case state.IsVSCodeProductMode(target.ProductMode):
		s.applySurfaceCapabilitySettingsMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
			record.ProductMode = state.ProductModeVSCode
			record.Backend = agentproto.BackendCodex
		}, func(local *state.SurfaceConsoleRecord) {
			s.setSurfaceDesiredContract(local, state.VSCodeSurfaceBackendContract())
		})
	case target.Backend == agentproto.BackendClaude:
		s.applySurfaceCapabilitySettingsMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
			record.ProductMode = state.ProductModeNormal
			record.Backend = agentproto.BackendClaude
		}, func(local *state.SurfaceConsoleRecord) {
			s.setSurfaceDesiredContract(local, state.HeadlessClaudeSurfaceBackendContract(local.ClaudeProfileID))
		})
	case target.Backend == agentproto.BackendOpenCode:
		s.applySurfaceCapabilitySettingsMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
			record.ProductMode = state.ProductModeNormal
			record.Backend = agentproto.BackendOpenCode
			if candidate := xutil.FirstNonEmpty(strings.TrimSpace(record.OpenCodeProfileID), strings.TrimSpace(surface.OpenCodeProfileID)); candidate != "" {
				record.OpenCodeProfileID = state.NormalizeDesiredOpenCodeProfileID(candidate)
			}
		}, func(local *state.SurfaceConsoleRecord) {
			s.setSurfaceDesiredContract(local, state.HeadlessOpenCodeSurfaceBackendContract(local.OpenCodeProfileID))
		})
	case target.Backend == agentproto.BackendAntigravity:
		s.applySurfaceCapabilitySettingsMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
			record.ProductMode = state.ProductModeNormal
			record.Backend = agentproto.BackendAntigravity
		}, func(local *state.SurfaceConsoleRecord) {
			s.setSurfaceDesiredContract(local, state.HeadlessAntigravitySurfaceBackendContract())
		})
	default:
		s.applySurfaceCapabilitySettingsMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
			record.ProductMode = state.ProductModeNormal
			record.Backend = agentproto.BackendCodex
		}, func(local *state.SurfaceConsoleRecord) {
			s.setSurfaceDesiredContract(local, state.HeadlessCodexSurfaceBackendContract(local.CodexProfileID))
		})
	}
	if currentWorkspaceKey != "" && state.IsHeadlessProductMode(target.ProductMode) {
		s.transitionSurfaceRouteCore(surface, nil, surfaceRouteCoreState{WorkspaceKey: currentWorkspaceKey})
	}
	if state.IsHeadlessProductMode(target.ProductMode) {
		if issue, valid := s.validateSurfaceProfileForBackend(surface, target.Backend); !valid {
			repairEvents := s.profileRepairEvents(
				surface,
				issue,
				fmt.Sprintf("已切换到 %s 模式，但", targetAlias),
				"surface_mode_switched",
				fmt.Sprintf("已切换到 %s 模式", targetAlias),
			)
			if commandCardOwnsInlineResult(action) {
				return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
					Sealed:     true,
					StatusKind: "warning",
					StatusText: fmt.Sprintf("已切换到 %s 模式，但当前配置不可用，请按下方卡片或提示完成调整后再启动工作区。", targetAlias),
				}, append(events, repairEvents...)...)
			}
			return append(events, repairEvents...)
		}
	}
	if shouldContinueWorkspaceAfterNormalBackendSwitch(currentMode, currentBackend, target, currentWorkspaceKey) {
		resumeEvents := s.continueWorkspaceAfterNormalBackendSwitch(surface, currentWorkspaceKey)
		statusText := fmt.Sprintf("已切换到 %s 模式。正在按当前工作区准备新会话待命。", targetAlias)
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "success",
				StatusText: statusText,
			}, append([]eventcontract.Event{}, resumeEvents...)...)
		}
		events = append(events, notice(surface, "surface_mode_switched", statusText)...)
		return append(events, resumeEvents...)
	}
	statusText := fmt.Sprintf("已切换到 %s 模式。当前没有接管中的目标。", targetAlias)
	if commandCardOwnsInlineResult(action) {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			Sealed:     true,
			StatusKind: "success",
			StatusText: statusText,
		}, events...)
	}
	return append(events, notice(surface, "surface_mode_switched", statusText)...)
}

func shouldContinueWorkspaceAfterNormalBackendSwitch(currentMode state.ProductMode, currentBackend agentproto.Backend, target surfaceModeSelection, workspaceKey string) bool {
	if normalizeWorkspaceClaimKey(workspaceKey) == "" {
		return false
	}
	return state.NormalizeProductMode(currentMode) == state.ProductModeNormal &&
		state.IsHeadlessProductMode(target.ProductMode) &&
		agentproto.NormalizeBackend(currentBackend) != agentproto.NormalizeBackend(target.Backend)
}

func (s *Service) continueWorkspaceAfterNormalBackendSwitch(surface *state.SurfaceConsoleRecord, workspaceKey string) []eventcontract.Event {
	workspaceKey = normalizeWorkspaceClaimKey(workspaceKey)
	if surface == nil || workspaceKey == "" {
		return nil
	}
	targetBackend := state.SurfaceDesiredBackendContract(surface).Backend
	continuation := s.buildHeadlessWorkspaceRouteRestartContinuation(surface, workspaceKey, targetBackend, true)
	resolution := s.resolveWorkspaceContract(surface, workspaceKey, targetBackend)
	return s.executeResolvedWorkspaceContinuation(surface, continuation, resolution, attachWorkspaceOptions{PrepareNewThread: true})
}

func (s *Service) handleClaudeProfileCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	if !s.surfaceIsHeadless(surface) || s.surfaceBackend(surface) != agentproto.BackendClaude {
		text := "当前不在 Claude 模式，暂时不能切换 Claude 配置。请先 `/mode claude`。"
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind: "error",
				StatusText: text,
			})
		}
		return notice(surface, "claude_profile_mode_required", text)
	}

	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	if len(parts) != 2 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/claudeprofile` 查看当前状态；`/claudeprofile <profile-id>`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}

	target, ok := s.resolveClaudeProfileSelection(parts[1])
	if !ok {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "找不到这个 Claude 配置。请从下拉里选择已有配置，或到管理页先创建。",
			FormDefaultValue: state.NormalizeClaudeProfileID(parts[1]),
		})
	}
	if !target.Available {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       fmt.Sprintf("Claude 配置 %s 当前不可用：%s", s.claudeProfileDisplayName(target.ID), claudeProfileUnavailableReasonText(target)),
			FormDefaultValue: strings.TrimSpace(target.ID),
		})
	}

	currentProfileID := s.surfaceClaudeProfileID(surface)
	currentWorkspaceKey := normalizeWorkspaceClaimKey(s.surfaceCurrentWorkspaceKey(surface))
	hasDetachedWorkspaceToLaunch := currentWorkspaceKey != "" && surface.AttachedInstanceID == "" && surface.PendingHeadless == nil
	targetLabel := s.claudeProfileDisplayName(target.ID)
	if target.ID == currentProfileID && !hasDetachedWorkspaceToLaunch {
		text := fmt.Sprintf("当前已在使用 Claude 配置：%s。", targetLabel)
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "info",
				StatusText: text,
			})
		}
		return notice(surface, "claude_profile_current", text)
	}

	if blocked := s.blockRouteMutation(surface); blocked != nil {
		if commandCardOwnsInlineResult(action) {
			text := ""
			if len(blocked) > 0 && blocked[0].Notice != nil {
				text = blocked[0].Notice.Text
			}
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind: "error",
				StatusText: text,
			})
		}
		return blocked
	}

	inst := s.root.Instances[surface.AttachedInstanceID]
	if surface.PendingHeadless != nil || s.surfaceHasLiveRemoteWork(surface) || s.surfaceNeedsDelayedDetach(surface, inst) {
		text := "当前仍有执行中的 turn、派发中的请求、排队消息或工作区准备流程，暂时不能切换 Claude 配置。请等待完成、/stop，或先 /detach。"
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind: "error",
				StatusText: text,
			})
		}
		return notice(surface, "claude_profile_busy", text)
	}

	continuation := s.buildHeadlessContractSwitchContinuation(surface, currentWorkspaceKey, agentproto.BackendClaude)
	events := s.discardDrafts(surface)
	events = s.queueHeadlessContractRestart(events, surface, continuation)
	events = append(events, s.finalizeDetachedSurface(surface)...)
	s.applySurfaceCapabilitySettingsMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
		record.ClaudeProfileID = target.ID
	}, func(local *state.SurfaceConsoleRecord) {
		s.setSurfaceClaudeProfileID(local, target.ID)
		if currentWorkspaceKey == "" {
			// access/plan 为会话级设置，切换 profile 不重置。
			clearSurfacePromptRuntimeOverride(local)
		}
	})
	reconcileEvents := s.reconcileGatewayHeadlessSurfacesAfterContractChange(surface)
	if currentWorkspaceKey == "" {
		text := fmt.Sprintf("已切换到 Claude 配置：%s。当前没有接管中的工作区。", targetLabel)
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "success",
				StatusText: text,
			}, append(events, reconcileEvents...)...)
		}
		return append(append(events, reconcileEvents...), notice(surface, "claude_profile_switched", text)...)
	}

	s.transitionSurfaceRouteCore(surface, nil, surfaceRouteCoreState{WorkspaceKey: currentWorkspaceKey})
	if blocked := s.restoreCurrentClaudeWorkspaceProfileSnapshot(surface); len(blocked) != 0 {
		return append(events, blocked...)
	}
	resumeEvents := s.restartHeadlessContractContinuation(surface, continuation)
	statusText := fmt.Sprintf("已切换到 Claude 配置：%s。正在重新准备当前工作区。", targetLabel)
	if commandCardOwnsInlineResult(action) {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			Sealed:     true,
			StatusKind: "success",
			StatusText: statusText,
		}, append(append(events, reconcileEvents...), resumeEvents...)...)
	}
	events = append(append(events, reconcileEvents...), notice(surface, "claude_profile_switched", statusText)...)
	return append(events, resumeEvents...)
}

func (s *Service) handleAutoWhipCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	if len(parts) != 2 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/autowhip` 查看当前状态；`/autowhip on`；`/autowhip off`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}

	switch strings.ToLower(parts[1]) {
	case "on", "enable", "enabled", "true":
		if surface.AutoWhip.Enabled {
			if commandCardOwnsInlineResult(action) {
				return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
					Sealed:     true,
					StatusKind: "info",
					StatusText: "当前飞书会话的 autowhip 已开启。",
				})
			}
			return notice(surface, "autowhip_enabled", "当前飞书会话的 AutoWhip 已开启。")
		}
		clearAutoWhipRuntime(surface)
		surface.AutoWhip.Enabled = true
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "success",
				StatusText: "已开启当前飞书会话的 AutoWhip。服务重启后不会恢复之前的 AutoWhip 状态。",
			})
		}
		return notice(surface, "autowhip_enabled", "已开启当前飞书会话的 AutoWhip。服务重启后不会恢复之前的 AutoWhip 状态。")
	case "off", "disable", "disabled", "false":
		clearAutoWhipRuntime(surface)
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "success",
				StatusText: "已关闭当前飞书会话的 autowhip。",
			})
		}
		return notice(surface, "autowhip_disabled", "已关闭当前飞书会话的 AutoWhip。")
	default:
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/autowhip` 查看当前状态；`/autowhip on`；`/autowhip off`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
}

func (s *Service) handleAutoContinueCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	if len(parts) != 2 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/autocontinue` 查看当前状态；`/autocontinue on`；`/autocontinue off`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}

	switch strings.ToLower(parts[1]) {
	case "on", "enable", "enabled", "true":
		if surface.AutoContinue.Enabled {
			if commandCardOwnsInlineResult(action) {
				return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
					Sealed:     true,
					StatusKind: "info",
					StatusText: "当前飞书会话的自动继续已开启。",
				})
			}
			return notice(surface, "autocontinue_enabled", "当前飞书会话的自动继续已开启。")
		}
		clearAutoContinueRuntime(surface)
		surface.AutoContinue.Enabled = true
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "success",
				StatusText: "已开启当前飞书会话的自动继续。服务重启后不会恢复之前的自动继续状态。",
			})
		}
		return notice(surface, "autocontinue_enabled", "已开启当前飞书会话的自动继续。服务重启后不会恢复之前的自动继续状态。")
	case "off", "disable", "disabled", "false":
		surface.AutoContinue = state.AutoContinueRuntimeRecord{}
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "success",
				StatusText: "已关闭当前飞书会话的自动继续。",
			})
		}
		return notice(surface, "autocontinue_disabled", "已关闭当前飞书会话的自动继续。")
	default:
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/autocontinue` 查看当前状态；`/autocontinue on`；`/autocontinue off`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
}

func (s *Service) handleVerboseCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	if len(parts) != 2 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/verbose` 查看当前设置；`/verbose quiet`；`/verbose normal`；`/verbose verbose`；`/verbose chatty`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	target, ok := parseSurfaceVerbosity(parts[1])
	if !ok {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/verbose` 查看当前设置；`/verbose quiet`；`/verbose normal`；`/verbose verbose`；`/verbose chatty`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	current := state.NormalizeSurfaceVerbosity(surface.Verbosity)
	if target == current {
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "info",
				StatusText: fmt.Sprintf("当前飞书前端详细程度已经是 %s。", target),
			})
		}
		return notice(surface, "surface_verbose_current", fmt.Sprintf("当前飞书前端详细程度已经是 %s。", target))
	}
	surface.Verbosity = target
	if commandCardOwnsInlineResult(action) {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			Sealed:     true,
			StatusKind: "success",
			StatusText: fmt.Sprintf("已将当前飞书会话的前端详细程度切换为 %s。", target),
		})
	}
	return notice(surface, "surface_verbose_updated", fmt.Sprintf("已将当前飞书会话的前端详细程度切换为 %s。", target))
}

func (s *Service) handlePlanCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	if len(parts) == 2 && isClearCommand(parts[1]) {
		text := "已清除飞书临时 Plan mode 覆盖。之后从飞书发送的消息将跟随底层当前状态。"
		clearSurfacePlanModeOverride(surface)
		return s.surfaceSettingFeedbackEvents(surface, action, surfaceSettingFeedback{
			NoticeCode:     "surface_plan_mode_cleared",
			NoticeText:     text,
			CardStatusText: text,
		})
	}
	if len(parts) != 2 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/plan` 查看当前设置；`/plan on`；`/plan off`；`/plan clear`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	target, ok := parsePlanMode(parts[1])
	if !ok {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/plan` 查看当前设置；`/plan on`；`/plan off`；`/plan clear`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	current := state.NormalizePlanModeSetting(surface.PlanMode)
	if target == current && (!s.surfaceUsesLocalRequestedPromptOverrides(surface) || surface.PlanModeOverrideSet) {
		text := fmt.Sprintf("当前 Plan mode 已经是 %s。", target)
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "info",
				StatusText: text,
			})
		}
		return notice(surface, "surface_plan_mode_current", text)
	}
	text := fmt.Sprintf("已将当前飞书会话的 Plan mode 切换为 %s。", target)
	if surface.ActiveQueueItemID != "" || len(surface.QueuedQueueItemIDs) != 0 {
		text += " 当前已在执行或排队的消息不受影响。"
	}
	setSurfacePlanModeOverride(surface, target)
	return s.surfaceSettingFeedbackEvents(surface, action, surfaceSettingFeedback{
		NoticeCode:     "surface_plan_mode_updated",
		NoticeText:     text,
		CardStatusText: text,
	})
}

func (s *Service) handleModelCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	inst, blocked := s.instanceForPromptSettingCommand(surface, action)
	if blocked != nil {
		return blocked
	}
	if len(parts) == 2 && isClearCommand(parts[1]) {
		return s.applyPromptOverrideChange(surface, action, inst, func(override *state.ModelConfigRecord) {
			override.Model = ""
			override.ReasoningEffort = ""
		}, func(control.PromptRouteSummary) surfaceSettingFeedback {
			return surfaceSettingFeedback{
				NoticeCode:     "surface_override_cleared",
				NoticeText:     "已清除飞书临时模型覆盖。之后从飞书发送的消息将恢复使用底层真实配置。",
				CardStatusText: "已清除飞书临时模型覆盖。之后从飞书发送的消息将恢复使用底层真实配置。",
			}
		})
	}
	if len(parts) > 3 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/model` 查看当前配置；`/model <模型>`；`/model <模型> <推理强度>`；`/model clear`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	fixedProfileModel := ""
	fixedProfileReasoning := ""
	if profile, ok := s.surfaceCodexProfileSummary(surface); ok {
		if model, fixed := fixedCodexAPIProfileModel(profile); fixed {
			fixedProfileModel = model
			fixedProfileReasoning = fixedCodexAPIProfileReasoning(profile)
		}
	}
	if fixedProfileModel != "" && !strings.EqualFold(strings.TrimSpace(parts[1]), fixedProfileModel) {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "当前 Codex Profile 使用固定模型 " + fixedProfileModel + "，不能切换到其它模型。如需使用其它模型，请切换 Codex Profile。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	if fixedProfileModel != "" && len(parts) == 3 && fixedProfileReasoning != "" &&
		!strings.EqualFold(normalizeModelReasoningEffort(parts[2]), fixedProfileReasoning) {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "当前 Codex Profile 使用固定推理强度 " + fixedProfileReasoning + "，不能切换到其它推理强度。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	if fixedProfileModel != "" && len(parts) == 3 && fixedProfileReasoning == "" {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "当前 Codex Profile 使用固定模型 " + fixedProfileModel + "；未配置固定推理强度时请保持自动。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	if fixedProfileModel != "" {
		return s.applyPromptOverrideChange(surface, action, inst, func(override *state.ModelConfigRecord) {
			override.Model = ""
			override.ReasoningEffort = ""
		}, func(control.PromptRouteSummary) surfaceSettingFeedback {
			text := "已恢复使用当前 Codex Profile 的固定模型：" + fixedProfileModel + "。"
			return surfaceSettingFeedback{
				NoticeCode:     "surface_fixed_profile_model_restored",
				NoticeText:     text,
				CardStatusText: text,
			}
		})
	}
	backend := s.surfaceBackend(surface)
	effort := ""
	modelReasoningWarning := ""
	if len(parts) == 3 {
		validation := s.validateReasoningEffortForPromptModel(inst, backend, parts[1], parts[2])
		if validation.Support == modelReasoningUnsupported {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind:       "error",
				StatusText:       modelReasoningValidationErrorText(validation),
				FormDefaultValue: actionCommandArgumentText(action),
			})
		}
		effort = validation.Effort
		if validation.Support == modelReasoningUnknown && strings.TrimSpace(validation.Detail) != "" {
			modelReasoningWarning = validation.Detail
		}
	}
	modelReasoningCleanup := ""
	return s.applyPromptOverrideChange(surface, action, inst, func(override *state.ModelConfigRecord) {
		override.Model = parts[1]
		if len(parts) == 3 {
			override.ReasoningEffort = effort
			return
		}
		if _, found := modelCatalogEntryForModel(inst, parts[1]); !found {
			modelReasoningWarning = modelReasoningLookupStatusText(inst, backend, parts[1])
		}
		currentEffort := strings.TrimSpace(override.ReasoningEffort)
		if currentEffort == "" {
			return
		}
		validation := s.checkModelReasoningSupport(inst, backend, parts[1], currentEffort)
		switch validation.Support {
		case modelReasoningUnsupported:
			override.ReasoningEffort = ""
			modelReasoningCleanup = "当前模型不支持原来的推理强度 " + currentEffort + "，已回到模型默认思考强度。"
		case modelReasoningUnknown:
			modelReasoningCleanup = "当前模型无法本地校验原来的推理强度 " + currentEffort + "；已保留该覆盖。"
		}
	}, func(summary control.PromptRouteSummary) surfaceSettingFeedback {
		cardText := "已更新飞书临时模型覆盖。"
		noticeText := formatOverrideNotice(summary, cardText)
		if modelReasoningCleanup != "" {
			cardText += " " + modelReasoningCleanup
			noticeText += "\n" + modelReasoningCleanup
		}
		if modelReasoningWarning != "" {
			cardText += " " + modelReasoningWarning
			noticeText += "\n" + modelReasoningWarning
		}
		return surfaceSettingFeedback{
			NoticeCode:     "surface_override_updated",
			NoticeText:     noticeText,
			CardStatusText: cardText,
		}
	})
}

func (s *Service) handleReasoningCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	inst, blocked := s.instanceForPromptSettingCommand(surface, action)
	if blocked != nil {
		return blocked
	}
	if len(parts) == 2 && isClearCommand(parts[1]) {
		return s.applyPromptOverrideChange(surface, action, inst, func(override *state.ModelConfigRecord) {
			override.ReasoningEffort = ""
		}, func(control.PromptRouteSummary) surfaceSettingFeedback {
			return surfaceSettingFeedback{
				NoticeCode:     "surface_override_reasoning_cleared",
				NoticeText:     "已清除飞书临时推理强度覆盖。",
				CardStatusText: "已清除飞书临时推理强度覆盖。",
			}
		})
	}
	backend := s.surfaceBackend(surface)
	if profile, ok := s.surfaceCodexProfileSummary(surface); ok {
		if fixedModel, fixed := fixedCodexAPIProfileModel(profile); fixed {
			fixedReasoning := fixedCodexAPIProfileReasoning(profile)
			if fixedReasoning == "" {
				return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
					StatusKind:       "error",
					StatusText:       "当前 Codex Profile 使用固定模型 " + fixedModel + "；未配置固定推理强度时请保持自动。",
					FormDefaultValue: actionCommandArgumentText(action),
				})
			}
			if normalizeModelReasoningEffort(parts[1]) != fixedReasoning {
				return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
					StatusKind:       "error",
					StatusText:       "当前 Codex Profile 使用固定推理强度 " + fixedReasoning + "，不能切换到其它推理强度。",
					FormDefaultValue: actionCommandArgumentText(action),
				})
			}
			return s.applyPromptOverrideChange(surface, action, inst, func(override *state.ModelConfigRecord) {
				override.ReasoningEffort = ""
			}, func(control.PromptRouteSummary) surfaceSettingFeedback {
				text := "已恢复使用当前 Codex Profile 的固定推理强度：" + fixedReasoning + "。"
				return surfaceSettingFeedback{
					NoticeCode:     "surface_fixed_profile_reasoning_restored",
					NoticeText:     text,
					CardStatusText: text,
				}
			})
		}
	}
	effort := ""
	reasoningWarning := ""
	if len(parts) == 2 {
		currentModel := s.resolveNextPromptSummary(inst, surface, "", "", state.ModelConfigRecord{}).EffectiveModel
		validation := s.validateReasoningEffortForPromptModel(inst, backend, currentModel, parts[1])
		if validation.Support == modelReasoningUnsupported {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind:       "error",
				StatusText:       "用法：`/reasoning` 查看当前配置；`/reasoning <推理强度>`；`/reasoning clear`。" + modelReasoningValidationErrorText(validation),
				FormDefaultValue: actionCommandArgumentText(action),
			})
		}
		effort = validation.Effort
		if validation.Support == modelReasoningUnknown && strings.TrimSpace(validation.Detail) != "" {
			reasoningWarning = validation.Detail
		}
	}
	if len(parts) != 2 || effort == "" {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/reasoning` 查看当前配置；`/reasoning <推理强度>`；`/reasoning clear`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	return s.applyPromptOverrideChange(surface, action, inst, func(override *state.ModelConfigRecord) {
		override.ReasoningEffort = effort
	}, func(summary control.PromptRouteSummary) surfaceSettingFeedback {
		cardText := "已更新飞书临时推理强度覆盖。"
		noticeText := formatOverrideNotice(summary, cardText)
		if reasoningWarning != "" {
			cardText += " " + reasoningWarning
			noticeText += "\n" + reasoningWarning
		}
		return surfaceSettingFeedback{
			NoticeCode:     "surface_override_updated",
			NoticeText:     noticeText,
			CardStatusText: cardText,
		}
	})
}

func modelReasoningValidationErrorText(validation modelReasoningValidation) string {
	if validation.Support != modelReasoningUnsupported {
		return ""
	}
	detail := strings.TrimSpace(validation.Detail)
	if detail == "" {
		detail = "当前模型不支持这个推理强度。"
	}
	if len(validation.SupportedEfforts) != 0 {
		detail += " 当前模型支持：" + strings.Join(validation.SupportedEfforts, "、") + "。"
	}
	if strings.TrimSpace(validation.Model) != "" {
		detail += " 模型：" + strings.TrimSpace(validation.Model) + "。"
	}
	return detail
}

func (s *Service) handleAccessCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	if s.surfaceBackend(surface) == agentproto.BackendOpenCode {
		return s.handleOpenCodeAccessCommand(surface, action, parts)
	}
	if s.surfaceBackend(surface) == agentproto.BackendAntigravity {
		return s.handleAntigravityAccessCommand(surface, action, parts)
	}
	if len(parts) != 2 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/access` 查看当前配置；`/access full`；`/access confirm`；`/access clear`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	if isClearCommand(parts[1]) {
		s.applySurfaceAccessModeChange(surface, func(override *state.ModelConfigRecord) {
			override.AccessMode = ""
		})
		s.persistCurrentClaudeWorkspaceProfileSnapshot(surface)
		return s.surfaceSettingFeedbackEvents(surface, action, surfaceSettingFeedback{
			NoticeCode:     "surface_access_reset",
			NoticeText:     "已恢复当前会话的默认执行权限。",
			CardStatusText: "已恢复当前会话的默认执行权限。",
		})
	}
	mode := agentproto.NormalizeAccessMode(parts[1])
	if mode == "" || mode == agentproto.AccessModeAuto {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "执行权限建议使用 `full` 或 `confirm`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}
	s.applySurfaceAccessModeChange(surface, func(override *state.ModelConfigRecord) {
		override.AccessMode = mode
	})
	s.persistCurrentClaudeWorkspaceProfileSnapshot(surface)
	return s.surfaceSettingFeedbackEvents(surface, action, surfaceSettingFeedback{
		NoticeCode:     "surface_access_updated",
		NoticeText:     "已更新当前会话的执行权限模式。",
		CardStatusText: "已更新当前会话的执行权限模式。",
	})
}

func (s *Service) applySurfaceAccessModeChange(surface *state.SurfaceConsoleRecord, mutate func(*state.ModelConfigRecord)) {
	if surface == nil || mutate == nil {
		return
	}
	override := surface.PromptOverride
	mutate(&override)
	backend := agentproto.NormalizeBackend(state.SurfaceDesiredBackendContract(surface).Backend)
	surface.PromptOverride = state.NormalizePromptOverrideForBackend(backend, override)
}
