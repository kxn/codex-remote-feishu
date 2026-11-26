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

func (s *Service) maybeRestartAntigravityHeadlessForPrompt(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, override state.ModelConfigRecord, workspaceHint string) ([]eventcontract.Event, bool) {
	if surface == nil || inst == nil || !isHeadlessInstance(inst) {
		return nil, false
	}
	if state.EffectiveInstanceBackend(inst) != agentproto.BackendAntigravity {
		return nil, false
	}
	desired := s.headlessLaunchContractWithOverride(surface, override)
	if desired.Backend != agentproto.BackendAntigravity {
		return nil, false
	}
	current := state.HeadlessLaunchContractFromInstance(inst)
	if antigravityLaunchContractMatches(current, desired) {
		return nil, false
	}
	workspaceKey := state.ResolveHeadlessResumeWorkspaceKey(xutil.FirstNonEmpty(s.surfaceCurrentWorkspaceKey(surface), inst.WorkspaceKey, inst.WorkspaceRoot), workspaceHint)
	attempt := s.buildCurrentHeadlessResumeAttempt(surface, workspaceKey, desired.Backend)
	if normalizeWorkspaceClaimKey(attempt.WorkspaceKey) == "" {
		return notice(surface, "antigravity_access_restart_workspace_missing", "当前无法确定 Antigravity headless 的工作区，暂时不能自动切换执行权限。"), true
	}
	return s.startAntigravityPromptDispatchRestart(surface, inst, attempt, desired), true
}

func antigravityLaunchContractMatches(current, desired state.HeadlessLaunchContract) bool {
	current = state.NormalizeHeadlessLaunchContract(current)
	desired = state.NormalizeHeadlessLaunchContract(desired)
	if current.Backend != agentproto.BackendAntigravity || desired.Backend != agentproto.BackendAntigravity {
		return false
	}
	// Only toggling `full_access` alters the CLI launch flag (`--dangerously-skip-permissions`).
	// `confirm`, `accept_edits`, `auto`, and `plan` switch dynamically via ACP configOptions.
	return state.AntigravityLaunchUsesSkipPermissions(current.AntigravityRuntimeAccessMode) ==
		state.AntigravityLaunchUsesSkipPermissions(desired.AntigravityRuntimeAccessMode)
}

func (s *Service) startAntigravityPromptDispatchRestart(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, attempt SurfaceResumeAttempt, launchContract state.HeadlessLaunchContract) []eventcontract.Event {
	if surface == nil || inst == nil {
		return nil
	}
	launchContract = state.NormalizeHeadlessLaunchContract(launchContract)
	if launchContract.Backend != agentproto.BackendAntigravity {
		return nil
	}
	workspaceKey := normalizeWorkspaceClaimKey(attempt.WorkspaceKey)
	if workspaceKey == "" {
		return nil
	}
	threadCWD := strings.TrimSpace(xutil.FirstNonEmpty(attempt.ThreadCWD, workspaceKey))

	s.nextHeadlessID++
	instanceID := fmt.Sprintf("inst-headless-prompt-restart-%d-%d", s.now().UnixNano(), s.nextHeadlessID)
	pending := &state.HeadlessLaunchRecord{
		InstanceID:                   instanceID,
		ThreadID:                     strings.TrimSpace(attempt.ThreadID),
		ThreadTitle:                  strings.TrimSpace(attempt.ThreadTitle),
		WorkspaceKey:                 workspaceKey,
		ThreadCWD:                    threadCWD,
		Backend:                      launchContract.Backend,
		AntigravityRuntimeAccessMode: launchContract.AntigravityRuntimeAccessMode,
		RequestedAt:                  s.now(),
		ExpiresAt:                    s.now().Add(s.config.HeadlessLaunchWait),
		Status:                       state.HeadlessLaunchStarting,
		Purpose:                      state.HeadlessLaunchPurposePromptDispatchRestart,
		PrepareNewThread:             attempt.PrepareNewThread,
		SourceInstanceID:             inst.InstanceID,
	}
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
				Code:  "antigravity_runtime_restarting",
				Title: "正在切换执行权限",
				Text:  "当前 Antigravity 实例正在按下一条消息需要的执行权限重新准备；完成后会自动继续发送。",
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
				return command
			}(),
		},
	}
}
