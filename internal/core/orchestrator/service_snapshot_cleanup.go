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

func (s *Service) observeConfig(inst *state.InstanceRecord, threadID, cwd, scope, model, effort, access, planMode string, observedPermission *agentproto.ObservedPermissionState) {
	if inst == nil {
		return
	}
	cwd = state.NormalizeWorkspaceKey(cwd)
	workspaceKey := state.ResolveWorkspaceKey(inst.WorkspaceKey, inst.WorkspaceRoot, cwd)
	cwdDefaultKey := xutil.FirstNonEmpty(cwd, workspaceKey)
	access = agentproto.NormalizeAccessMode(access)
	backend := state.EffectiveInstanceBackend(inst)
	vscode := isVSCodeInstance(inst)
	claudeHeadless := !vscode && agentproto.NormalizeBackend(backend) == agentproto.BackendClaude
	codexHeadless := !vscode && agentproto.NormalizeBackend(backend) == agentproto.BackendCodex
	opencodeHeadless := !vscode && agentproto.NormalizeBackend(backend) == agentproto.BackendOpenCode
	antigravityHeadless := !vscode && agentproto.NormalizeBackend(backend) == agentproto.BackendAntigravity
	deepSeekHeadless := !vscode && agentproto.NormalizeBackend(backend) == agentproto.BackendDeepSeek
	switch scope {
	case "cwd_default":
		if codexHeadless || claudeHeadless || opencodeHeadless || antigravityHeadless || deepSeekHeadless {
			return
		}
		s.updateInstanceCWDDefaults(inst, cwdDefaultKey, func(current *state.ModelConfigRecord) {
			if model != "" {
				current.Model = model
			}
			if effort != "" {
				current.ReasoningEffort = effort
			}
			if access != "" {
				current.AccessMode = access
			}
		})
		if workspaceKey == "" || vscode {
			return
		}
		s.updateWorkspaceDefaults(workspaceKey, state.ObservedInstanceBackendContract(inst), func(current *state.ModelConfigRecord) {
			if model != "" {
				current.Model = model
			}
			if effort != "" {
				current.ReasoningEffort = effort
			}
			if access != "" {
				current.AccessMode = access
			}
		})
	default:
		if threadID == "" && access == "" && strings.TrimSpace(planMode) == "" {
			return
		}
		if threadID != "" {
			thread := s.ensureThread(inst, threadID)
			if cwd != "" {
				thread.CWD = cwd
			}
			if model != "" {
				thread.ExplicitModel = model
			}
			if effort != "" {
				thread.ExplicitReasoningEffort = effort
			}
			if access != "" {
				thread.ObservedAccessMode = access
			}
			if strings.TrimSpace(planMode) != "" {
				applyObservedPlanMode(thread, planMode)
			}
			if observedPermission != nil {
				thread.ObservedPermission = agentproto.CloneObservedPermissionState(observedPermission)
			}
		}
		if access != "" && vscode {
			s.updateInstanceCWDDefaults(inst, cwdDefaultKey, func(current *state.ModelConfigRecord) {
				current.AccessMode = access
			})
		}
		if access != "" && workspaceKey != "" && !vscode && !codexHeadless && !claudeHeadless && !opencodeHeadless && !antigravityHeadless && !deepSeekHeadless {
			s.updateWorkspaceDefaults(workspaceKey, state.ObservedInstanceBackendContract(inst), func(current *state.ModelConfigRecord) {
				current.AccessMode = access
			})
		}
	}
}

func (s *Service) updateInstanceCWDDefaults(inst *state.InstanceRecord, cwd string, apply func(*state.ModelConfigRecord)) {
	cwd = state.NormalizeWorkspaceKey(cwd)
	if inst == nil || cwd == "" || apply == nil {
		return
	}
	if inst.CWDDefaults == nil {
		inst.CWDDefaults = map[string]state.ModelConfigRecord{}
	}
	current := compactModelConfig(inst.CWDDefaults[cwd])
	apply(&current)
	current = compactModelConfig(current)
	if modelConfigRecordEmpty(current) {
		delete(inst.CWDDefaults, cwd)
		return
	}
	inst.CWDDefaults[cwd] = current
}

func (s *Service) discardDrafts(surface *state.SurfaceConsoleRecord) []eventcontract.Event {
	var events []eventcontract.Event
	for _, image := range surface.StagedImages {
		if image.State != state.ImageStaged {
			continue
		}
		image.State = state.ImageDiscarded
		events = append(events, s.pendingInputEvents(surface, control.PendingInputState{
			QueueItemID: image.ImageID,
			Status:      string(image.State),
			QueueOff:    true,
			ThumbsDown:  true,
		}, []string{image.SourceMessageID})...)
	}
	for _, file := range surface.StagedFiles {
		if file.State != state.FileStaged {
			continue
		}
		file.State = state.FileDiscarded
		events = append(events, s.pendingInputEvents(surface, control.PendingInputState{
			QueueItemID: file.FileID,
			Status:      string(file.State),
			QueueOff:    true,
			ThumbsDown:  true,
		}, []string{file.SourceMessageID})...)
	}
	for _, queueID := range append([]string{}, surface.QueuedQueueItemIDs...) {
		item := surface.QueueItems[queueID]
		if item == nil || item.Status != state.QueueItemQueued {
			continue
		}
		item.Status = state.QueueItemDiscarded
		s.markImagesForMessages(surface, queueItemSourceMessageIDs(item), state.ImageDiscarded)
		s.markFilesForMessages(surface, queueItemSourceMessageIDs(item), state.FileDiscarded)
		events = append(events, s.pendingInputEvents(surface, control.PendingInputState{
			QueueItemID: item.ID,
			Status:      string(item.Status),
			QueueOff:    true,
			ThumbsDown:  true,
		}, queueItemSourceMessageIDs(item))...)
	}
	surface.QueuedQueueItemIDs = nil
	surface.StagedImages = map[string]*state.StagedImageRecord{}
	surface.StagedFiles = map[string]*state.StagedFileRecord{}
	return events
}

func (s *Service) discardStagedInputsForRouteChange(surface *state.SurfaceConsoleRecord, prevThreadID string, prevRouteMode state.RouteMode, nextThreadID string, nextRouteMode state.RouteMode) []eventcontract.Event {
	if surface == nil {
		return nil
	}
	prevThreadID = strings.TrimSpace(prevThreadID)
	nextThreadID = strings.TrimSpace(nextThreadID)
	if prevThreadID == nextThreadID && prevRouteMode == nextRouteMode {
		return nil
	}
	discarded := 0
	var events []eventcontract.Event
	for imageID, image := range surface.StagedImages {
		if image == nil || image.State != state.ImageStaged {
			continue
		}
		image.State = state.ImageDiscarded
		discarded++
		events = append(events, s.pendingInputEvents(surface, control.PendingInputState{
			QueueItemID: imageID,
			Status:      string(image.State),
			QueueOff:    true,
			ThumbsDown:  true,
		}, []string{image.SourceMessageID})...)
		delete(surface.StagedImages, imageID)
	}
	for fileID, file := range surface.StagedFiles {
		if file == nil || file.State != state.FileStaged {
			continue
		}
		file.State = state.FileDiscarded
		discarded++
		events = append(events, s.pendingInputEvents(surface, control.PendingInputState{
			QueueItemID: fileID,
			Status:      string(file.State),
			QueueOff:    true,
			ThumbsDown:  true,
		}, []string{file.SourceMessageID})...)
		delete(surface.StagedFiles, fileID)
	}
	if discarded == 0 {
		return nil
	}
	events = append(events, eventcontract.Event{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: surface.SurfaceSessionID,
		Notice: &control.Notice{
			Code: "staged_inputs_discarded_on_route_change",
			Text: fmt.Sprintf("由于输入目标发生变化，已丢弃 %d 个尚未绑定的附件。", discarded),
		},
	})
	return events
}

func (s *Service) maybePromoteWorkspaceRoot(inst *state.InstanceRecord, cwd string) {
	if inst == nil {
		return
	}
	if state.InstanceIsRemote(inst) {
		instNodeID := state.InstanceNodeID(inst)
		rawCWD := strings.TrimSpace(cwd)
		if wkNode, unwrapped, ok := state.ParseRemoteWorkspaceKey(rawCWD); ok {
			if state.NormalizeBotNodeID(wkNode) != instNodeID {
				return
			}
			rawCWD = unwrapped
		}
		currentRoot := strings.TrimSpace(inst.WorkspaceRoot)
		if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(currentRoot); ok {
			currentRoot = unwrapped
		}
		if currentRoot == "" {
			if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(inst.WorkspaceKey); ok {
				currentRoot = unwrapped
			}
		}
		if currentRoot == "" {
			currentRoot = rawCWD
		}
		if currentRoot == "" {
			return
		}
		wrappedKey := state.FormatRemoteWorkspaceKey(instNodeID, currentRoot)
		if _, cleanedPath, ok := state.ParseRemoteWorkspaceKey(wrappedKey); ok {
			currentRoot = cleanedPath
		}
		inst.WorkspaceRoot = currentRoot
		inst.WorkspaceKey = wrappedKey
		inst.ShortName = state.WorkspaceShortName(inst.WorkspaceKey)
		if inst.DisplayName == "" {
			inst.DisplayName = inst.ShortName
		}
		return
	}
	cwd = state.NormalizeWorkspaceKey(cwd)
	if cwd == "" {
		return
	}
	currentRoot := state.NormalizeWorkspaceKey(inst.WorkspaceRoot)
	switch {
	case currentRoot == "":
		currentRoot = cwd
	}
	inst.WorkspaceRoot = currentRoot
	inst.WorkspaceKey = state.ResolveWorkspaceKey(currentRoot)
	inst.ShortName = state.WorkspaceShortName(inst.WorkspaceKey)
	if inst.DisplayName == "" {
		inst.DisplayName = inst.ShortName
	}
}

func (s *Service) retargetManagedHeadlessInstance(inst *state.InstanceRecord, cwd string) {
	if inst == nil || !isHeadlessInstance(inst) {
		return
	}
	if wkNode, unwrapped, isRemote := state.ParseRemoteWorkspaceKey(cwd); isRemote || state.InstanceIsRemote(inst) {
		targetNodeID := state.InstanceNodeID(inst)
		remotePath := strings.TrimSpace(cwd)
		if isRemote {
			if !state.InstanceIsRemote(inst) {
				targetNodeID = wkNode
				inst.NodeID = wkNode
			}
			remotePath = unwrapped
		}
		wrappedKey := state.FormatRemoteWorkspaceKey(targetNodeID, remotePath)
		if wrappedKey == "" {
			return
		}
		cleanedPath := remotePath
		if _, cleaned, ok := state.ParseRemoteWorkspaceKey(wrappedKey); ok {
			cleanedPath = cleaned
		}
		inst.WorkspaceRoot = cleanedPath
		inst.WorkspaceKey = wrappedKey
		inst.ShortName = state.WorkspaceShortName(wrappedKey)
		inst.DisplayName = inst.ShortName
		return
	}
	cwd = state.NormalizeWorkspaceKey(cwd)
	if cwd == "" {
		return
	}
	inst.WorkspaceRoot = cwd
	inst.WorkspaceKey = state.ResolveWorkspaceKey(cwd)
	inst.ShortName = state.WorkspaceShortName(cwd)
	inst.DisplayName = inst.ShortName
}
