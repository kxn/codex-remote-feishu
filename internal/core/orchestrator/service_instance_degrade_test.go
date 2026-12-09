package orchestrator

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestApplyInstanceTransportDegradedKeepsAttachmentAndQueuedWork(t *testing.T) {
	now := time.Date(2026, 4, 4, 12, 0, 0, 0, time.UTC)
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
			"thread-1": {ThreadID: "thread-1", Name: "修复登录流程", CWD: "/data/dl/droid"},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1", InstanceID: "inst-1"})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: "surface-1", ThreadID: "thread-1"})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-1",
		MessageID:        "msg-1",
		Text:             "你好",
	})
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		ThreadID:  "thread-1",
		TurnID:    "turn-1",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorUnknown},
	})
	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:     agentproto.EventItemDelta,
		ThreadID: "thread-1",
		TurnID:   "turn-1",
		ItemID:   "item-1",
		ItemKind: "agent_message",
		Delta:    "部分输出",
	})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-1",
		MessageID:        "msg-2",
		Text:             "第二条",
	})

	events := svc.ApplyInstanceTransportDegraded("inst-1", true)
	if svc.turns.activeRemote["inst-1"] == nil {
		t.Fatalf("expected active remote ownership to stay during transport degrade")
	}
	if svc.root.Instances["inst-1"].Online || svc.root.Instances["inst-1"].ActiveTurnID != "" {
		t.Fatalf("expected instance to become offline without active turn, got %#v", svc.root.Instances["inst-1"])
	}
	if len(svc.itemBuffers) == 0 {
		t.Fatalf("expected turn buffers to remain available while waiting for recovery")
	}

	surface := svc.root.Surfaces["surface-1"]
	if surface.ActiveQueueItemID != "queue-1" {
		t.Fatalf("expected active queue item to stay attached on transport degrade, got %s", surface.ActiveQueueItemID)
	}
	if surface.AttachedInstanceID != "inst-1" || surface.SelectedThreadID != "thread-1" {
		t.Fatalf("expected attachment and selected thread to stay, got %+v", surface)
	}
	active := surface.QueueItems["queue-1"]
	if active == nil || active.Status != state.QueueItemRunning {
		t.Fatalf("expected active queue item to stay running on transport degrade, got %#v", active)
	}
	queued := surface.QueueItems["queue-2"]
	if queued == nil || queued.Status != state.QueueItemQueued {
		t.Fatalf("expected queued item to remain queued on transport degrade, got %#v", queued)
	}
	snapshot := svc.SurfaceSnapshot("surface-1")
	if snapshot == nil || snapshot.Attachment.InstanceID != "inst-1" || snapshot.Dispatch.InstanceOnline || snapshot.Dispatch.QueuedCount != 1 || snapshot.Dispatch.ActiveItemStatus != string(state.QueueItemRunning) {
		t.Fatalf("expected snapshot to retain offline attachment and queued work, got %#v", snapshot)
	}

	var sawTypingOff, sawNotice bool
	for _, event := range events {
		if event.PendingInput != nil && event.PendingInput.QueueItemID == "queue-1" && event.PendingInput.TypingOff {
			sawTypingOff = true
		}
		if event.Notice != nil && event.Notice.Code == "attached_instance_transport_degraded" {
			sawNotice = true
		}
	}
	if !sawTypingOff || !sawNotice {
		t.Fatalf("expected typing-off and degraded notice, got %#v", events)
	}

	recovery := svc.ApplyInstanceConnected("inst-1")
	if surface.ActiveQueueItemID != "queue-1" {
		t.Fatalf("expected original active work to stay bound after reconnect, got active=%s", surface.ActiveQueueItemID)
	}
	if len(recovery) != 0 {
		t.Fatalf("expected reconnect to wait for the in-flight turn before dispatching queued work, got %#v", recovery)
	}

	finished := svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:      agentproto.EventTurnCompleted,
		ThreadID:  "thread-1",
		TurnID:    "turn-1",
		Status:    "completed",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorUnknown},
	})
	if surface.ActiveQueueItemID != "queue-2" {
		t.Fatalf("expected queued work to resume after preserved turn completed, got active=%s", surface.ActiveQueueItemID)
	}
	resumed := surface.QueueItems["queue-2"]
	if resumed == nil || resumed.Status != state.QueueItemDispatching {
		t.Fatalf("expected queued item to re-dispatch after preserved turn completed, got %#v", resumed)
	}
	var sawCommand bool
	for _, event := range finished {
		if event.Command != nil && event.Command.Kind == agentproto.CommandPromptSend {
			sawCommand = true
		}
	}
	if !sawCommand {
		t.Fatalf("expected preserved turn completion to dispatch queued work, got %#v", finished)
	}
}
