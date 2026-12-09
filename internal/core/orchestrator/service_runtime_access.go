package orchestrator

import (
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type runtimeAccessCommandSpec struct {
	Backend              agentproto.Backend
	UsageText            string
	NormalizeTarget      func(string) string
	InvalidTarget        func(string) bool
	InvalidTargetText    string
	MatchesContract      func(current, desired state.HeadlessLaunchContract) bool
	ApplyAccessMode      func(surface *state.SurfaceConsoleRecord, target string)
	UpdatedText          string
	UpdatedNoticeCode    string
	ResetText            string
	ResetNoticeCode      string
	RestartingText       string
	BusyText             string
	UnchangedRunningText string
}

var (
	antigravityRuntimeAccessCommandSpec = runtimeAccessCommandSpec{
		Backend:         agentproto.BackendAntigravity,
		UsageText:       "用法：`/access` 查看当前配置；`/access full`；`/access auto`；`/access accept-edits`；`/access confirm`；`/access clear`。",
		NormalizeTarget: state.NormalizeAntigravityRuntimeAccessMode,
		InvalidTarget: func(target string) bool {
			return target == "" || target == "plan"
		},
		InvalidTargetText:    "Antigravity 执行权限建议使用 `full`、`auto`、`accept-edits` 或 `confirm`；计划模式请使用 `/plan on`。",
		MatchesContract:      antigravityLaunchContractMatches,
		UpdatedText:          "已更新 Antigravity 执行权限模式。",
		UpdatedNoticeCode:    "antigravity_access_updated",
		ResetText:            "已恢复 Antigravity 默认执行权限。",
		ResetNoticeCode:      "antigravity_access_reset",
		RestartingText:       " 该变更涉及跳过确认启动参数，正在重新准备当前工作区。",
		BusyText:             " 当前已在执行、排队或交互中的消息不受影响。",
		UnchangedRunningText: " 已通过 ACP 会话模式动态生效，无需重启当前工作区。",
	}

	deepSeekRuntimeAccessCommandSpec = runtimeAccessCommandSpec{
		Backend:         agentproto.BackendDeepSeek,
		UsageText:       "用法：`/access` 查看当前配置；`/access full`；`/access confirm`；`/access clear`。",
		NormalizeTarget: state.NormalizeDeepSeekRuntimeAccessMode,
		InvalidTarget: func(target string) bool {
			return target == "" || target == "plan"
		},
		InvalidTargetText: "DeepSeek Harness 执行权限建议使用 `full` 或 `confirm`；只读代码审阅请使用 `/review`。",
		MatchesContract:   deepSeekLaunchContractMatches,
		UpdatedText:       "已更新 DeepSeek Harness 执行权限模式。",
		UpdatedNoticeCode: "deepseek_access_updated",
		ResetText:         "已恢复 DeepSeek Harness 默认执行权限。",
		ResetNoticeCode:   "deepseek_access_reset",
		RestartingText:    " 正在重新准备当前工作区。",
		BusyText:          " 当前已在执行、排队或交互中的消息不受影响；下一条消息会在派发前按新权限准备 DeepSeek Harness。",
	}

	openCodeRuntimeAccessCommandSpec = runtimeAccessCommandSpec{
		Backend:         agentproto.BackendOpenCode,
		UsageText:       "用法：`/access` 查看当前配置；`/access full`；`/access confirm`；`/access clear`。",
		NormalizeTarget: state.NormalizeOpenCodeRuntimeAccessMode,
		InvalidTarget: func(target string) bool {
			return target == ""
		},
		InvalidTargetText: "OpenCode 执行权限建议使用 `full` 或 `confirm`。",
		MatchesContract:   openCodeLaunchContractMatches,
		UpdatedText:       "已更新 OpenCode 执行权限模式。",
		UpdatedNoticeCode: "opencode_access_updated",
		ResetText:         "已恢复 OpenCode 默认执行权限。",
		ResetNoticeCode:   "opencode_access_reset",
		RestartingText:    " 正在重新准备当前工作区。",
		BusyText:          " 当前已在执行、排队或交互中的消息不受影响；下一条消息会在派发前按新权限准备 OpenCode。",
	}
)

func (s *Service) handleAntigravityAccessCommand(surface *state.SurfaceConsoleRecord, action control.Action, parts []string) []eventcontract.Event {
	spec := antigravityRuntimeAccessCommandSpec
	spec.ApplyAccessMode = s.applyAntigravityRuntimeAccessMode
	return s.handleRuntimeAccessCommand(surface, action, parts, spec)
}

func (s *Service) handleOpenCodeAccessCommand(surface *state.SurfaceConsoleRecord, action control.Action, parts []string) []eventcontract.Event {
	spec := openCodeRuntimeAccessCommandSpec
	spec.ApplyAccessMode = s.applyOpenCodeRuntimeAccessMode
	return s.handleRuntimeAccessCommand(surface, action, parts, spec)
}

func (s *Service) handleDeepSeekAccessCommand(surface *state.SurfaceConsoleRecord, action control.Action, parts []string) []eventcontract.Event {
	spec := deepSeekRuntimeAccessCommandSpec
	spec.ApplyAccessMode = s.applyDeepSeekRuntimeAccessMode
	return s.handleRuntimeAccessCommand(surface, action, parts, spec)
}

func (s *Service) handleRuntimeAccessCommand(surface *state.SurfaceConsoleRecord, action control.Action, parts []string, spec runtimeAccessCommandSpec) []eventcontract.Event {
	if len(parts) != 2 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       spec.UsageText,
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}

	target := ""
	clearing := isClearCommand(parts[1])
	if !clearing {
		target = spec.NormalizeTarget(parts[1])
		if spec.InvalidTarget(target) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind:       "error",
				StatusText:       spec.InvalidTargetText,
				FormDefaultValue: actionCommandArgumentText(action),
			})
		}
	}

	inst := s.root.Instances[surface.AttachedInstanceID]
	currentWorkspaceKey := normalizeWorkspaceClaimKey(s.surfaceCurrentWorkspaceKey(surface))
	continuation := s.buildHeadlessContractSwitchContinuation(surface, currentWorkspaceKey, spec.Backend)
	desired := s.headlessLaunchContractWithOverride(surface, state.ModelConfigRecord{AccessMode: target})
	blockedLive := surface.PendingHeadless != nil ||
		s.surfaceHasLiveRemoteWork(surface) ||
		s.surfaceNeedsDelayedDetach(surface, inst) ||
		s.surfaceHasRouteMutationBlocker(surface)
	restartNow := currentWorkspaceKey != "" && !blockedLive
	if restartNow && inst != nil && spec.MatchesContract(state.HeadlessLaunchContractFromInstance(inst), desired) {
		restartNow = false
	}

	var events []eventcontract.Event
	if restartNow {
		events = s.discardDrafts(surface)
		events = s.queueHeadlessContractRestart(events, surface, continuation)
		events = append(events, s.finalizeDetachedSurface(surface)...)
	}
	spec.ApplyAccessMode(surface, target)
	desiredValue := ""
	if !clearing {
		desiredValue = target
	}
	s.updateDesiredPreferencesForSurface(surface, &desiredValue, nil)
	accessNote := ""
	if clearing {
		accessNote, _ = s.applyResolvedPreferencesToSurface(surface, spec.Backend, true, false)
	}
	reconcileEvents := s.reconcileGatewayHeadlessSurfacesAfterContractChange(surface)

	statusText := spec.UpdatedText
	noticeCode := spec.UpdatedNoticeCode
	if clearing {
		statusText = appendPreferenceNotes(spec.ResetText, accessNote)
		noticeCode = spec.ResetNoticeCode
	}
	if restartNow {
		s.transitionSurfaceRouteCore(surface, nil, surfaceRouteCoreState{WorkspaceKey: currentWorkspaceKey})
		resumeEvents := s.restartHeadlessContractContinuation(surface, continuation)
		statusText += spec.RestartingText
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
	} else if blockedLive {
		statusText += spec.BusyText
	} else if spec.UnchangedRunningText != "" {
		statusText += spec.UnchangedRunningText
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

func (s *Service) applyOpenCodeRuntimeAccessMode(surface *state.SurfaceConsoleRecord, target string) {
	target = state.NormalizeOpenCodeRuntimeAccessMode(target)
	s.applySurfaceAccessModeChange(surface, func(override *state.ModelConfigRecord) {
		override.AccessMode = target
	})
}

func (s *Service) applyDeepSeekRuntimeAccessMode(surface *state.SurfaceConsoleRecord, target string) {
	target = state.NormalizeDeepSeekRuntimeAccessMode(target)
	s.applySurfaceAccessModeChange(surface, func(override *state.ModelConfigRecord) {
		override.AccessMode = target
	})
}
