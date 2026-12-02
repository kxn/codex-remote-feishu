package orchestrator

import (
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func defaultOpenCodeProfileSummary() state.OpenCodeProfileSummary {
	return normalizeOpenCodeProfileSummary(state.OpenCodeProfileSummary{
		ID:        state.DefaultOpenCodeProfileID,
		Revision:  1,
		Name:      "本机默认",
		BuiltIn:   true,
		Available: true,
	})
}

func openCodeProfileSummarySortKey(record state.OpenCodeProfileSummary) profileCatalogSortKey {
	return profileCatalogSortKey{
		BuiltIn: record.BuiltIn,
		Name:    record.Name,
		ID:      record.ID,
	}
}

func (s *Service) MaterializeOpenCodeProfiles(records []state.OpenCodeProfileSummary) {
	if s.root == nil {
		return
	}
	s.root.OpenCodeProfiles = materializeProfileCatalogRecords(
		records,
		defaultOpenCodeProfileSummary(),
		normalizeOpenCodeProfileSummary,
		func(record state.OpenCodeProfileSummary) string {
			return strings.TrimSpace(record.ID)
		},
	)
}

func (s *Service) OpenCodeProfiles() []state.OpenCodeProfileSummary {
	if s.root == nil || len(s.root.OpenCodeProfiles) == 0 {
		return []state.OpenCodeProfileSummary{defaultOpenCodeProfileSummary()}
	}
	return sortedProfileCatalogRecords(s.root.OpenCodeProfiles, normalizeOpenCodeProfileSummary, openCodeProfileSummarySortKey)
}

func normalizeOpenCodeProfileSummary(value state.OpenCodeProfileSummary) state.OpenCodeProfileSummary {
	value.ID = state.NormalizeOpenCodeProfileID(value.ID)
	value.Name = strings.TrimSpace(value.Name)
	value.ProviderType = strings.TrimSpace(value.ProviderType)
	value.BaseURL = strings.TrimSpace(value.BaseURL)
	value.Model = strings.TrimSpace(value.Model)
	value.StatusCode = strings.TrimSpace(value.StatusCode)
	value.ETag = strings.TrimSpace(value.ETag)
	if value.ID == state.DefaultOpenCodeProfileID {
		value.Revision = maxUint64(value.Revision, 1)
		value.Name = "本机默认"
		value.BuiltIn = true
		value.StatusCode = strings.TrimSpace(value.StatusCode)
		value.Available = value.StatusCode == ""
		value.Editable = false
		value.Deletable = false
	} else {
		if value.Name == "" {
			value.Name = value.ID
		}
		if value.Revision == 0 {
			value.Available = false
			if value.StatusCode == "" {
				value.StatusCode = "profile_revision_unavailable"
			}
		}
	}
	if value.ETag == "" && value.Revision != 0 {
		value.ETag = state.OpenCodeProfileDefinitionETag(value.ID, value.Revision)
	}
	return value
}

func maxUint64(left, right uint64) uint64 {
	if left > right {
		return left
	}
	return right
}

func (s *Service) resolveOpenCodeProfileSelection(value string) (state.OpenCodeProfileSummary, bool) {
	targetID := state.NormalizeOpenCodeProfileID(value)
	for _, profile := range s.OpenCodeProfiles() {
		if strings.EqualFold(strings.TrimSpace(profile.ID), targetID) {
			return profile, true
		}
	}
	return state.OpenCodeProfileSummary{}, false
}

func (s *Service) openCodeProfileCommandOptions() []control.CommandCatalogFormFieldOption {
	return s.openCodeProfileCommandOptionsForSelection(true)
}

func (s *Service) openCodeProfileCommandOptionsForSelection(includeUnavailable bool) []control.CommandCatalogFormFieldOption {
	return buildProfileCommandOptions(
		s.OpenCodeProfiles(),
		includeUnavailable,
		func(p state.OpenCodeProfileSummary) string { return p.ID },
		func(p state.OpenCodeProfileSummary) string { return p.Name },
		func(p state.OpenCodeProfileSummary) bool { return p.Available },
		"本机默认",
		state.DefaultOpenCodeProfileID,
	)
}

func (s *Service) unavailableOpenCodeProfileLines() []string {
	return buildUnavailableProfileLines(
		s.OpenCodeProfiles(),
		func(p state.OpenCodeProfileSummary) bool { return p.Available },
		openCodeProfileDisplayName,
		openCodeProfileUnavailableReasonText,
	)
}

func (s *Service) handleOpenCodeProfileCommand(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	return s.handleProfileSwitchCommand(surface, action, profileSwitchCommandSpec{
		Backend:          agentproto.BackendOpenCode,
		EntityLabel:      "OpenCode Profile",
		ModeRequiredText: "当前不在 OpenCode 模式，暂时不能切换 OpenCode Profile。请先 `/mode opencode`。",
		ModeRequiredCode: "opencode_profile_mode_required",
		UsageText:        "用法：`/opencodeprofile` 查看当前状态；`/opencodeprofile <profile-id>`。",
		NotFoundText:     "找不到这个 OpenCode Profile。请从下拉里选择已有 Profile，或到管理页先创建。",
		NormalizeRawArg:  state.NormalizeOpenCodeProfileID,
		CurrentCode:      "opencode_profile_current",
		BusyText:         "当前仍有执行中的 turn、派发中的请求、排队消息或工作区准备流程，暂时不能切换 OpenCode Profile。请等待完成、/stop，或先 /detach。",
		BusyCode:         "opencode_profile_busy",
		SwitchedCode:     "opencode_profile_switched",
		ResolveTarget: func(surface *state.SurfaceConsoleRecord, rawArg string) (profileSwitchTarget, bool) {
			target, ok := s.resolveOpenCodeProfileSelection(rawArg)
			if !ok {
				return profileSwitchTarget{}, false
			}
			label := openCodeProfileDisplayName(target)
			return profileSwitchTarget{
				ID:              target.ID,
				Label:           label,
				Available:       target.Available,
				UnavailableText: fmt.Sprintf("OpenCode Profile %s 当前不可用：%s", label, openCodeProfileUnavailableReasonText(target)),
				IsCurrent:       target.ID == s.surfaceOpenCodeProfileID(surface) && openCodeAdmissionRefMatchesProfile(surface.OpenCodeAdmissionRef, target),
				CustomizeContinue: func(localSurface *state.SurfaceConsoleRecord, workspaceKey string, prev headlessContractSwitchContinuation) (headlessContractSwitchContinuation, []eventcontract.Event, string) {
					return s.openCodeProfileSwitchNewThreadContinuation(localSurface, workspaceKey, prev), nil, ""
				},
				ApplySelection: func(localSurface *state.SurfaceConsoleRecord, currentWorkspaceKey string) {
					s.applyOpenCodeProfileSelection(localSurface, target, currentWorkspaceKey == "")
				},
				ReconcileGateway: s.reconcileGatewayHeadlessSurfacesAfterOpenCodeProfileChange,
			}, true
		},
	})
}

func (s *Service) openCodeProfileSwitchNewThreadContinuation(surface *state.SurfaceConsoleRecord, workspaceKey string, previous headlessContractSwitchContinuation) headlessContractSwitchContinuation {
	next := s.buildHeadlessWorkspaceRouteRestartContinuation(surface, workspaceKey, agentproto.BackendOpenCode, true)
	next.RestartManagedNow = previous.RestartManagedNow
	next.RestartInstanceID = previous.RestartInstanceID
	return next
}

func (s *Service) applyOpenCodeProfileSelection(surface *state.SurfaceConsoleRecord, target state.OpenCodeProfileSummary, clearDetachedRuntime bool) {
	admissionRef := openCodeAdmissionRefForProfile(target)
	s.applySurfaceCapabilitySettingsMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
		record.OpenCodeProfileID = target.ID
		record.OpenCodeAdmissionRef = state.NormalizeOpenCodeAdmissionRef(admissionRef)
	}, func(local *state.SurfaceConsoleRecord) {
		local.OpenCodeProfileID = state.NormalizeDesiredOpenCodeProfileID(target.ID)
		local.OpenCodeAdmissionRef = admissionRef
		if clearDetachedRuntime {
			// access/plan 为会话级设置，切换 profile 不重置。
			clearSurfacePromptRuntimeOverride(local)
		}
	})
	if state.SurfaceUsesBotCapabilitySettings(surface) {
		s.freezeOpenCodeAdmissionRefForGatewayProfile(surface, target.ID, admissionRef)
	}
}

func (s *Service) freezeOpenCodeAdmissionRefForGatewayProfile(current *state.SurfaceConsoleRecord, profileID string, admissionRef *state.OpenCodeAdmissionRef) {
	if s == nil || s.root == nil || current == nil {
		return
	}
	gatewayKey := state.BotCapabilitySettingsKey(current.GatewayID)
	if gatewayKey == "" {
		return
	}
	profileID = state.NormalizeOpenCodeProfileID(profileID)
	for _, surface := range s.root.Surfaces {
		if surface == nil || state.BotCapabilitySettingsKey(surface.GatewayID) != gatewayKey {
			continue
		}
		contract := s.surfaceDesiredContract(surface)
		if contract.Backend != agentproto.BackendOpenCode || state.EffectiveSurfaceOpenCodeProfileID(contract) != profileID {
			continue
		}
		surface.OpenCodeAdmissionRef = state.NormalizeOpenCodeAdmissionRef(admissionRef)
	}
}

func openCodeAdmissionRefForProfile(profile state.OpenCodeProfileSummary) *state.OpenCodeAdmissionRef {
	profile = normalizeOpenCodeProfileSummary(profile)
	if strings.TrimSpace(profile.ID) == "" || profile.Revision == 0 {
		return nil
	}
	return &state.OpenCodeAdmissionRef{
		ProfileRef: state.OpenCodeProfileRef{
			ID:       profile.ID,
			Revision: profile.Revision,
		},
	}
}

func openCodeAdmissionRefMatchesProfile(ref *state.OpenCodeAdmissionRef, profile state.OpenCodeProfileSummary) bool {
	expected := openCodeAdmissionRefForProfile(profile)
	actual := state.NormalizeOpenCodeAdmissionRef(ref)
	if expected == nil || actual == nil {
		return expected == nil && actual == nil
	}
	return *actual == *expected
}

func openCodeProfileDisplayName(profile state.OpenCodeProfileSummary) string {
	if name := strings.TrimSpace(profile.Name); name != "" {
		return name
	}
	return strings.TrimSpace(profile.ID)
}

func openCodeProfileUnavailableReasonText(profile state.OpenCodeProfileSummary) string {
	if text, handled := providerUnavailableReasonText(profile.StatusCode); handled {
		return text
	}
	switch strings.TrimSpace(profile.StatusCode) {
	case "opencode_native_unconfigured":
		return "未检测到本机 OpenCode 登录或配置（环境变量、opencode.json / auth.json）。请先完成本机配置，或使用自定义 OpenCode Profile。"
	case "profile_revision_unavailable":
		return "当前保存的 Profile 版本已经不可用，请到 Web 管理界面刷新或重新保存。"
	case "profile_definition_incomplete":
		return "配置不完整，请到 Web 管理界面补齐端点、模型和 API Key。"
	case "profile_secret_missing":
		return "缺少 API Key，请到 Web 管理界面补齐后再使用。"
	case "profile_catalog_degraded":
		return "Profile 目录暂不可用，请稍后刷新。"
	default:
		return "当前不可用，请到 Web 管理界面检查配置。"
	}
}
