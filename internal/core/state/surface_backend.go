package state

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type SurfaceBackendContract struct {
	ProductMode          ProductMode
	Backend              agentproto.Backend
	CodexProfileID       string
	ClaudeProfileID      string
	OpenCodeProfileID    string
	AntigravityProfileID string
	DeepSeekProfileID    string
}

type InstanceBackendContract struct {
	Backend              agentproto.Backend
	CodexProfileID       string
	ClaudeProfileID      string
	OpenCodeProfileID    string
	AntigravityProfileID string
	DeepSeekProfileID    string
}

type HeadlessLaunchContract struct {
	Backend                      agentproto.Backend
	CodexProfileID               string
	CodexAdmissionRef            *CodexAdmissionRef
	CodexConnectionContract      *CodexConnectionContract
	CodexThreadPolicy            *CodexThreadPolicy
	ClaudeProfileID              string
	ClaudeReasoningEffort        string
	OpenCodeProfileID            string
	OpenCodeAdmissionRef         *OpenCodeAdmissionRef
	OpenCodeRuntimeAccessMode    string
	AntigravityProfileID         string
	AntigravityRuntimeAccessMode string
	DeepSeekProfileID            string
	DeepSeekRuntimeAccessMode    string
}

func VSCodeSurfaceBackendContract() SurfaceBackendContract {
	return SurfaceBackendContract{
		ProductMode: ProductModeVSCode,
		Backend:     agentproto.BackendCodex,
	}
}

func HeadlessCodexSurfaceBackendContract(profileID string) SurfaceBackendContract {
	return SurfaceBackendContract{
		ProductMode:    ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: NormalizeDesiredCodexProfileID(profileID),
	}
}

func HeadlessClaudeSurfaceBackendContract(profileID string) SurfaceBackendContract {
	return SurfaceBackendContract{
		ProductMode:     ProductModeNormal,
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: NormalizeDesiredClaudeProfileID(profileID),
	}
}

func HeadlessOpenCodeSurfaceBackendContract(profileID string) SurfaceBackendContract {
	return SurfaceBackendContract{
		ProductMode:       ProductModeNormal,
		Backend:           agentproto.BackendOpenCode,
		OpenCodeProfileID: NormalizeDesiredOpenCodeProfileID(profileID),
	}
}

func HeadlessAntigravitySurfaceBackendContract(profileIDs ...string) SurfaceBackendContract {
	profileID := ""
	if len(profileIDs) > 0 {
		profileID = profileIDs[0]
	}
	return SurfaceBackendContract{
		ProductMode:          ProductModeNormal,
		Backend:              agentproto.BackendAntigravity,
		AntigravityProfileID: NormalizeDesiredAntigravityProfileID(profileID),
	}
}

func HeadlessDeepSeekSurfaceBackendContract(profileID string) SurfaceBackendContract {
	return SurfaceBackendContract{
		ProductMode:       ProductModeNormal,
		Backend:           agentproto.BackendDeepSeek,
		DeepSeekProfileID: NormalizeDesiredDeepSeekProfileID(profileID),
	}
}

func PersistedSurfaceBackendContract(mode ProductMode, backend agentproto.Backend, codexProfileID, claudeProfileID, openCodeProfileID string, extraProfileIDs ...string) SurfaceBackendContract {
	mode = NormalizeProductMode(mode)
	codexProfileID = strings.TrimSpace(codexProfileID)
	claudeProfileID = strings.TrimSpace(claudeProfileID)
	openCodeProfileID = strings.TrimSpace(openCodeProfileID)
	deepSeekProfileID := ""
	antigravityProfileID := ""
	if len(extraProfileIDs) > 0 {
		deepSeekProfileID = strings.TrimSpace(extraProfileIDs[0])
	}
	if len(extraProfileIDs) > 1 {
		antigravityProfileID = strings.TrimSpace(extraProfileIDs[1])
	}
	normalizedBackend := agentproto.NormalizeBackend(backend)
	if IsHeadlessProductMode(mode) &&
		claudeProfileID != "" &&
		(strings.TrimSpace(string(backend)) == "" ||
			(normalizedBackend == agentproto.BackendCodex && codexProfileID == "")) {
		return HeadlessClaudeSurfaceBackendContract(claudeProfileID)
	}
	return NormalizeSurfaceBackendContract(SurfaceBackendContract{
		ProductMode:          mode,
		Backend:              backend,
		CodexProfileID:       codexProfileID,
		ClaudeProfileID:      claudeProfileID,
		OpenCodeProfileID:    openCodeProfileID,
		AntigravityProfileID: antigravityProfileID,
		DeepSeekProfileID:    deepSeekProfileID,
	})
}

func CodexInstanceBackendContract(profileID string) InstanceBackendContract {
	return InstanceBackendContract{
		Backend:        agentproto.BackendCodex,
		CodexProfileID: NormalizeCodexProfileID(profileID),
	}
}

func ClaudeInstanceBackendContract(profileID string) InstanceBackendContract {
	return InstanceBackendContract{
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: NormalizeClaudeProfileID(profileID),
	}
}

func OpenCodeInstanceBackendContract(profileID string) InstanceBackendContract {
	return InstanceBackendContract{
		Backend:           agentproto.BackendOpenCode,
		OpenCodeProfileID: NormalizeOpenCodeProfileID(profileID),
	}
}

func AntigravityInstanceBackendContract(profileIDs ...string) InstanceBackendContract {
	profileID := ""
	if len(profileIDs) > 0 {
		profileID = profileIDs[0]
	}
	return InstanceBackendContract{
		Backend:              agentproto.BackendAntigravity,
		AntigravityProfileID: NormalizeAntigravityProfileID(profileID),
	}
}

func DeepSeekInstanceBackendContract(profileID string) InstanceBackendContract {
	return InstanceBackendContract{
		Backend:           agentproto.BackendDeepSeek,
		DeepSeekProfileID: NormalizeDeepSeekProfileID(profileID),
	}
}

func HeadlessCodexLaunchContract(profileID string) HeadlessLaunchContract {
	return HeadlessLaunchContract{
		Backend:        agentproto.BackendCodex,
		CodexProfileID: NormalizeCodexProfileID(profileID),
	}
}

func HeadlessClaudeLaunchContract(profileID, reasoningEffort string) HeadlessLaunchContract {
	return HeadlessLaunchContract{
		Backend:               agentproto.BackendClaude,
		ClaudeProfileID:       NormalizeClaudeProfileID(profileID),
		ClaudeReasoningEffort: NormalizeClaudeReasoningEffort(reasoningEffort),
	}
}

func HeadlessOpenCodeLaunchContract(profileID string, runtimeAccessMode ...string) HeadlessLaunchContract {
	accessMode := ""
	if len(runtimeAccessMode) != 0 {
		accessMode = NormalizeOpenCodeRuntimeAccessMode(runtimeAccessMode[0])
	}
	return HeadlessLaunchContract{
		Backend:                   agentproto.BackendOpenCode,
		OpenCodeProfileID:         NormalizeOpenCodeProfileID(profileID),
		OpenCodeRuntimeAccessMode: accessMode,
	}
}

func HeadlessAntigravityLaunchContract(runtimeAccessMode ...string) HeadlessLaunchContract {
	return HeadlessAntigravityLaunchContractWithProfile("", runtimeAccessMode...)
}

func HeadlessAntigravityLaunchContractWithProfile(profileID string, runtimeAccessMode ...string) HeadlessLaunchContract {
	accessMode := ""
	if len(runtimeAccessMode) != 0 {
		accessMode = NormalizeAntigravityRuntimeAccessMode(runtimeAccessMode[0])
	}
	return HeadlessLaunchContract{
		Backend:                      agentproto.BackendAntigravity,
		AntigravityProfileID:         NormalizeAntigravityProfileID(profileID),
		AntigravityRuntimeAccessMode: accessMode,
	}
}

func HeadlessDeepSeekLaunchContract(profileID string, runtimeAccessMode ...string) HeadlessLaunchContract {
	accessMode := ""
	if len(runtimeAccessMode) != 0 {
		accessMode = NormalizeDeepSeekRuntimeAccessMode(runtimeAccessMode[0])
	}
	return HeadlessLaunchContract{
		Backend:                   agentproto.BackendDeepSeek,
		DeepSeekProfileID:         NormalizeDeepSeekProfileID(profileID),
		DeepSeekRuntimeAccessMode: accessMode,
	}
}

func NormalizeHeadlessBackend(backend agentproto.Backend) agentproto.Backend {
	return agentproto.NormalizeBackend(backend)
}

func NormalizeSurfaceBackend(mode ProductMode, backend agentproto.Backend) agentproto.Backend {
	if !IsHeadlessProductMode(mode) {
		return agentproto.BackendCodex
	}
	return NormalizeHeadlessBackend(backend)
}

func NormalizeSurfaceBackendContract(contract SurfaceBackendContract) SurfaceBackendContract {
	contract.ProductMode = NormalizeProductMode(contract.ProductMode)
	if !IsHeadlessProductMode(contract.ProductMode) {
		return VSCodeSurfaceBackendContract()
	}
	switch NormalizeHeadlessBackend(contract.Backend) {
	case agentproto.BackendClaude:
		return HeadlessClaudeSurfaceBackendContract(contract.ClaudeProfileID)
	case agentproto.BackendOpenCode:
		return HeadlessOpenCodeSurfaceBackendContract(contract.OpenCodeProfileID)
	case agentproto.BackendAntigravity:
		return HeadlessAntigravitySurfaceBackendContract(contract.AntigravityProfileID)
	case agentproto.BackendDeepSeek:
		return HeadlessDeepSeekSurfaceBackendContract(contract.DeepSeekProfileID)
	default:
		return HeadlessCodexSurfaceBackendContract(contract.CodexProfileID)
	}
}

func SurfaceDesiredBackendContract(surface *SurfaceConsoleRecord) SurfaceBackendContract {
	if surface == nil {
		return HeadlessCodexSurfaceBackendContract("")
	}
	return NormalizeSurfaceBackendContract(SurfaceBackendContract{
		ProductMode:          surface.ProductMode,
		Backend:              surface.Backend,
		CodexProfileID:       surface.CodexProfileID,
		ClaudeProfileID:      surface.ClaudeProfileID,
		OpenCodeProfileID:    surface.OpenCodeProfileID,
		AntigravityProfileID: surface.AntigravityProfileID,
		DeepSeekProfileID:    surface.DeepSeekProfileID,
	})
}

func NormalizeObservedInstanceBackendContract(contract InstanceBackendContract) InstanceBackendContract {
	contract.Backend = NormalizeHeadlessBackend(contract.Backend)
	switch contract.Backend {
	case agentproto.BackendClaude:
		return ClaudeInstanceBackendContract(contract.ClaudeProfileID)
	case agentproto.BackendOpenCode:
		return OpenCodeInstanceBackendContract(contract.OpenCodeProfileID)
	case agentproto.BackendAntigravity:
		return AntigravityInstanceBackendContract(contract.AntigravityProfileID)
	case agentproto.BackendDeepSeek:
		return DeepSeekInstanceBackendContract(contract.DeepSeekProfileID)
	default:
		return CodexInstanceBackendContract(contract.CodexProfileID)
	}
}

func ObservedInstanceBackendContract(inst *InstanceRecord) InstanceBackendContract {
	if inst == nil {
		return NormalizeObservedInstanceBackendContract(InstanceBackendContract{})
	}
	return NormalizeObservedInstanceBackendContract(InstanceBackendContract{
		Backend:              inst.Backend,
		CodexProfileID:       inst.CodexProfileID,
		ClaudeProfileID:      inst.ClaudeProfileID,
		OpenCodeProfileID:    inst.OpenCodeProfileID,
		AntigravityProfileID: inst.AntigravityProfileID,
		DeepSeekProfileID:    inst.DeepSeekProfileID,
	})
}

func NormalizeHeadlessLaunchContract(contract HeadlessLaunchContract) HeadlessLaunchContract {
	contract.Backend = NormalizeHeadlessBackend(contract.Backend)
	switch contract.Backend {
	case agentproto.BackendClaude:
		return HeadlessClaudeLaunchContract(contract.ClaudeProfileID, contract.ClaudeReasoningEffort)
	case agentproto.BackendOpenCode:
		normalized := HeadlessOpenCodeLaunchContract(contract.OpenCodeProfileID, contract.OpenCodeRuntimeAccessMode)
		normalized.OpenCodeAdmissionRef = NormalizeOpenCodeAdmissionRef(contract.OpenCodeAdmissionRef)
		return normalized
	case agentproto.BackendAntigravity:
		return HeadlessAntigravityLaunchContractWithProfile(contract.AntigravityProfileID, contract.AntigravityRuntimeAccessMode)
	case agentproto.BackendDeepSeek:
		return HeadlessDeepSeekLaunchContract(contract.DeepSeekProfileID, contract.DeepSeekRuntimeAccessMode)
	default:
		normalized := HeadlessCodexLaunchContract(contract.CodexProfileID)
		normalized.CodexAdmissionRef = NormalizeCodexAdmissionRef(contract.CodexAdmissionRef)
		normalized.CodexConnectionContract = CloneCodexConnectionContract(contract.CodexConnectionContract)
		normalized.CodexThreadPolicy = CloneCodexThreadPolicy(contract.CodexThreadPolicy)
		return normalized
	}
}

func HeadlessLaunchContractFromSurface(surface *SurfaceConsoleRecord) HeadlessLaunchContract {
	desired := SurfaceDesiredBackendContract(surface)
	reasoning := ""
	if surface != nil {
		reasoning = surface.PromptOverride.ReasoningEffort
	}
	if desired.Backend == agentproto.BackendClaude {
		return HeadlessClaudeLaunchContract(EffectiveSurfaceClaudeProfileID(desired), reasoning)
	}
	if desired.Backend == agentproto.BackendOpenCode {
		accessMode := ""
		if surface != nil {
			accessMode = surface.PromptOverride.AccessMode
		}
		launch := HeadlessOpenCodeLaunchContract(EffectiveSurfaceOpenCodeProfileID(desired), accessMode)
		if surface != nil {
			launch.OpenCodeAdmissionRef = NormalizeOpenCodeAdmissionRef(surface.OpenCodeAdmissionRef)
		}
		return NormalizeHeadlessLaunchContract(launch)
	}
	if desired.Backend == agentproto.BackendAntigravity {
		accessMode := ""
		if surface != nil {
			accessMode = surface.PromptOverride.AccessMode
		}
		return HeadlessAntigravityLaunchContractWithProfile(EffectiveSurfaceAntigravityProfileID(desired), accessMode)
	}
	if desired.Backend == agentproto.BackendDeepSeek {
		accessMode := ""
		if surface != nil {
			accessMode = surface.PromptOverride.AccessMode
		}
		return HeadlessDeepSeekLaunchContract(EffectiveSurfaceDeepSeekProfileID(desired), accessMode)
	}
	return HeadlessCodexLaunchContract(EffectiveSurfaceCodexProfileID(desired))
}

func HeadlessLaunchContractFromPending(pending *HeadlessLaunchRecord) HeadlessLaunchContract {
	if pending == nil {
		return NormalizeHeadlessLaunchContract(HeadlessLaunchContract{})
	}
	return NormalizeHeadlessLaunchContract(HeadlessLaunchContract{
		Backend:                      pending.Backend,
		CodexProfileID:               pending.CodexProfileID,
		CodexAdmissionRef:            pending.CodexAdmissionRef,
		CodexConnectionContract:      pending.CodexConnectionContract,
		CodexThreadPolicy:            pending.CodexThreadPolicy,
		ClaudeProfileID:              pending.ClaudeProfileID,
		ClaudeReasoningEffort:        pending.ClaudeReasoningEffort,
		OpenCodeProfileID:            pending.OpenCodeProfileID,
		OpenCodeAdmissionRef:         pending.OpenCodeAdmissionRef,
		OpenCodeRuntimeAccessMode:    pending.OpenCodeRuntimeAccessMode,
		AntigravityProfileID:         pending.AntigravityProfileID,
		AntigravityRuntimeAccessMode: pending.AntigravityRuntimeAccessMode,
		DeepSeekProfileID:            pending.DeepSeekProfileID,
		DeepSeekRuntimeAccessMode:    pending.DeepSeekRuntimeAccessMode,
	})
}

func HeadlessLaunchContractFromInstance(inst *InstanceRecord) HeadlessLaunchContract {
	if inst == nil {
		return NormalizeHeadlessLaunchContract(HeadlessLaunchContract{})
	}
	return NormalizeHeadlessLaunchContract(HeadlessLaunchContract{
		Backend:                      inst.Backend,
		CodexProfileID:               inst.CodexProfileID,
		CodexAdmissionRef:            inst.CodexAdmissionRef,
		CodexConnectionContract:      inst.CodexConnectionContract,
		CodexThreadPolicy:            inst.CodexThreadPolicy,
		ClaudeProfileID:              inst.ClaudeProfileID,
		ClaudeReasoningEffort:        inst.ClaudeReasoningEffort,
		OpenCodeProfileID:            inst.OpenCodeProfileID,
		OpenCodeAdmissionRef:         inst.OpenCodeAdmissionRef,
		OpenCodeRuntimeAccessMode:    inst.OpenCodeRuntimeAccessMode,
		AntigravityProfileID:         inst.AntigravityProfileID,
		AntigravityRuntimeAccessMode: inst.AntigravityRuntimeAccessMode,
		DeepSeekProfileID:            inst.DeepSeekProfileID,
		DeepSeekRuntimeAccessMode:    inst.DeepSeekRuntimeAccessMode,
	})
}

func NormalizeOpenCodeRuntimeAccessMode(value string) string {
	switch agentproto.NormalizeAccessMode(value) {
	case agentproto.AccessModeFullAccess:
		return agentproto.AccessModeFullAccess
	case agentproto.AccessModeConfirm:
		return agentproto.AccessModeConfirm
	default:
		return ""
	}
}

func NormalizeAntigravityRuntimeAccessMode(value string) string {
	switch agentproto.NormalizeAccessMode(value) {
	case agentproto.AccessModeFullAccess:
		return agentproto.AccessModeFullAccess
	case agentproto.AccessModeAcceptEdits:
		return agentproto.AccessModeAcceptEdits
	case agentproto.AccessModeAuto:
		return agentproto.AccessModeAuto
	case agentproto.AccessModeConfirm:
		return agentproto.AccessModeConfirm
	default:
		if strings.EqualFold(strings.TrimSpace(value), "plan") {
			return "plan"
		}
		return ""
	}
}

func AntigravityLaunchUsesSkipPermissions(value string) bool {
	return NormalizeAntigravityRuntimeAccessMode(value) == agentproto.AccessModeFullAccess
}

func NormalizeDeepSeekRuntimeAccessMode(value string) string {
	switch agentproto.NormalizeAccessMode(value) {
	case agentproto.AccessModeFullAccess:
		return agentproto.AccessModeFullAccess
	case agentproto.AccessModeConfirm:
		return agentproto.AccessModeConfirm
	default:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "plan", "read-only", "read_only", "readonly":
			return "plan"
		}
		return ""
	}
}

func DeepSeekLaunchUsesFullAccess(value string) bool {
	return NormalizeDeepSeekRuntimeAccessMode(value) == agentproto.AccessModeFullAccess
}

func EffectiveSurfaceCodexProfileID(contract SurfaceBackendContract) string {
	contract = NormalizeSurfaceBackendContract(contract)
	if !IsHeadlessProductMode(contract.ProductMode) || contract.Backend != agentproto.BackendCodex {
		return ""
	}
	if strings.TrimSpace(contract.CodexProfileID) == "" {
		return DefaultCodexProfileID
	}
	return NormalizeCodexProfileID(contract.CodexProfileID)
}

func EffectiveSurfaceClaudeProfileID(contract SurfaceBackendContract) string {
	contract = NormalizeSurfaceBackendContract(contract)
	if !IsHeadlessProductMode(contract.ProductMode) || contract.Backend != agentproto.BackendClaude {
		return ""
	}
	if strings.TrimSpace(contract.ClaudeProfileID) == "" {
		return DefaultClaudeProfileID
	}
	return NormalizeClaudeProfileID(contract.ClaudeProfileID)
}

func EffectiveSurfaceOpenCodeProfileID(contract SurfaceBackendContract) string {
	contract = NormalizeSurfaceBackendContract(contract)
	if !IsHeadlessProductMode(contract.ProductMode) || contract.Backend != agentproto.BackendOpenCode {
		return ""
	}
	if strings.TrimSpace(contract.OpenCodeProfileID) == "" {
		return DefaultOpenCodeProfileID
	}
	return NormalizeOpenCodeProfileID(contract.OpenCodeProfileID)
}

func EffectiveSurfaceAntigravityProfileID(contract SurfaceBackendContract) string {
	contract = NormalizeSurfaceBackendContract(contract)
	if !IsHeadlessProductMode(contract.ProductMode) || contract.Backend != agentproto.BackendAntigravity {
		return ""
	}
	if strings.TrimSpace(contract.AntigravityProfileID) == "" {
		return DefaultAntigravityProfileID
	}
	return NormalizeAntigravityProfileID(contract.AntigravityProfileID)
}

func EffectiveSurfaceDeepSeekProfileID(contract SurfaceBackendContract) string {
	contract = NormalizeSurfaceBackendContract(contract)
	if !IsHeadlessProductMode(contract.ProductMode) || contract.Backend != agentproto.BackendDeepSeek {
		return ""
	}
	if strings.TrimSpace(contract.DeepSeekProfileID) == "" {
		return DefaultDeepSeekProfileID
	}
	return NormalizeDeepSeekProfileID(contract.DeepSeekProfileID)
}

func EffectiveSurfaceBackend(surface *SurfaceConsoleRecord, inst *InstanceRecord) agentproto.Backend {
	desired := SurfaceDesiredBackendContract(surface)
	if !IsHeadlessProductMode(desired.ProductMode) {
		return agentproto.BackendCodex
	}
	if inst != nil {
		return NormalizeSurfaceBackend(desired.ProductMode, EffectiveInstanceBackend(inst))
	}
	return desired.Backend
}

func NormalizeDesiredCodexProfileID(profileID string) string {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		return ""
	}
	return NormalizeCodexProfileID(profileID)
}

func NormalizeDesiredClaudeProfileID(profileID string) string {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		return ""
	}
	return NormalizeClaudeProfileID(profileID)
}

func NormalizeOpenCodeProfileID(profileID string) string {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" || strings.EqualFold(profileID, "default") {
		return DefaultOpenCodeProfileID
	}
	return profileID
}

func NormalizeDesiredOpenCodeProfileID(profileID string) string {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		return ""
	}
	return NormalizeOpenCodeProfileID(profileID)
}

func NormalizeAntigravityProfileID(profileID string) string {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" || strings.EqualFold(profileID, "default") {
		return DefaultAntigravityProfileID
	}
	return profileID
}

func NormalizeDesiredAntigravityProfileID(profileID string) string {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		return ""
	}
	return NormalizeAntigravityProfileID(profileID)
}

func NormalizeDeepSeekProfileID(profileID string) string {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" || strings.EqualFold(profileID, "default") {
		return DefaultDeepSeekProfileID
	}
	return profileID
}

func NormalizeDesiredDeepSeekProfileID(profileID string) string {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		return ""
	}
	return NormalizeDeepSeekProfileID(profileID)
}

func NormalizeBackendProfileID(backend agentproto.Backend, profileID string) string {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendClaude:
		return NormalizeClaudeProfileID(profileID)
	case agentproto.BackendOpenCode:
		return NormalizeOpenCodeProfileID(profileID)
	case agentproto.BackendAntigravity:
		return NormalizeAntigravityProfileID(profileID)
	case agentproto.BackendDeepSeek:
		return NormalizeDeepSeekProfileID(profileID)
	default:
		return NormalizeCodexProfileID(profileID)
	}
}

func IsDefaultBackendProfileID(backend agentproto.Backend, profileID string) bool {
	if strings.TrimSpace(profileID) == "" {
		return true
	}
	normalizedBackend := agentproto.NormalizeBackend(backend)
	return NormalizeBackendProfileID(normalizedBackend, profileID) == NormalizeBackendProfileID(normalizedBackend, "")
}

func IsTeamSurfaceID(surfaceID string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(surfaceID))
	return strings.HasPrefix(trimmed, "team:") || strings.HasPrefix(trimmed, "team-")
}

// SurfaceModeAlias projects the stored runtime shape + backend pair back to the
// current user-visible mode names.
func SurfaceModeAlias(mode ProductMode, backend agentproto.Backend) string {
	if !IsHeadlessProductMode(mode) {
		return string(ProductModeVSCode)
	}
	switch NormalizeHeadlessBackend(backend) {
	case agentproto.BackendClaude:
		return "claude"
	case agentproto.BackendOpenCode:
		return "opencode"
	case agentproto.BackendAntigravity:
		return "antigravity"
	case agentproto.BackendDeepSeek:
		return "deepseek"
	default:
		return "codex"
	}
}
