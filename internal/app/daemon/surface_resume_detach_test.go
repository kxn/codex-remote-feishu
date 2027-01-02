package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/surfaceresume"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

type detachResumeCheckGateway struct {
	recordingGateway
	once func()
}

func (g *detachResumeCheckGateway) Apply(ctx context.Context, ops []feishu.Operation) error {
	if f := g.once; f != nil {
		g.once = nil
		f()
	}
	return g.recordingGateway.Apply(ctx, ops)
}

func TestDetachActionsClearPersistedResumeTarget(t *testing.T) {
	for _, actionKind := range []control.ActionKind{control.ActionDetach, control.ActionWorkspaceDetach} {
		t.Run(string(actionKind), func(t *testing.T) {
			stateDir := t.TempDir()
			putSurfaceResumeStateForTest(t, stateDir, surfaceresume.Entry{
				SurfaceSessionID:   "surface-1",
				GatewayID:          "app-1",
				ChatID:             "chat-1",
				ActorUserID:        "user-1",
				ProductMode:        "normal",
				Backend:            "codex",
				ResumeInstanceID:   "inst-headless-1",
				ResumeThreadID:     "thread-1",
				ResumeThreadCWD:    "/data/dl/droid",
				ResumeWorkspaceKey: "/data/dl/droid",
				ResumeRouteMode:    "pinned",
				ResumeHeadless:     true,
			})
			app := newRestoreHintTestApp(stateDir)

			app.HandleAction(context.Background(), control.Action{
				Kind:             actionKind,
				GatewayID:        "app-1",
				SurfaceSessionID: "surface-1",
				ChatID:           "chat-1",
				ActorUserID:      "user-1",
			})

			entry := app.SurfaceResumeState("surface-1")
			if entry == nil {
				t.Fatal("expected detached surface metadata to remain persisted")
			}
			if entry.ResumeInstanceID != "" || entry.ResumeThreadID != "" || entry.ResumeThreadCWD != "" || entry.ResumeWorkspaceKey != "" || entry.ResumeRouteMode != "" || entry.ResumeHeadless {
				t.Fatalf("expected %s to clear persisted resume target, got %#v", actionKind, entry)
			}
			if _, ok := app.surfaceResumeRuntime.recovery["surface-1"]; ok {
				t.Fatalf("expected %s to remove surface from recovery state", actionKind)
			}

			restarted := newRestoreHintTestApp(stateDir)
			if _, ok := restarted.surfaceResumeRuntime.recovery["surface-1"]; ok {
				t.Fatalf("expected %s to stay out of recovery after state reload", actionKind)
			}
		})
	}
}

func TestAbandoningSurfaceDoesNotRepersistResumeOnAgentEventDuringDetach(t *testing.T) {
	ctx := context.Background()
	const sid, iid = "feishu:app-1:user:u1", "inst-headless-1"
	const tid, turn = "thread-1", "turn-1"

	a := newRestoreHintTestApp(t.TempDir())
	g := &detachResumeCheckGateway{}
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
	if _, ok := a.surfaceResumeRuntime.recovery[sid]; ok {
		t.Fatal("expected abandoning surface to be absent from recovery")
	}

	// Status updates arriving before turn.completed (interrupted) must not re-persist the target.
	a.onEvents(ctx, iid, []agentproto.Event{
		{
			Kind:          agentproto.EventThreadRuntimeStatusUpdated,
			ThreadID:      tid,
			Status:        "idle",
			Loaded:        true,
			TrafficClass:  agentproto.TrafficClassPrimary,
			RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeIdle},
			Initiator:     agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface},
		},
		{
			Kind:         agentproto.EventItemCompleted,
			ThreadID:     tid,
			TurnID:       turn,
			ItemID:       "item-1",
			TrafficClass: agentproto.TrafficClassPrimary,
			Initiator:    agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: sid},
		},
	})
	if saved() {
		t.Fatal("agent event during pending detach re-persisted abandoned resume target")
	}
	if _, ok := a.surfaceResumeRuntime.recovery[sid]; ok {
		t.Fatal("agent event during pending detach re-added surface to recovery")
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

func TestAbandoningSurfaceClearsStalePersistedResumeInsteadOfFallback(t *testing.T) {
	ctx := context.Background()
	const sid, iid = "feishu:app-1:user:u1", "inst-headless-1"
	const tid = "thread-1"

	stateDir := t.TempDir()
	a := newRestoreHintTestApp(stateDir)
	seedHeadlessInstance(a, iid, tid)

	a.HandleAction(ctx, control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: sid,
		ThreadID:         tid,
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "u1",
	})

	a.mu.Lock()
	surf := a.service.Surface(sid)
	if surf == nil || surf.AttachedInstanceID != iid {
		a.mu.Unlock()
		t.Fatal("expected attached surface")
	}
	staleEntry := surfaceresume.Entry{
		SurfaceSessionID: sid,
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "u1",
		ProductMode:      "normal",
		Backend:          "codex",
		CodexProfileID:   "team-proxy",
		CodexAdmissionRef: &state.CodexAdmissionRef{
			ProfileRef:           state.CodexProfileRef{ID: "team-proxy", Revision: 2},
			ContextPreferenceRef: state.CodexContextPreferenceRef{ProfileID: "team-proxy", Revision: 3},
		},
		ResumeInstanceID:   iid,
		ResumeThreadID:     tid,
		ResumeThreadCWD:    "/data/dl/droid",
		ResumeWorkspaceKey: "/data/dl/droid",
		ResumeRouteMode:    "pinned",
		ResumeHeadless:     true,
	}
	if err := a.surfaceResumeRuntime.store.Put(staleEntry); err != nil {
		a.mu.Unlock()
		t.Fatalf("seed stale resume entry: %v", err)
	}
	a.surfaceResumeRuntime.recovery[sid] = &surfaceResumeRecoveryState{Entry: staleEntry}
	surf.Abandoning = true

	if _, _, ok := a.currentSurfaceResumeTargetAndWorkspaceLocked(surf); ok {
		a.mu.Unlock()
		t.Fatal("expected currentSurfaceResumeTargetAndWorkspaceLocked to reject abandoning surface")
	}
	a.syncSurfaceResumeStateLocked(nil)
	a.syncSurfaceResumeStateForInstanceLocked(iid, nil)
	_, inRecovery := a.surfaceResumeRuntime.recovery[sid]
	a.mu.Unlock()

	if inRecovery {
		t.Fatal("expected abandoning surface to be removed from recovery")
	}
	entry := a.SurfaceResumeState(sid)
	if entry == nil {
		t.Fatal("expected non-resume surface metadata to remain persisted")
	}
	if entry.GatewayID != "app-1" || entry.ChatID != "chat-1" || entry.ActorUserID != "u1" {
		t.Fatalf("expected non-resume metadata preserved, got %#v", entry)
	}
	if entry.ResumeInstanceID != "" || entry.ResumeThreadID != "" || entry.ResumeThreadCWD != "" ||
		entry.ResumeWorkspaceKey != "" || entry.ResumeRouteMode != "" || entry.ResumeHeadless || entry.CodexAdmissionRef != nil {
		t.Fatalf("expected abandoning surface to clear stale resume target and admission ref, got %#v", entry)
	}
}
