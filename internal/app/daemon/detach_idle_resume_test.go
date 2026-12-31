package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

type detachIdleCheckGateway struct {
	recordingGateway
	once func()
}

func (g *detachIdleCheckGateway) Apply(ctx context.Context, ops []feishu.Operation) error {
	if f := g.once; f != nil {
		g.once = nil
		f()
	}
	return g.recordingGateway.Apply(ctx, ops)
}

func TestDetachDuringTurnDoesNotRepersistResumeOnIdleEvent(t *testing.T) {
	ctx := context.Background()
	const sid, iid = "feishu:app-1:user:u1", "inst-headless-1"
	const tid, turn = "thread-1", "turn-1"

	a := newRestoreHintTestApp(t.TempDir())
	g := &detachIdleCheckGateway{}
	a.gateway = g

	var stopped, interrupt, tick, rebound bool
	a.sendAgentCommand = func(_ string, c agentproto.Command) error {
		if c.Kind == agentproto.CommandTurnInterrupt && c.Target.TurnID == turn {
			interrupt = true
		}
		return nil
	}
	a.startHeadless = func(relayruntime.HeadlessLaunchOptions) (int, error) {
		t.Fatal("unexpected headless launch")
		return 0, nil
	}
	a.stopProcess = func(int, time.Duration) error {
		stopped = true
		return nil
	}

	seedHeadlessInstance(a, iid, tid)
	a.service.Instance(iid).PID = 12345

	act := control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: sid,
		ThreadID:         tid,
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "u1",
	}
	a.HandleAction(ctx, act)
	surf := a.service.Surface(sid)
	attached := func() bool { return surf.AttachedInstanceID == iid && surf.SelectedThreadID == tid }
	saved := func() bool {
		x := a.SurfaceResumeState(sid)
		return x != nil && x.ResumeThreadID == tid
	}
	if surf == nil || !attached() || !saved() {
		t.Fatal("setup failed")
	}

	startToolTestRemoteTurn(t, a, sid, iid, tid, turn)
	act.Kind = control.ActionDetach
	act.ThreadID = ""
	a.HandleAction(ctx, act)
	if !interrupt || !surf.Abandoning || !attached() || saved() {
		t.Fatal("expected detach pending and resume target cleared")
	}

	// An idle runtime-status notification arrives before turn.completed (interrupted).
	a.onEvents(ctx, iid, []agentproto.Event{{
		Kind:          agentproto.EventThreadRuntimeStatusUpdated,
		ThreadID:      tid,
		Status:        "idle",
		Loaded:        true,
		TrafficClass:  agentproto.TrafficClassPrimary,
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeIdle},
		Initiator:     agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface},
	}})

	if saved() {
		t.Fatal("idle status event during pending detach re-persisted abandoned resume target")
	}

	g.operations = nil
	g.once = func() {
		if stopped || surf.Abandoning || surf.AttachedInstanceID != "" || surf.SelectedThreadID != "" {
			t.Fatal("missed detach window")
		}
		tick = true
		a.onTick(ctx, time.Now())
		rebound = attached()
	}

	a.onEvents(ctx, iid, []agentproto.Event{{
		Kind:         agentproto.EventTurnCompleted,
		ThreadID:     tid,
		TurnID:       turn,
		Status:       "interrupted",
		TrafficClass: agentproto.TrafficClassPrimary,
		Initiator:    agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: sid},
	}})

	for _, op := range g.operations {
		if strings.Contains(op.CardBody, "已恢复到之前会话") {
			t.Fatalf("unexpected restore notice emitted during detach: %q", op.CardBody)
		}
	}
	if !tick || !stopped || surf.AttachedInstanceID != "" || surf.SelectedThreadID != "" {
		t.Fatalf("expected clean detach cleanup: tick=%v stopped=%v inst=%q thread=%q", tick, stopped, surf.AttachedInstanceID, surf.SelectedThreadID)
	}
	if rebound {
		t.Fatal("unexpected reattachment to abandoned session during detach")
	}
}
