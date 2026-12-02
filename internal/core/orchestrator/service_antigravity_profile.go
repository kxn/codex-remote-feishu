package orchestrator

import (
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func defaultAntigravityProfileSummary() state.AntigravityProfileSummary {
	return normalizeAntigravityProfileSummary(state.AntigravityProfileSummary{
		ID:        state.DefaultAntigravityProfileID,
		Name:      "本机默认",
		BuiltIn:   true,
		Available: true,
	})
}

func antigravityProfileSummarySortKey(record state.AntigravityProfileSummary) profileCatalogSortKey {
	return profileCatalogSortKey{
		BuiltIn: record.BuiltIn,
		Name:    record.Name,
		ID:      record.ID,
	}
}

func (s *Service) MaterializeAntigravityProfiles(records []state.AntigravityProfileSummary) {
	if s.root == nil {
		return
	}
	s.root.AntigravityProfiles = materializeProfileCatalogRecords(
		records,
		defaultAntigravityProfileSummary(),
		normalizeAntigravityProfileSummary,
		func(record state.AntigravityProfileSummary) string {
			return strings.TrimSpace(record.ID)
		},
	)
}

func (s *Service) AntigravityProfiles() []state.AntigravityProfileSummary {
	if s.root == nil || len(s.root.AntigravityProfiles) == 0 {
		return []state.AntigravityProfileSummary{defaultAntigravityProfileSummary()}
	}
	return sortedProfileCatalogRecords(s.root.AntigravityProfiles, normalizeAntigravityProfileSummary, antigravityProfileSummarySortKey)
}

func normalizeAntigravityProfileSummary(value state.AntigravityProfileSummary) state.AntigravityProfileSummary {
	value.ID = state.NormalizeAntigravityProfileID(value.ID)
	value.Name = strings.TrimSpace(value.Name)
	value.Model = strings.TrimSpace(value.Model)
	value.ReasoningEffort = state.NormalizeAntigravityReasoningEffort(value.ReasoningEffort)
	value.StatusCode = strings.TrimSpace(value.StatusCode)
	if value.ID == state.DefaultAntigravityProfileID {
		value.Name = "本机默认"
		value.BuiltIn = true
		value.Available = value.StatusCode == ""
		value.Editable = false
		value.Deletable = false
	} else if value.Name == "" {
		value.Name = value.ID
	}
	return value
}

func (s *Service) antigravityProfileSummaryByID(profileID string) (state.AntigravityProfileSummary, bool) {
	profileID = state.NormalizeAntigravityProfileID(profileID)
	if s == nil || s.root == nil {
		return state.AntigravityProfileSummary{}, false
	}
	if s.root.AntigravityProfiles != nil {
		if profile, ok := s.root.AntigravityProfiles[profileID]; ok {
			return normalizeAntigravityProfileSummary(profile), true
		}
	}
	for _, profile := range s.AntigravityProfiles() {
		if strings.EqualFold(strings.TrimSpace(profile.ID), profileID) {
			return normalizeAntigravityProfileSummary(profile), true
		}
	}
	return state.AntigravityProfileSummary{}, false
}

func (s *Service) surfaceAntigravityProfileSummary(surface *state.SurfaceConsoleRecord) (state.AntigravityProfileSummary, bool) {
	return s.antigravityProfileSummaryByID(s.surfaceAntigravityProfileID(surface))
}

func (s *Service) resolveAntigravityProfileSelection(value string) (state.AntigravityProfileSummary, bool) {
	targetID := state.NormalizeAntigravityProfileID(value)
	for _, profile := range s.AntigravityProfiles() {
		if strings.EqualFold(strings.TrimSpace(profile.ID), targetID) {
			return profile, true
		}
	}
	return state.AntigravityProfileSummary{}, false
}

func (s *Service) antigravityProfileCommandOptions() []control.CommandCatalogFormFieldOption {
	return s.antigravityProfileCommandOptionsForSelection(true)
}

func (s *Service) antigravityProfileCommandOptionsForSelection(includeUnavailable bool) []control.CommandCatalogFormFieldOption {
	return buildProfileCommandOptions(
		s.AntigravityProfiles(),
		includeUnavailable,
		func(p state.AntigravityProfileSummary) string { return p.ID },
		func(p state.AntigravityProfileSummary) string { return p.Name },
		func(p state.AntigravityProfileSummary) bool { return p.Available },
		"本机默认",
		state.DefaultAntigravityProfileID,
	)
}

func (s *Service) unavailableAntigravityProfileLines() []string {
	return buildUnavailableProfileLines(
		s.AntigravityProfiles(),
		func(p state.AntigravityProfileSummary) bool { return p.Available },
		antigravityProfileDisplayName,
		antigravityProfileUnavailableReasonText,
	)
}

func (s *Service) handleAntigravityProfileCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	return s.handleProfileSwitchCommand(surface, action, profileSwitchCommandSpec{
		Backend:          agentproto.BackendAntigravity,
		EntityLabel:      "Antigravity Profile",
		ModeRequiredText: "当前不在 Antigravity 模式，暂时不能切换 Antigravity Profile。请先 `/mode antigravity`。",
		ModeRequiredCode: "antigravity_profile_mode_required",
		UsageText:        "用法：`/antigravityprofile` 查看当前状态；`/antigravityprofile <profile-id>`。",
		NotFoundText:     "找不到这个 Antigravity Profile。请从下拉里选择已有 Profile，或到管理页先创建。",
		NormalizeRawArg:  state.NormalizeAntigravityProfileID,
		CurrentCode:      "antigravity_profile_current",
		BusyText:         "当前仍有执行中的 turn、派发中的请求、排队消息或工作区准备流程，暂时不能切换 Antigravity Profile。请等待完成、/stop，或先 /detach。",
		BusyCode:         "antigravity_profile_busy",
		SwitchedCode:     "antigravity_profile_switched",
		ResolveTarget: func(surface *state.SurfaceConsoleRecord, rawArg string) (profileSwitchTarget, bool) {
			target, ok := s.resolveAntigravityProfileSelection(rawArg)
			if !ok {
				return profileSwitchTarget{}, false
			}
			label := antigravityProfileDisplayName(target)
			return profileSwitchTarget{
				ID:              target.ID,
				Label:           label,
				Available:       target.Available,
				UnavailableText: fmt.Sprintf("Antigravity Profile %s 当前不可用：%s", label, antigravityProfileUnavailableReasonText(target)),
				IsCurrent:       target.ID == s.surfaceAntigravityProfileID(surface),
				CustomizeContinue: func(localSurface *state.SurfaceConsoleRecord, workspaceKey string, prev headlessContractSwitchContinuation) (headlessContractSwitchContinuation, []eventcontract.Event, string) {
					return s.antigravityProfileSwitchNewThreadContinuation(localSurface, workspaceKey, prev), nil, ""
				},
				ApplySelection: func(localSurface *state.SurfaceConsoleRecord, currentWorkspaceKey string) {
					s.applyAntigravityProfileSelection(localSurface, target, currentWorkspaceKey == "")
				},
				ReconcileGateway: s.reconcileGatewayHeadlessSurfacesAfterAntigravityProfileChange,
			}, true
		},
	})
}

func (s *Service) antigravityProfileSwitchNewThreadContinuation(surface *state.SurfaceConsoleRecord, workspaceKey string, previous headlessContractSwitchContinuation) headlessContractSwitchContinuation {
	next := s.buildHeadlessWorkspaceRouteRestartContinuation(surface, workspaceKey, agentproto.BackendAntigravity, true)
	next.RestartManagedNow = previous.RestartManagedNow
	next.RestartInstanceID = previous.RestartInstanceID
	return next
}

func (s *Service) applyAntigravityProfileSelection(surface *state.SurfaceConsoleRecord, target state.AntigravityProfileSummary, clearDetachedRuntime bool) {
	s.applySurfaceCapabilitySettingsMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
		record.AntigravityProfileID = target.ID
		record.PromptOverride.Model = ""
		record.PromptOverride.ReasoningEffort = ""
	}, func(local *state.SurfaceConsoleRecord) {
		local.AntigravityProfileID = state.NormalizeDesiredAntigravityProfileID(target.ID)
		local.PromptOverride.Model = ""
		local.PromptOverride.ReasoningEffort = ""
		if clearDetachedRuntime {
			clearSurfacePromptRuntimeOverride(local)
		}
	})
}

func antigravityProfileDisplayName(profile state.AntigravityProfileSummary) string {
	if name := strings.TrimSpace(profile.Name); name != "" {
		return name
	}
	return strings.TrimSpace(profile.ID)
}

func antigravityProfileUnavailableReasonText(profile state.AntigravityProfileSummary) string {
	switch strings.TrimSpace(profile.StatusCode) {
	case "antigravity_binary_not_found":
		return "未检测到宿主机上的 Antigravity (`agy`) 可执行文件。请先完成本机安装和登录。"
	case "profile_catalog_degraded":
		return "Profile 目录暂不可用，请稍后刷新。"
	default:
		if code := strings.TrimSpace(profile.StatusCode); code != "" {
			return code
		}
		return "当前 Profile 不可用，请到 Web 管理界面检查配置。"
	}
}
