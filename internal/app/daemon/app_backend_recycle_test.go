package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func newStaleManagedApp(t *testing.T) (*App, *state.InstanceRecord) {
	t.Helper()
	app, _, _ := setupDriftTestApp(t, agentproto.BackendClaude, config.DefaultAppConfig(), filepath.Join(t.TempDir(), executableName("claude")))
	inst := &state.InstanceRecord{InstanceID: "old", PID: 4101, Managed: true, Online: true, Backend: agentproto.BackendClaude, Source: "headless", BackendBinaryFingerprint: "old"}
	app.service.UpsertInstance(inst)
	app.managedHeadlessRuntime.Processes[inst.InstanceID] = &headlessruntime.Process{InstanceID: inst.InstanceID, PID: inst.PID, Status: headlessruntime.StatusIdle, Backend: inst.Backend, BackendBinaryFingerprint: "old"}
	app.backendDriftRuntime.Expected[inst.Backend] = config.BinaryFingerprint{RealPath: "new"}
	return app, inst
}

func TestBackendDriftLiveTurnOverridesCachedIdle(t *testing.T) {
	app, inst := newStaleManagedApp(t)
	inst.ActiveTurnID = "active"
	app.stopProcess = func(int, time.Duration) error { t.Fatal("active process stopped"); return nil }
	stats := app.recycleStaleBackends(time.Now(), inst.Backend, true)
	if stats.DeferredBusyCount != 1 || stats.ReloadedManagedCount != 0 {
		t.Fatalf("busy stats: %+v", stats)
	}
}

func TestBackendDriftStopFailurePreservesOwnershipAndRetries(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		name := "connected"
		if disconnect {
			name = "disconnect"
		}
		t.Run(name, func(t *testing.T) {
			app, inst := newStaleManagedApp(t)
			app.stopProcess = func(int, time.Duration) error {
				if disconnect {
					app.onDisconnect(context.Background(), inst.InstanceID)
				}
				return errors.New("failed")
			}
			stats := app.recycleStaleBackends(time.Now(), inst.Backend, false)
			proc := app.managedHeadlessRuntime.Processes[inst.InstanceID]
			if stats.ReloadedManagedCount != 0 || proc == nil || proc.LastError == "" || app.service.Instance(inst.InstanceID) != inst || inst.Online == disconnect {
				t.Fatalf("lost stop result: %+v, process=%+v, online=%t", stats, proc, inst.Online)
			}
			if disconnect {
				if proc.Status != headlessruntime.StatusOffline {
					t.Fatalf("unexpected %s", proc.Status)
				}
				return
			}
			app.stopProcess = func(int, time.Duration) error { return nil }
			stats = app.recycleStaleBackends(time.Now(), inst.Backend, true)
			if stats.ReloadedManagedCount != 1 || app.service.Instance(inst.InstanceID) != nil {
				t.Fatalf("retry: %+v", stats)
			}
		})
	}
}

func TestBackendDriftConcurrentReloadAndReplacement(t *testing.T) {
	app, inst := newStaleManagedApp(t)
	id := inst.InstanceID
	stopStarted := make(chan struct{})
	release := make(chan struct{})
	result := make(chan backendReloadStats, 1)
	app.stopProcess = func(pid int, _ time.Duration) error {
		if pid != 4101 {
			t.Errorf("wrong pid %d", pid)
		}
		close(stopStarted)
		<-release
		return nil
	}
	app.sendAgentCommand = func(string, agentproto.Command) error { return nil }
	go func() { result <- app.recycleStaleBackends(time.Now(), agentproto.BackendClaude, false) }()
	waitForTestSignal(t, stopStarted, "drift stop")
	if app.service.Instance(id).Online {
		t.Error("stopping process still available")
	}
	if got := app.recycleStaleBackends(time.Now(), agentproto.BackendClaude, true); got.ReloadedManagedCount != 0 {
		t.Errorf("second reload: %+v", got)
	}
	app.handleDaemonCommand(control.DaemonCommand{Kind: control.DaemonCommandKillHeadless, InstanceID: id})
	app.onHello(context.Background(), agentproto.Hello{Instance: agentproto.InstanceHello{InstanceID: id, Backend: agentproto.BackendClaude, Source: "headless", Managed: true, PID: 4102}})
	close(release)
	stats := <-result
	proc := app.managedHeadlessRuntime.Processes[id]
	if stats.ReloadedManagedCount != 0 || proc == nil || proc.PID != 4102 || proc.Status == headlessruntime.StatusStopping || app.service.Instance(id) == nil || !app.service.Instance(id).Online {
		t.Fatalf("old result clobbered replacement: %+v, process=%+v", stats, proc)
	}
}

func TestBackendProbeIgnoresLateResults(t *testing.T) {
	r := newBackendDriftRuntimeState(time.Now())
	b := agentproto.BackendClaude
	r.publish(b, config.BinaryFingerprint{RealPath: "new"}, 2)
	r.publish(b, config.BinaryFingerprint{RealPath: "obsolete"}, 1)
	if r.Expected[b].RealPath != "new" {
		t.Fatal("late probe replaced current fingerprint")
	}
	r.publish(b, config.BinaryFingerprint{}, 3)
	r.publish(b, config.BinaryFingerprint{RealPath: "obsolete"}, 2)
	if _, ok := r.Expected[b]; ok {
		t.Fatal("late probe restored missing backend")
	}
}
func TestBackendDriftDetectRefreshUsesNewFingerprint(t *testing.T) {
	bin := filepath.Join(t.TempDir(), executableName("claude"))
	old := writeDriftBinary(t, bin, "#!/bin/sh\necho '2.1.0 (Claude Code)'\n", time.Unix(1700000100, 0))
	b := agentproto.BackendClaude
	a, _, _ := setupDriftTestApp(t, b, config.DefaultAppConfig(), bin)
	const id = "review"
	a.stopProcess = func(int, time.Duration) error { t.Fatal("GET stopped a process"); return nil }
	a.mu.Lock()
	a.managedHeadlessRuntime.Processes[id] = &headlessruntime.Process{InstanceID: id, Backend: b, PID: 4101, Status: headlessruntime.StatusIdle, BackendBinaryFingerprint: old.Key()}
	a.service.UpsertInstance(&state.InstanceRecord{InstanceID: id, Backend: b, Managed: true, Online: true, PID: 4101, Source: "headless", BackendBinaryFingerprint: old.Key()})
	a.mu.Unlock()
	detect := func() backendRuntimeInfo {
		rec := performAdminRequest(t, a, http.MethodGet, "/api/admin/runtime-requirements/detect?refresh=1", "")
		var payload runtimeRequirementsResponse
		if rec.Code != 200 || json.NewDecoder(rec.Body).Decode(&payload) != nil {
			t.Fatal("bad detect response", rec.Code)
		}
		for _, info := range payload.Backends {
			if info.Backend == "claude" {
				return info
			}
		}
		t.Fatal("missing claude")
		return backendRuntimeInfo{}
	}
	before := detect()
	updated := writeDriftBinary(t, bin, "#!/bin/sh\necho '2.2.0 (Claude Code)'\n", time.Unix(1700000200, 0))
	after := detect()
	if old.Key() == updated.Key() || before.Version == after.Version || before.StaleIdleCount != 0 || after.RunningManagedCount != 1 {
		t.Fatalf("bad setup %v -> %v", before, after)
	}
	if after.StaleIdleCount != 1 {
		t.Fatalf("detect refresh version=%s -> %s running=%d staleIdle=%d, want 1", before.Version, after.Version, after.RunningManagedCount, after.StaleIdleCount)
	}
}

func TestTeamStopFailureDoesNotCountOrReuseRetiredSlot(t *testing.T) {
	app, _ := newStaleManagedApp(t)
	app.stopProcess = func(int, time.Duration) error { return errors.New("failed") }
	slot := &teamCarrierSlot{idle: true, pid: 4102, backend: agentproto.BackendClaude, binaryFingerprint: "old"}
	rt := &TeamCarrierRuntime{app: app, idleSlots: map[string]*teamCarrierSlot{"role": slot}}
	got := rt.StopStaleIdleSlots(map[agentproto.Backend]string{agentproto.BackendClaude: "new"}, time.Second)
	if got != 0 || len(rt.idleSlots) != 0 || !slot.stopping {
		t.Fatalf("count=%d, idle=%d, stopping=%t", got, len(rt.idleSlots), slot.stopping)
	}
}

func TestBackendDriftDisconnectKeepsReservationUntilStopReturns(t *testing.T) {
	app, inst := newStaleManagedApp(t)
	calls := 0
	app.stopProcess = func(int, time.Duration) error {
		calls++
		if calls == 1 {
			app.onDisconnect(context.Background(), inst.InstanceID)
			app.handleDaemonCommand(control.DaemonCommand{Kind: control.DaemonCommandKillHeadless, InstanceID: inst.InstanceID})
		}
		return nil
	}
	stats := app.recycleStaleBackends(time.Now(), inst.Backend, true)
	if calls != 1 || stats.ReloadedManagedCount != 1 {
		t.Fatalf("disconnect allowed another stop: calls=%d stats=%+v", calls, stats)
	}
}

func TestBackendDriftStoppingInstanceRejectsPendingDispatch(t *testing.T) {
	app, inst := newStaleManagedApp(t)
	app.service.MaterializeSurfaceResume("s", "app", "chat", "user", state.ProductModeNormal, inst.Backend, "", state.SurfaceVerbosityNormal, "")
	app.service.Surface("s").AttachedInstanceID = inst.InstanceID
	dispatch := func() {
		app.handleUIEvents(context.Background(), []eventcontract.Event{{
			Kind: eventcontract.KindAgentCommand, SurfaceSessionID: "s",
			Command: &agentproto.Command{Kind: agentproto.CommandPromptSend},
		}})
	}
	sends := 0
	app.sendAgentCommand = func(string, agentproto.Command) error { sends++; return nil }
	app.stopProcess = func(int, time.Duration) error {
		dispatch()
		return errors.New("failed")
	}
	app.recycleStaleBackends(time.Now(), inst.Backend, true)
	if sends != 0 || app.managedHeadlessRuntime.Processes[inst.InstanceID].LastError == "" {
		t.Fatalf("command reached a stopping instance, sends=%d", sends)
	}
	dispatch()
	if sends != 1 {
		t.Fatalf("expected dispatch after failed stop, sends=%d", sends)
	}
}

func TestShutdownDrainsScheduledBackendProbe(t *testing.T) {
	app := New(":0", ":0", nil, agentproto.ServerIdentity{})
	app.mu.Lock()
	app.maybeScheduleBackendDriftCheckLocked(time.Now().Add(2 * time.Minute))
	scheduled := app.backendDriftRuntime.CheckInFlight
	app.mu.Unlock()
	if !scheduled {
		t.Fatal("expected probe to be scheduled")
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.backendDriftRuntime.CheckInFlight {
		t.Fatal("shutdown returned with a running probe")
	}
}
