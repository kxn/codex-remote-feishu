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

func (s *Service) attachWorkspace(surface *state.SurfaceConsoleRecord, workspaceKey string) []eventcontract.Event {
	return s.attachWorkspaceWithOptions(surface, workspaceKey, attachWorkspaceOptions{})
}

func (s *Service) attachWorkspaceWithOptions(surface *state.SurfaceConsoleRecord, workspaceKey string, options attachWorkspaceOptions) []eventcontract.Event {
	workspaceKey = normalizeWorkspaceClaimKey(workspaceKey)
	if workspaceKey == "" {
		return notice(surface, "workspace_not_found", "目标工作区不存在。请重新发送 /list。")
	}
	currentWorkspace := s.surfaceCurrentWorkspaceKey(surface)
	if surface.AttachedInstanceID != "" && currentWorkspace == workspaceKey {
		return notice(surface, "workspace_already_attached", fmt.Sprintf("当前已接管工作区：%s。", workspaceKey))
	}
	if surface.AttachedInstanceID != "" && currentWorkspace != "" && currentWorkspace != workspaceKey {
		if blocked := s.blockFreshThreadAttach(surface, options.OverlayCleanup); blocked != nil {
			return blocked
		}
	}
	if owner := s.workspaceBusyOwnerForSurface(surface, workspaceKey); owner != nil {
		return notice(surface, "workspace_busy", "目标 workspace 当前已被其他飞书会话接管，请等待对方 /detach。")
	}
	s.persistCurrentClaudeWorkspaceProfileSnapshot(surface)

	resolution := s.resolveWorkspaceContract(surface, workspaceKey, s.surfaceBackend(surface))
	inst := (*state.InstanceRecord)(nil)
	switch resolution.Mode {
	case contractResolutionAttachVisible, contractResolutionReuseManaged:
		inst = resolution.Instance
	case contractResolutionUnavailable:
		return notice(surface, xutil.FirstNonEmpty(strings.TrimSpace(resolution.NoticeCode), "workspace_instance_busy"), xutil.FirstNonEmpty(strings.TrimSpace(resolution.NoticeText), "目标工作区当前暂时不可接管，请稍后重试。"))
	default:
		if len(s.workspaceOnlineInstances(workspaceKey)) == 0 {
			return notice(surface, "workspace_not_found", "目标工作区已失效，请重新发送 /list。")
		}
		if resolution.IncompatibleSeen {
			return notice(surface, "workspace_contract_mismatch", "目标工作区当前只有不符合当前配置的实例，不能直接接管。请切换配置后再试，或从会话恢复路径进入。")
		}
		return notice(surface, "workspace_instance_busy", "目标工作区当前暂时不可接管，请稍后重试。")
	}
	if blocked := s.prepareFeishuRoomWorkspaceChange(surface, workspaceKey); blocked != nil {
		return blocked
	}

	events := s.prepareSurfaceForExecutionReattachWithOverlayCleanup(surface, options.OverlayCleanup)

	if !s.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID: inst.InstanceID,
		WorkspaceKey:       workspaceKey,
		RouteMode:          state.RouteModeUnbound,
	}) {
		return append(events, notice(surface, "workspace_instance_busy", "目标工作区当前暂时不可接管，请稍后重试。")...)
	}
	s.syncFeishuRoomWorkspaceBinding(surface, workspaceKey)
	surface.LastSelection = &state.SelectionAnnouncementRecord{
		ThreadID:  "",
		RouteMode: string(state.RouteModeUnbound),
		Title:     "未选择会话",
		Preview:   "",
	}
	if blocked := s.restoreCurrentClaudeWorkspaceProfileSnapshot(surface); len(blocked) != 0 {
		return append(events, blocked...)
	}
	if options.PrepareNewThread {
		return s.prepareNewThreadWithOverlayCleanup(surface, options.OverlayCleanup)
	}

	noticeCode := "workspace_attached"
	noticeText := fmt.Sprintf("已接管工作区 %s。请继续 /use 选择一个会话，或直接发送文本开启新会话（也可 /new 先进入待命）。", workspaceKey)
	if currentWorkspace != "" && currentWorkspace != workspaceKey {
		noticeCode = "workspace_switched"
		noticeText = fmt.Sprintf("已切换到工作区 %s。请继续 /use 选择一个会话，或直接发送文本开启新会话（也可 /new 先进入待命）。", workspaceKey)
	}
	visibleThreadCount := len(workspaceVisibleThreads(inst, workspaceKey))
	if options.ResumeNotice {
		noticeCode = "surface_resume_workspace_attached"
		if visibleThreadCount == 0 {
			noticeText = fmt.Sprintf("之前的会话暂未恢复，已先回到工作区 %s。当前还没有可见会话；你可以直接发送文本开启新会话（或 /new 先进入待命），也可稍后发送 /use。", workspaceKey)
		} else {
			noticeText = fmt.Sprintf("之前的会话当前不可见，已先回到工作区 %s。请继续 /use 选择要恢复的会话，或直接发送文本开启新会话（也可 /new 先进入待命）。", workspaceKey)
		}
	} else if visibleThreadCount == 0 {
		noticeText = fmt.Sprintf("已接管工作区 %s。当前还没有可见会话；你可以直接发送文本开启新会话（或 /new 先进入待命），也可稍后发送 /use。", workspaceKey)
	}
	events = append(events, eventcontract.Event{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: surface.SurfaceSessionID,
		Notice: &control.Notice{
			Code: noticeCode,
			Text: noticeText,
		},
	})
	if !options.SuppressAutoUsePrompt {
		events = append(events, s.autoPromptUseThread(surface, inst)...)
	}
	return events
}

func (s *Service) attachInstance(surface *state.SurfaceConsoleRecord, instanceID string) []eventcontract.Event {
	return s.attachInstanceWithMode(surface, instanceID, attachInstanceModeDefault)
}

func (s *Service) attachInstanceWithMode(surface *state.SurfaceConsoleRecord, instanceID string, mode attachInstanceMode) []eventcontract.Event {
	inst := s.root.Instances[instanceID]
	if inst == nil {
		return notice(surface, "instance_not_found", "实例不存在。")
	}
	s.normalizeSurfaceProductMode(surface)
	surfaceBackend := s.surfaceBackend(surface)
	instanceBackend := state.EffectiveInstanceBackend(inst)
	workspaceKey := instanceWorkspaceClaimKey(inst)
	switchingInstance := surface.AttachedInstanceID != "" && surface.AttachedInstanceID != instanceID
	if s.surfaceIsVSCode(surface) && (instanceBackend != agentproto.BackendCodex || !isVSCodeInstance(inst)) {
		return notice(surface, "mode_backend_mismatch", "当前处于 vscode 模式，只能接管 Codex VS Code 实例。请先选择 VS Code 实例，或切回 `/mode codex` / `/mode claude` / `/mode opencode`。")
	}
	if s.surfaceIsHeadless(surface) && instanceBackend != surfaceBackend {
		return notice(surface, "mode_backend_mismatch", fmt.Sprintf("当前处于 %s 模式，不能直接接管 %s backend。请先 `/mode %s`。", s.surfaceModeAlias(surface), instanceBackend, instanceBackend))
	}
	if switchingInstance && !s.surfaceIsVSCode(surface) {
		return notice(surface, "attach_requires_detach", "当前会话已接管其他工作区，请先 /detach。")
	}
	if switchingInstance {
		if blocked := s.blockFreshThreadAttach(surface, surfaceOverlayRouteCleanupOptions{}); blocked != nil {
			return blocked
		}
	}
	if surface.AttachedInstanceID == instanceID {
		if !s.surfaceIsVSCode(surface) && workspaceKey != "" {
			return notice(surface, "already_attached", fmt.Sprintf("当前已接管工作区：%s。", workspaceKey))
		}
		return notice(surface, "already_attached", fmt.Sprintf("当前已接管 %s。", inst.DisplayName))
	}
	if s.surfaceUsesWorkspaceClaims(surface) && workspaceKey == "" {
		return notice(surface, "workspace_key_missing", "当前无法确定目标对应的工作区，暂时不能在 headless 模式接管。请切到 `/mode vscode` 后再试。")
	}
	if owner := s.workspaceBusyOwnerForSurface(surface, workspaceKey); owner != nil {
		return notice(surface, "workspace_busy", "目标 workspace 当前已被其他飞书会话接管，请等待对方 /detach。")
	}
	if owner := s.instanceClaimSurface(instanceID); owner != nil && owner.SurfaceSessionID != surface.SurfaceSessionID {
		return notice(surface, "instance_busy", fmt.Sprintf("%s 当前已被其他飞书会话接管，请等待对方 /detach。", inst.DisplayName))
	}
	if blocked := s.prepareFeishuRoomWorkspaceChange(surface, workspaceKey); blocked != nil {
		return blocked
	}
	s.persistCurrentClaudeWorkspaceProfileSnapshot(surface)

	events := s.prepareSurfaceForExecutionReattachWithOverlayCleanup(surface, surfaceOverlayRouteCleanupOptions{})
	if blocked := s.restoreCurrentClaudeWorkspaceProfileSnapshot(surface); len(blocked) != 0 {
		return append(events, blocked...)
	}

	if s.surfaceIsVSCode(surface) {
		if !s.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
			AttachedInstanceID: instanceID,
			RouteMode:          state.RouteModeFollowLocal,
		}) {
			return append(events, notice(surface, "instance_busy", fmt.Sprintf("%s 当前已被其他飞书会话接管，请等待对方 /detach。", inst.DisplayName))...)
		}
		return append(events, s.attachVSCodeInstance(surface, inst, switchingInstance, mode)...)
	}

	initialThreadID := s.defaultAttachThread(inst)
	if initialThreadID != "" && s.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID: instanceID,
		WorkspaceKey:       workspaceKey,
		RouteMode:          state.RouteModePinned,
		SelectedThreadID:   initialThreadID,
		ThreadClaimPolicy:  surfaceRouteThreadClaimVisible,
	}) {
	} else if !s.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID: instanceID,
		WorkspaceKey:       workspaceKey,
		RouteMode:          state.RouteModeUnbound,
	}) {
		if s.surfaceUsesWorkspaceClaims(surface) {
			return append(events, notice(surface, "workspace_busy", "目标 workspace 当前已被其他飞书会话接管，请等待对方 /detach。")...)
		}
		return append(events, notice(surface, "instance_busy", fmt.Sprintf("%s 当前已被其他飞书会话接管，请等待对方 /detach。", inst.DisplayName))...)
	}
	s.syncFeishuRoomWorkspaceBinding(surface, workspaceKey)
	lastTitle := ""
	lastPreview := ""
	if surface.SelectedThreadID != "" {
		lastTitle = displayThreadTitle(inst, inst.Threads[surface.SelectedThreadID])
		lastPreview = threadPreview(inst.Threads[surface.SelectedThreadID])
	}
	surface.LastSelection = &state.SelectionAnnouncementRecord{
		ThreadID:  surface.SelectedThreadID,
		RouteMode: string(surface.RouteMode),
		Title:     lastTitle,
		Preview:   lastPreview,
	}

	title := "未选择会话"
	text := s.attachedLeadText(surface, inst)
	if surface.SelectedThreadID != "" {
		title = displayThreadTitle(inst, inst.Threads[surface.SelectedThreadID])
		text = fmt.Sprintf("%s 当前输入目标：%s", text, title)
	} else if initialThreadID != "" {
		text = fmt.Sprintf("%s 默认会话当前已被其他飞书会话占用，请先通过 /use 选择可用会话。", text)
	} else if len(visibleThreads(inst)) != 0 {
		text = fmt.Sprintf("%s 当前还没有选择会话，请先通过 /use 选择一个会话。", text)
	} else {
		if s.surfaceIsVSCode(surface) {
			text = fmt.Sprintf("%s 当前没有可用会话，请等待 VS Code 切到会话后再 /use，或直接 /detach。", text)
		} else {
			text = fmt.Sprintf("%s 当前工作区还没有可用会话；你可以稍后再 /use，或直接发送文本开启新会话（也可 /new 先进入待命）。", text)
		}
	}
	events = append(events, eventcontract.Event{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: surface.SurfaceSessionID,
		Notice: &control.Notice{
			Code: "attached",
			Text: text,
		},
	})
	if surface.SelectedThreadID != "" {
		events = append(events, s.replayThreadUpdate(surface, inst, surface.SelectedThreadID)...)
	}
	events = append(events, s.maybeRequestThreadRefresh(surface, inst, surface.SelectedThreadID)...)
	if surface.SelectedThreadID == "" {
		events = append(events, s.autoPromptUseThread(surface, inst)...)
	}
	return events
}

func (s *Service) attachVSCodeInstance(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, switched bool, mode attachInstanceMode) []eventcontract.Event {
	if surface == nil || inst == nil {
		return nil
	}
	if !s.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID: inst.InstanceID,
		RouteMode:          state.RouteModeFollowLocal,
	}) {
		return notice(surface, "instance_busy", fmt.Sprintf("%s 当前已被其他飞书会话接管，请等待对方 /detach。", inst.DisplayName))
	}
	events := s.reevaluateFollowSurface(surface)
	if len(events) == 0 && surface.SelectedThreadID == "" {
		events = append(events, s.threadSelectionEvents(surface, "", string(state.RouteModeFollowLocal), "跟随当前 VS Code（等待中）")...)
	}

	verb := "已接管"
	if switched {
		verb = "已切换到"
	}
	noticeCode := "attached"
	text := fmt.Sprintf("%s %s。", verb, inst.DisplayName)
	if mode == attachInstanceModeSurfaceResume {
		noticeCode = "surface_resume_instance_attached"
		text = fmt.Sprintf("已恢复到 VS Code 实例 %s。", inst.DisplayName)
	}
	if surface.SelectedThreadID != "" {
		thread := s.ensureThread(inst, surface.SelectedThreadID)
		text = fmt.Sprintf("%s 当前跟随会话：%s", text, displayThreadTitle(inst, thread))
	} else if len(visibleThreads(inst)) != 0 {
		if mode == attachInstanceModeSurfaceResume {
			text = fmt.Sprintf("%s 当前还没有新的 VS Code 焦点；请先在 VS Code 里再说一句话，或发送 /use 选择当前实例已知会话。", text)
		} else {
			text = fmt.Sprintf("%s 已进入跟随模式；当前还没有可接管的 VS Code 焦点。请先在 VS Code 里实际操作一次会话，或发送 /use 选择当前实例已知会话。", text)
		}
	} else {
		if mode == attachInstanceModeSurfaceResume {
			text = fmt.Sprintf("%s 当前还没有观测到新的 VS Code 活动；请先在 VS Code 里再说一句话，或稍后重试。", text)
		} else {
			text = fmt.Sprintf("%s 已进入跟随模式；当前还没有观测到会话。请先在 VS Code 里实际操作一次会话，或稍后重试。", text)
		}
	}

	result := []eventcontract.Event{{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: surface.SurfaceSessionID,
		Notice: &control.Notice{
			Code: noticeCode,
			Text: text,
		},
	}}
	result = append(result, events...)
	if surface.SelectedThreadID != "" {
		result = append(result, s.replayThreadUpdate(surface, inst, surface.SelectedThreadID)...)
	}
	result = append(result, s.maybeRequestThreadRefresh(surface, inst, surface.SelectedThreadID)...)
	return result
}

func (s *Service) attachHeadlessInstance(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, pending *state.HeadlessLaunchRecord) []eventcontract.Event {
	if surface == nil || inst == nil || pending == nil {
		return nil
	}
	cleanup := surfaceOverlayRouteCleanupOptions{}
	if record := s.activeTargetPicker(surface); targetPickerPendingStillRunning(surface, record) {
		cleanup.PreserveTargetPicker = true
	}
	if pending.Purpose == state.HeadlessLaunchPurposePromptDispatchRestart {
		return s.attachHeadlessPromptDispatchRestart(surface, inst, pending)
	}
	s.applyPendingHeadlessRuntimeToInstance(surface, inst, pending)
	if pending.Purpose == state.HeadlessLaunchPurposeWorkspaceRouteRestart {
		return s.attachHeadlessWorkspaceRouteRestart(surface, inst, pending)
	}
	if pending.Purpose == state.HeadlessLaunchPurposeFreshWorkspace {
		pendingContract := state.HeadlessLaunchContractFromPending(pending)
		switch pendingContract.Backend {
		case agentproto.BackendClaude:
			s.setSurfaceDesiredContract(surface, state.HeadlessClaudeSurfaceBackendContract(pendingContract.ClaudeProfileID))
		case agentproto.BackendOpenCode:
			s.setSurfaceDesiredContract(surface, state.HeadlessOpenCodeSurfaceBackendContract(pendingContract.OpenCodeProfileID))
			surface.OpenCodeAdmissionRef = state.NormalizeOpenCodeAdmissionRef(pendingContract.OpenCodeAdmissionRef)
		case agentproto.BackendAntigravity:
			s.setSurfaceDesiredContract(surface, state.HeadlessAntigravitySurfaceBackendContract(pendingContract.AntigravityProfileID))
		case agentproto.BackendDeepSeek:
			s.setSurfaceDesiredContract(surface, state.HeadlessDeepSeekSurfaceBackendContract(pendingContract.DeepSeekProfileID))
		default:
			s.setSurfaceDesiredContract(surface, state.HeadlessCodexSurfaceBackendContract(pendingContract.CodexProfileID))
		}
		workspaceKey := pendingHeadlessWorkspaceClaimKey(pending)
		if pending.PrepareNewThread {
			return s.attachWorkspaceWithOptions(surface, workspaceKey, attachWorkspaceOptions{
				PrepareNewThread: true,
				OverlayCleanup:   cleanup,
			})
		}
		return s.attachWorkspaceWithOptions(surface, workspaceKey, attachWorkspaceOptions{
			OverlayCleanup: cleanup,
		})
	}
	if strings.TrimSpace(pending.ThreadID) != "" {
		thread := s.ensureThread(inst, pending.ThreadID)
		if strings.TrimSpace(thread.Name) == "" {
			thread.Name = strings.TrimSpace(pending.ThreadName)
		}
		if strings.TrimSpace(thread.Preview) == "" {
			thread.Preview = strings.TrimSpace(pending.ThreadPreview)
		}
		// This connection belongs to a concrete managed instance. A global
		// merged view can pick the same thread ID from another instance and
		// leak that instance's workspace into this restore attempt.
		thread.WorkspaceKey = pendingHeadlessWorkspaceClaimKey(pending)
		thread.CWD = strings.TrimSpace(pending.ThreadCWD)
		view := &mergedThreadView{
			ThreadID: pending.ThreadID,
			Backend:  state.EffectiveInstanceBackend(inst),
			Inst:     inst,
			Thread:   thread,
		}
		mode := attachSurfaceToKnownThreadDefault
		if pending.AutoRestore {
			mode = attachSurfaceToKnownThreadHeadlessRestore
		}
		events := s.attachSurfaceToKnownThreadWithOverlayCleanup(surface, inst, view, mode, cleanup)
		return s.finishFailedAutoRestoreThreadConnect(surface, pending, events)
	}
	s.consumeSurfacePendingHeadlessLaunch(surface, pending.InstanceID)
	events := []eventcontract.Event{}
	if surface.AttachedInstanceID == pending.InstanceID {
		events = append(events, s.finalizeDetachedSurface(surface)...)
	}
	events = append(events,
		eventcontract.Event{
			Kind:             eventcontract.KindDaemonCommand,
			SurfaceSessionID: surface.SurfaceSessionID,
			DaemonCommand: &control.DaemonCommand{
				Kind:             control.DaemonCommandKillHeadless,
				SurfaceSessionID: surface.SurfaceSessionID,
				InstanceID:       pending.InstanceID,
			},
		},
	)
	return events
}

func (s *Service) attachHeadlessWorkspaceRouteRestart(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, pending *state.HeadlessLaunchRecord) []eventcontract.Event {
	if surface == nil || inst == nil || pending == nil {
		return nil
	}
	pendingContract := state.HeadlessLaunchContractFromPending(pending)
	switch pendingContract.Backend {
	case agentproto.BackendClaude:
		s.setSurfaceDesiredContract(surface, state.HeadlessClaudeSurfaceBackendContract(pendingContract.ClaudeProfileID))
	case agentproto.BackendOpenCode:
		s.setSurfaceDesiredContract(surface, state.HeadlessOpenCodeSurfaceBackendContract(pendingContract.OpenCodeProfileID))
		surface.OpenCodeAdmissionRef = state.NormalizeOpenCodeAdmissionRef(pendingContract.OpenCodeAdmissionRef)
	case agentproto.BackendAntigravity:
		s.setSurfaceDesiredContract(surface, state.HeadlessAntigravitySurfaceBackendContract(pendingContract.AntigravityProfileID))
	case agentproto.BackendDeepSeek:
		s.setSurfaceDesiredContract(surface, state.HeadlessDeepSeekSurfaceBackendContract(pendingContract.DeepSeekProfileID))
	default:
		s.setSurfaceDesiredContract(surface, state.HeadlessCodexSurfaceBackendContract(pendingContract.CodexProfileID))
	}
	workspaceKey := pendingHeadlessWorkspaceClaimKey(pending)
	if workspaceKey == "" {
		workspaceKey = state.ResolveHeadlessResumeWorkspaceKey(instanceWorkspaceClaimKey(inst), pending.ThreadCWD)
	}
	if workspaceKey == "" {
		s.consumeSurfacePendingHeadlessLaunch(surface, pending.InstanceID)
		return notice(surface, "workspace_route_restart_failed", "当前工作区信息缺失，无法完成运行环境重启。请重新 /list 选择工作区。")
	}
	next := surfaceRouteCoreState{
		AttachedInstanceID: strings.TrimSpace(inst.InstanceID),
		WorkspaceKey:       workspaceKey,
		RouteMode:          state.RouteModeUnbound,
	}
	if pending.PrepareNewThread {
		next.RouteMode = state.RouteModeNewThreadReady
		next.PreparedThreadCWD = workspaceKey
		next.PreparedFromThreadID = strings.TrimSpace(pending.ThreadID)
	}
	if !s.transitionSurfaceRouteCore(surface, inst, next) {
		s.consumeSurfacePendingHeadlessLaunch(surface, pending.InstanceID)
		return append(
			notice(surface, "workspace_route_restart_failed", "当前工作区暂时不可接管，已取消这次运行环境重启。请稍后重试。"),
			eventcontract.Event{
				Kind:             eventcontract.KindDaemonCommand,
				SurfaceSessionID: surface.SurfaceSessionID,
				DaemonCommand: &control.DaemonCommand{
					Kind:             control.DaemonCommandKillHeadless,
					SurfaceSessionID: surface.SurfaceSessionID,
					InstanceID:       pending.InstanceID,
					WorkspaceKey:     pending.WorkspaceKey,
					ThreadCWD:        pending.ThreadCWD,
				},
			},
		)
	}
	surface.Backend = state.EffectiveInstanceBackend(inst)
	s.resetSurfaceExecutionGates(surface)
	s.consumeSurfacePendingHeadlessLaunch(surface, pending.InstanceID)
	if isHeadlessInstance(inst) && workspaceKey != "" {
		s.retargetManagedHeadlessInstance(inst, workspaceKey)
	}
	if !pending.PrepareNewThread {
		return notice(surface, "workspace_route_restarted", "当前工作区已重新准备完成。")
	}
	events := s.threadSelectionEvents(surface, "", string(state.RouteModeNewThreadReady), preparedNewThreadSelectionTitle())
	return append(events, notice(surface, "new_thread_ready", "当前工作区已重新准备完成。下一条文本会创建新会话。")...)
}

func (s *Service) applyPendingHeadlessRuntimeToInstance(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, pending *state.HeadlessLaunchRecord) {
	if surface == nil || inst == nil || pending == nil {
		return
	}
	switch state.NormalizeHeadlessBackend(pending.Backend) {
	case agentproto.BackendCodex:
		admissionRef := state.NormalizeCodexAdmissionRef(pending.CodexAdmissionRef)
		connection := state.CloneCodexConnectionContract(pending.CodexConnectionContract)
		threadPolicy := state.CloneCodexThreadPolicy(pending.CodexThreadPolicy)
		inst.CodexAdmissionRef = admissionRef
		inst.CodexConnectionContract = connection
		inst.CodexThreadPolicy = threadPolicy
		surface.CodexAdmissionRef = state.NormalizeCodexAdmissionRef(admissionRef)
		surface.CodexConnectionContract = state.CloneCodexConnectionContract(connection)
		surface.CodexThreadPolicy = state.CloneCodexThreadPolicy(threadPolicy)
	case agentproto.BackendOpenCode:
		admissionRef := state.NormalizeOpenCodeAdmissionRef(pending.OpenCodeAdmissionRef)
		profileID := state.NormalizeOpenCodeProfileID(pending.OpenCodeProfileID)
		if admissionRef != nil && strings.TrimSpace(admissionRef.ProfileRef.ID) != "" {
			profileID = state.NormalizeOpenCodeProfileID(admissionRef.ProfileRef.ID)
		}
		inst.OpenCodeProfileID = profileID
		inst.OpenCodeAdmissionRef = admissionRef
		inst.OpenCodeRuntimeAccessMode = state.NormalizeOpenCodeRuntimeAccessMode(pending.OpenCodeRuntimeAccessMode)
		surface.OpenCodeAdmissionRef = state.NormalizeOpenCodeAdmissionRef(admissionRef)
	case agentproto.BackendAntigravity:
		inst.AntigravityProfileID = state.NormalizeAntigravityProfileID(pending.AntigravityProfileID)
		inst.AntigravityRuntimeAccessMode = state.NormalizeAntigravityRuntimeAccessMode(pending.AntigravityRuntimeAccessMode)
	case agentproto.BackendDeepSeek:
		inst.DeepSeekProfileID = state.NormalizeDeepSeekProfileID(pending.DeepSeekProfileID)
		inst.DeepSeekRuntimeAccessMode = state.NormalizeDeepSeekRuntimeAccessMode(pending.DeepSeekRuntimeAccessMode)
	}
}

func (s *Service) finishFailedAutoRestoreThreadConnect(surface *state.SurfaceConsoleRecord, pending *state.HeadlessLaunchRecord, events []eventcontract.Event) []eventcontract.Event {
	if surface == nil || pending == nil || !pending.AutoRestore {
		return events
	}
	if !eventsContainAutoRestoreThreadConnectFailure(events) {
		// Successful attach — consume pending headless so subsequent actions
		// are not blocked by pendingHeadlessActionBlocked.
		s.consumeSurfacePendingHeadlessLaunch(surface, pending.InstanceID)
		return events
	}
	if s.consumeSurfacePendingHeadlessLaunch(surface, pending.InstanceID) == nil {
		return events
	}
	workspaceKey := pendingHeadlessWorkspaceClaimKey(pending)
	if workspaceKey == "" {
		workspaceKey = normalizeWorkspaceClaimKey(surface.ClaimedWorkspaceKey)
	}
	if surface.AttachedInstanceID == pending.InstanceID {
		events = append(events, s.finalizeDetachedSurface(surface)...)
	} else {
		s.transitionSurfaceRouteCore(surface, nil, surfaceRouteCoreState{WorkspaceKey: workspaceKey})
	}
	events = append(events, eventcontract.Event{
		Kind:             eventcontract.KindDaemonCommand,
		SurfaceSessionID: surface.SurfaceSessionID,
		DaemonCommand: &control.DaemonCommand{
			Kind:             control.DaemonCommandKillHeadless,
			SurfaceSessionID: surface.SurfaceSessionID,
			InstanceID:       pending.InstanceID,
			ThreadID:         pending.ThreadID,
			ThreadTitle:      pending.ThreadTitle,
			WorkspaceKey:     pending.WorkspaceKey,
			ThreadCWD:        pending.ThreadCWD,
		},
	})
	return events
}

func eventsContainAutoRestoreThreadConnectFailure(events []eventcontract.Event) bool {
	for _, event := range events {
		if event.Notice == nil {
			continue
		}
		code := strings.TrimSpace(event.Notice.Code)
		if strings.HasPrefix(code, "headless_restore_") && code != "headless_restore_attached" {
			return true
		}
	}
	return false
}

func (s *Service) attachHeadlessPromptDispatchRestart(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, pending *state.HeadlessLaunchRecord) []eventcontract.Event {
	if surface == nil || inst == nil || pending == nil {
		return nil
	}
	s.applyPendingHeadlessRuntimeToInstance(surface, inst, pending)
	workspaceKey := pendingHeadlessWorkspaceClaimKey(pending)
	if workspaceKey == "" {
		workspaceKey = state.ResolveHeadlessResumeWorkspaceKey(instanceWorkspaceClaimKey(inst), pending.ThreadCWD)
	}
	next := promptDispatchRestartRouteState(inst.InstanceID, workspaceKey, pending)
	if !s.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID:   next.AttachedInstanceID,
		WorkspaceKey:         next.WorkspaceKey,
		RouteMode:            next.RouteMode,
		SelectedThreadID:     next.SelectedThreadID,
		PreparedThreadCWD:    next.PreparedThreadCWD,
		PreparedFromThreadID: next.PreparedFromThreadID,
		ThreadClaimPolicy:    next.ThreadClaimPolicy,
	}) {
		return attachSurfaceToKnownThreadInstanceBusyNotice(surface, inst, attachSurfaceToKnownThreadDefault)
	}
	surface.Backend = state.EffectiveInstanceBackend(inst)
	s.resetSurfaceExecutionGates(surface)
	s.consumeSurfacePendingHeadlessLaunch(surface, pending.InstanceID)
	if isHeadlessInstance(inst) && workspaceKey != "" {
		s.retargetManagedHeadlessInstance(inst, workspaceKey)
	}
	return nil
}

func promptDispatchRestartRouteState(instanceID, workspaceKey string, pending *state.HeadlessLaunchRecord) surfaceRouteCoreState {
	next := surfaceRouteCoreState{
		AttachedInstanceID: strings.TrimSpace(instanceID),
		WorkspaceKey:       normalizeWorkspaceClaimKey(workspaceKey),
		RouteMode:          state.RouteModeUnbound,
	}
	if pending == nil {
		return next
	}
	if pending.PrepareNewThread {
		next.RouteMode = state.RouteModeNewThreadReady
		next.PreparedThreadCWD = strings.TrimSpace(xutil.FirstNonEmpty(pending.ThreadCWD, next.WorkspaceKey))
		next.PreparedFromThreadID = strings.TrimSpace(pending.ThreadID)
		return next
	}
	if threadID := strings.TrimSpace(pending.ThreadID); threadID != "" {
		next.RouteMode = state.RouteModePinned
		next.SelectedThreadID = threadID
		next.ThreadClaimPolicy = surfaceRouteThreadClaimKnown
	}
	return next
}
