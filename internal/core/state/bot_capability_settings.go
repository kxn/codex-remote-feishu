package state

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
)

const (
	SurfaceCapabilitySettingsSourceSurface = "surface"
	SurfaceCapabilitySettingsSourceBot     = "bot"
	SurfaceCapabilitySettingsSourceInvalid = "invalid"

	teamLocalNodeID           = "node:local"
	BotNodeLockModeFlexible   = "flexible"
	BotNodeLockModePinned     = "pinned"
	BotRemoteModelNodeLocal   = "node_local"
	BotRemoteModelHubDispatch = "hub_dispatch"
)

type BotCapabilitySettingsLookupStatus string

const (
	BotCapabilitySettingsLookupNotApplicable BotCapabilitySettingsLookupStatus = "not_applicable"
	BotCapabilitySettingsLookupAbsent        BotCapabilitySettingsLookupStatus = "absent"
	BotCapabilitySettingsLookupValid         BotCapabilitySettingsLookupStatus = "valid"
	BotCapabilitySettingsLookupInvalid       BotCapabilitySettingsLookupStatus = "invalid"
)

func BotCapabilitySettingsKey(gatewayID string) string {
	gatewayID = strings.TrimSpace(gatewayID)
	if gatewayID == "" {
		return ""
	}
	return "feishu:gateway:" + gatewayID
}

func NormalizeBotCapabilitySettingsRecord(record BotCapabilitySettingsRecord) (BotCapabilitySettingsRecord, bool) {
	record.GatewayID = strings.TrimSpace(record.GatewayID)
	if record.GatewayID == "" {
		return BotCapabilitySettingsRecord{}, false
	}
	record.CodexProfileID = NormalizeDesiredCodexProfileID(record.CodexProfileID)
	record = CanonicalizeBotCapabilityProfileSelection(record)
	codexProfileID := record.CodexProfileID
	claudeProfileID := NormalizeDesiredClaudeProfileID(record.ClaudeProfileID)
	openCodeProfileID := NormalizeDesiredOpenCodeProfileID(record.OpenCodeProfileID)
	antigravityProfileID := NormalizeDesiredAntigravityProfileID(record.AntigravityProfileID)
	deepSeekProfileID := NormalizeDesiredDeepSeekProfileID(record.DeepSeekProfileID)
	contract := NormalizeSurfaceBackendContract(SurfaceBackendContract{
		ProductMode:          record.ProductMode,
		Backend:              record.Backend,
		CodexProfileID:       codexProfileID,
		ClaudeProfileID:      claudeProfileID,
		OpenCodeProfileID:    openCodeProfileID,
		AntigravityProfileID: antigravityProfileID,
		DeepSeekProfileID:    deepSeekProfileID,
	})
	record.ProductMode = contract.ProductMode
	record.Backend = contract.Backend
	record.CodexProfileID = codexProfileID
	record.ClaudeProfileID = claudeProfileID
	record.OpenCodeProfileID = openCodeProfileID
	record.AntigravityProfileID = antigravityProfileID
	record.DeepSeekProfileID = deepSeekProfileID
	record.NodeID = NormalizeBotNodeID(record.NodeID)
	record.NodeLockMode = NormalizeBotNodeLockMode(record.NodeLockMode)
	record.RemoteModelSource = NormalizeBotRemoteModelSource(record.RemoteModelSource)
	record.RemoteLocalProfileName = strings.TrimSpace(record.RemoteLocalProfileName)
	record.RemoteHubProviderID = strings.TrimSpace(record.RemoteHubProviderID)
	record.RemoteHubModel = strings.TrimSpace(record.RemoteHubModel)
	record.DesiredAccessMode = NormalizeDesiredAccessMode(record.DesiredAccessMode)
	record.DesiredReasoningEffort = NormalizePreferredReasoningEffort(record.DesiredReasoningEffort)
	record.CodexPromptOverride = NormalizePromptOverrideForBackend(agentproto.BackendCodex, record.CodexPromptOverride)
	record.CodexLivePromptOverride = NormalizePromptOverrideForBackend(agentproto.BackendCodexLive, record.CodexLivePromptOverride)
	record.ClaudePromptOverride = NormalizePromptOverrideForBackend(agentproto.BackendClaude, record.ClaudePromptOverride)
	record.OpenCodePromptOverride = NormalizePromptOverrideForBackend(agentproto.BackendOpenCode, record.OpenCodePromptOverride)
	record.AntigravityPromptOverride = NormalizePromptOverrideForBackend(agentproto.BackendAntigravity, record.AntigravityPromptOverride)
	record.DeepSeekPromptOverride = NormalizePromptOverrideForBackend(agentproto.BackendDeepSeek, record.DeepSeekPromptOverride)
	activeOverride := NormalizePromptOverrideForBackend(record.Backend, record.PromptOverride)
	if BotBackendPromptOverride(record, record.Backend) == (ModelConfigRecord{}) && activeOverride != (ModelConfigRecord{}) {
		SetBotBackendPromptOverride(&record, record.Backend, activeOverride)
	}
	record.PromptOverride = BotBackendPromptOverride(record, record.Backend)
	record.PlanMode, record.PlanModeOverrideSet = NormalizePlanOverrideForBackend(record.Backend, record.PlanMode, record.PlanModeOverrideSet)
	record.UpdatedBy = strings.TrimSpace(record.UpdatedBy)
	if !record.UpdatedAt.IsZero() {
		record.UpdatedAt = record.UpdatedAt.UTC()
	}
	return record, true
}

func CanonicalizeBotCapabilityProfileSelection(record BotCapabilitySettingsRecord) BotCapabilitySettingsRecord {
	record.CodexProfileID = strings.TrimSpace(record.CodexProfileID)
	if record.CodexProfileID == "" {
		record.CodexProfileID = CodexProfileIDFromLegacyProviderID(record.LegacyCodexProviderID)
	}
	record.CodexProfileID = NormalizeDesiredCodexProfileID(record.CodexProfileID)
	record.LegacyCodexProviderID = ""
	return record
}

func NormalizeModelConfigRecord(record ModelConfigRecord) ModelConfigRecord {
	record.Model = strings.TrimSpace(record.Model)
	record.ReasoningEffort = NormalizeReasoningEffort(record.ReasoningEffort)
	record.AccessMode = agentproto.NormalizeAccessMode(record.AccessMode)
	return record
}

func BotBackendPromptOverride(record BotCapabilitySettingsRecord, backend agentproto.Backend) ModelConfigRecord {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendCodexLive:
		return NormalizePromptOverrideForBackend(agentproto.BackendCodexLive, record.CodexLivePromptOverride)
	case agentproto.BackendClaude:
		return NormalizePromptOverrideForBackend(agentproto.BackendClaude, record.ClaudePromptOverride)
	case agentproto.BackendOpenCode:
		return NormalizePromptOverrideForBackend(agentproto.BackendOpenCode, record.OpenCodePromptOverride)
	case agentproto.BackendAntigravity:
		return NormalizePromptOverrideForBackend(agentproto.BackendAntigravity, record.AntigravityPromptOverride)
	case agentproto.BackendDeepSeek:
		return NormalizePromptOverrideForBackend(agentproto.BackendDeepSeek, record.DeepSeekPromptOverride)
	default:
		return NormalizePromptOverrideForBackend(agentproto.BackendCodex, record.CodexPromptOverride)
	}
}

func SetBotBackendPromptOverride(record *BotCapabilitySettingsRecord, backend agentproto.Backend, override ModelConfigRecord) {
	if record == nil {
		return
	}
	normalizedBackend := agentproto.NormalizeBackend(backend)
	normalizedOverride := NormalizePromptOverrideForBackend(normalizedBackend, override)
	switch normalizedBackend {
	case agentproto.BackendCodexLive:
		record.CodexLivePromptOverride = normalizedOverride
	case agentproto.BackendClaude:
		record.ClaudePromptOverride = normalizedOverride
	case agentproto.BackendOpenCode:
		record.OpenCodePromptOverride = normalizedOverride
	case agentproto.BackendAntigravity:
		record.AntigravityPromptOverride = normalizedOverride
	case agentproto.BackendDeepSeek:
		record.DeepSeekPromptOverride = normalizedOverride
	default:
		record.CodexPromptOverride = normalizedOverride
	}
	if agentproto.NormalizeBackend(record.Backend) == normalizedBackend {
		record.PromptOverride = normalizedOverride
	}
}

func BackendAcceptsFeishuPromptOverrides(backend agentproto.Backend) bool {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendOpenCode:
		return false
	default:
		return true
	}
}

func DefaultEffectiveAccessModeForBackend(backend agentproto.Backend) string {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendCodexLive, agentproto.BackendOpenCode, agentproto.BackendAntigravity, agentproto.BackendDeepSeek:
		return ""
	default:
		return agentproto.AccessModeFullAccess
	}
}

func NormalizePromptOverrideForBackend(backend agentproto.Backend, record ModelConfigRecord) ModelConfigRecord {
	rawAccessMode := record.AccessMode
	record = NormalizeModelConfigRecord(record)
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendOpenCode:
		return ModelConfigRecord{
			ReasoningEffort: NormalizeOpenCodeReasoningEffort(record.ReasoningEffort),
			AccessMode:      NormalizeOpenCodeRuntimeAccessMode(rawAccessMode),
		}
	case agentproto.BackendAntigravity:
		return ModelConfigRecord{
			Model:           strings.TrimSpace(record.Model),
			ReasoningEffort: NormalizeAntigravityReasoningEffort(record.ReasoningEffort),
			AccessMode:      NormalizeAntigravityRuntimeAccessMode(rawAccessMode),
		}
	case agentproto.BackendDeepSeek:
		return ModelConfigRecord{
			Model:           strings.TrimSpace(record.Model),
			ReasoningEffort: NormalizeDeepSeekReasoningEffort(record.ReasoningEffort),
			AccessMode:      NormalizeDeepSeekRuntimeAccessMode(rawAccessMode),
		}
	case agentproto.BackendClaude:
		record.ReasoningEffort = NormalizeClaudeReasoningEffort(record.ReasoningEffort)
	}
	if record.AccessMode == agentproto.AccessModeAuto {
		record.AccessMode = ""
	}
	return record
}

func BackendAcceptsFeishuPlanOverride(backend agentproto.Backend) bool {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendOpenCode:
		return true
	default:
		return true
	}
}

func NormalizePlanOverrideForBackend(backend agentproto.Backend, plan PlanModeSetting, overrideSet bool) (PlanModeSetting, bool) {
	plan = NormalizePlanModeSetting(plan)
	if !BackendAcceptsFeishuPlanOverride(backend) {
		return PlanModeSettingOff, false
	}
	return plan, overrideSet
}

func BotCapabilitySettingsContract(record BotCapabilitySettingsRecord) SurfaceBackendContract {
	normalized, ok := NormalizeBotCapabilitySettingsRecord(record)
	if !ok {
		return HeadlessCodexSurfaceBackendContract("")
	}
	return NormalizeSurfaceBackendContract(SurfaceBackendContract{
		ProductMode:          normalized.ProductMode,
		Backend:              normalized.Backend,
		CodexProfileID:       normalized.CodexProfileID,
		ClaudeProfileID:      normalized.ClaudeProfileID,
		OpenCodeProfileID:    normalized.OpenCodeProfileID,
		AntigravityProfileID: normalized.AntigravityProfileID,
		DeepSeekProfileID:    normalized.DeepSeekProfileID,
	})
}

func EffectiveSurfaceCapabilitySettings(root *Root, surface *SurfaceConsoleRecord) SurfaceCapabilitySettings {
	record, status := LookupSurfaceBotCapabilitySettings(root, surface)
	if status == BotCapabilitySettingsLookupValid {
		contract := BotCapabilitySettingsContract(record)
		promptOverride := NormalizePromptOverrideForBackend(contract.Backend, record.PromptOverride)
		// access/plan 是会话级设置：飞书 surface 用自己的字段，bot record 只提供
		// model/reasoning 等机器人级默认。
		accessMode := ""
		planMode := PlanModeSettingOff
		planModeOverrideSet := false
		if surface != nil {
			accessMode = strings.TrimSpace(surface.PromptOverride.AccessMode)
			planMode = surface.PlanMode
			planModeOverrideSet = surface.PlanModeOverrideSet
		}
		promptOverride.AccessMode = accessMode
		promptOverride = NormalizePromptOverrideForBackend(contract.Backend, promptOverride)
		planMode, planModeOverrideSet = NormalizePlanOverrideForBackend(contract.Backend, planMode, planModeOverrideSet)
		return SurfaceCapabilitySettings{
			Contract:            contract,
			PromptOverride:      promptOverride,
			PlanMode:            planMode,
			PlanModeOverrideSet: planModeOverrideSet,
			Source:              SurfaceCapabilitySettingsSourceBot,
		}
	}
	if status == BotCapabilitySettingsLookupInvalid {
		return SurfaceCapabilitySettings{Source: SurfaceCapabilitySettingsSourceInvalid}
	}
	if surface == nil {
		return SurfaceCapabilitySettings{
			Contract: HeadlessCodexSurfaceBackendContract(""),
			Source:   SurfaceCapabilitySettingsSourceSurface,
		}
	}
	contract := SurfaceDesiredBackendContract(surface)
	planMode, planModeOverrideSet := NormalizePlanOverrideForBackend(contract.Backend, surface.PlanMode, surface.PlanModeOverrideSet)
	return SurfaceCapabilitySettings{
		Contract:            contract,
		PromptOverride:      NormalizePromptOverrideForBackend(contract.Backend, surface.PromptOverride),
		PlanMode:            planMode,
		PlanModeOverrideSet: planModeOverrideSet,
		Source:              SurfaceCapabilitySettingsSourceSurface,
	}
}

func LookupSurfaceBotCapabilitySettings(root *Root, surface *SurfaceConsoleRecord) (BotCapabilitySettingsRecord, BotCapabilitySettingsLookupStatus) {
	if root == nil || surface == nil || !SurfaceUsesBotCapabilitySettings(surface) {
		return BotCapabilitySettingsRecord{}, BotCapabilitySettingsLookupNotApplicable
	}
	key := BotCapabilitySettingsKey(surface.GatewayID)
	if key == "" {
		return BotCapabilitySettingsRecord{}, BotCapabilitySettingsLookupNotApplicable
	}
	record, ok := root.BotCapabilitySettings[key]
	if !ok {
		return BotCapabilitySettingsRecord{}, BotCapabilitySettingsLookupAbsent
	}
	record, ok = NormalizeBotCapabilitySettingsRecord(record)
	if !ok {
		return BotCapabilitySettingsRecord{}, BotCapabilitySettingsLookupInvalid
	}
	if BotCapabilitySettingsKey(record.GatewayID) != key {
		return BotCapabilitySettingsRecord{}, BotCapabilitySettingsLookupInvalid
	}
	return record, BotCapabilitySettingsLookupValid
}

func SurfaceUsesBotCapabilitySettings(surface *SurfaceConsoleRecord) bool {
	if surface == nil || strings.TrimSpace(surface.ChatID) == "" {
		return false
	}
	if surface.Platform != "" && surface.Platform != "feishu" {
		return false
	}
	ref, ok := feishuidentity.ParseSurfaceRef(surface.SurfaceSessionID)
	return ok && ref.GatewayID == strings.TrimSpace(surface.GatewayID) && (ref.IsUser() || ref.IsChat())
}

func NormalizeBotNodeID(v string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return ""
	}
	if strings.EqualFold(trimmed, "local") || strings.EqualFold(trimmed, teamLocalNodeID) {
		return teamLocalNodeID
	}
	return trimmed
}

func EffectiveBotNodeID(record BotCapabilitySettingsRecord) string {
	if normalized := NormalizeBotNodeID(record.NodeID); normalized != "" {
		return normalized
	}
	return teamLocalNodeID
}

func NormalizeBotNodeLockMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return ""
	case BotNodeLockModePinned:
		return BotNodeLockModePinned
	case BotNodeLockModeFlexible:
		return BotNodeLockModeFlexible
	default:
		return ""
	}
}

func EffectiveBotNodeLockMode(record BotCapabilitySettingsRecord) string {
	if NormalizeBotNodeLockMode(record.NodeLockMode) == BotNodeLockModePinned {
		return BotNodeLockModePinned
	}
	return BotNodeLockModeFlexible
}

func NormalizeBotRemoteModelSource(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return ""
	case BotRemoteModelHubDispatch:
		return BotRemoteModelHubDispatch
	case BotRemoteModelNodeLocal:
		return BotRemoteModelNodeLocal
	default:
		return ""
	}
}

func EffectiveBotRemoteModelSource(record BotCapabilitySettingsRecord) string {
	if NormalizeBotRemoteModelSource(record.RemoteModelSource) == BotRemoteModelHubDispatch {
		return BotRemoteModelHubDispatch
	}
	return BotRemoteModelNodeLocal
}
