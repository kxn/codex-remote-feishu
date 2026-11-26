package orchestrator

import (
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func (s *Service) handleAntigravityAccessCommand(surface *state.SurfaceConsoleRecord, action control.Action, parts []string) []eventcontract.Event {
	if len(parts) != 2 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       "用法：`/access` 查看当前配置；`/access full`；`/access auto`；`/access accept-edits`；`/access confirm`；`/access clear`。",
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}

	target := ""
	clearing := isClearCommand(parts[1])
	if !clearing {
		target = state.NormalizeAntigravityRuntimeAccessMode(parts[1])
		if target == "" || target == "plan" {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind:       "error",
				StatusText:       "Antigravity 执行权限建议使用 `full`、`auto`、`accept-edits` 或 `confirm`；计划模式请使用 `/plan on`。",
				FormDefaultValue: actionCommandArgumentText(action),
			})
		}
	}

	inst := s.root.Instances[surface.AttachedInstanceID]
	currentWorkspaceKey := normalizeWorkspaceClaimKey(s.surfaceCurrentWorkspaceKey(surface))
	continuation := s.buildHeadlessContractSwitchContinuation(surface, currentWorkspaceKey, agentproto.BackendAntigravity)
	desired := s.headlessLaunchContractWithOverride(surface, state.ModelConfigRecord{AccessMode: target})
	restartNow := currentWorkspaceKey != "" &&
		surface.PendingHeadless == nil &&
		!s.surfaceHasLiveRemoteWork(surface) &&
		!s.surfaceNeedsDelayedDetach(surface, inst) &&
		!s.surfaceHasRouteMutationBlocker(surface)
	if restartNow && inst != nil && antigravityLaunchContractMatches(state.HeadlessLaunchContractFromInstance(inst), desired) {
		restartNow = false
	}

	var events []eventcontract.Event
	if restartNow {
		events = s.discardDrafts(surface)
		events = s.queueHeadlessContractRestart(events, surface, continuation)
		events = append(events, s.finalizeDetachedSurface(surface)...)
	}
	s.applyAntigravityRuntimeAccessMode(surface, target)
	reconcileEvents := s.reconcileGatewayHeadlessSurfacesAfterContractChange(surface)

	statusText := "已更新 Antigravity 执行权限模式。"
	noticeCode := "antigravity_access_updated"
	if clearing {
		statusText = "已恢复 Antigravity 默认执行权限。"
		noticeCode = "antigravity_access_reset"
	}
	if restartNow {
		s.transitionSurfaceRouteCore(surface, nil, surfaceRouteCoreState{WorkspaceKey: currentWorkspaceKey})
		resumeEvents := s.restartHeadlessContractContinuation(surface, continuation)
		statusText += " 该变更涉及跳过确认启动参数，正在重新准备当前工作区。"
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "success",
				StatusText: statusText,
			}, append(append(events, reconcileEvents...), resumeEvents...)...)
		}
		events = append(append(events, reconcileEvents...), notice(surface, noticeCode, statusText)...)
		return append(events, resumeEvents...)
	}
	if currentWorkspaceKey == "" {
		statusText += " 当前没有接管中的工作区。"
	} else if surface.PendingHeadless != nil || s.surfaceHasLiveRemoteWork(surface) || s.surfaceNeedsDelayedDetach(surface, inst) || s.surfaceHasRouteMutationBlocker(surface) {
		statusText += " 当前已在执行、排队或交互中的消息不受影响。"
	} else {
		statusText += " 已通过 ACP 会话模式动态生效，无需重启当前工作区。"
	}
	if commandCardOwnsInlineResult(action) {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			Sealed:     true,
			StatusKind: "success",
			StatusText: statusText,
		}, append(events, reconcileEvents...)...)
	}
	return append(append(events, reconcileEvents...), notice(surface, noticeCode, statusText)...)
}

func (s *Service) applyAntigravityRuntimeAccessMode(surface *state.SurfaceConsoleRecord, target string) {
	target = state.NormalizeAntigravityRuntimeAccessMode(target)
	s.applySurfaceAccessModeChange(surface, func(override *state.ModelConfigRecord) {
		override.AccessMode = target
	})
}
