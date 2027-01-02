package orchestrator

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestThreadRuntimeStatusNotLoadedDoesNotBlockHeadlessRecovery(t *testing.T) {
	now := time.Date(2026, 4, 16, 12, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-offline",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		ShortName:     "droid",
		Online:        false,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {
				ThreadID:      "thread-1",
				Name:          "修复登录流程",
				CWD:           "/data/dl/droid",
				Loaded:        false,
				State:         "not_loaded",
				RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded},
			},
		},
	})

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		ThreadID:         "thread-1",
	})
	if len(events) != 2 || events[1].DaemonCommand == nil || events[1].DaemonCommand.Kind != control.DaemonCommandStartHeadless {
		t.Fatalf("expected notLoaded thread to remain recoverable via headless, got %#v", events)
	}
	snapshot := svc.SurfaceSnapshot("surface-1")
	if snapshot == nil || snapshot.PendingHeadless.ThreadID != "thread-1" {
		t.Fatalf("expected pending headless recovery for notLoaded thread, got %#v", snapshot)
	}
}

func TestThreadRuntimeStatusActiveMakesClaimedThreadBusyRunning(t *testing.T) {
	now := time.Date(2026, 4, 16, 12, 10, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-1",
		DisplayName:             "droid",
		WorkspaceRoot:           "/data/dl/droid",
		WorkspaceKey:            "/data/dl/droid",
		ShortName:               "droid",
		Online:                  true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {
				ThreadID:      "thread-1",
				Name:          "修复登录流程",
				CWD:           "/data/dl/droid",
				Loaded:        true,
				State:         "running",
				RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeActive, ActiveFlags: []agentproto.ThreadActiveFlag{agentproto.ThreadActiveFlagWaitingOnApproval}},
			},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "feishu:app-1:chat:oc_1", GatewayID: "app-1", ChatID: "oc_1", ActorUserID: "user-1", InstanceID: "inst-1"})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: "feishu:app-1:chat:oc_1", ThreadID: "thread-1"})
	svc.root.Surfaces["feishu:app-2:chat:oc_1"] = &state.SurfaceConsoleRecord{
		SurfaceSessionID:    "feishu:app-2:chat:oc_1",
		Platform:            "feishu",
		GatewayID:           "app-2",
		ChatID:              "oc_1",
		ProductMode:         state.ProductModeNormal,
		Backend:             agentproto.BackendCodex,
		ClaimedWorkspaceKey: "/data/dl/droid",
		AttachedInstanceID:  "inst-1",
		RouteMode:           state.RouteModeUnbound,
		QueueItems:          map[string]*state.QueueItemRecord{},
		StagedImages:        map[string]*state.StagedImageRecord{},
		PendingRequests:     map[string]*state.RequestPromptRecord{},
	}

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: "feishu:app-2:chat:oc_1",
		ThreadID:         "thread-1",
	})
	if len(events) != 1 || events[0].Notice == nil || events[0].Notice.Code != "thread_busy_running" {
		t.Fatalf("expected authoritative active runtime status to produce running-busy notice, got %#v", events)
	}
}

func TestThreadRuntimeStatusUpdateProjectsFlagsWithoutHidingSelectedThread(t *testing.T) {
	now := time.Date(2026, 4, 16, 12, 20, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-1",
		DisplayName:             "droid",
		WorkspaceRoot:           "/data/dl/droid",
		WorkspaceKey:            "/data/dl/droid",
		ShortName:               "droid",
		Online:                  true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "修复登录流程", CWD: "/data/dl/droid", Loaded: true},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1", InstanceID: "inst-1"})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: "surface-1", ThreadID: "thread-1"})

	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:     agentproto.EventThreadRuntimeStatusUpdated,
		ThreadID: "thread-1",
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{
			Type:        agentproto.ThreadRuntimeStatusTypeActive,
			ActiveFlags: []agentproto.ThreadActiveFlag{agentproto.ThreadActiveFlagWaitingOnUserInput},
		},
	})
	snapshot := svc.SurfaceSnapshot("surface-1")
	summary := requireThreadSummary(t, snapshot, "thread-1")
	if summary.RuntimeStatus != string(agentproto.ThreadRuntimeStatusTypeActive) || !summary.WaitingOnUserInput || !summary.Loaded {
		t.Fatalf("expected snapshot to project active waiting status, got %#v", summary)
	}

	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:          agentproto.EventThreadRuntimeStatusUpdated,
		ThreadID:      "thread-1",
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded},
	})
	snapshot = svc.SurfaceSnapshot("surface-1")
	summary = requireThreadSummary(t, snapshot, "thread-1")
	if summary.RuntimeStatus != string(agentproto.ThreadRuntimeStatusTypeNotLoaded) || summary.Loaded {
		t.Fatalf("expected selected thread to remain visible but not loaded, got %#v", summary)
	}
	if snapshot.Attachment.SelectedThreadID != "thread-1" {
		t.Fatalf("expected selected thread to remain pinned after notLoaded update, got %#v", snapshot.Attachment)
	}
}

func TestThreadsSnapshotPreservesActiveRuntimeStatusWhenThreadOmitted(t *testing.T) {
	now := time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-1",
		DisplayName:             "droid",
		WorkspaceRoot:           "/data/dl/droid",
		WorkspaceKey:            "/data/dl/droid",
		ShortName:               "droid",
		Online:                  true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "新会话", CWD: "/data/dl/droid", Loaded: true},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1", InstanceID: "inst-1"})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: "surface-1", ThreadID: "thread-1"})

	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:     agentproto.EventThreadRuntimeStatusUpdated,
		ThreadID: "thread-1",
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{
			Type:        agentproto.ThreadRuntimeStatusTypeActive,
			ActiveFlags: []agentproto.ThreadActiveFlag{agentproto.ThreadActiveFlagWaitingOnUserInput},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionTextMessage, SurfaceSessionID: "surface-1", MessageID: "msg-live-1", Text: "hi"})
	svc.BindPendingRemoteCommand("surface-1", "cmd-live-1")
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		CommandID: "cmd-live-1",
		ThreadID:  "thread-1",
		TurnID:    "turn-1",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
	})

	// Paginated snapshot omits thread-1; it must not downgrade thread-1 to notLoaded.
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:    agentproto.EventThreadsSnapshot,
		Threads: []agentproto.ThreadSnapshotRecord{{ThreadID: "thread-2", ListOrder: 1}},
	})
	summary := requireThreadSummary(t, svc.SurfaceSnapshot("surface-1"), "thread-1")
	if !summary.Loaded || summary.RuntimeStatus != string(agentproto.ThreadRuntimeStatusTypeActive) || !summary.WaitingOnUserInput {
		t.Fatalf("expected omitted thread to retain active waiting status, got %#v", summary)
	}

	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:     agentproto.EventItemDelta,
		ThreadID: "thread-1",
		TurnID:   "turn-1",
		ItemID:   "item-1",
		Delta:    "working",
	})
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:     agentproto.EventItemCompleted,
		ThreadID: "thread-1",
		TurnID:   "turn-1",
		ItemID:   "item-1",
		ItemKind: "agent_message",
		Metadata: map[string]any{"text": "working"},
	})
	summary = requireThreadSummary(t, svc.SurfaceSnapshot("surface-1"), "thread-1")
	if !summary.Loaded || summary.RuntimeStatus != string(agentproto.ThreadRuntimeStatusTypeActive) {
		t.Fatalf("expected active runtime status to remain consistent during turn output, got %#v", summary)
	}

	// Explicit notLoaded update still transitions cleanly.
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:          agentproto.EventThreadRuntimeStatusUpdated,
		ThreadID:      "thread-1",
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded},
	})
	summary = requireThreadSummary(t, svc.SurfaceSnapshot("surface-1"), "thread-1")
	if summary.Loaded || summary.RuntimeStatus != string(agentproto.ThreadRuntimeStatusTypeNotLoaded) {
		t.Fatalf("expected explicit notLoaded update to unload thread, got %#v", summary)
	}
}

func TestThreadsSnapshotAppliesExplicitNotLoadedWhenThreadIncluded(t *testing.T) {
	now := time.Date(2027, 1, 2, 15, 5, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		ShortName:     "droid",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {
				ThreadID:      "thread-1",
				Name:          "活跃会话",
				CWD:           "/data/dl/droid",
				Loaded:        true,
				RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeActive},
			},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1", InstanceID: "inst-1"})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: "surface-1", ThreadID: "thread-1"})

	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind: agentproto.EventThreadsSnapshot,
		Threads: []agentproto.ThreadSnapshotRecord{{
			ThreadID:      "thread-1",
			Loaded:        false,
			RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded},
		}},
	})
	summary := requireThreadSummary(t, svc.SurfaceSnapshot("surface-1"), "thread-1")
	if summary.Loaded || summary.RuntimeStatus != string(agentproto.ThreadRuntimeStatusTypeNotLoaded) {
		t.Fatalf("expected included notLoaded snapshot entry to update thread, got %#v", summary)
	}
}

func TestLoadedTransitionReconcilesStaleNotLoadedRuntimeStatus(t *testing.T) {
	now := time.Date(2027, 1, 2, 15, 10, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		ShortName:     "droid",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {
				ThreadID:      "thread-1",
				Name:          "恢复会话",
				CWD:           "/data/dl/droid",
				Loaded:        false,
				RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded},
			},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1", InstanceID: "inst-1"})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: "surface-1", ThreadID: "thread-1"})

	// Focusing a previously notLoaded thread reconciles RuntimeStatus to idle.
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:     agentproto.EventThreadFocused,
		ThreadID: "thread-1",
	})
	summary := requireThreadSummary(t, svc.SurfaceSnapshot("surface-1"), "thread-1")
	if !summary.Loaded || summary.RuntimeStatus != string(agentproto.ThreadRuntimeStatusTypeIdle) {
		t.Fatalf("expected focused notLoaded thread to reconcile to idle, got %#v", summary)
	}

	// Mark notLoaded again, then start a local turn without RuntimeStatus; must reconcile to active.
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:          agentproto.EventThreadRuntimeStatusUpdated,
		ThreadID:      "thread-1",
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded},
	})
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		ThreadID:  "thread-1",
		TurnID:    "turn-local-1",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
	})
	summary = requireThreadSummary(t, svc.SurfaceSnapshot("surface-1"), "thread-1")
	if !summary.Loaded || summary.RuntimeStatus != string(agentproto.ThreadRuntimeStatusTypeActive) {
		t.Fatalf("expected local turn start to reconcile notLoaded thread to active, got %#v", summary)
	}

	// Finish local turn, mark notLoaded again, then start a remote turn without RuntimeStatus; must reconcile to active.
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:      agentproto.EventTurnCompleted,
		ThreadID:  "thread-1",
		TurnID:    "turn-local-1",
		Status:    "completed",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
	})
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:          agentproto.EventThreadRuntimeStatusUpdated,
		ThreadID:      "thread-1",
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionTextMessage, SurfaceSessionID: "surface-1", MessageID: "msg-1", Text: "hi"})
	svc.BindPendingRemoteCommand("surface-1", "cmd-remote-1")
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		CommandID: "cmd-remote-1",
		ThreadID:  "thread-1",
		TurnID:    "turn-remote-1",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
	})
	summary = requireThreadSummary(t, svc.SurfaceSnapshot("surface-1"), "thread-1")
	if !summary.Loaded || summary.RuntimeStatus != string(agentproto.ThreadRuntimeStatusTypeActive) {
		t.Fatalf("expected remote turn start to reconcile notLoaded thread to active, got %#v", summary)
	}
}

func TestThreadsSnapshotDoesNotDowngradeLiveTurnWhenStaleNotLoadedIncluded(t *testing.T) {
	now := time.Date(2027, 1, 2, 15, 25, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-1",
		DisplayName:             "droid",
		WorkspaceRoot:           "/data/dl/droid",
		WorkspaceKey:            "/data/dl/droid",
		ShortName:               "droid",
		Online:                  true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "运行中会话", CWD: "/data/dl/droid", Loaded: true},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1", InstanceID: "inst-1"})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: "surface-1", ThreadID: "thread-1"})

	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:     agentproto.EventThreadRuntimeStatusUpdated,
		ThreadID: "thread-1",
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{
			Type:        agentproto.ThreadRuntimeStatusTypeActive,
			ActiveFlags: []agentproto.ThreadActiveFlag{agentproto.ThreadActiveFlagWaitingOnUserInput},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionTextMessage, SurfaceSessionID: "surface-1", MessageID: "msg-live-1", Text: "hi"})
	svc.BindPendingRemoteCommand("surface-1", "cmd-live-1")
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		CommandID: "cmd-live-1",
		ThreadID:  "thread-1",
		TurnID:    "turn-1",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
	})

	// Stale in-flight snapshot includes thread-1 with old notLoaded status.
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind: agentproto.EventThreadsSnapshot,
		Threads: []agentproto.ThreadSnapshotRecord{{
			ThreadID:      "thread-1",
			Loaded:        false,
			RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded},
		}},
	})
	summary := requireThreadSummary(t, svc.SurfaceSnapshot("surface-1"), "thread-1")
	if !summary.Loaded || summary.RuntimeStatus != string(agentproto.ThreadRuntimeStatusTypeActive) || !summary.WaitingOnUserInput {
		t.Fatalf("expected stale snapshot notLoaded to be ignored during live turn, got %#v", summary)
	}
}

func requireThreadSummary(t *testing.T, snapshot *control.Snapshot, threadID string) control.ThreadSummary {
	t.Helper()
	if snapshot == nil {
		t.Fatal("expected surface snapshot")
	}
	for _, thread := range snapshot.Threads {
		if thread.ThreadID == threadID {
			return thread
		}
	}
	t.Fatalf("thread %s not found in snapshot %#v", threadID, snapshot.Threads)
	return control.ThreadSummary{}
}
