package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestEventAffectsSurfaceResumeState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		event agentproto.Event
		want  bool
	}{
		{name: "item delta", event: agentproto.Event{Kind: agentproto.EventItemDelta}, want: false},
		{name: "item completed", event: agentproto.Event{Kind: agentproto.EventItemCompleted}, want: true},
		{name: "turn completed", event: agentproto.Event{Kind: agentproto.EventTurnCompleted}, want: true},
		{name: "thread discovered", event: agentproto.Event{Kind: agentproto.EventThreadDiscovered}, want: true},
		{name: "thread runtime status updated", event: agentproto.Event{Kind: agentproto.EventThreadRuntimeStatusUpdated}, want: true},
		{name: "threads snapshot", event: agentproto.Event{Kind: agentproto.EventThreadsSnapshot}, want: true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := eventAffectsSurfaceResumeState(tc.event); got != tc.want {
				t.Fatalf("eventAffectsSurfaceResumeState(%s) = %t, want %t", tc.event.Kind, got, tc.want)
			}
		})
	}
}

func TestEventAffectsBotCapabilitySettingsState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		event agentproto.Event
		want  bool
	}{
		{name: "request resolved", event: agentproto.Event{Kind: agentproto.EventRequestResolved}, want: true},
		{name: "item delta", event: agentproto.Event{Kind: agentproto.EventItemDelta}, want: false},
		{name: "turn completed", event: agentproto.Event{Kind: agentproto.EventTurnCompleted}, want: false},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := eventAffectsBotCapabilitySettingsState(tc.event); got != tc.want {
				t.Fatalf("eventAffectsBotCapabilitySettingsState(%s) = %t, want %t", tc.event.Kind, got, tc.want)
			}
		})
	}
}

func TestShouldLogAgentEvent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		event agentproto.Event
		want  bool
	}{
		{name: "item delta", event: agentproto.Event{Kind: agentproto.EventItemDelta}, want: false},
		{name: "item completed", event: agentproto.Event{Kind: agentproto.EventItemCompleted}, want: true},
		{name: "threads snapshot", event: agentproto.Event{Kind: agentproto.EventThreadsSnapshot}, want: true},
		{name: "system error", event: agentproto.Event{Kind: agentproto.EventSystemError}, want: true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := shouldLogAgentEvent(tc.event); got != tc.want {
				t.Fatalf("shouldLogAgentEvent(%s) = %t, want %t", tc.event.Kind, got, tc.want)
			}
		})
	}
}

func TestIngressPumpIsolatesInstancesAndKeepsPerInstanceFIFO(t *testing.T) {
	pump := newIngressPump()
	for _, item := range []ingressWorkItem{
		{
			instanceID: "inst-a",
			kind:       ingressWorkEvents,
			events:     []agentproto.Event{{Kind: agentproto.EventItemDelta, ItemID: "a-1"}},
		},
		{
			instanceID: "inst-a",
			kind:       ingressWorkEvents,
			events:     []agentproto.Event{{Kind: agentproto.EventItemDelta, ItemID: "a-2"}},
		},
		{
			instanceID: "inst-b",
			kind:       ingressWorkEvents,
			events:     []agentproto.Event{{Kind: agentproto.EventItemDelta, ItemID: "b-1"}},
		},
		{
			instanceID: "inst-b",
			kind:       ingressWorkEvents,
			events:     []agentproto.Event{{Kind: agentproto.EventItemDelta, ItemID: "b-2"}},
		},
	} {
		if err := pump.Enqueue(item); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer func() {
		pump.Close()
		pump.Wait()
	}()

	aStarted := make(chan struct{})
	releaseA := make(chan struct{})
	var mu sync.Mutex
	orderByInst := map[string][]string{}
	bDone := make(chan struct{})
	aDone := make(chan struct{})

	go func() {
		err := pump.Run(ctx, func(item ingressWorkItem) {
			id := item.events[0].ItemID
			if id == "a-1" {
				close(aStarted)
				<-releaseA
			}
			mu.Lock()
			orderByInst[item.instanceID] = append(orderByInst[item.instanceID], id)
			aLen := len(orderByInst["inst-a"])
			bLen := len(orderByInst["inst-b"])
			mu.Unlock()
			if item.instanceID == "inst-b" && bLen == 2 {
				close(bDone)
			}
			if item.instanceID == "inst-a" && aLen == 2 {
				close(aDone)
			}
		})
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("pump run: %v", err)
		}
	}()

	select {
	case <-aStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for inst-a to start")
	}

	select {
	case <-bDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("inst-b blocked behind stalled inst-a handler")
	}

	close(releaseA)
	select {
	case <-aDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for inst-a to finish")
	}

	mu.Lock()
	defer mu.Unlock()
	if got := orderByInst["inst-a"]; len(got) != 2 || got[0] != "a-1" || got[1] != "a-2" {
		t.Fatalf("inst-a FIFO violated: %v", got)
	}
	if got := orderByInst["inst-b"]; len(got) != 2 || got[0] != "b-1" || got[1] != "b-2" {
		t.Fatalf("inst-b FIFO violated: %v", got)
	}
}

func TestIngressPumpEnqueueDoesNotBlockOnSlowHandler(t *testing.T) {
	pump := newIngressPump()
	if err := pump.Enqueue(ingressWorkItem{
		instanceID: "inst-a",
		kind:       ingressWorkEvents,
		events:     []agentproto.Event{{Kind: agentproto.EventItemDelta, ItemID: "a-1"}},
	}); err != nil {
		t.Fatalf("enqueue first item: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer func() {
		pump.Close()
		pump.Wait()
	}()

	started := make(chan struct{})
	release := make(chan struct{})
	processed := make(chan string, 2)
	go func() {
		err := pump.Run(ctx, func(item ingressWorkItem) {
			if item.events[0].ItemID == "a-1" {
				close(started)
				<-release
			}
			processed <- item.events[0].ItemID
		})
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("pump run: %v", err)
		}
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow handler to start")
	}

	enqueueDone := make(chan error, 1)
	go func() {
		enqueueDone <- pump.Enqueue(ingressWorkItem{
			instanceID: "inst-a",
			kind:       ingressWorkEvents,
			events:     []agentproto.Event{{Kind: agentproto.EventItemDelta, ItemID: "a-2"}},
		})
	}()

	select {
	case err := <-enqueueDone:
		if err != nil {
			t.Fatalf("enqueue second item: %v", err)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("enqueue blocked on slow handler")
	}

	close(release)

	for _, expected := range []string{"a-1", "a-2"} {
		select {
		case got := <-processed:
			if got != expected {
				t.Fatalf("processed item = %s, want %s", got, expected)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for processed item %s", expected)
		}
	}
}

func TestAppRelayCallbacksUseIngressPump(t *testing.T) {
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.startIngressPump(ctx, nil)
	defer app.stopIngressPump()

	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		ShortName:     "droid",
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})
	app.rememberRelayConnection("inst-1", 1)

	app.enqueueEvents(context.Background(), relayws.ConnectionMeta{ConnectionID: 1}, "inst-1", []agentproto.Event{{
		Kind: agentproto.EventThreadsSnapshot,
		Threads: []agentproto.ThreadSnapshotRecord{{
			ThreadID: "thread-1",
			Name:     "修复登录流程",
			CWD:      "/data/dl/droid",
			Loaded:   true,
		}},
	}})

	waitForDaemonCondition(t, 2*time.Second, func() bool {
		app.mu.Lock()
		defer app.mu.Unlock()
		inst := app.service.Instance("inst-1")
		return inst != nil && inst.Threads["thread-1"] != nil
	})
}

func TestSyncSurfaceResumeStateForInstanceLockedScopesRecoveryState(t *testing.T) {
	t.Parallel()

	app := newRestoreHintTestApp(t.TempDir())
	seedHeadlessInstance(app, "inst-1", "thread-1")
	seedHeadlessInstance(app, "inst-2", "thread-2")

	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionAttachInstance,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-1",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-2",
		ChatID:           "chat-2",
		ActorUserID:      "user-2",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionAttachInstance,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-2",
		ChatID:           "chat-2",
		ActorUserID:      "user-2",
		InstanceID:       "inst-2",
	})

	app.mu.Lock()
	if err := app.surfaceResumeRuntime.store.Delete("surface-1"); err != nil {
		app.mu.Unlock()
		t.Fatalf("delete surface-1 resume state: %v", err)
	}
	if err := app.surfaceResumeRuntime.store.Delete("surface-2"); err != nil {
		app.mu.Unlock()
		t.Fatalf("delete surface-2 resume state: %v", err)
	}
	delete(app.surfaceResumeRuntime.recovery, "surface-1")
	delete(app.surfaceResumeRuntime.recovery, "surface-2")
	app.syncSurfaceResumeStateForInstanceLocked("inst-1", nil)
	_, entry1 := app.surfaceResumeRuntime.store.Get("surface-1")
	_, entry2 := app.surfaceResumeRuntime.store.Get("surface-2")
	_, recovery1 := app.surfaceResumeRuntime.recovery["surface-1"]
	_, recovery2 := app.surfaceResumeRuntime.recovery["surface-2"]
	app.mu.Unlock()

	if !entry1 {
		t.Fatal("expected scoped surface resume sync to repopulate attached surface")
	}
	if entry2 {
		t.Fatal("expected scoped surface resume sync to skip unrelated attached surface")
	}
	if !recovery1 {
		t.Fatal("expected scoped sync to repopulate attached recovery state")
	}
	if recovery2 {
		t.Fatal("expected scoped sync to skip unrelated recovery state")
	}
}

func TestSyncSurfaceResumeStateForInstanceLockedScopesToAttachedInstance(t *testing.T) {
	t.Parallel()

	app := newRestoreHintTestApp(t.TempDir())
	seedHeadlessInstance(app, "inst-1", "thread-1")
	seedHeadlessInstance(app, "inst-2", "thread-2")

	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionAttachInstance,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-1",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-2",
		ChatID:           "chat-2",
		ActorUserID:      "user-2",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionAttachInstance,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-2",
		ChatID:           "chat-2",
		ActorUserID:      "user-2",
		InstanceID:       "inst-2",
	})

	app.mu.Lock()
	if err := app.surfaceResumeRuntime.store.Delete("surface-1"); err != nil {
		app.mu.Unlock()
		t.Fatalf("delete surface-1 resume state: %v", err)
	}
	if err := app.surfaceResumeRuntime.store.Delete("surface-2"); err != nil {
		app.mu.Unlock()
		t.Fatalf("delete surface-2 resume state: %v", err)
	}
	app.syncSurfaceResumeStateForInstanceLocked("inst-1", nil)
	_, entry1 := app.surfaceResumeRuntime.store.Get("surface-1")
	_, entry2 := app.surfaceResumeRuntime.store.Get("surface-2")
	app.mu.Unlock()

	if !entry1 {
		t.Fatal("expected scoped surface resume sync to repopulate attached surface")
	}
	if entry2 {
		t.Fatal("expected scoped surface resume sync to skip unrelated attached surface")
	}
}

func waitForDaemonCondition(t *testing.T, timeout time.Duration, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !check() {
		t.Fatal("condition not satisfied before timeout")
	}
}

func TestDaemonShutdownWithoutIngressPumpStartReturns(t *testing.T) {
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = app.Shutdown(context.Background())
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown blocked without ingress pump start")
	}
}

func TestIngressPumpCloseRejectsNewWork(t *testing.T) {
	pump := newIngressPump()
	pump.Close()
	if err := pump.Enqueue(ingressWorkItem{
		instanceID: "inst-a",
		kind:       ingressWorkDisconnect,
	}); !errors.Is(err, errIngressPumpClosed) {
		t.Fatalf("expected closed pump error, got %v", err)
	}
}

func TestIngressPumpRejectsDataWhenInstanceQueueFull(t *testing.T) {
	pump := newIngressPump()
	pump.maxPerInstance = 1

	first := ingressWorkItem{
		instanceID:   "inst-a",
		connectionID: 1,
		kind:         ingressWorkEvents,
		events:       []agentproto.Event{{Kind: agentproto.EventItemDelta, ItemID: "a-1"}},
	}
	second := ingressWorkItem{
		instanceID:   "inst-a",
		connectionID: 1,
		kind:         ingressWorkEvents,
		events:       []agentproto.Event{{Kind: agentproto.EventItemDelta, ItemID: "a-2"}},
	}
	if err := pump.Enqueue(first); err != nil {
		t.Fatalf("enqueue first item: %v", err)
	}
	if err := pump.Enqueue(second); !errors.Is(err, errIngressQueueFull) {
		t.Fatalf("expected queue full error, got %v", err)
	}
	if err := pump.Enqueue(ingressWorkItem{
		instanceID:   "inst-a",
		connectionID: 2,
		kind:         ingressWorkHello,
		hello:        &agentproto.Hello{Instance: agentproto.InstanceHello{InstanceID: "inst-a"}},
	}); err != nil {
		t.Fatalf("expected hello to bypass full queue, got %v", err)
	}
}

func TestAppStopIngressPumpWaitsForRunner(t *testing.T) {
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	app.startIngressPump(ctx, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		app.stopIngressPump()
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stopIngressPump blocked")
	}
}

func TestIngressPumpRunReturnsOnContextCancel(t *testing.T) {
	pump := newIngressPump()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := pump.Run(ctx, func(ingressWorkItem) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context canceled", err)
	}
}

func TestIngressPumpConcurrentEnqueueIsSafe(t *testing.T) {
	pump := newIngressPump()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer func() {
		pump.Close()
		pump.Wait()
	}()

	var wg sync.WaitGroup
	gotCh := make(chan string, 4)
	go func() {
		err := pump.Run(ctx, func(item ingressWorkItem) {
			gotCh <- item.instanceID + ":" + item.kind.String()
		})
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("pump run: %v", err)
		}
	}()

	items := []ingressWorkItem{
		{instanceID: "inst-a", kind: ingressWorkDisconnect},
		{instanceID: "inst-b", kind: ingressWorkDisconnect},
		{instanceID: "inst-a", kind: ingressWorkDisconnect},
		{instanceID: "inst-b", kind: ingressWorkDisconnect},
	}
	wg.Add(len(items))
	for _, item := range items {
		go func(item ingressWorkItem) {
			defer wg.Done()
			if err := pump.Enqueue(item); err != nil {
				t.Errorf("enqueue: %v", err)
			}
		}(item)
	}
	wg.Wait()

	for range items {
		select {
		case <-gotCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for concurrent items")
		}
	}
}

func (k ingressWorkKind) String() string {
	return string(k)
}

func TestAppProcessIngressDropsStaleConnectionItems(t *testing.T) {
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID: "inst-1",
		Threads:    map[string]*state.ThreadRecord{},
	})
	app.rememberRelayConnection("inst-1", 2)

	app.processIngressWork(ingressWorkItem{
		instanceID:   "inst-1",
		connectionID: 1,
		kind:         ingressWorkEvents,
		events: []agentproto.Event{{
			Kind: agentproto.EventThreadsSnapshot,
			Threads: []agentproto.ThreadSnapshotRecord{{
				ThreadID: "thread-stale",
				Name:     "stale",
				Loaded:   true,
			}},
		}},
	})

	stats := app.ingress.Stats("inst-1")
	if stats.StaleDropCount != 1 {
		t.Fatalf("expected stale drop count to increment, got %#v", stats)
	}
	if thread := app.service.Instance("inst-1").Threads["thread-stale"]; thread != nil {
		t.Fatalf("expected stale ingress item to be dropped, got %#v", thread)
	}
}

func TestAppHandleIngressOverloadKeepsAttachmentUntilPreservedTurnCompletes(t *testing.T) {
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.service.UpsertInstance(&state.InstanceRecord{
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
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1", InstanceID: "inst-1"})
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: "surface-1", ThreadID: "thread-1"})
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionTextMessage, SurfaceSessionID: "surface-1", MessageID: "msg-1", Text: "你好"})
	app.service.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		ThreadID:  "thread-1",
		TurnID:    "turn-1",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorUnknown},
	})
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionTextMessage, SurfaceSessionID: "surface-1", MessageID: "msg-2", Text: "第二条"})

	app.rememberRelayConnection("inst-1", 7)
	app.handleIngressOverload("inst-1", 7)
	app.processIngressWork(ingressWorkItem{
		instanceID:   "inst-1",
		connectionID: 7,
		kind:         ingressWorkDisconnect,
	})

	surface := app.service.SurfaceSnapshot("surface-1")
	if surface == nil || surface.Attachment.InstanceID != "inst-1" || surface.Attachment.SelectedThreadID != "thread-1" {
		t.Fatalf("expected transport degrade to keep attachment and selected thread, got %#v", surface)
	}

	recovery := app.service.ApplyInstanceConnected("inst-1")
	if len(recovery) != 0 {
		t.Fatalf("expected reconnect to wait for preserved turn completion, got %#v", recovery)
	}
	active := app.service.ActiveRemoteTurns()
	if len(active) != 1 || active[0].SourceMessageID != "msg-1" || active[0].TurnID != "turn-1" {
		t.Fatalf("expected in-flight turn to stay active across reconnect, got %#v", active)
	}

	resumed := app.service.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:      agentproto.EventTurnCompleted,
		ThreadID:  "thread-1",
		TurnID:    "turn-1",
		Status:    "completed",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorUnknown},
	})
	var sawPromptSend bool
	for _, event := range resumed {
		if event.Command != nil && event.Command.Kind == agentproto.CommandPromptSend {
			sawPromptSend = true
		}
	}
	if !sawPromptSend {
		t.Fatalf("expected preserved turn completion to re-dispatch queued work, got %#v", resumed)
	}

	pending := app.service.PendingRemoteTurns()
	if len(pending) != 1 || pending[0].SourceMessageID != "msg-2" {
		t.Fatalf("expected queued work to resume after preserved turn completion, got %#v", pending)
	}
}

type concurrentRecordingGateway struct {
	mu         sync.Mutex
	operations []feishu.Operation
}

func (g *concurrentRecordingGateway) Start(context.Context, feishu.ActionHandler) error { return nil }

func (g *concurrentRecordingGateway) Apply(_ context.Context, operations []feishu.Operation) error {
	g.mu.Lock()
	g.operations = append(g.operations, operations...)
	g.mu.Unlock()
	return nil
}

func (g *concurrentRecordingGateway) hasFinalForSurface(surfaceID, bodySubstring string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, op := range g.operations {
		if op.SurfaceSessionID == surfaceID && op.Kind == feishu.OperationSendCard && strings.Contains(op.CardBody, bodySubstring) {
			return true
		}
	}
	return false
}

type blockingSurfacePreviewer struct {
	blockSurface string
	entered      chan struct{}
	release      chan struct{}
	once         sync.Once
}

func (p *blockingSurfacePreviewer) RewriteFinalBlock(_ context.Context, req previewpkg.FinalBlockPreviewRequest) (previewpkg.FinalBlockPreviewResult, error) {
	if req.SurfaceSessionID == p.blockSurface {
		p.once.Do(func() { close(p.entered) })
		<-p.release
	}
	return previewpkg.FinalBlockPreviewResult{Block: req.Block}, nil
}

func TestFinalBlockPreviewBlockDoesNotStallOtherInstanceDelivery(t *testing.T) {
	gw := &concurrentRecordingGateway{}
	app := New(":0", ":0", gw, agentproto.ServerIdentity{})
	previewer := &blockingSurfacePreviewer{
		blockSurface: "surface-a",
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	app.SetFinalBlockPreviewer(previewer)
	app.finalPreviewTimeout = 5 * time.Second

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.startIngressPump(ctx, nil)
	defer app.stopIngressPump()

	for _, pair := range []struct {
		instID, surfaceID, chatID, threadID string
	}{
		{"inst-a", "surface-a", "chat-a", "thread-a"},
		{"inst-b", "surface-b", "chat-b", "thread-b"},
	} {
		app.service.UpsertInstance(&state.InstanceRecord{
			InstanceID:              pair.instID,
			DisplayName:             pair.instID,
			WorkspaceRoot:           "/data/dl/" + pair.instID,
			WorkspaceKey:            "/data/dl/" + pair.instID,
			ShortName:               pair.instID,
			Online:                  true,
			ObservedFocusedThreadID: pair.threadID,
			Threads: map[string]*state.ThreadRecord{
				pair.threadID: {ThreadID: pair.threadID, Name: pair.threadID, CWD: "/data/dl/" + pair.instID, Loaded: true},
			},
		})
		app.rememberRelayConnection(pair.instID, 1)
		app.service.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: pair.surfaceID, ChatID: pair.chatID, ActorUserID: "user-1", InstanceID: pair.instID})
		app.service.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: pair.surfaceID, ThreadID: pair.threadID})
	}

	app.enqueueEvents(ctx, relayws.ConnectionMeta{ConnectionID: 1}, "inst-a", []agentproto.Event{
		{Kind: agentproto.EventTurnStarted, ThreadID: "thread-a", TurnID: "turn-a", Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI}},
		{Kind: agentproto.EventItemCompleted, ThreadID: "thread-a", TurnID: "turn-a", ItemID: "item-a", ItemKind: "agent_message", Metadata: map[string]any{"text": "answer A"}, Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI}},
		{Kind: agentproto.EventTurnCompleted, ThreadID: "thread-a", TurnID: "turn-a", Status: "completed", Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI}},
	})

	select {
	case <-previewer.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for surface-a preview to start")
	}

	app.enqueueEvents(ctx, relayws.ConnectionMeta{ConnectionID: 1}, "inst-b", []agentproto.Event{
		{Kind: agentproto.EventTurnStarted, ThreadID: "thread-b", TurnID: "turn-b", Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI}},
		{Kind: agentproto.EventItemCompleted, ThreadID: "thread-b", TurnID: "turn-b", ItemID: "item-b", ItemKind: "agent_message", Metadata: map[string]any{"text": "answer B"}, Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI}},
		{Kind: agentproto.EventTurnCompleted, ThreadID: "thread-b", TurnID: "turn-b", Status: "completed", Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI}},
	})

	// surface-b must finish delivery while surface-a is still blocked in RewriteFinalBlock.
	waitForDaemonCondition(t, 500*time.Millisecond, func() bool {
		return gw.hasFinalForSurface("surface-b", "answer B")
	})
	if gw.hasFinalForSurface("surface-a", "answer A") {
		t.Fatal("surface-a delivered before preview was released")
	}

	close(previewer.release)
	waitForDaemonCondition(t, 2*time.Second, func() bool {
		return gw.hasFinalForSurface("surface-a", "answer A")
	})
}

func TestIngressPumpCloseDrainsAlreadyEnqueuedInstances(t *testing.T) {
	pump := newIngressPump()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	got := map[string]bool{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := pump.Run(ctx, func(item ingressWorkItem) {
			mu.Lock()
			got[item.instanceID] = true
			mu.Unlock()
		}); err != nil {
			t.Errorf("pump run: %v", err)
		}
	}()

	for _, inst := range []string{"inst-1", "inst-2", "inst-3", "inst-4"} {
		if err := pump.Enqueue(ingressWorkItem{
			instanceID: inst,
			kind:       ingressWorkEvents,
			events:     []agentproto.Event{{Kind: agentproto.EventItemDelta, ItemID: inst}},
		}); err != nil {
			t.Fatalf("enqueue %s: %v", inst, err)
		}
	}
	pump.Close()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pump did not finish after Close")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, inst := range []string{"inst-1", "inst-2", "inst-3", "inst-4"} {
		if !got[inst] {
			t.Fatalf("enqueued item for %s dropped on Close", inst)
		}
	}
}

type ctxBlockingPreviewer struct {
	entered chan struct{}
	once    sync.Once
}

func (p *ctxBlockingPreviewer) RewriteFinalBlock(ctx context.Context, req previewpkg.FinalBlockPreviewRequest) (previewpkg.FinalBlockPreviewResult, error) {
	p.once.Do(func() { close(p.entered) })
	<-ctx.Done()
	return previewpkg.FinalBlockPreviewResult{Block: req.Block}, ctx.Err()
}

func TestStopIngressPumpCancelsBlockedFinalPreviewImmediately(t *testing.T) {
	app := New(":0", ":0", &concurrentRecordingGateway{}, agentproto.ServerIdentity{})
	previewer := &ctxBlockingPreviewer{entered: make(chan struct{})}
	app.SetFinalBlockPreviewer(previewer)
	app.finalPreviewTimeout = 30 * time.Second

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.startIngressPump(ctx, nil)

	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-a",
		DisplayName:             "inst-a",
		WorkspaceRoot:           "/data/dl/inst-a",
		WorkspaceKey:            "/data/dl/inst-a",
		ShortName:               "inst-a",
		Online:                  true,
		ObservedFocusedThreadID: "thread-a",
		Threads: map[string]*state.ThreadRecord{
			"thread-a": {ThreadID: "thread-a", Name: "thread-a", CWD: "/data/dl/inst-a", Loaded: true},
		},
	})
	app.rememberRelayConnection("inst-a", 1)
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-a", ChatID: "chat-a", ActorUserID: "user-1", InstanceID: "inst-a"})
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: "surface-a", ThreadID: "thread-a"})

	app.enqueueEvents(ctx, relayws.ConnectionMeta{ConnectionID: 1}, "inst-a", []agentproto.Event{
		{Kind: agentproto.EventTurnStarted, ThreadID: "thread-a", TurnID: "turn-a", Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI}},
		{Kind: agentproto.EventItemCompleted, ThreadID: "thread-a", TurnID: "turn-a", ItemID: "item-a", ItemKind: "agent_message", Metadata: map[string]any{"text": "answer A"}, Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI}},
		{Kind: agentproto.EventTurnCompleted, ThreadID: "thread-a", TurnID: "turn-a", Status: "completed", Initiator: agentproto.Initiator{Kind: agentproto.InitiatorLocalUI}},
	})

	select {
	case <-previewer.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for preview to enter")
	}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		app.stopIngressPump()
	}()

	select {
	case <-stopped:
	case <-time.After(1 * time.Second):
		t.Fatal("stopIngressPump hung on blocked final preview instead of cancelling lifecycle ctx")
	}
}
