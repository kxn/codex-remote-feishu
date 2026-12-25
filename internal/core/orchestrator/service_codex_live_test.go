package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func newCodexLiveTestService(t *testing.T) *Service {
	t.Helper()
	now := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
		nodes: []NodeOptionInfo{{
			ID:       "node:local",
			Online:   true,
			Backends: []string{"codex", "codex-live"},
		}},
	})
	return svc
}

func TestCodexLiveModeSwitchConcurrentAttachAndSubscribeLifecycle(t *testing.T) {
	svc := newCodexLiveTestService(t)
	ws := "/tmp/live-repo"

	// Two separate private surfaces switch to codex-live (also testing "live" alias).
	s1 := "feishu:gw1:user:u1"
	s2 := "feishu:gw2:user:u2"
	for _, sid := range []string{s1, s2} {
		gw := strings.Split(sid, ":")[1]
		events := svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionModeCommand,
			SurfaceSessionID: sid,
			GatewayID:        gw,
			ChatID:           "oc_" + gw,
			Text:             "/mode live",
		})
		if len(events) == 0 {
			t.Fatalf("expected mode switch events for %s", sid)
		}
		if got := svc.SurfaceBackend(sid); got != agentproto.BackendCodexLive {
			t.Fatalf("SurfaceBackend(%s) = %q, want codex-live", sid, got)
		}
	}

	// Register two distinct codex-live WS instances pointing to the same workspace & thread.
	for _, instID := range []string{"inst-live-1", "inst-live-2"} {
		svc.UpsertInstance(&state.InstanceRecord{
			InstanceID:    instID,
			Online:        true,
			Managed:       true,
			Source:        "headless",
			Backend:       agentproto.BackendCodexLive,
			WorkspaceRoot: ws,
			WorkspaceKey:  ws,
			Threads: map[string]*state.ThreadRecord{
				"thr-shared": {
					ThreadID:     "thr-shared",
					Name:         "Shared Desktop Thread",
					WorkspaceKey: ws,
					CWD:          ws,
					Loaded:       true,
					RuntimeStatus: &agentproto.ThreadRuntimeStatus{
						Type: agentproto.ThreadRuntimeStatusTypeActive,
					},
					LastUsedAt: time.Now().UTC(),
				},
			},
		})
	}

	// Surface 1 attaches inst-live-1 and selects thr-shared -> must emit CommandThreadSubscribe immediately.
	ev1 := svc.attachInstance(svc.root.Surfaces[s1], "inst-live-1")
	ev1 = append(ev1, svc.useThread(svc.root.Surfaces[s1], "thr-shared", false)...)
	var sawSub1 bool
	for _, ev := range ev1 {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandThreadSubscribe && ev.Command.Target.ThreadID == "thr-shared" {
			if ev.TargetInstanceID != "inst-live-1" {
				t.Fatalf("expected TargetInstanceID=inst-live-1 on subscribe, got %q", ev.TargetInstanceID)
			}
			sawSub1 = true
		}
	}
	if !sawSub1 {
		t.Fatalf("expected immediate CommandThreadSubscribe on /use for s1")
	}

	// Surface 2 attaches inst-live-2 on the EXACT SAME workspace & thread (no mutual exclusion!).
	if owner := svc.workspaceBusyOwnerForSurface(svc.root.Surfaces[s2], ws); owner != nil {
		t.Fatalf("codex-live must not see workspace busy owner, got %s", owner.SurfaceSessionID)
	}
	ev2 := svc.attachInstance(svc.root.Surfaces[s2], "inst-live-2")
	ev2 = append(ev2, svc.useThread(svc.root.Surfaces[s2], "thr-shared", false)...)
	var sawSub2 bool
	for _, ev := range ev2 {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandThreadSubscribe && ev.Command.Target.ThreadID == "thr-shared" {
			sawSub2 = true
		}
	}
	if !sawSub2 {
		t.Fatalf("expected immediate CommandThreadSubscribe on /use for s2 without exclusivity error")
	}

	// /new on s1 unsubscribes thr-shared and enters RouteModeNewThreadReady.
	evNew := svc.prepareNewThread(svc.root.Surfaces[s1])
	var sawUnsub bool
	for _, ev := range evNew {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandThreadUnsubscribe && ev.Command.Target.ThreadID == "thr-shared" {
			if ev.TargetInstanceID != "inst-live-1" {
				t.Fatalf("expected TargetInstanceID=inst-live-1 on unsubscribe, got %q", ev.TargetInstanceID)
			}
			sawUnsub = true
		}
	}
	if !sawUnsub || svc.root.Surfaces[s1].RouteMode != state.RouteModeNewThreadReady {
		t.Fatalf("expected CommandThreadUnsubscribe and RouteModeNewThreadReady on /new, sawUnsub=%v route=%s", sawUnsub, svc.root.Surfaces[s1].RouteMode)
	}
	if !NonTurnAgentCommand(agentproto.CommandThreadSubscribe) || !NonTurnAgentCommand(agentproto.CommandThreadUnsubscribe) {
		t.Fatalf("expected subscribe/unsubscribe to be classified as NonTurnAgentCommand")
	}
}

func TestCodexLiveExternalTurnQueueEchoApprovalAndSettingsSync(t *testing.T) {
	svc := newCodexLiveTestService(t)
	ws := "/tmp/live-collab"
	sid := "feishu:gw1:user:u1"

	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		Text:             "/mode codex-live",
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-live-1",
		Online:        true,
		Managed:       true,
		Source:        "headless",
		Backend:       agentproto.BackendCodexLive,
		WorkspaceRoot: ws,
		WorkspaceKey:  ws,
		Threads: map[string]*state.ThreadRecord{
			"thr-1": {ThreadID: "thr-1", Name: "Desktop", WorkspaceKey: ws, CWD: ws, Loaded: true},
		},
	})
	surface := svc.root.Surfaces[sid]
	svc.attachInstance(surface, "inst-live-1")
	svc.useThread(surface, "thr-1", false)

	// 1. External client starts a turn -> surface enters DispatchModePausedForLocal SILENTLY (no "VS Code" notice).
	startEvs := svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		ThreadID:  "thr-1",
		TurnID:    "turn-ext-1",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
	})
	for _, ev := range startEvs {
		if ev.Notice != nil && ev.Notice.Code == "local_activity_detected" {
			t.Fatalf("codex-live must not emit legacy VS Code local_activity_detected notice")
		}
	}
	if surface.DispatchMode != state.DispatchModePausedForLocal {
		t.Fatalf("expected DispatchModePausedForLocal during external turn, got %s", surface.DispatchMode)
	}

	// 2. Feishu user sends a message while external turn is running -> must QUEUE, not send immediately.
	msgEvs := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		MessageID:        "om-feishu-1",
		ActorUserID:      "u1",
		Text:             "queued feishu question",
	})
	for _, ev := range msgEvs {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandPromptSend {
			t.Fatalf("feishu message must queue while external turn is active, not dispatch immediately")
		}
	}
	if len(surface.QueuedQueueItemIDs) != 1 {
		t.Fatalf("expected 1 queued item, got %d", len(surface.QueuedQueueItemIDs))
	}

	// 3. External user_message item arrives on both ItemStarted & ItemCompleted -> echoes ONCE.
	echo1 := svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventItemStarted,
		ThreadID:  "thr-1",
		TurnID:    "turn-ext-1",
		ItemID:    "item-u1",
		ItemKind:  "user_message",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
		Metadata:  map[string]any{"text": "fix the bug"},
	})
	echo2 := svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventItemCompleted,
		ThreadID:  "thr-1",
		TurnID:    "turn-ext-1",
		ItemID:    "item-u1",
		ItemKind:  "user_message",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
		Metadata:  map[string]any{"text": "fix the bug"},
	})
	echoCount := 0
	for _, ev := range append(echo1, echo2...) {
		if ev.Notice != nil && ev.Notice.Code == "codex_live_external_user_message" && strings.Contains(ev.Notice.Text, "fix the bug") {
			echoCount++
		}
	}
	if echoCount != 1 {
		t.Fatalf("expected external user message echo exactly once, got %d", echoCount)
	}

	// 4. External turn triggers approval request -> Feishu presents request card; external resolution clears it.
	reqEvs := svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventRequestStarted,
		ThreadID:  "thr-1",
		TurnID:    "turn-ext-1",
		RequestID: "req-ext-1",
		Status:    "pending",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
		Metadata: map[string]any{
			"requestType": "approval",
			"requestKind": "approval_command",
			"title":       "需要确认执行命令",
			"body":        "rm -rf /tmp/x",
		},
	})
	var sawApprovalCard bool
	for _, ev := range reqEvs {
		if ev.RequestView != nil && ev.RequestView.RequestID == "req-ext-1" {
			sawApprovalCard = true
		}
	}
	if !sawApprovalCard {
		t.Fatalf("expected approval card on Feishu for external turn request, got %+v", reqEvs)
	}
	svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventRequestResolved,
		ThreadID:  "thr-1",
		TurnID:    "turn-ext-1",
		RequestID: "req-ext-1",
		Status:    "resolved",
	})
	if len(surface.PendingRequests) != 0 {
		t.Fatalf("expected pending requests cleared after external resolution, got %d", len(surface.PendingRequests))
	}

	// 5. External assistant output + turn/completed -> restores DispatchModeNormal AND immediately dispatches queued Feishu item!
	svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventItemCompleted,
		ThreadID:  "thr-1",
		TurnID:    "turn-ext-1",
		ItemID:    "item-a1",
		ItemKind:  "agent_message",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
		Metadata:  map[string]any{"text": "fixed it"},
	})
	doneEvs := svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventTurnCompleted,
		ThreadID:  "thr-1",
		TurnID:    "turn-ext-1",
		Status:    "completed",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
	})
	var sawReply, sawDispatchedPrompt bool
	for _, ev := range doneEvs {
		if (ev.TimelineText != nil && strings.Contains(ev.TimelineText.Text, "fixed it")) ||
			(ev.Block != nil && strings.Contains(ev.Block.Text, "fixed it")) {
			sawReply = true
		}
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandPromptSend && ev.Command.Target.ThreadID == "thr-1" {
			sawDispatchedPrompt = true
		}
	}
	if !sawReply || !sawDispatchedPrompt {
		t.Fatalf("expected external reply + queued prompt dispatch on completion: sawReply=%v sawDispatch=%v events=%+v", sawReply, sawDispatchedPrompt, doneEvs)
	}
	if surface.DispatchMode != state.DispatchModeNormal {
		t.Fatalf("expected DispatchModeNormal restored, got %s", surface.DispatchMode)
	}

	// 6. EventThreadSettingsUpdated syncs model/effort onto the thread, and loaded badge renders.
	svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:     agentproto.EventThreadSettingsUpdated,
		ThreadID: "thr-1",
		ThreadSettings: &agentproto.ThreadSettingsUpdate{
			ThreadID:        "thr-1",
			Model:           "gpt-5.4-mini",
			ReasoningEffort: "xhigh",
		},
	})
	thread := svc.root.Instances["inst-live-1"].Threads["thr-1"]
	if thread.ExplicitModel != "gpt-5.4-mini" || thread.ExplicitReasoningEffort != "xhigh" {
		t.Fatalf("expected synced model/effort on thread, got %+v", thread)
	}
	if badge := codexLiveThreadStatusBadge(thread); badge != "🟢 已打开" {
		t.Fatalf("expected loaded badge, got %q", badge)
	}
}

func TestCodexLiveLongExternalTurnDoesNotExpireWatchdog(t *testing.T) {
	now := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
		nodes: []NodeOptionInfo{{
			ID:       "node:local",
			Online:   true,
			Backends: []string{"codex", "codex-live"},
		}},
	})
	ws := "/tmp/live-long-turn"
	sid := "feishu:gw1:user:u1"
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		Text:             "/mode codex-live",
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-live-1",
		Online:        true,
		Managed:       true,
		Source:        "headless",
		Backend:       agentproto.BackendCodexLive,
		WorkspaceRoot: ws,
		WorkspaceKey:  ws,
		Threads: map[string]*state.ThreadRecord{
			"thr-1": {ThreadID: "thr-1", Name: "Long Desktop", WorkspaceKey: ws, CWD: ws, Loaded: true},
		},
	})
	surface := svc.root.Surfaces[sid]
	svc.attachInstance(surface, "inst-live-1")
	svc.useThread(surface, "thr-1", false)

	svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		ThreadID:  "thr-1",
		TurnID:    "turn-long-1",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
	})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		MessageID:        "om-q-1",
		ActorUserID:      "u1",
		Text:             "wait for desktop",
	})

	// Advance clock by 60s (> LocalPauseMaxWait 15s) -> must remain paused and queued!
	tickEvs := svc.Tick(now.Add(60 * time.Second))
	for _, ev := range tickEvs {
		if ev.Notice != nil && ev.Notice.Code == "local_activity_watchdog_resumed" {
			t.Fatalf("codex-live must not fire local_activity_watchdog_resumed: %+v", ev)
		}
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandPromptSend {
			t.Fatalf("codex-live must not dispatch queued prompt before turn/completed")
		}
	}
	if surface.DispatchMode != state.DispatchModePausedForLocal || len(surface.QueuedQueueItemIDs) != 1 {
		t.Fatalf("expected surface paused with 1 queued item after 60s tick, got mode=%s queued=%d", surface.DispatchMode, len(surface.QueuedQueueItemIDs))
	}

	doneEvs := svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventTurnCompleted,
		ThreadID:  "thr-1",
		TurnID:    "turn-long-1",
		Status:    "completed",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
	})
	if findAgentCommand(doneEvs, agentproto.CommandPromptSend) == nil {
		t.Fatalf("expected queued prompt dispatched after external turn/completed")
	}
}

func TestCodexLiveMidTurnAttachViaRuntimeStatusPausesAndDispatchesOnIdle(t *testing.T) {
	svc := newCodexLiveTestService(t)
	ws := "/tmp/live-mid-attach"
	sid := "feishu:gw1:user:u1"
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		Text:             "/mode codex-live",
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-live-1",
		Online:        true,
		Managed:       true,
		Source:        "headless",
		Backend:       agentproto.BackendCodexLive,
		WorkspaceRoot: ws,
		WorkspaceKey:  ws,
		Threads: map[string]*state.ThreadRecord{
			"thr-1": {ThreadID: "thr-1", Name: "Mid Turn", WorkspaceKey: ws, CWD: ws, Loaded: true},
		},
	})
	surface := svc.root.Surfaces[sid]
	svc.attachInstance(surface, "inst-live-1")
	svc.useThread(surface, "thr-1", false)

	// Mid-turn subscribe emits EventThreadRuntimeStatusUpdated(active) -> surface enters DispatchModePausedForLocal.
	svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:          agentproto.EventThreadRuntimeStatusUpdated,
		ThreadID:      "thr-1",
		Loaded:        true,
		Status:        "active",
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeActive},
	})
	if surface.DispatchMode != state.DispatchModePausedForLocal {
		t.Fatalf("expected DispatchModePausedForLocal after active runtime status, got %s", surface.DispatchMode)
	}

	msgEvs := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		MessageID:        "om-mid-1",
		ActorUserID:      "u1",
		Text:             "wait until idle",
	})
	if findAgentCommand(msgEvs, agentproto.CommandPromptSend) != nil || len(surface.QueuedQueueItemIDs) != 1 {
		t.Fatalf("expected Feishu prompt queued while subscribed thread is active")
	}

	// Thread transitions back to idle -> restores DispatchModeNormal and dispatches queued prompt.
	idleEvs := svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:          agentproto.EventThreadRuntimeStatusUpdated,
		ThreadID:      "thr-1",
		Loaded:        true,
		Status:        "idle",
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeIdle},
	})
	if surface.DispatchMode != state.DispatchModeNormal {
		t.Fatalf("expected DispatchModeNormal after idle runtime status, got %s", surface.DispatchMode)
	}
	if findAgentCommand(idleEvs, agentproto.CommandPromptSend) == nil {
		t.Fatalf("expected queued prompt dispatched when thread returns idle")
	}
}

func TestCodexLiveSwitchOrNewWhileExternalTurnRunningAndCrossThreadIsolation(t *testing.T) {
	svc := newCodexLiveTestService(t)
	ws := "/tmp/live-switch"
	sid := "feishu:gw1:user:u1"
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		Text:             "/mode codex-live",
	})
	inst := &state.InstanceRecord{
		InstanceID:    "inst-live-1",
		Online:        true,
		Managed:       true,
		Source:        "headless",
		Backend:       agentproto.BackendCodexLive,
		WorkspaceRoot: ws,
		WorkspaceKey:  ws,
		Threads: map[string]*state.ThreadRecord{
			"thr-1": {ThreadID: "thr-1", Name: "One", WorkspaceKey: ws, CWD: ws, Loaded: true},
			"thr-2": {ThreadID: "thr-2", Name: "Two", WorkspaceKey: ws, CWD: ws, Loaded: true},
		},
	}
	svc.UpsertInstance(inst)
	surface := svc.root.Surfaces[sid]
	svc.attachInstance(surface, "inst-live-1")
	svc.useThread(surface, "thr-1", false)

	// External turn on unsubscribed thr-other must NOT echo into surface or pause surface or poison inst.ActiveTurnID.
	unsubStart := svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		ThreadID:  "thr-other",
		TurnID:    "turn-other",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
	})
	unsubUser := svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventItemStarted,
		ThreadID:  "thr-other",
		TurnID:    "turn-other",
		ItemID:    "item-other-u",
		ItemKind:  "user_message",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
		Metadata:  map[string]any{"text": "secret other thread prompt"},
	})
	for _, ev := range append(unsubStart, unsubUser...) {
		if ev.Notice != nil && ev.Notice.Code == "codex_live_external_user_message" {
			t.Fatalf("must not echo unsubscribed thread user message into surface viewing thr-1")
		}
	}
	if surface.DispatchMode == state.DispatchModePausedForLocal || inst.ActiveTurnID != "" {
		t.Fatalf("unsubscribed thread must not pause surface or set inst.ActiveTurnID (mode=%s activeTurn=%s)", surface.DispatchMode, inst.ActiveTurnID)
	}

	// Start external turn on thr-1 -> surface enters DispatchModePausedForLocal and inst tracks ActiveTurnID.
	svc.ApplyAgentEvent("inst-live-1", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		ThreadID:  "thr-1",
		TurnID:    "turn-thr1",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI},
	})
	if surface.DispatchMode != state.DispatchModePausedForLocal || inst.ActiveTurnID != "turn-thr1" {
		t.Fatalf("expected thr-1 paused and active turn tracked, got mode=%s activeTurn=%q", surface.DispatchMode, inst.ActiveTurnID)
	}

	// Switching to thr-2 while thr-1 external turn is active must clear pause/active turn and allow immediate dispatch on thr-2.
	switchEvs := svc.useThread(surface, "thr-2", false)
	if surface.DispatchMode != state.DispatchModeNormal || inst.ActiveTurnID != "" {
		t.Fatalf("switching away from busy thr-1 must clear pause & ActiveTurnID, got mode=%s activeTurn=%q", surface.DispatchMode, inst.ActiveTurnID)
	}
	var unsubThr1, subThr2 bool
	for _, ev := range switchEvs {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandThreadUnsubscribe && ev.Command.Target.ThreadID == "thr-1" {
			unsubThr1 = true
		}
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandThreadSubscribe && ev.Command.Target.ThreadID == "thr-2" {
			subThr2 = true
		}
	}
	if !unsubThr1 || !subThr2 {
		t.Fatalf("expected unsubscribe(thr-1) and subscribe(thr-2), got unsub=%v sub=%v", unsubThr1, subThr2)
	}
	promptOnThr2 := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		MessageID:        "om-thr2-1",
		ActorUserID:      "u1",
		Text:             "run on thr-2 immediately",
	})
	if cmd := findAgentCommand(promptOnThr2, agentproto.CommandPromptSend); cmd == nil || cmd.Target.ThreadID != "thr-2" {
		t.Fatalf("expected immediate CommandPromptSend on thr-2, got %+v", promptOnThr2)
	}
}

func TestCodexLiveForeignCompletionCannotSplitActiveTurnOrBlockQueue(t *testing.T) {
	svc := newCodexLiveTestService(t)
	const sid = "feishu:gw1:user:u1"
	const ws = "/tmp/live-overlap"
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionModeCommand, SurfaceSessionID: sid, GatewayID: "gw1", ChatID: "oc_gw1", Text: "/mode live"})
	inst := &state.InstanceRecord{
		InstanceID: "live", Online: true, Managed: true, Source: "headless",
		Backend: agentproto.BackendCodexLive, WorkspaceRoot: ws, WorkspaceKey: ws,
		Threads: map[string]*state.ThreadRecord{"main": {ThreadID: "main", WorkspaceKey: ws, CWD: ws, Loaded: true}},
	}
	svc.UpsertInstance(inst)
	surface := svc.root.Surfaces[sid]
	svc.attachInstance(surface, inst.InstanceID)
	svc.useThread(surface, "main", false)
	send := func(id string) {
		svc.ApplySurfaceAction(control.Action{Kind: control.ActionTextMessage, SurfaceSessionID: sid, GatewayID: "gw1", ChatID: "oc_gw1", MessageID: id, Text: id})
	}
	send("first")
	parent := agentproto.Event{Kind: agentproto.EventTurnStarted, ThreadID: "main", TurnID: "root", Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: sid}}
	svc.ApplyAgentEvent(inst.InstanceID, parent)
	if inst.ActiveTurnID != "root" || surface.ActiveQueueItemID == "" {
		t.Fatal("remote turn did not start")
	}
	// Even a wrapper without subagent annotations must not corrupt the tracked turn.
	other := agentproto.Event{Kind: agentproto.EventTurnStarted, ThreadID: "other", TurnID: "other-turn", Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI}}
	svc.ApplyAgentEvent(inst.InstanceID, other)
	if inst.ObservedFocusedThreadID == "other" || surface.DispatchMode != state.DispatchModeNormal {
		t.Fatal("unselected thread stole focus or paused the queue")
	}
	other.Kind, other.Status = agentproto.EventTurnCompleted, "completed"
	svc.ApplyAgentEvent(inst.InstanceID, other)
	if inst.ActiveThreadID != "main" || inst.ActiveTurnID != "root" {
		t.Errorf("foreign completion changed owner to %q/%q", inst.ActiveThreadID, inst.ActiveTurnID)
	}
	parent.Kind, parent.Status = agentproto.EventTurnCompleted, "completed"
	svc.ApplyAgentEvent(inst.InstanceID, parent)
	send("second")
	send("third")
	active := surface.QueueItems[surface.ActiveQueueItemID]
	if inst.ActiveTurnID != "" || active == nil || active.SourceMessageID != "second" || len(surface.QueuedQueueItemIDs) != 1 || surface.QueueItems[surface.QueuedQueueItemIDs[0]].SourceMessageID != "third" {
		t.Fatalf("expected FIFO dispatch after parent completion, turn=%q active=%q queued=%v", inst.ActiveTurnID, surface.ActiveQueueItemID, surface.QueuedQueueItemIDs)
	}
}
