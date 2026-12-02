package orchestrator

import (
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func defaultDeepSeekProfileSummary() state.DeepSeekProfileSummary {
	return normalizeDeepSeekProfileSummary(state.DeepSeekProfileSummary{
		ID:        state.DefaultDeepSeekProfileID,
		Name:      "本机默认",
		BuiltIn:   true,
		Available: true,
	})
}

func deepSeekProfileSummarySortKey(record state.DeepSeekProfileSummary) profileCatalogSortKey {
	return profileCatalogSortKey{
		BuiltIn: record.BuiltIn,
		Name:    record.Name,
		ID:      record.ID,
	}
}

func (s *Service) MaterializeDeepSeekProfiles(records []state.DeepSeekProfileSummary) {
	if s.root == nil {
		return
	}
	s.root.DeepSeekProfiles = materializeProfileCatalogRecords(
		records,
		defaultDeepSeekProfileSummary(),
		normalizeDeepSeekProfileSummary,
		func(record state.DeepSeekProfileSummary) string {
			return strings.TrimSpace(record.ID)
		},
	)
}

func (s *Service) MaterializeDeepSeekAvailability(avail state.DeepSeekAvailability) {
	if s.root == nil {
		return
	}
	avail.BinaryPath = strings.TrimSpace(avail.BinaryPath)
	avail.NodeVersion = strings.TrimSpace(avail.NodeVersion)
	avail.ErrorMessage = strings.TrimSpace(avail.ErrorMessage)
	s.root.DeepSeekAvailability = avail
}

func (s *Service) DeepSeekProfiles() []state.DeepSeekProfileSummary {
	if s.root == nil || len(s.root.DeepSeekProfiles) == 0 {
		return []state.DeepSeekProfileSummary{defaultDeepSeekProfileSummary()}
	}
	return sortedProfileCatalogRecords(s.root.DeepSeekProfiles, normalizeDeepSeekProfileSummary, deepSeekProfileSummarySortKey)
}

func normalizeDeepSeekProfileSummary(value state.DeepSeekProfileSummary) state.DeepSeekProfileSummary {
	value.ID = state.NormalizeDeepSeekProfileID(value.ID)
	value.Name = strings.TrimSpace(value.Name)
	value.ProviderType = strings.TrimSpace(value.ProviderType)
	value.BaseURL = strings.TrimSpace(value.BaseURL)
	value.Model = strings.TrimSpace(value.Model)
	value.ReasoningEffort = state.NormalizeDeepSeekReasoningEffort(value.ReasoningEffort)
	value.StatusCode = strings.TrimSpace(value.StatusCode)
	if value.ID == state.DefaultDeepSeekProfileID {
		value.Name = "本机默认"
		value.BuiltIn = true
		value.Available = value.StatusCode == ""
		value.Editable = false
		value.Deletable = false
	} else {
		if value.Name == "" {
			value.Name = value.ID
		}
	}
	return value
}

func (s *Service) deepSeekProfileSummaryByID(profileID string) (state.DeepSeekProfileSummary, bool) {
	profileID = state.NormalizeDeepSeekProfileID(profileID)
	if s == nil || s.root == nil {
		return state.DeepSeekProfileSummary{}, false
	}
	if s.root.DeepSeekProfiles != nil {
		if profile, ok := s.root.DeepSeekProfiles[profileID]; ok {
			return normalizeDeepSeekProfileSummary(profile), true
		}
	}
	for _, profile := range s.DeepSeekProfiles() {
		if strings.EqualFold(strings.TrimSpace(profile.ID), profileID) {
			return normalizeDeepSeekProfileSummary(profile), true
		}
	}
	return state.DeepSeekProfileSummary{}, false
}

func (s *Service) surfaceDeepSeekProfileSummary(surface *state.SurfaceConsoleRecord) (state.DeepSeekProfileSummary, bool) {
	return s.deepSeekProfileSummaryByID(s.surfaceDeepSeekProfileID(surface))
}

func (s *Service) resolveDeepSeekProfileSelection(value string) (state.DeepSeekProfileSummary, bool) {
	targetID := state.NormalizeDeepSeekProfileID(value)
	for _, profile := range s.DeepSeekProfiles() {
		if strings.EqualFold(strings.TrimSpace(profile.ID), targetID) {
			return profile, true
		}
	}
	return state.DeepSeekProfileSummary{}, false
}

func (s *Service) deepSeekProfileCommandOptions() []control.CommandCatalogFormFieldOption {
	return s.deepSeekProfileCommandOptionsForSelection(true)
}

func (s *Service) deepSeekProfileCommandOptionsForSelection(includeUnavailable bool) []control.CommandCatalogFormFieldOption {
	return buildProfileCommandOptions(
		s.DeepSeekProfiles(),
		includeUnavailable,
		func(p state.DeepSeekProfileSummary) string { return p.ID },
		func(p state.DeepSeekProfileSummary) string { return p.Name },
		func(p state.DeepSeekProfileSummary) bool { return p.Available },
		"本机默认",
		state.DefaultDeepSeekProfileID,
	)
}

func (s *Service) unavailableDeepSeekProfileLines() []string {
	return buildUnavailableProfileLines(
		s.DeepSeekProfiles(),
		func(p state.DeepSeekProfileSummary) bool { return p.Available },
		deepSeekProfileDisplayName,
		deepSeekProfileUnavailableReasonText,
	)
}

func (s *Service) handleDeepSeekProfileCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	return s.handleProfileSwitchCommand(surface, action, profileSwitchCommandSpec{
		Backend:          agentproto.BackendDeepSeek,
		EntityLabel:      "DeepSeek Profile",
		ModeRequiredText: "当前不在 DeepSeek 模式，暂时不能切换 DeepSeek Profile。请先 `/mode deepseek`。",
		ModeRequiredCode: "deepseek_profile_mode_required",
		UsageText:        "用法：`/deepseekprofile` 查看当前状态；`/deepseekprofile <profile-id>`。",
		NotFoundText:     "找不到这个 DeepSeek Profile。请从下拉里选择已有 Profile，或到管理页先创建。",
		NormalizeRawArg:  state.NormalizeDeepSeekProfileID,
		CurrentCode:      "deepseek_profile_current",
		BusyText:         "当前仍有执行中的 turn、派发中的请求、排队消息或工作区准备流程，暂时不能切换 DeepSeek Profile。请等待完成、/stop，或先 /detach。",
		BusyCode:         "deepseek_profile_busy",
		SwitchedCode:     "deepseek_profile_switched",
		ResolveTarget: func(surface *state.SurfaceConsoleRecord, rawArg string) (profileSwitchTarget, bool) {
			target, ok := s.resolveDeepSeekProfileSelection(rawArg)
			if !ok {
				return profileSwitchTarget{}, false
			}
			label := deepSeekProfileDisplayName(target)
			return profileSwitchTarget{
				ID:              target.ID,
				Label:           label,
				Available:       target.Available,
				UnavailableText: fmt.Sprintf("DeepSeek Profile %s 当前不可用：%s", label, deepSeekProfileUnavailableReasonText(target)),
				IsCurrent:       target.ID == s.surfaceDeepSeekProfileID(surface),
				CustomizeContinue: func(localSurface *state.SurfaceConsoleRecord, workspaceKey string, prev headlessContractSwitchContinuation) (headlessContractSwitchContinuation, []eventcontract.Event, string) {
					return s.deepSeekProfileSwitchNewThreadContinuation(localSurface, workspaceKey, prev), nil, ""
				},
				ApplySelection: func(localSurface *state.SurfaceConsoleRecord, currentWorkspaceKey string) {
					s.applyDeepSeekProfileSelection(localSurface, target, currentWorkspaceKey == "")
				},
				ReconcileGateway: s.reconcileGatewayHeadlessSurfacesAfterDeepSeekProfileChange,
			}, true
		},
	})
}

func (s *Service) deepSeekProfileSwitchNewThreadContinuation(surface *state.SurfaceConsoleRecord, workspaceKey string, previous headlessContractSwitchContinuation) headlessContractSwitchContinuation {
	next := s.buildHeadlessWorkspaceRouteRestartContinuation(surface, workspaceKey, agentproto.BackendDeepSeek, true)
	next.RestartManagedNow = previous.RestartManagedNow
	next.RestartInstanceID = previous.RestartInstanceID
	return next
}

func (s *Service) applyDeepSeekProfileSelection(surface *state.SurfaceConsoleRecord, target state.DeepSeekProfileSummary, clearDetachedRuntime bool) {
	s.applySurfaceCapabilitySettingsMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
		record.DeepSeekProfileID = target.ID
		record.PromptOverride.Model = ""
		record.PromptOverride.ReasoningEffort = ""
	}, func(local *state.SurfaceConsoleRecord) {
		local.DeepSeekProfileID = state.NormalizeDesiredDeepSeekProfileID(target.ID)
		local.PromptOverride.Model = ""
		local.PromptOverride.ReasoningEffort = ""
		if clearDetachedRuntime {
			clearSurfacePromptRuntimeOverride(local)
		}
	})
}

func deepSeekProfileDisplayName(profile state.DeepSeekProfileSummary) string {
	if name := strings.TrimSpace(profile.Name); name != "" {
		return name
	}
	return strings.TrimSpace(profile.ID)
}

func deepSeekProfileUnavailableReasonText(profile state.DeepSeekProfileSummary) string {
	if text, handled := providerUnavailableReasonText(profile.StatusCode); handled {
		return text
	}
	switch strings.TrimSpace(profile.StatusCode) {
	case "deepseek_binary_not_found":
		return "未检测到宿主机上的 DeepSeek Harness (`dsh`) 可执行文件，或 Node.js 版本不足 24.9.0。"
	case "deepseek_native_unconfigured":
		return "未检测到本机 DeepSeek 配置或凭据（`~/.dsh/.credentials.yaml`、`~/.dsh/profiles/web/cordis.patch.yml` 或 `DEEPSEEK_API_KEY`）。请先完成本机配置，或创建自定义 DeepSeek Profile。"
	case "profile_definition_incomplete":
		return "配置不完整，请到 Web 管理界面补齐端点和模型。"
	case "profile_secret_missing":
		return "缺少 API Key，请到 Web 管理界面补齐后再使用。"
	case "profile_catalog_degraded":
		return "Profile 目录暂不可用，请稍后刷新。"
	default:
		return "当前 Profile 不可用，请到 Web 管理界面检查配置。"
	}
}
