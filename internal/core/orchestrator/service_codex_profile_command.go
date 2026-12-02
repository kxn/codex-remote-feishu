package orchestrator

import (
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func (s *Service) resolveCodexProfileSelection(value string) (state.CodexProfileSummary, bool) {
	targetID := strings.TrimSpace(value)
	if strings.EqualFold(targetID, state.DefaultCodexProfileID) {
		targetID = state.NativeCodexProfileID
	}
	for _, profile := range s.CodexProfiles() {
		if strings.EqualFold(strings.TrimSpace(profile.ID), targetID) {
			return profile, true
		}
	}
	return state.CodexProfileSummary{}, false
}

func (s *Service) handleCodexProfileCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	return s.handleProfileSwitchCommand(surface, action, profileSwitchCommandSpec{
		Backend:          agentproto.BackendCodex,
		EntityLabel:      "Codex Profile",
		ModeRequiredText: "当前不在 Codex 模式，暂时不能切换 Codex Profile。请先 `/mode codex`。",
		ModeRequiredCode: "codex_profile_mode_required",
		UsageText:        "用法：`/codexprofile` 查看当前状态；`/codexprofile <profile-id>`。",
		NotFoundText:     "找不到这个 Codex Profile。请从下拉里选择已有 Profile，或到管理页先创建。",
		CurrentCode:      "codex_profile_current",
		BusyText:         "当前仍有执行中的 turn、派发中的请求、排队消息或工作区准备流程，暂时不能切换 Codex Profile。请等待完成、/stop，或先 /detach。",
		BusyCode:         "codex_profile_busy",
		SwitchedCode:     "codex_profile_switched",
		ResolveTarget: func(surface *state.SurfaceConsoleRecord, rawArg string) (profileSwitchTarget, bool) {
			target, ok := s.resolveCodexProfileSelection(rawArg)
			if !ok {
				return profileSwitchTarget{}, false
			}
			label := codexProfileDisplayName(target)
			isCurrent := target.ID == s.surfaceCodexProfileID(surface)
			_, targetFixedModel := fixedCodexAPIProfileModel(target)
			sourceFixedModel := false
			if curProfile, hasCur := s.surfaceCodexProfileSummary(surface); hasCur {
				_, sourceFixedModel = fixedCodexAPIProfileModel(curProfile)
			}
			clearModelOverride := !isCurrent && (targetFixedModel || sourceFixedModel || strings.TrimSpace(target.Model) != "")
			clearReasoningOverride := !isCurrent && (targetFixedModel || sourceFixedModel || strings.TrimSpace(target.ReasoningEffort) != "")
			applySelection := func(localSurface *state.SurfaceConsoleRecord, _ string) {
				s.applySurfaceCapabilitySettingsMutation(localSurface, func(record *state.BotCapabilitySettingsRecord) {
					record.CodexProfileID = target.ID
					if clearModelOverride {
						record.PromptOverride.Model = ""
					}
					if clearReasoningOverride {
						record.PromptOverride.ReasoningEffort = ""
					}
				}, func(local *state.SurfaceConsoleRecord) {
					s.setSurfaceDesiredContract(local, state.HeadlessCodexSurfaceBackendContract(target.ID))
					s.setSurfaceCodexProfileID(local, target.ID)
					if clearModelOverride {
						local.PromptOverride.Model = ""
					}
					if clearReasoningOverride {
						local.PromptOverride.ReasoningEffort = ""
					}
				})
			}
			return profileSwitchTarget{
				ID:              target.ID,
				Label:           label,
				Available:       target.Available,
				UnavailableText: fmt.Sprintf("Codex Profile %s 当前不可用：%s", label, codexProfileUnavailableReasonText(target)),
				IsCurrent:       isCurrent,
				ApplyOnCurrent:  true,
				ApplySelection:  applySelection,
				CustomizeContinue: func(localSurface *state.SurfaceConsoleRecord, workspaceKey string, prev headlessContractSwitchContinuation) (headlessContractSwitchContinuation, []eventcontract.Event, string) {
					if !s.codexProfileSwitchStartsNewThread(localSurface, prev, target) {
						return prev, nil, ""
					}
					next := s.codexProfileSwitchNewThreadContinuation(localSurface, workspaceKey, prev)
					if !next.Attempt.PrepareNewThread {
						return next, nil, ""
					}
					return next, []eventcontract.Event{codexModelGroupNewThreadNoticeEvent(localSurface)}, "正在重新准备当前工作区，并会进入新会话待命。"
				},
			}, true
		},
	})
}

func codexProfileDisplayName(profile state.CodexProfileSummary) string {
	if name := strings.TrimSpace(profile.Name); name != "" {
		return name
	}
	return strings.TrimSpace(profile.ID)
}
