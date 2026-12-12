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

type surfaceProfileDriftIssue struct {
	Backend      agentproto.Backend
	ProfileID    string
	ProfileName  string
	Missing      bool
	Reason       string
	CommandID    string
	SlashCommand string
	BackendLabel string
}

func (s *Service) SetAntigravityAvailability(avail state.AntigravityAvailability) {
	if s == nil || s.root == nil {
		return
	}
	s.root.AntigravityAvailability = state.AntigravityAvailability{
		Checked:        avail.Checked,
		BinaryResolved: avail.BinaryResolved,
		BinaryPath:     strings.TrimSpace(avail.BinaryPath),
		ErrorMessage:   strings.TrimSpace(avail.ErrorMessage),
	}
}

func (s *Service) surfaceProfileIDForBackend(surface *state.SurfaceConsoleRecord, backend agentproto.Backend) string {
	backend = agentproto.NormalizeBackend(backend)
	if s != nil && s.root != nil && surface != nil {
		if record, status := state.LookupSurfaceBotCapabilitySettings(s.root, surface); status == state.BotCapabilitySettingsLookupValid {
			switch backend {
			case agentproto.BackendClaude:
				return state.NormalizeDesiredClaudeProfileID(record.ClaudeProfileID)
			case agentproto.BackendOpenCode:
				return state.NormalizeDesiredOpenCodeProfileID(record.OpenCodeProfileID)
			case agentproto.BackendAntigravity:
				return state.NormalizeDesiredAntigravityProfileID(record.AntigravityProfileID)
			case agentproto.BackendDeepSeek:
				return state.NormalizeDesiredDeepSeekProfileID(record.DeepSeekProfileID)
			default:
				return state.NormalizeDesiredCodexProfileID(record.CodexProfileID)
			}
		}
	}
	switch backend {
	case agentproto.BackendClaude:
		return s.surfaceClaudeProfileID(surface)
	case agentproto.BackendOpenCode:
		return s.surfaceOpenCodeProfileID(surface)
	case agentproto.BackendAntigravity:
		return s.surfaceAntigravityProfileID(surface)
	case agentproto.BackendDeepSeek:
		return s.surfaceDeepSeekProfileID(surface)
	default:
		return s.surfaceCodexProfileID(surface)
	}
}

func (s *Service) validateSurfaceProfileForBackend(surface *state.SurfaceConsoleRecord, backend agentproto.Backend) (surfaceProfileDriftIssue, bool) {
	if s == nil || s.root == nil || surface == nil {
		return surfaceProfileDriftIssue{}, true
	}
	if s.surfaceTargetNodeID(surface) != "node:local" {
		return surfaceProfileDriftIssue{}, true
	}
	backend = state.NormalizeHeadlessBackend(backend)
	switch backend {
	case agentproto.BackendCodexLive:
		return surfaceProfileDriftIssue{}, true
	case agentproto.BackendClaude:
		// Only validate once the profile catalog has been materialized; unit tests
		// that omit profile materialization must remain unaffected.
		if len(s.root.ClaudeProfiles) == 0 {
			return surfaceProfileDriftIssue{}, true
		}
		profileID := s.surfaceProfileIDForBackend(surface, agentproto.BackendClaude)
		profile, ok := s.resolveClaudeProfileSelection(profileID)
		return validateResolvedCatalogProfile(agentproto.BackendClaude, "Claude 配置", profileID, ok, profile.ID, func() string { return claudeProfileDisplayName(profile) }, profile.Available, func() string { return claudeProfileUnavailableReasonText(profile) })
	case agentproto.BackendOpenCode:
		if len(s.root.OpenCodeProfiles) == 0 {
			return surfaceProfileDriftIssue{}, true
		}
		profileID := s.surfaceProfileIDForBackend(surface, agentproto.BackendOpenCode)
		profile, ok := s.resolveOpenCodeProfileSelection(profileID)
		return validateResolvedCatalogProfile(agentproto.BackendOpenCode, "OpenCode Profile", profileID, ok, profile.ID, func() string { return openCodeProfileDisplayName(profile) }, profile.Available, func() string { return openCodeProfileUnavailableReasonText(profile) })
	case agentproto.BackendAntigravity:
		avail := s.root.AntigravityAvailability
		if avail.Checked && !avail.BinaryResolved {
			reason := "当前宿主机未检测到可用的 Antigravity (agy) 可执行文件。"
			if errText := strings.TrimSpace(avail.ErrorMessage); errText != "" {
				reason = fmt.Sprintf("Antigravity (agy) 当前不可用：%s", errText)
			}
			issue := profileIssueMetadataForBackend(agentproto.BackendAntigravity)
			issue.CommandID = control.FeishuCommandMode
			issue.SlashCommand = "/mode"
			issue.ProfileID = s.surfaceProfileIDForBackend(surface, agentproto.BackendAntigravity)
			issue.ProfileName = issue.ProfileID
			issue.Reason = reason
			return issue, false
		}
		if len(s.root.AntigravityProfiles) == 0 {
			return surfaceProfileDriftIssue{}, true
		}
		profileID := s.surfaceProfileIDForBackend(surface, agentproto.BackendAntigravity)
		profile, ok := s.resolveAntigravityProfileSelection(profileID)
		return validateResolvedCatalogProfile(agentproto.BackendAntigravity, "Antigravity Profile", profileID, ok, profile.ID, func() string { return antigravityProfileDisplayName(profile) }, profile.Available, func() string { return antigravityProfileUnavailableReasonText(profile) })
	case agentproto.BackendDeepSeek:
		avail := s.root.DeepSeekAvailability
		if avail.Checked && (!avail.BinaryResolved || !avail.NodeSupported) {
			reason := "当前宿主机未检测到可用的 DeepSeek Harness (`dsh`) 可执行文件，或 Node.js 版本低于 24.9.0。"
			if errText := strings.TrimSpace(avail.ErrorMessage); errText != "" {
				reason = fmt.Sprintf("DeepSeek Harness (dsh) 当前不可用：%s", errText)
			}
			issue := profileIssueMetadataForBackend(agentproto.BackendDeepSeek)
			issue.CommandID = control.FeishuCommandMode
			issue.SlashCommand = "/mode"
			issue.ProfileID = s.surfaceProfileIDForBackend(surface, agentproto.BackendDeepSeek)
			issue.ProfileName = issue.ProfileID
			issue.Reason = reason
			return issue, false
		}
		if len(s.root.DeepSeekProfiles) == 0 {
			return surfaceProfileDriftIssue{}, true
		}
		profileID := s.surfaceProfileIDForBackend(surface, agentproto.BackendDeepSeek)
		profile, ok := s.resolveDeepSeekProfileSelection(profileID)
		return validateResolvedCatalogProfile(agentproto.BackendDeepSeek, "DeepSeek Profile", profileID, ok, profile.ID, func() string { return deepSeekProfileDisplayName(profile) }, profile.Available, func() string { return deepSeekProfileUnavailableReasonText(profile) })
	default:
		if len(s.root.CodexProfiles) == 0 {
			return surfaceProfileDriftIssue{}, true
		}
		profileID := s.surfaceProfileIDForBackend(surface, agentproto.BackendCodex)
		profile, ok := s.resolveCodexProfileSelection(profileID)
		return validateResolvedCatalogProfile(agentproto.BackendCodex, "Codex Profile", profileID, ok, profile.ID, func() string { return codexProfileDisplayName(profile) }, profile.Available, func() string { return codexProfileUnavailableReasonText(profile) })
	}
}

func validateResolvedCatalogProfile(
	backend agentproto.Backend,
	entityLabel string,
	profileID string,
	ok bool,
	resolvedID string,
	displayName func() string,
	available bool,
	unavailableReason func() string,
) (surfaceProfileDriftIssue, bool) {
	meta := profileIssueMetadataForBackend(backend)
	if !ok {
		meta.ProfileID = profileID
		meta.ProfileName = profileID
		meta.Missing = true
		meta.Reason = fmt.Sprintf("%s %s 已不存在。", entityLabel, profileID)
		return meta, false
	}
	if !available {
		display := displayName()
		meta.ProfileID = resolvedID
		meta.ProfileName = display
		meta.Reason = fmt.Sprintf("%s %s 当前不可用：%s", entityLabel, display, unavailableReason())
		return meta, false
	}
	return surfaceProfileDriftIssue{}, true
}

func claudeProfileDisplayName(profile state.ClaudeProfileRecord) string {
	if name := strings.TrimSpace(profile.Name); name != "" {
		return name
	}
	return strings.TrimSpace(profile.ID)
}

func profileIssueMetadataForBackend(backend agentproto.Backend) surfaceProfileDriftIssue {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendClaude:
		return surfaceProfileDriftIssue{
			Backend:      agentproto.BackendClaude,
			CommandID:    control.FeishuCommandClaudeProfile,
			SlashCommand: "/claudeprofile",
			BackendLabel: "Claude",
		}
	case agentproto.BackendOpenCode:
		return surfaceProfileDriftIssue{
			Backend:      agentproto.BackendOpenCode,
			CommandID:    control.FeishuCommandOpenCodeProfile,
			SlashCommand: "/opencodeprofile",
			BackendLabel: "OpenCode",
		}
	case agentproto.BackendAntigravity:
		return surfaceProfileDriftIssue{
			Backend:      agentproto.BackendAntigravity,
			CommandID:    control.FeishuCommandAntigravityProfile,
			SlashCommand: "/antigravityprofile",
			BackendLabel: "Antigravity",
		}
	case agentproto.BackendDeepSeek:
		return surfaceProfileDriftIssue{
			Backend:      agentproto.BackendDeepSeek,
			CommandID:    control.FeishuCommandDeepSeekProfile,
			SlashCommand: "/deepseekprofile",
			BackendLabel: "DeepSeek Harness",
		}
	default:
		return surfaceProfileDriftIssue{
			Backend:      agentproto.BackendCodex,
			CommandID:    control.FeishuCommandCodexProfile,
			SlashCommand: "/codexprofile",
			BackendLabel: "Codex",
		}
	}
}

func (s *Service) availableProfileOptionsForBackend(backend agentproto.Backend) []control.CommandCatalogFormFieldOption {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendClaude:
		return s.claudeProfileCommandOptionsForSelection(false)
	case agentproto.BackendOpenCode:
		return s.openCodeProfileCommandOptionsForSelection(false)
	case agentproto.BackendAntigravity:
		return s.antigravityProfileCommandOptionsForSelection(false)
	case agentproto.BackendDeepSeek:
		return s.deepSeekProfileCommandOptionsForSelection(false)
	default:
		return s.codexProfileCommandOptions(false)
	}
}

func (s *Service) profileRepairEvents(surface *state.SurfaceConsoleRecord, issue surfaceProfileDriftIssue, leadText, noticeCode, noticeTitle string) []eventcontract.Event {
	if surface == nil {
		return nil
	}
	if issue.CommandID == "" {
		meta := profileIssueMetadataForBackend(issue.Backend)
		issue.Backend = meta.Backend
		issue.CommandID = meta.CommandID
		issue.SlashCommand = meta.SlashCommand
		issue.BackendLabel = meta.BackendLabel
	}
	isModeRepair := issue.CommandID == control.FeishuCommandMode
	var availableOptions []control.CommandCatalogFormFieldOption
	if !isModeRepair {
		availableOptions = s.availableProfileOptionsForBackend(issue.Backend)
	}
	hasRepairOptions := isModeRepair || len(availableOptions) > 0
	reasonLine := strings.TrimSpace(leadText) + strings.TrimSpace(issue.Reason)
	if noticeCode == "" {
		noticeCode = "profile_repair_required"
	}
	if noticeTitle == "" {
		noticeTitle = "需要切换配置"
	}
	if surfaceFeishuRoomID(surface) != "" {
		guide := fmt.Sprintf("请在和机器人的私聊中使用 `%s` 重新选择可用配置。", issue.SlashCommand)
		if !hasRepairOptions {
			guide = fmt.Sprintf("当前没有可用的 %s 配置。请先在 Web 管理页面（`/admin/`）或本机 CLI 完成配置后再重试。", issue.BackendLabel)
		}
		text := reasonLine
		if guide != "" {
			if text != "" {
				text += "\n"
			}
			text += guide
		}
		return []eventcontract.Event{surfaceEventFromPayload(surface, eventcontract.NoticePayload{Notice: control.Notice{
			Code:  noticeCode,
			Title: noticeTitle,
			Text:  text,
		}}, eventcontract.EventMeta{})}
	}

	view := s.buildConfigCommandView(surface, issue.CommandID)
	if view.Config == nil {
		return []eventcontract.Event{surfaceEventFromPayload(surface, eventcontract.NoticePayload{Notice: control.Notice{
			Code:  noticeCode,
			Title: noticeTitle,
			Text:  reasonLine,
		}}, eventcontract.EventMeta{})}
	}
	view.Config.CatalogBackend = issue.Backend
	view.Config.CatalogVariantID = control.FeishuCommandVariantIDForContext(
		view.Config.CatalogFamilyID,
		control.CatalogContext{ProductMode: string(state.ProductModeNormal), Backend: issue.Backend},
	)
	if isModeRepair {
		view.Config.Sealed = false
		view.Config.StatusKind = "warning"
		view.Config.StatusText = fmt.Sprintf("%s\n请在下方下拉列表中选择其他运行模式，或在 Web 管理页面（`/admin/`）完成配置后重试。", reasonLine)
	} else {
		view.Config.FormOptions = availableOptions
		view.Config.FormDefaultValue = ""
		if strings.TrimSpace(issue.ProfileID) != "" {
			view.Config.CurrentValue = issue.ProfileID
		}
		if len(availableOptions) == 0 {
			view.Config.Sealed = true
			view.Config.StatusKind = "error"
			view.Config.StatusText = fmt.Sprintf("%s\n当前没有可用的 %s 配置。请到 Web 管理页面（`/admin/`）或本机 CLI 完成配置后再试。", reasonLine, issue.BackendLabel)
		} else {
			view.Config.Sealed = false
			view.Config.StatusKind = "warning"
			view.Config.StatusText = fmt.Sprintf("%s\n请在下方下拉列表中直接选择可用配置。", reasonLine)
		}
	}
	page := control.NormalizeFeishuPageView(s.commandPageFromView(surface, view))
	if strings.TrimSpace(noticeTitle) != "" {
		page.Title = strings.TrimSpace(noticeTitle)
	}
	if view.Config.Sealed || strings.HasPrefix(strings.TrimSpace(noticeCode), "headless_restore_") {
		page.ThemeKey = "error"
	} else {
		page.ThemeKey = "approval"
	}
	return []eventcontract.Event{surfaceEventFromPayload(surface, eventcontract.PagePayload{
		View:    page,
		Context: s.buildFeishuPageContextFromView(surface, page),
	}, eventcontract.EventMeta{})}
}

func (s *Service) headlessProfileDispatchGate(surface *state.SurfaceConsoleRecord) []eventcontract.Event {
	if s == nil || surface == nil || !s.surfaceIsHeadless(surface) {
		return nil
	}
	backend := s.surfaceBackend(surface)
	issue, ok := s.validateSurfaceProfileForBackend(surface, backend)
	if ok {
		return nil
	}
	return s.profileRepairEvents(surface, issue, "", "profile_repair_required", "当前配置不可用")
}

func (s *Service) persistDroppedPromptOverrides(surface *state.SurfaceConsoleRecord, backend agentproto.Backend, guard promptOverrideGuardResult) bool {
	if s == nil || surface == nil || (!guard.DroppedModel && !guard.DroppedReasoning) {
		return false
	}
	if s.botCapabilitySettingsInvalid(surface) {
		return false
	}
	targetBackend := agentproto.NormalizeBackend(agentproto.Backend(xutil.FirstNonEmpty(string(guard.Backend), string(backend))))
	droppedModel := strings.TrimSpace(guard.Model)
	droppedEffort := strings.TrimSpace(guard.ReasoningEffort)
	changed := false
	mutateOverride := func(current *state.ModelConfigRecord) {
		if current == nil {
			return
		}
		if guard.DroppedModel && strings.TrimSpace(current.Model) != "" {
			if droppedModel == "" || strings.EqualFold(strings.TrimSpace(current.Model), droppedModel) {
				current.Model = ""
				changed = true
			}
		}
		if guard.DroppedReasoning && strings.TrimSpace(current.ReasoningEffort) != "" {
			if droppedEffort == "" || strings.EqualFold(strings.TrimSpace(current.ReasoningEffort), droppedEffort) {
				current.ReasoningEffort = ""
				changed = true
			}
		}
	}
	s.applySurfaceCapabilityLifecycleMutation(surface, func(record *state.BotCapabilitySettingsRecord) {
		if agentproto.NormalizeBackend(record.Backend) != targetBackend {
			return
		}
		override := record.PromptOverride
		mutateOverride(&override)
		record.PromptOverride = state.NormalizePromptOverrideForBackend(targetBackend, compactPromptOverrideForBackend(targetBackend, override))
	}, func(local *state.SurfaceConsoleRecord) {
		if agentproto.NormalizeBackend(s.surfaceBackend(local)) != targetBackend {
			return
		}
		override := local.PromptOverride
		mutateOverride(&override)
		local.PromptOverride = state.NormalizePromptOverrideForBackend(targetBackend, compactPromptOverrideForBackend(targetBackend, override))
	})
	if changed && targetBackend == agentproto.BackendClaude {
		s.persistCurrentClaudeWorkspaceProfileSnapshot(surface)
	}
	return changed
}

func (s *Service) effectiveSurfacePromptOverrideForGuard(surface *state.SurfaceConsoleRecord) state.ModelConfigRecord {
	if surface == nil {
		return state.ModelConfigRecord{}
	}
	if s != nil && s.root != nil {
		if settings := state.EffectiveSurfaceCapabilitySettings(s.root, surface); settings.Source == state.SurfaceCapabilitySettingsSourceBot {
			return settings.PromptOverride
		}
	}
	return surface.PromptOverride
}

func (s *Service) reconcileSurfacesOnModelCatalogUpdated(inst *state.InstanceRecord) []eventcontract.Event {
	if s == nil || s.root == nil || inst == nil {
		return nil
	}
	instanceID := strings.TrimSpace(inst.InstanceID)
	if instanceID == "" {
		return nil
	}
	var events []eventcontract.Event
	for _, surface := range s.root.Surfaces {
		if surface == nil || strings.TrimSpace(surface.AttachedInstanceID) != instanceID {
			continue
		}
		override := s.effectiveSurfacePromptOverrideForGuard(surface)
		if strings.TrimSpace(override.Model) == "" && strings.TrimSpace(override.ReasoningEffort) == "" {
			continue
		}
		dispatchPlan := agentproto.DefaultPromptDispatchPlanForExecutionThread(strings.TrimSpace(surface.SelectedThreadID))
		_, guard := s.sanitizePromptOverridesForDispatch(surface, dispatchPlan, override)
		if !guard.DroppedModel && !guard.DroppedReasoning {
			continue
		}
		backend := s.promptConfigBackend(inst, surface)
		s.persistDroppedPromptOverrides(surface, backend, guard)
		if guard.DroppedModel {
			events = append(events, s.modelOverrideGuardNoticeEvent(surface, guard))
		}
		if guard.DroppedReasoning {
			events = append(events, s.modelReasoningGuardNoticeEvent(surface, guard))
		}
	}
	return events
}

// BuildAutoRestoreRepairEvents upgrades terminal auto-restore failures for profile
// unavailability or missing workspace into an interactive repair card in DM (or
// read-only DM/primary-bot guidance in Feishu group chats), while preserving canonical
// failure copy. Returns nil for non-repairable failure codes.
func (s *Service) BuildAutoRestoreRepairEvents(surfaceID, failureCode string) []eventcontract.Event {
	if s == nil || s.root == nil {
		return nil
	}
	surface := s.root.Surfaces[strings.TrimSpace(surfaceID)]
	if surface == nil {
		return nil
	}
	code := strings.TrimSpace(failureCode)
	canonical := headlessRestoreFailureNotice(code)
	if canonical == nil {
		return nil
	}
	if code == "headless_restore_workspace_missing" {
		noticeCopy := *canonical
		if surfaceFeishuRoomID(surface) != "" {
			room := s.ensureFeishuRoomContextForSurface(surface)
			if primaryBotStateForSurface(surface, room) != control.CatalogPrimaryBotStateCurrent {
				noticeCopy.Text = strings.TrimSpace(noticeCopy.Text) + "\n当前机器人不是本群主机器人，请让群内主机器人发送 `/list` 重新选择工作区。"
				return []eventcontract.Event{surfaceEventFromPayload(surface, eventcontract.NoticePayload{Notice: noticeCopy}, eventcontract.EventMeta{})}
			}
		}
		noticeCopy.ActionBackend = s.surfaceBackend(surface)
		noticeCopy.ActionButtons = []control.CommandCatalogButton{{
			Label:       "选择工作区",
			Kind:        control.CommandCatalogButtonAction,
			CommandID:   control.FeishuCommandList,
			CommandText: "/list",
			Style:       "primary",
		}}
		return []eventcontract.Event{surfaceEventFromPayload(surface, eventcontract.NoticePayload{Notice: noticeCopy}, eventcontract.EventMeta{})}
	}

	profileBackend, isProfileFailure := isAutoRestoreProfileFailureCode(code)
	if !isProfileFailure {
		return nil
	}
	backend := s.surfaceBackend(surface)
	if profileBackend != "" {
		backend = profileBackend
	}
	issue, valid := s.validateSurfaceProfileForBackend(surface, backend)
	if valid {
		meta := profileIssueMetadataForBackend(backend)
		issue = meta
		issue.ProfileID = s.surfaceProfileIDForBackend(surface, backend)
		issue.Reason = canonical.Text
	} else if !strings.Contains(issue.Reason, canonical.Text) {
		issue.Reason = canonical.Text + "\n" + issue.Reason
	}
	return s.profileRepairEvents(surface, issue, "", canonical.Code, canonical.Title)
}
