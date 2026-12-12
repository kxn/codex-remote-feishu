package orchestrator

import (
	"fmt"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type headlessPreflightSpec struct {
	Backend              agentproto.Backend
	MatchesContract      func(current, desired state.HeadlessLaunchContract) bool
	MissingWorkspaceCode string
	MissingWorkspaceText string
	RestartNoticeCode    string
	RestartNoticeTitle   string
	RestartNoticeText    string
	BeforeStart          func(s *Service, surface *state.SurfaceConsoleRecord)
}

var headlessPreflightSpecs = map[agentproto.Backend]headlessPreflightSpec{
	agentproto.BackendClaude: {
		Backend: agentproto.BackendClaude,
		MatchesContract: func(current, desired state.HeadlessLaunchContract) bool {
			return current == desired
		},
		MissingWorkspaceCode: "claude_reasoning_restart_workspace_missing",
		MissingWorkspaceText: "当前无法确定 Claude headless 的工作区，暂时不能自动切换推理强度。",
		RestartNoticeCode:    "claude_runtime_restarting",
		RestartNoticeTitle:   "正在切换推理强度",
		RestartNoticeText:    "当前 Claude 实例正在按下一条消息需要的推理强度重新准备；完成后会自动继续发送。",
		BeforeStart: func(s *Service, surface *state.SurfaceConsoleRecord) {
			s.persistCurrentClaudeWorkspaceProfileSnapshot(surface)
		},
	},
	agentproto.BackendOpenCode: {
		Backend:              agentproto.BackendOpenCode,
		MatchesContract:      openCodeLaunchContractMatches,
		MissingWorkspaceCode: "opencode_access_restart_workspace_missing",
		MissingWorkspaceText: "当前无法确定 OpenCode headless 的工作区，暂时不能自动切换执行权限。",
		RestartNoticeCode:    "opencode_runtime_restarting",
		RestartNoticeTitle:   "正在切换执行权限",
		RestartNoticeText:    "当前 OpenCode 实例正在按下一条消息需要的执行权限重新准备；完成后会自动继续发送。",
	},
	agentproto.BackendAntigravity: {
		Backend:              agentproto.BackendAntigravity,
		MatchesContract:      antigravityLaunchContractMatches,
		MissingWorkspaceCode: "antigravity_access_restart_workspace_missing",
		MissingWorkspaceText: "当前无法确定 Antigravity headless 的工作区，暂时不能自动切换执行权限。",
		RestartNoticeCode:    "antigravity_runtime_restarting",
		RestartNoticeTitle:   "正在切换执行权限",
		RestartNoticeText:    "当前 Antigravity 实例正在按下一条消息需要的执行权限重新准备；完成后会自动继续发送。",
	},
	agentproto.BackendDeepSeek: {
		Backend:              agentproto.BackendDeepSeek,
		MatchesContract:      deepSeekLaunchContractMatches,
		MissingWorkspaceCode: "deepseek_access_restart_workspace_missing",
		MissingWorkspaceText: "当前无法确定 DeepSeek Harness headless 的工作区，暂时不能自动切换执行权限。",
		RestartNoticeCode:    "deepseek_runtime_restarting",
		RestartNoticeTitle:   "正在切换执行权限",
		RestartNoticeText:    "当前 DeepSeek Harness 实例正在按下一条消息需要的执行权限重新准备；完成后会自动继续发送。",
	},
}

func deepSeekLaunchContractMatches(current, desired state.HeadlessLaunchContract) bool {
	current = state.NormalizeHeadlessLaunchContract(current)
	desired = state.NormalizeHeadlessLaunchContract(desired)
	if current.Backend != agentproto.BackendDeepSeek || desired.Backend != agentproto.BackendDeepSeek {
		return false
	}
	if state.NormalizeDeepSeekProfileID(current.DeepSeekProfileID) != state.NormalizeDeepSeekProfileID(desired.DeepSeekProfileID) {
		return false
	}
	desiredAccess := state.NormalizeDeepSeekRuntimeAccessMode(desired.DeepSeekRuntimeAccessMode)
	return state.NormalizeDeepSeekRuntimeAccessMode(current.DeepSeekRuntimeAccessMode) == desiredAccess
}

func openCodeLaunchContractMatches(current, desired state.HeadlessLaunchContract) bool {
	current = state.NormalizeHeadlessLaunchContract(current)
	desired = state.NormalizeHeadlessLaunchContract(desired)
	if current.Backend != agentproto.BackendOpenCode || desired.Backend != agentproto.BackendOpenCode {
		return false
	}
	if state.NormalizeOpenCodeProfileID(current.OpenCodeProfileID) != state.NormalizeOpenCodeProfileID(desired.OpenCodeProfileID) {
		return false
	}
	if desiredRef := state.NormalizeOpenCodeAdmissionRef(desired.OpenCodeAdmissionRef); desiredRef != nil {
		currentRef := state.NormalizeOpenCodeAdmissionRef(current.OpenCodeAdmissionRef)
		if currentRef == nil || *currentRef != *desiredRef {
			return false
		}
	}
	desiredAccess := state.NormalizeOpenCodeRuntimeAccessMode(desired.OpenCodeRuntimeAccessMode)
	return state.NormalizeOpenCodeRuntimeAccessMode(current.OpenCodeRuntimeAccessMode) == desiredAccess
}

func antigravityLaunchContractMatches(current, desired state.HeadlessLaunchContract) bool {
	current = state.NormalizeHeadlessLaunchContract(current)
	desired = state.NormalizeHeadlessLaunchContract(desired)
	if current.Backend != agentproto.BackendAntigravity || desired.Backend != agentproto.BackendAntigravity {
		return false
	}
	if state.NormalizeAntigravityProfileID(current.AntigravityProfileID) != state.NormalizeAntigravityProfileID(desired.AntigravityProfileID) {
		return false
	}
	// Only toggling `full_access` alters the CLI launch flag (`--dangerously-skip-permissions`).
	// `confirm`, `accept_edits`, `auto`, and `plan` switch dynamically via ACP configOptions.
	return state.AntigravityLaunchUsesSkipPermissions(current.AntigravityRuntimeAccessMode) ==
		state.AntigravityLaunchUsesSkipPermissions(desired.AntigravityRuntimeAccessMode)
}

func remoteLaunchContractMatches(backend agentproto.Backend, current, desired state.HeadlessLaunchContract) bool {
	current = state.NormalizeHeadlessLaunchContract(current)
	desired = state.NormalizeHeadlessLaunchContract(desired)
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendCodex:
		return true
	case agentproto.BackendClaude:
		return state.NormalizeClaudeReasoningEffort(current.ClaudeReasoningEffort) == state.NormalizeClaudeReasoningEffort(desired.ClaudeReasoningEffort)
	case agentproto.BackendOpenCode:
		return state.NormalizeOpenCodeRuntimeAccessMode(current.OpenCodeRuntimeAccessMode) == state.NormalizeOpenCodeRuntimeAccessMode(desired.OpenCodeRuntimeAccessMode)
	case agentproto.BackendAntigravity:
		return state.AntigravityLaunchUsesSkipPermissions(current.AntigravityRuntimeAccessMode) ==
			state.AntigravityLaunchUsesSkipPermissions(desired.AntigravityRuntimeAccessMode)
	case agentproto.BackendDeepSeek:
		return state.NormalizeDeepSeekRuntimeAccessMode(current.DeepSeekRuntimeAccessMode) == state.NormalizeDeepSeekRuntimeAccessMode(desired.DeepSeekRuntimeAccessMode)
	default:
		return true
	}
}

func (s *Service) maybeRestartHeadlessForPrompt(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, override state.ModelConfigRecord, workspaceHint string) ([]eventcontract.Event, bool) {
	if surface == nil || inst == nil || !isHeadlessInstance(inst) {
		return nil, false
	}
	backend := state.EffectiveInstanceBackend(inst)
	spec, ok := headlessPreflightSpecs[backend]
	if !ok {
		return nil, false
	}
	desired := s.headlessLaunchContractWithOverride(surface, override)
	if desired.Backend != spec.Backend {
		return nil, false
	}
	current := state.HeadlessLaunchContractFromInstance(inst)
	if state.InstanceIsRemote(inst) {
		if remoteLaunchContractMatches(backend, current, desired) {
			return nil, false
		}
	} else if spec.MatchesContract(current, desired) {
		return nil, false
	}
	workspaceKey := state.ResolveHeadlessResumeWorkspaceKey(xutil.FirstNonEmpty(s.surfaceCurrentWorkspaceKey(surface), inst.WorkspaceKey, inst.WorkspaceRoot), workspaceHint)
	attempt := s.buildCurrentHeadlessResumeAttempt(surface, workspaceKey, desired.Backend)
	if normalizeWorkspaceClaimKey(attempt.WorkspaceKey) == "" {
		return notice(surface, spec.MissingWorkspaceCode, spec.MissingWorkspaceText), true
	}
	return s.startPromptDispatchRestart(surface, inst, attempt, desired, spec), true
}

func headlessLaunchRecordFromContract(
	instanceID string,
	attempt SurfaceResumeAttempt,
	workspaceKey string,
	threadCWD string,
	requestedAt time.Time,
	expiresAt time.Time,
	purpose state.HeadlessLaunchPurpose,
	sourceInstanceID string,
	contract state.HeadlessLaunchContract,
) *state.HeadlessLaunchRecord {
	contract = state.NormalizeHeadlessLaunchContract(contract)
	return &state.HeadlessLaunchRecord{
		InstanceID:                   instanceID,
		ThreadID:                     strings.TrimSpace(attempt.ThreadID),
		ThreadTitle:                  strings.TrimSpace(attempt.ThreadTitle),
		WorkspaceKey:                 workspaceKey,
		ThreadCWD:                    threadCWD,
		Backend:                      contract.Backend,
		CodexProfileID:               contract.CodexProfileID,
		CodexAdmissionRef:            state.NormalizeCodexAdmissionRef(contract.CodexAdmissionRef),
		CodexConnectionContract:      state.CloneCodexConnectionContract(contract.CodexConnectionContract),
		CodexThreadPolicy:            state.CloneCodexThreadPolicy(contract.CodexThreadPolicy),
		ClaudeProfileID:              contract.ClaudeProfileID,
		ClaudeReasoningEffort:        contract.ClaudeReasoningEffort,
		OpenCodeProfileID:            contract.OpenCodeProfileID,
		OpenCodeAdmissionRef:         state.NormalizeOpenCodeAdmissionRef(contract.OpenCodeAdmissionRef),
		OpenCodeRuntimeAccessMode:    contract.OpenCodeRuntimeAccessMode,
		AntigravityProfileID:         contract.AntigravityProfileID,
		AntigravityRuntimeAccessMode: contract.AntigravityRuntimeAccessMode,
		DeepSeekProfileID:            contract.DeepSeekProfileID,
		DeepSeekRuntimeAccessMode:    contract.DeepSeekRuntimeAccessMode,
		RequestedAt:                  requestedAt,
		ExpiresAt:                    expiresAt,
		Status:                       state.HeadlessLaunchStarting,
		Purpose:                      purpose,
		PrepareNewThread:             attempt.PrepareNewThread,
		SourceInstanceID:             sourceInstanceID,
	}
}

func (s *Service) startPromptDispatchRestart(
	surface *state.SurfaceConsoleRecord,
	inst *state.InstanceRecord,
	attempt SurfaceResumeAttempt,
	launchContract state.HeadlessLaunchContract,
	spec headlessPreflightSpec,
) []eventcontract.Event {
	if surface == nil || inst == nil {
		return nil
	}
	launchContract = state.NormalizeHeadlessLaunchContract(launchContract)
	if launchContract.Backend != spec.Backend {
		return nil
	}
	workspaceKey := normalizeWorkspaceClaimKey(attempt.WorkspaceKey)
	if workspaceKey == "" {
		return nil
	}
	threadCWD := strings.TrimSpace(xutil.FirstNonEmpty(attempt.ThreadCWD, workspaceKey))

	if spec.BeforeStart != nil {
		spec.BeforeStart(s, surface)
	}
	s.nextHeadlessID++
	instanceID := fmt.Sprintf("inst-headless-prompt-restart-%d-%d", s.now().UnixNano(), s.nextHeadlessID)
	now := s.now()
	pending := headlessLaunchRecordFromContract(
		instanceID,
		attempt,
		workspaceKey,
		threadCWD,
		now,
		now.Add(s.config.HeadlessLaunchWait),
		state.HeadlessLaunchPurposePromptDispatchRestart,
		inst.InstanceID,
		launchContract,
	)
	if !s.claimWorkspace(surface, workspaceKey) {
		return notice(surface, "workspace_busy", "目标 workspace 当前已被其他飞书会话接管，请等待对方 /detach。")
	}
	if !s.enterPromptDispatchRestartPendingRoute(surface, workspaceKey) {
		return notice(surface, "workspace_busy", "目标 workspace 当前已被其他飞书会话接管，请等待对方 /detach。")
	}
	s.adoptSurfacePendingHeadlessLaunch(surface, pending)

	return []eventcontract.Event{
		{
			Kind:             eventcontract.KindNotice,
			SurfaceSessionID: surface.SurfaceSessionID,
			Notice: &control.Notice{
				Code:  spec.RestartNoticeCode,
				Title: spec.RestartNoticeTitle,
				Text:  spec.RestartNoticeText,
			},
		},
		{
			Kind:             eventcontract.KindDaemonCommand,
			SurfaceSessionID: surface.SurfaceSessionID,
			DaemonCommand: &control.DaemonCommand{
				Kind:             control.DaemonCommandKillHeadless,
				SurfaceSessionID: surface.SurfaceSessionID,
				InstanceID:       inst.InstanceID,
				ThreadID:         strings.TrimSpace(attempt.ThreadID),
				ThreadTitle:      strings.TrimSpace(attempt.ThreadTitle),
				WorkspaceKey:     workspaceKey,
				ThreadCWD:        threadCWD,
				NodeID:           state.InstanceNodeID(inst),
			},
		},
		{
			Kind:             eventcontract.KindDaemonCommand,
			SurfaceSessionID: surface.SurfaceSessionID,
			DaemonCommand: func() *control.DaemonCommand {
				command := &control.DaemonCommand{
					Kind:             control.DaemonCommandStartHeadless,
					SurfaceSessionID: surface.SurfaceSessionID,
					InstanceID:       instanceID,
					ThreadID:         strings.TrimSpace(attempt.ThreadID),
					ThreadTitle:      strings.TrimSpace(attempt.ThreadTitle),
					WorkspaceKey:     workspaceKey,
					ThreadCWD:        threadCWD,
				}
				s.applyHeadlessLaunchContract(command, launchContract)
				s.populateDaemonCommandNodeAndPreferences(surface, command)
				return command
			}(),
		},
	}
}
