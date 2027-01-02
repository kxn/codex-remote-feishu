package orchestrator

import (
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func applyThreadRuntimeStatus(thread *state.ThreadRecord, runtime *agentproto.ThreadRuntimeStatus) {
	if thread == nil || runtime == nil {
		return
	}
	thread.RuntimeStatus = agentproto.CloneThreadRuntimeStatus(runtime)
	thread.Loaded = runtime.IsLoaded()
}

func markThreadNotLoaded(thread *state.ThreadRecord) {
	if thread == nil {
		return
	}
	applyThreadRuntimeStatus(thread, &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded})
}

func markThreadLoaded(thread *state.ThreadRecord, active bool) {
	if thread == nil {
		return
	}
	thread.Loaded = true
	if thread.RuntimeStatus != nil && !thread.RuntimeStatus.IsLoaded() {
		statusType := agentproto.ThreadRuntimeStatusTypeIdle
		if active {
			statusType = agentproto.ThreadRuntimeStatusTypeActive
		}
		applyThreadRuntimeStatus(thread, &agentproto.ThreadRuntimeStatus{Type: statusType})
	}
}

func syncThreadLoadedState(thread *state.ThreadRecord, loaded bool, active bool) {
	if thread == nil {
		return
	}
	if loaded {
		markThreadLoaded(thread, active)
		return
	}
	if thread.RuntimeStatus != nil {
		markThreadNotLoaded(thread)
		return
	}
	thread.Loaded = false
}

func threadRuntimeStatusType(thread *state.ThreadRecord) string {
	if thread == nil || thread.RuntimeStatus == nil {
		return ""
	}
	return string(thread.RuntimeStatus.Type)
}

func threadWaitingOnApproval(thread *state.ThreadRecord) bool {
	return thread != nil && thread.RuntimeStatus != nil && thread.RuntimeStatus.HasFlag(agentproto.ThreadActiveFlagWaitingOnApproval)
}

func threadWaitingOnUserInput(thread *state.ThreadRecord) bool {
	return thread != nil && thread.RuntimeStatus != nil && thread.RuntimeStatus.HasFlag(agentproto.ThreadActiveFlagWaitingOnUserInput)
}

func threadRuntimeActive(thread *state.ThreadRecord) bool {
	return thread != nil && thread.RuntimeStatus != nil && thread.RuntimeStatus.Type == agentproto.ThreadRuntimeStatusTypeActive
}

func threadProjectedState(thread *state.ThreadRecord) string {
	if thread == nil || thread.RuntimeStatus == nil {
		return ""
	}
	return thread.RuntimeStatus.LegacyState()
}
