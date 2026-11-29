package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/codexupgraderuntime"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func newBackendUpgradeTestApp(t *testing.T) *App {
	t.Helper()
	gateway := newLifecycleGateway()
	app, _ := newUpgradeTestApp(t, gateway)
	return app
}

func TestBackendUpgradeOptionBRefusesBusySessionsAndTeamSlots(t *testing.T) {
	t.Run("active turn on target backend blocks", func(t *testing.T) {
		app := newBackendUpgradeTestApp(t)
		app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
			return backendupgrade.Inspection{
				Backend:        opts.Backend,
				DisplayName:    backendupgrade.DisplayName(opts.Backend),
				ResolvedBinary: "/tmp/bin/claude",
				RealBinary:     "/tmp/bin/claude",
				CurrentVersion: "1.0.0",
				Strategy:       backendupgrade.StrategyCLISelfUpdate,
				CommandSummary: "claude update",
				Upgradeable:    true,
				HasUpdate:      true,
			}
		}
		app.service.UpsertInstance(&state.InstanceRecord{
			InstanceID:    "inst-claude",
			Backend:       agentproto.BackendClaude,
			WorkspaceRoot: "/tmp/ws-claude",
			WorkspaceKey:  "/tmp/ws-claude",
			Source:        "headless",
			Managed:       true,
			Online:        true,
			ActiveTurnID:  "turn-1",
			Threads:       map[string]*state.ThreadRecord{},
		})

		preflight, err := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "", true)
		if err != nil {
			t.Fatalf("preflightBackendUpgrade: %v", err)
		}
		if preflight.CanUpgrade {
			t.Fatalf("expected CanUpgrade=false when active turn exists, got %#v", preflight)
		}
		if len(preflight.BlockedReasons) == 0 {
			t.Fatalf("expected blocked reasons, got %#v", preflight)
		}
		if _, err := app.startBackendUpgrade(context.Background(), backendUpgradeStartRequest{Backend: agentproto.BackendClaude}); err == nil {
			t.Fatal("expected startBackendUpgrade to refuse busy instance")
		}
	})

	t.Run("initiator queued input blocks under strict Option B", func(t *testing.T) {
		app := newBackendUpgradeTestApp(t)
		app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
			return backendupgrade.Inspection{
				Backend:        opts.Backend,
				DisplayName:    backendupgrade.DisplayName(opts.Backend),
				ResolvedBinary: "/tmp/bin/opencode",
				RealBinary:     "/tmp/bin/opencode",
				CurrentVersion: "0.2.0",
				Strategy:       backendupgrade.StrategyCLISelfUpdate,
				CommandSummary: "opencode upgrade",
				Upgradeable:    true,
				HasUpdate:      true,
			}
		}
		app.service.MaterializeSurface("surface-opencode", "", "chat-oc", "user-oc")
		surf := app.service.Surface("surface-opencode")
		surf.Backend = agentproto.BackendOpenCode
		surf.QueuedQueueItemIDs = []string{"q-1"}

		preflight, err := app.preflightBackendUpgrade(context.Background(), agentproto.BackendOpenCode, "surface-opencode", true)
		if err != nil {
			t.Fatalf("preflightBackendUpgrade: %v", err)
		}
		if preflight.CanUpgrade || len(preflight.BlockedReasons) == 0 {
			t.Fatalf("expected queued input on initiator surface to block upgrade, got %#v", preflight)
		}
	})

	t.Run("active team carrier slot and side-ask block target backend", func(t *testing.T) {
		app := newBackendUpgradeTestApp(t)
		app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
			return backendupgrade.Inspection{
				Backend:        opts.Backend,
				DisplayName:    backendupgrade.DisplayName(opts.Backend),
				ResolvedBinary: "/tmp/bin/claude",
				RealBinary:     "/tmp/bin/claude",
				CurrentVersion: "1.0.0",
				Strategy:       backendupgrade.StrategyCLISelfUpdate,
				CommandSummary: "claude update",
				Upgradeable:    true,
				HasUpdate:      true,
			}
		}
		carrier := NewTeamCarrierRuntime(app, nil)
		sideAsk := NewClaudeForkSideAskExecutor(app, nil)
		app.teamRuntimeMu.Lock()
		app.teamRuntime = &TeamRuntime{Carrier: carrier, SideAsk: sideAsk}
		app.teamRuntimeMu.Unlock()

		carrier.mu.Lock()
		carrier.slots["team-slot-1"] = &teamCarrierSlot{
			instanceID:        "team-slot-1",
			carrierInstanceID: "team-slot-1",
			projectID:         "proj-1",
			roleID:            "architect",
			backend:           agentproto.BackendClaude,
		}
		carrier.mu.Unlock()

		preflight, err := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "", true)
		if err != nil {
			t.Fatalf("preflightBackendUpgrade: %v", err)
		}
		if preflight.CanUpgrade || !strings.Contains(strings.Join(preflight.BlockedReasons, " "), "architect") {
			t.Fatalf("expected team role architect to block claude upgrade, got %#v", preflight.BlockedReasons)
		}

		// Clear team carrier slot, simulate active Claude side-ask.
		carrier.mu.Lock()
		delete(carrier.slots, "team-slot-1")
		carrier.mu.Unlock()
		sideAsk.mu.Lock()
		sideAsk.running["proj-1::reviewer"] = func() {}
		sideAsk.mu.Unlock()

		preflightSideAsk, err := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "", true)
		if err != nil {
			t.Fatalf("preflightBackendUpgrade side-ask: %v", err)
		}
		if preflightSideAsk.CanUpgrade || len(preflightSideAsk.BlockedReasons) == 0 {
			t.Fatalf("expected active claude side-ask to block claude upgrade, got %#v", preflightSideAsk)
		}

		// Cross-backend: OpenCode must not be blocked by Claude side-ask!
		preflightOC, err := app.preflightBackendUpgrade(context.Background(), agentproto.BackendOpenCode, "", true)
		if err != nil {
			t.Fatalf("preflightBackendUpgrade opencode: %v", err)
		}
		if !preflightOC.CanUpgrade {
			t.Fatalf("expected opencode upgrade to be allowed while claude side-ask runs, got %#v", preflightOC.BlockedReasons)
		}
	})
}

func TestBackendUpgradeStopsIdleProcessesBeforeUpgradeAndKillsConfirmedExternal(t *testing.T) {
	app := newBackendUpgradeTestApp(t)
	startT := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	var timeline []string

	app.stopProcess = func(pid int, _ time.Duration) error {
		mu.Lock()
		timeline = append(timeline, fmt.Sprintf("stop:%d", pid))
		mu.Unlock()
		return nil
	}
	app.codexUpgradeRuntime.TerminateProcess = func(target relayruntime.ProcessTarget, _ time.Duration) error {
		mu.Lock()
		timeline = append(timeline, fmt.Sprintf("kill_ext:%d:%s", target.PID, target.StartTime.UTC().Format(time.RFC3339)))
		mu.Unlock()
		return nil
	}
	app.codexUpgradeRuntime.ListProcesses = func() ([]relayruntime.HostProcess, error) {
		return []relayruntime.HostProcess{
			{PID: 4001, PPID: 1, StartTime: startT, ExePath: "/tmp/bin/codex-remote"},
			// Descendant of managed headless wrapper 4001 -> must be excluded from external processes.
			{PID: 4003, PPID: 4001, StartTime: startT, ExePath: "/tmp/bin/claude", RealExe: "/tmp/bin/claude"},
			// Warm team carrier 4002 and child 4004 -> must be excluded from external processes.
			{PID: 4002, PPID: 1, StartTime: startT, ExePath: "/tmp/bin/codex-remote"},
			{PID: 4004, PPID: 4002, StartTime: startT, ExePath: "/tmp/bin/claude", RealExe: "/tmp/bin/claude"},
			// External user CLI process -> MUST appear in ExternalProcesses.
			{PID: 5001, PPID: 999, StartTime: startT, ExePath: "/tmp/bin/claude", RealExe: "/tmp/bin/claude", CmdLine: "claude --chat", CWD: "/tmp/user-proj"},
		}, nil
	}

	version := "1.0.0"
	app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
		return backendupgrade.Inspection{
			Backend:        opts.Backend,
			DisplayName:    backendupgrade.DisplayName(opts.Backend),
			ResolvedBinary: "/tmp/bin/claude",
			RealBinary:     "/tmp/bin/claude",
			CurrentVersion: version,
			Strategy:       backendupgrade.StrategyCLISelfUpdate,
			CommandSummary: "claude update",
			Upgradeable:    true,
			HasUpdate:      true,
		}
	}

	upgradeStarted := make(chan struct{})
	releaseUpgrade := make(chan struct{})
	app.codexUpgradeRuntime.RunBackendUpgrade = func(_ context.Context, _ backendupgrade.Inspection, _ string, _ []string, _ string) (backendupgrade.RunResult, error) {
		mu.Lock()
		timeline = append(timeline, "upgrade")
		mu.Unlock()
		close(upgradeStarted)
		<-releaseUpgrade
		version = "1.1.0"
		return backendupgrade.RunResult{
			BeforeVersion: "1.0.0",
			AfterVersion:  "1.1.0",
			Changed:       true,
			OutputTail:    "updated claude to 1.1.0",
		}, nil
	}

	// Managed idle headless instance for Claude + paused surface.
	app.managedHeadlessRuntime.Processes["inst-claude-idle"] = &headlessruntime.Process{
		InstanceID: "inst-claude-idle",
		PID:        4001,
		Status:     headlessruntime.StatusIdle,
	}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-claude-idle",
		Backend:       agentproto.BackendClaude,
		WorkspaceRoot: "/tmp/ws-claude",
		WorkspaceKey:  "/tmp/ws-claude",
		Source:        "headless",
		Managed:       true,
		PID:           4001,
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})
	app.service.MaterializeSurface("surface-claude-other", "", "chat-co", "user-co")
	surfClaude := app.service.Surface("surface-claude-other")
	surfClaude.Backend = agentproto.BackendClaude
	surfClaude.AttachedInstanceID = "inst-claude-idle"

	// Unrelated Codex surface must remain unpaused and unaffected!
	app.service.MaterializeSurface("surface-codex", "", "chat-cx", "user-cx")
	app.service.Surface("surface-codex").Backend = agentproto.BackendCodex

	// Warm idle team carrier slot for Claude.
	carrier := NewTeamCarrierRuntime(app, nil)
	app.teamRuntimeMu.Lock()
	app.teamRuntime = &TeamRuntime{Carrier: carrier}
	app.teamRuntimeMu.Unlock()
	carrier.mu.Lock()
	carrier.idleSlots["proj::reviewer"] = &teamCarrierSlot{
		carrierInstanceID: "team-warm-1",
		projectID:         "proj",
		roleID:            "reviewer",
		backend:           agentproto.BackendClaude,
		pid:               4002,
		idle:              true,
	}
	carrier.mu.Unlock()

	preflight, err := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "", true)
	if err != nil {
		t.Fatalf("preflightBackendUpgrade: %v", err)
	}
	if len(preflight.ExternalProcesses) != 1 || preflight.ExternalProcesses[0].PID != 5001 {
		t.Fatalf("expected only external PID 5001, got %#v", preflight.ExternalProcesses)
	}
	if preflight.ManagedIdleCount != 1 || preflight.TeamIdleCount != 1 {
		t.Fatalf("expected managedIdle=1 teamIdle=1, got managed=%d team=%d", preflight.ManagedIdleCount, preflight.TeamIdleCount)
	}

	done := make(chan codexupgraderuntime.TransactionSnapshot, 1)
	if _, err := app.startBackendUpgrade(context.Background(), backendUpgradeStartRequest{
		Backend:      agentproto.BackendClaude,
		KillExternal: true,
		ExternalTargets: []relayruntime.ProcessTarget{
			{PID: 5001, StartTime: startT},
		},
		OnComplete: func(snap codexupgraderuntime.TransactionSnapshot, runErr error) {
			if runErr != nil {
				t.Errorf("unexpected runErr: %v", runErr)
			}
			done <- snap
		},
	}); err != nil {
		t.Fatalf("startBackendUpgrade: %v", err)
	}

	select {
	case <-upgradeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RunBackendUpgrade")
	}

	// Verify idle stop + external kill happened BEFORE upgrade ran.
	mu.Lock()
	beforeUpgrade := strings.Join(timeline, ",")
	mu.Unlock()
	for _, want := range []string{"stop:4002", "stop:4001", "kill_ext:5001:", ",upgrade"} {
		if !strings.Contains(beforeUpgrade, want) {
			t.Fatalf("expected timeline %q to contain %q before/at upgrade", beforeUpgrade, want)
		}
	}
	upgradeIdx := strings.Index(beforeUpgrade, "upgrade")
	for _, prefix := range []string{"stop:4002", "stop:4001", "kill_ext:5001"} {
		if idx := strings.Index(beforeUpgrade, prefix); idx < 0 || idx > upgradeIdx {
			t.Fatalf("expected %s strictly before upgrade in timeline %q", prefix, beforeUpgrade)
		}
	}

	// Managed idle instance removed; paused Claude surface MUST stay DispatchModePausedForLocal!
	if got := app.service.Surface("surface-claude-other").DispatchMode; got != state.DispatchModePausedForLocal {
		t.Fatalf("surface-claude-other dispatch mode = %q, want paused_for_local", got)
	}
	// Cross-backend ingress: Codex surface unaffected!
	if got := app.service.Surface("surface-codex").DispatchMode; got != state.DispatchModeNormal {
		t.Fatalf("surface-codex dispatch mode = %q, want normal", got)
	}
	app.mu.Lock()
	blockedCodex := app.maybeHandleStandaloneCodexUpgradeActionLocked(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-codex",
		ChatID:           "chat-cx",
		ActorUserID:      "user-cx",
		Text:             "hello codex",
	})
	blockedClaude := app.maybeHandleStandaloneCodexUpgradeActionLocked(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-claude-other",
		ChatID:           "chat-co",
		ActorUserID:      "user-co",
		Text:             "queued claude prompt",
	})
	app.mu.Unlock()
	if blockedCodex {
		t.Fatal("expected Codex surface input NOT to be blocked by Claude upgrade")
	}
	if !blockedClaude {
		t.Fatal("expected Claude surface input to be intercepted during Claude upgrade")
	}
	if got := len(app.service.Surface("surface-claude-other").QueuedQueueItemIDs); got != 0 {
		t.Fatalf("expected detached surface after idle instance stop not to falsely enqueue inputs, got %d", got)
	}

	close(releaseUpgrade)

	var snap codexupgraderuntime.TransactionSnapshot
	select {
	case snap = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for upgrade completion")
	}
	if snap.Stage != codexupgraderuntime.TxStageSucceeded || snap.AfterVersion != "1.1.0" {
		t.Fatalf("unexpected final snapshot: %#v", snap)
	}
	if snap.StoppedManagedCount != 1 || snap.StoppedTeamCount != 1 || snap.KilledExternalCount != 1 {
		t.Fatalf("unexpected counts in snapshot: %#v", snap)
	}
	if got := app.service.Surface("surface-claude-other").DispatchMode; got != state.DispatchModeNormal {
		t.Fatalf("surface-claude-other should resume normal after upgrade, got %q", got)
	}
}

func TestBackendUpgradeSkipsReusedPIDAndRespectsUnconfirmedExternal(t *testing.T) {
	app := newBackendUpgradeTestApp(t)
	startT := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

	app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
		return backendupgrade.Inspection{
			Backend:        opts.Backend,
			DisplayName:    backendupgrade.DisplayName(opts.Backend),
			ResolvedBinary: "/tmp/bin/agy",
			RealBinary:     "/tmp/bin/agy",
			CurrentVersion: "2.0.0",
			Strategy:       backendupgrade.StrategyCLISelfUpdate,
			CommandSummary: "agy update",
			Upgradeable:    true,
			HasUpdate:      true,
		}
	}
	app.codexUpgradeRuntime.ListProcesses = func() ([]relayruntime.HostProcess, error) {
		return []relayruntime.HostProcess{
			{PID: 6001, PPID: 1, StartTime: startT, ExePath: "/tmp/bin/agy", CmdLine: "agy acp"},
		}, nil
	}

	var killed []int
	app.codexUpgradeRuntime.TerminateProcess = func(target relayruntime.ProcessTarget, _ time.Duration) error {
		killed = append(killed, target.PID)
		return relayruntime.ErrProcessPIDReused
	}
	app.codexUpgradeRuntime.RunBackendUpgrade = func(_ context.Context, _ backendupgrade.Inspection, _ string, _ []string, _ string) (backendupgrade.RunResult, error) {
		return backendupgrade.RunResult{BeforeVersion: "2.0.0", AfterVersion: "2.1.0", Changed: true}, nil
	}

	// 1. KillExternal=false leaves TerminateProcess completely untouched.
	doneNoKill := make(chan codexupgraderuntime.TransactionSnapshot, 1)
	if _, err := app.startBackendUpgrade(context.Background(), backendUpgradeStartRequest{
		Backend:      agentproto.BackendAntigravity,
		KillExternal: false,
		OnComplete:   func(snap codexupgraderuntime.TransactionSnapshot, _ error) { doneNoKill <- snap },
	}); err != nil {
		t.Fatalf("startBackendUpgrade no-kill: %v", err)
	}
	snap1 := <-doneNoKill
	if len(killed) != 0 || snap1.KilledExternalCount != 0 {
		t.Fatalf("expected 0 external terminations when KillExternal=false, killed=%v snap=%#v", killed, snap1)
	}

	// 2. KillExternal=true with ErrProcessPIDReused logs/skips safely and still finishes upgrade.
	doneReuse := make(chan codexupgraderuntime.TransactionSnapshot, 1)
	if _, err := app.startBackendUpgrade(context.Background(), backendUpgradeStartRequest{
		Backend:         agentproto.BackendAntigravity,
		KillExternal:    true,
		ExternalTargets: []relayruntime.ProcessTarget{{PID: 6001, StartTime: startT}},
		OnComplete:      func(snap codexupgraderuntime.TransactionSnapshot, _ error) { doneReuse <- snap },
	}); err != nil {
		t.Fatalf("startBackendUpgrade pid-reuse: %v", err)
	}
	snap2 := <-doneReuse
	if len(killed) != 1 || snap2.Stage != codexupgraderuntime.TxStageSucceeded || snap2.KilledExternalCount != 0 {
		t.Fatalf("expected ErrProcessPIDReused to skip without failing upgrade, killed=%v snap=%#v", killed, snap2)
	}
}

func TestFeishuBackendUpgradeOwnerFlowClaudeAndAgyKillExternal(t *testing.T) {
	gateway := newLifecycleGateway()
	app, _ := newUpgradeTestApp(t, gateway)
	startT := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

	curVer := "1.0.0"
	app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
		return backendupgrade.Inspection{
			Backend:        opts.Backend,
			DisplayName:    backendupgrade.DisplayName(opts.Backend),
			ResolvedBinary: filepath.Join("/tmp/bin", string(opts.Backend)),
			RealBinary:     filepath.Join("/tmp/bin", string(opts.Backend)),
			CurrentVersion: curVer,
			Strategy:       backendupgrade.StrategyCLISelfUpdate,
			CommandSummary: string(opts.Backend) + " update",
			Upgradeable:    true,
			HasUpdate:      true,
		}
	}
	app.codexUpgradeRuntime.ListProcesses = func() ([]relayruntime.HostProcess, error) {
		return []relayruntime.HostProcess{
			{PID: 7001, PPID: 99, StartTime: startT, ExePath: "/tmp/bin/claude", CmdLine: "claude -p hi", CWD: "/tmp/ext-repo"},
		}, nil
	}
	var killed []relayruntime.ProcessTarget
	app.codexUpgradeRuntime.TerminateProcess = func(target relayruntime.ProcessTarget, _ time.Duration) error {
		killed = append(killed, target)
		return nil
	}
	app.codexUpgradeRuntime.RunBackendUpgrade = func(_ context.Context, ins backendupgrade.Inspection, _ string, _ []string, _ string) (backendupgrade.RunResult, error) {
		curVer = "1.2.0"
		return backendupgrade.RunResult{BeforeVersion: "1.0.0", AfterVersion: "1.2.0", Changed: true}, nil
	}

	app.service.MaterializeSurface("surface-1", "", "chat-1", "user-1")
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionUpgradeCommand,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/upgrade claude",
	})

	openOp := waitForCodexUpgradeOperation(t, gateway, func(op feishu.Operation) bool {
		return op.CardTitle == "Claude 升级"
	})
	flowID := codexUpgradeOwnerFlowIDFromOperation(t, openOp, upgradeOwnerActionCheck)

	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionUpgradeOwnerFlow,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        openOp.MessageID,
		OwnerFlow: &control.ActionOwnerCardFlow{
			FlowID:   flowID,
			OptionID: upgradeOwnerActionCheck,
		},
	})
	readyOp := waitForCodexUpgradeOperation(t, gateway, func(op feishu.Operation) bool {
		return op.Kind == feishu.OperationUpdateCard && op.MessageID == openOp.MessageID && op.CardTitle == "发现可升级版本"
	})
	if !operationHasActionValue(readyOp, upgradeOwnerPayloadKind, upgradeOwnerPayloadOptionKey, upgradeOwnerActionConfirmKillExternal) {
		t.Fatalf("expected confirm_kill_external button when external processes exist, got %#v", readyOp.CardElements)
	}
	if !operationHasActionValue(readyOp, upgradeOwnerPayloadKind, upgradeOwnerPayloadOptionKey, upgradeOwnerActionConfirm) {
		t.Fatalf("expected confirm (no-kill) button alongside kill-external button, got %#v", readyOp.CardElements)
	}

	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionUpgradeOwnerFlow,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        openOp.MessageID,
		OwnerFlow: &control.ActionOwnerCardFlow{
			FlowID:   flowID,
			OptionID: upgradeOwnerActionConfirmKillExternal,
		},
	})

	waitForCodexUpgradeOperation(t, gateway, func(op feishu.Operation) bool {
		return op.Kind == feishu.OperationUpdateCard && op.MessageID == openOp.MessageID && op.CardTitle == "Claude 升级完成"
	})
	if len(killed) != 1 || killed[0].PID != 7001 {
		t.Fatalf("expected external PID 7001 to be killed via confirm_kill_external, got %#v", killed)
	}

	// Ensure /upgrade agy opens Antigravity card cleanly.
	curVer = "3.0.0"
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionUpgradeCommand,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/upgrade agy",
	})
	waitForCodexUpgradeOperation(t, gateway, func(op feishu.Operation) bool {
		return op.CardTitle == "Antigravity 升级"
	})
}

func TestBackendUpgradeHardeningExternalAuthBusyChecksAndContinuity(t *testing.T) {
	t.Run("strict externalTargets authorization rejects arbitrary PID", func(t *testing.T) {
		app := newBackendUpgradeTestApp(t)
		startT := time.Unix(1_700_000_000, 0)
		app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
			return backendupgrade.Inspection{
				Backend:        opts.Backend,
				DisplayName:    backendupgrade.DisplayName(opts.Backend),
				ResolvedBinary: "/tmp/bin/claude",
				RealBinary:     "/tmp/bin/claude",
				CurrentVersion: "1.0.0",
				Strategy:       backendupgrade.StrategyCLISelfUpdate,
				CommandSummary: "claude update",
				Upgradeable:    true,
				HasUpdate:      true,
			}
		}
		app.codexUpgradeRuntime.ListProcesses = func() ([]relayruntime.HostProcess, error) {
			return []relayruntime.HostProcess{
				{PID: 7001, PPID: 99, StartTime: startT, ExePath: "/tmp/bin/claude"},
			}, nil
		}

		_, err := app.startBackendUpgrade(context.Background(), backendUpgradeStartRequest{
			Backend:      agentproto.BackendClaude,
			KillExternal: true,
			ExternalTargets: []relayruntime.ProcessTarget{
				{PID: 9999, StartTime: startT},
			},
		})
		if !errors.Is(err, ErrBackendUpgradeInvalidExternalTarget) {
			t.Fatalf("expected ErrBackendUpgradeInvalidExternalTarget, got %v", err)
		}
	})

	t.Run("expanded Option B busy checks block upgrade", func(t *testing.T) {
		app := newBackendUpgradeTestApp(t)
		app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
			return backendupgrade.Inspection{
				Backend:        opts.Backend,
				DisplayName:    backendupgrade.DisplayName(opts.Backend),
				ResolvedBinary: "/tmp/bin/claude",
				CurrentVersion: "1.0.0",
				Strategy:       backendupgrade.StrategyCLISelfUpdate,
				Upgradeable:    true,
				HasUpdate:      true,
			}
		}
		app.service.MaterializeSurface("surface-busy", "", "chat-b", "user-b")
		surf := app.service.Surface("surface-busy")
		surf.Backend = agentproto.BackendClaude
		surf.AttachedInstanceID = "inst-claude-busy"
		app.service.UpsertInstance(&state.InstanceRecord{
			InstanceID:    "inst-claude-busy",
			Backend:       agentproto.BackendClaude,
			WorkspaceRoot: "/tmp/ws-b",
			WorkspaceKey:  "/tmp/ws-b",
			Source:        "headless",
			Managed:       true,
			Online:        true,
			Threads:       map[string]*state.ThreadRecord{},
		})

		surf.ReviewSession = &state.ReviewSessionRecord{Phase: state.ReviewSessionPhaseActive}
		preflight, err := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "", true)
		if err != nil || preflight.CanUpgrade {
			t.Fatalf("expected active review to block upgrade, got preflight=%#v err=%v", preflight, err)
		}
		surf.ReviewSession = nil

		surf.AutoContinue.Episode = &state.PendingAutoContinueEpisodeRecord{State: state.AutoContinueEpisodeScheduled}
		if preflight, _ := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "", true); preflight.CanUpgrade {
			t.Fatal("expected scheduled AutoContinue to block upgrade")
		}
		surf.AutoContinue.Episode = nil

		surf.AutoWhip.PendingReason = state.AutoWhipReasonIncompleteStop
		if preflight, _ := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "", true); preflight.CanUpgrade {
			t.Fatal("expected pending AutoWhip to block upgrade")
		}
		surf.AutoWhip.PendingReason = ""

		surf.PromptSuggestion = &state.PromptSuggestionRecord{PendingCodexTurn: "turn-ps"}
		if preflight, _ := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "", true); preflight.CanUpgrade {
			t.Fatal("expected pending PromptSuggestion to block upgrade")
		}
		surf.PromptSuggestion = nil

		app.service.RestoreGoalInterlockLeases([]orchestrator.GoalInterlockLease{{
			InstanceID: "inst-claude-busy",
			ThreadID:   "t-1",
			Phase:      orchestrator.GoalInterlockDraining,
		}})
		if preflight, _ := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "", true); preflight.CanUpgrade {
			t.Fatal("expected GoalInterlock lease to block upgrade")
		}
		app.service.RestoreGoalInterlockLeases(nil)

		app.mu.Lock()
		app.pendingThreadHistoryReads["req-h1"] = pendingThreadHistoryRead{InstanceID: "inst-claude-busy"}
		app.mu.Unlock()
		if preflight, _ := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "", true); preflight.CanUpgrade {
			t.Fatal("expected pendingThreadHistoryReads to block upgrade")
		}
	})

	t.Run("failed upgrade leaves AfterVersion empty and disconnects during stopping suppress offline notice", func(t *testing.T) {
		gateway := newLifecycleGateway()
		app, _ := newUpgradeTestApp(t, gateway)
		app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
			return backendupgrade.Inspection{
				Backend:        opts.Backend,
				DisplayName:    backendupgrade.DisplayName(opts.Backend),
				ResolvedBinary: "/tmp/bin/opencode",
				CurrentVersion: "1.0.0",
				TargetVersion:  "1.1.0",
				Strategy:       backendupgrade.StrategyCLISelfUpdate,
				Upgradeable:    true,
				HasUpdate:      true,
			}
		}
		app.codexUpgradeRuntime.RunBackendUpgrade = func(_ context.Context, _ backendupgrade.Inspection, _ string, _ []string, _ string) (backendupgrade.RunResult, error) {
			return backendupgrade.RunResult{BeforeVersion: "1.0.0", OutputTail: "Upgrade failed"}, fmt.Errorf("upgrade failed")
		}

		doneCh := make(chan codexupgraderuntime.TransactionSnapshot, 1)
		_, err := app.startBackendUpgrade(context.Background(), backendUpgradeStartRequest{
			Backend: agentproto.BackendOpenCode,
			OnComplete: func(snap codexupgraderuntime.TransactionSnapshot, _ error) {
				doneCh <- snap
			},
		})
		if err != nil {
			t.Fatalf("startBackendUpgrade: %v", err)
		}
		snap := <-doneCh
		if snap.AfterVersion != "" || snap.Changed {
			t.Fatalf("expected empty AfterVersion and Changed=false on failure, got %#v", snap)
		}

		// Disconnect during StatusStopping suppresses offline notice.
		app.service.MaterializeSurface("surf-stop", "", "chat-stop", "user-stop")
		surf := app.service.Surface("surf-stop")
		surf.AttachedInstanceID = "inst-oc-stop"
		app.service.UpsertInstance(&state.InstanceRecord{
			InstanceID:    "inst-oc-stop",
			Backend:       agentproto.BackendOpenCode,
			WorkspaceRoot: "/tmp/ws-oc",
			WorkspaceKey:  "/tmp/ws-oc",
			Source:        "headless",
			Managed:       true,
			Online:        true,
			Threads:       map[string]*state.ThreadRecord{},
		})
		app.mu.Lock()
		app.managedHeadlessRuntime.Processes["inst-oc-stop"] = &headlessruntime.Process{
			InstanceID: "inst-oc-stop",
			Backend:    agentproto.BackendOpenCode,
			PID:        4242,
			Status:     headlessruntime.StatusStopping,
		}
		app.mu.Unlock()
		before := len(gateway.snapshotOperations())
		app.onDisconnect(context.Background(), "inst-oc-stop")
		for _, op := range gateway.snapshotOperations()[before:] {
			if strings.Contains(op.CardBody, "离线") {
				t.Fatalf("expected offline notice suppressed during StatusStopping, got %#v", op)
			}
		}
	})

	t.Run("InitialBasePATH prevents PATH accumulation across repeated refreshes", func(t *testing.T) {
		defer config.SetUserShellEnvLookupForTest(func(env []string, key string) (string, error) {
			if key == "PATH" {
				return "/shell/bin:/usr/bin", nil
			}
			return "", nil
		})()
		app := newBackendUpgradeTestApp(t)
		app.SetHeadlessRuntime(HeadlessRuntimeConfig{
			BinaryPath:      "codex-remote",
			DynamicShellEnv: true,
			BaseEnv:         []string{"PATH=/usr/local/bin:/usr/bin"},
		})
		e1 := app.effectiveHeadlessBaseEnv()
		e2 := app.effectiveHeadlessBaseEnv()
		p1 := lookupEnvPATH(e1)
		p2 := lookupEnvPATH(e2)
		if p1 != p2 || p1 == "" {
			t.Fatalf("expected idempotent PATH across refreshes, got p1=%q p2=%q", p1, p2)
		}
	})

	t.Run("InitialBasePATHSet with empty InitialBasePATH does not freeze startup PATH", func(t *testing.T) {
		defer config.SetUserShellEnvLookupForTest(func(env []string, key string) (string, error) {
			if key == "PATH" {
				return "/fresh/shell/bin:/usr/bin", nil
			}
			return "", nil
		})()
		app := newBackendUpgradeTestApp(t)
		app.SetHeadlessRuntime(HeadlessRuntimeConfig{
			BinaryPath:         "codex-remote",
			DynamicShellEnv:    true,
			InitialBasePATH:    "",
			InitialBasePATHSet: true,
			BaseEnv:            []string{"PATH=/startup/stale:/usr/bin"},
		})
		gotPATH := lookupEnvPATH(app.effectiveHeadlessBaseEnv())
		if strings.Contains(gotPATH, "/startup/stale") {
			t.Fatalf("expected empty InitialBasePATHSet baseline not to freeze startup PATH, got %q", gotPATH)
		}
		if !strings.Contains(gotPATH, "/fresh/shell/bin") {
			t.Fatalf("expected refreshed shell PATH, got %q", gotPATH)
		}
	})
}

var _ = config.DefaultAppConfig
