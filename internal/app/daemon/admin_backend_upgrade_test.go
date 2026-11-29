package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/codexupgraderuntime"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestAdminBackendUpgradeHTTPFlow(t *testing.T) {
	app := newBackendUpgradeTestApp(t)
	startT := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	ver := "1.0.0"
	app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
		return backendupgrade.Inspection{
			Backend:        opts.Backend,
			DisplayName:    backendupgrade.DisplayName(opts.Backend),
			ResolvedBinary: "/tmp/bin/claude",
			RealBinary:     "/tmp/bin/claude",
			CurrentVersion: ver,
			Strategy:       backendupgrade.StrategyCLISelfUpdate,
			CommandSummary: "claude update",
			Upgradeable:    true,
			HasUpdate:      true,
		}
	}
	app.codexUpgradeRuntime.ListProcesses = func() ([]relayruntime.HostProcess, error) {
		return []relayruntime.HostProcess{
			{PID: 9101, PPID: 1, StartTime: startT, ExePath: "/tmp/bin/claude", CmdLine: "claude --resume abc", CWD: "/tmp/proj-a"},
		}, nil
	}
	var killed []relayruntime.ProcessTarget
	app.codexUpgradeRuntime.TerminateProcess = func(target relayruntime.ProcessTarget, _ time.Duration) error {
		killed = append(killed, target)
		return nil
	}
	app.codexUpgradeRuntime.RunBackendUpgrade = func(_ context.Context, _ backendupgrade.Inspection, _ string, _ []string, _ string) (backendupgrade.RunResult, error) {
		ver = "1.3.0"
		return backendupgrade.RunResult{
			BeforeVersion: "1.0.0",
			AfterVersion:  "1.3.0",
			Changed:       true,
			OutputTail:    "upgraded to 1.3.0",
		}, nil
	}

	// 1. Invalid backend rejected with 400.
	badReq := performAdminRequest(t, app, http.MethodPost, "/api/admin/backends/unknown/upgrade/preflight", "")
	if badReq.Code != http.StatusBadRequest {
		t.Fatalf("invalid backend status = %d, want 400 body=%s", badReq.Code, badReq.Body.String())
	}

	// 2. Busy instance returns CanUpgrade=false on preflight and 409 Conflict on start (strict Option B).
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-claude-busy",
		Backend:       agentproto.BackendClaude,
		WorkspaceRoot: "/tmp/ws",
		WorkspaceKey:  "/tmp/ws",
		Source:        "headless",
		Managed:       true,
		Online:        true,
		ActiveTurnID:  "turn-busy",
		Threads:       map[string]*state.ThreadRecord{},
	})
	busyPreflight := performAdminRequest(t, app, http.MethodPost, "/api/admin/backends/claude/upgrade/preflight", "")
	if busyPreflight.Code != http.StatusOK {
		t.Fatalf("busy preflight status = %d, want 200 body=%s", busyPreflight.Code, busyPreflight.Body.String())
	}
	var preflightRes backendUpgradePreflightResult
	if err := json.NewDecoder(busyPreflight.Body).Decode(&preflightRes); err != nil {
		t.Fatalf("decode preflight: %v", err)
	}
	if preflightRes.CanUpgrade || len(preflightRes.BlockedReasons) == 0 {
		t.Fatalf("expected busy preflight to disallow upgrade, got %#v", preflightRes)
	}
	if len(preflightRes.ExternalProcesses) != 1 || preflightRes.ExternalProcesses[0].PID != 9101 {
		t.Fatalf("expected external PID 9101 in preflight, got %#v", preflightRes.ExternalProcesses)
	}

	conflictStart := performAdminRequest(t, app, http.MethodPost, "/api/admin/backends/claude/upgrade/start", `{"killExternal":false}`)
	if conflictStart.Code != http.StatusConflict {
		t.Fatalf("busy start status = %d, want 409 body=%s", conflictStart.Code, conflictStart.Body.String())
	}

	// 3. Clear busy state with realistic managed child PID -> stop managed + confirmed external kill returns 202 and finishes cleanly.
	app.stopProcess = func(int, time.Duration) error { return nil }
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-claude-busy",
		Backend:       agentproto.BackendClaude,
		WorkspaceRoot: "/tmp/ws",
		WorkspaceKey:  "/tmp/ws",
		Source:        "headless",
		Managed:       true,
		PID:           9102,
		Online:        true,
		ActiveTurnID:  "",
		Threads:       map[string]*state.ThreadRecord{},
	})
	startBody, err := json.Marshal(backendUpgradeStartHTTPRequest{
		KillExternal: true,
		ExternalTargets: []relayruntime.ProcessTarget{
			{PID: 9101, StartTime: startT},
		},
	})
	if err != nil {
		t.Fatalf("marshal start body: %v", err)
	}
	startRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/backends/claude/upgrade/start", string(startBody))
	if startRec.Code != http.StatusAccepted {
		t.Fatalf("start status = %d, want 202 body=%s", startRec.Code, startRec.Body.String())
	}

	deadline := time.Now().Add(2 * time.Second)
	var statusPayload struct {
		Active *codexupgraderuntime.TransactionSnapshot `json:"active"`
		Last   *codexupgraderuntime.TransactionSnapshot `json:"last"`
	}
	for time.Now().Before(deadline) {
		statusRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/backends/upgrade/status", "")
		if statusRec.Code != http.StatusOK {
			t.Fatalf("status HTTP %d: %s", statusRec.Code, statusRec.Body.String())
		}
		if err := json.NewDecoder(statusRec.Body).Decode(&statusPayload); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if statusPayload.Active == nil && statusPayload.Last != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if statusPayload.Last == nil || statusPayload.Last.Stage != codexupgraderuntime.TxStageSucceeded || statusPayload.Last.AfterVersion != "1.3.0" {
		t.Fatalf("unexpected upgrade status result: active=%#v last=%#v", statusPayload.Active, statusPayload.Last)
	}
	if len(killed) != 1 || killed[0].PID != 9101 {
		t.Fatalf("expected external PID 9101 terminated, got %#v", killed)
	}
}

func TestAdminBackendUpgradeHTTPErrorStatusMapping(t *testing.T) {
	app := newBackendUpgradeTestApp(t)
	startT := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	upgradeable := true
	latestVersion := "2.1.0"
	app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
		return backendupgrade.Inspection{
			Backend:        opts.Backend,
			DisplayName:    backendupgrade.DisplayName(opts.Backend),
			ResolvedBinary: "/tmp/bin/claude",
			RealBinary:     "/tmp/bin/claude",
			CurrentVersion: "1.0.0",
			LatestVersion:  latestVersion,
			TargetVersion:  latestVersion,
			Strategy:       backendupgrade.StrategyCLISelfUpdate,
			CommandSummary: "claude update",
			Upgradeable:    upgradeable,
			HasUpdate:      true,
		}
	}
	app.codexUpgradeRuntime.ListProcesses = func() ([]relayruntime.HostProcess, error) {
		return []relayruntime.HostProcess{
			{PID: 9101, PPID: 1, StartTime: startT, ExePath: "/tmp/bin/claude", CmdLine: "claude"},
		}, nil
	}

	// 1. ExpectedVersion mismatch -> 409 Conflict (backend_upgrade_blocked).
	mismatchRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/backends/claude/upgrade/start", `{"expectedVersion":"2.0.0"}`)
	if mismatchRec.Code != http.StatusConflict {
		t.Fatalf("version mismatch status = %d, want 409 body=%s", mismatchRec.Code, mismatchRec.Body.String())
	}

	// 2. Unauthorized external PID target -> 400 Bad Request (backend_upgrade_invalid).
	badTargetRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/backends/claude/upgrade/start", `{"killExternal":true,"externalTargets":[{"pid":9999,"startTime":"2026-11-29T12:00:00Z"}]}`)
	if badTargetRec.Code != http.StatusBadRequest {
		t.Fatalf("unauthorized target status = %d, want 400 body=%s", badTargetRec.Code, badTargetRec.Body.String())
	}

	// 3. Unsupported upgrade state -> 400 Bad Request.
	upgradeable = false
	unsupportedRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/backends/claude/upgrade/start", `{}`)
	if unsupportedRec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported upgrade status = %d, want 400 body=%s", unsupportedRec.Code, unsupportedRec.Body.String())
	}
	upgradeable = true

	// 4. Active upgrade transaction -> 409 Conflict.
	app.mu.Lock()
	app.codexUpgradeRuntime.Active = &codexupgraderuntime.Transaction{ID: "tx-active", Backend: agentproto.BackendCodex}
	app.mu.Unlock()
	activeRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/backends/claude/upgrade/start", `{}`)
	if activeRec.Code != http.StatusConflict {
		t.Fatalf("active upgrade status = %d, want 409 body=%s", activeRec.Code, activeRec.Body.String())
	}
}
