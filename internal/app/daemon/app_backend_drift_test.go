package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/headlessruntime"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func setupDriftTestApp(t *testing.T, backend agentproto.Backend, cfg config.AppConfig, binPath string) (*App, *recordingGateway, string) {
	t.Helper()
	home := t.TempDir()
	setTestHome(t, home)

	wrapperBin := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, wrapperBin, "#!/bin/sh\necho wrapper\n")

	switch backend {
	case agentproto.BackendCodex:
		cfg.Wrapper.CodexRealBinary = binPath
	case agentproto.BackendClaude:
		cfg.Claude.BinaryPath = binPath
	case agentproto.BackendOpenCode:
		cfg.OpenCode.BinaryPath = binPath
	case agentproto.BackendAntigravity:
		cfg.Antigravity.BinaryPath = binPath
	case agentproto.BackendDeepSeek:
		cfg.DeepSeek.BinaryPath = binPath
	}

	gateway := &recordingGateway{}
	app, configPath, _ := newVSCodeAdminTestAppWithGateway(t, gateway, home, wrapperBin, false)
	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	stateDir := filepath.Join(home, ".local", "state", "codex-remote")
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		IdleTTL:    time.Hour,
		KillGrace:  time.Second,
		Paths:      relayruntime.Paths{StateDir: stateDir},
		BinaryPath: wrapperBin,
		BaseEnv:    []string{"HOME=" + home, "PATH=" + filepath.Dir(binPath)},
	})
	return app, gateway, stateDir
}

func writeDriftBinary(t *testing.T, path, content string, mtime time.Time) config.BinaryFingerprint {
	t.Helper()
	writeExecutableFile(t, path, content)
	if !mtime.IsZero() {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatalf("Chtimes(%s): %v", path, err)
		}
	}
	return config.ComputeBinaryFingerprint(config.ResolvedBackendBinary{
		Path:     path,
		RealPath: canonicalExecutablePath(path),
		Source:   config.BinarySourceConfigOverride,
	})
}

func TestBackendDriftCheckRecyclesIdlePrewarmPoolAndRespawns(t *testing.T) {
	dir := t.TempDir()
	codexBin := filepath.Join(dir, executableName("codex"))
	fpOld := writeDriftBinary(t, codexBin, "#!/bin/sh\necho 'codex 0.175.0'\n", time.Unix(1700000100, 0))

	app, _, _ := setupDriftTestApp(t, agentproto.BackendCodex, config.DefaultAppConfig(), codexBin)
	var stoppedPIDs []int
	app.stopProcess = func(pid int, _ time.Duration) error {
		stoppedPIDs = append(stoppedPIDs, pid)
		return nil
	}
	var startLaunches []relayruntime.HeadlessLaunchOptions
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		startLaunches = append(startLaunches, opts)
		return 6001, nil
	}
	app.mu.Lock()
	app.headlessRuntime.MinIdle = 1
	app.managedHeadlessRuntime.Processes["inst-pool-old"] = &headlessruntime.Process{
		InstanceID:               "inst-pool-old",
		Backend:                  agentproto.BackendCodex,
		PID:                      4001,
		Status:                   headlessruntime.StatusIdle,
		StartedAt:                time.Now().UTC(),
		BackendBinaryFingerprint: fpOld.Key(),
	}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:               "inst-pool-old",
		Backend:                  agentproto.BackendCodex,
		Managed:                  true,
		Online:                   true,
		PID:                      4001,
		Source:                   "headless",
		BackendBinaryFingerprint: fpOld.Key(),
	})
	app.mu.Unlock()

	fpNew := writeDriftBinary(t, codexBin, "#!/bin/sh\necho 'codex 0.176.0-newer-payload'\n", time.Unix(1700000200, 0))
	if fpOld.Key() == fpNew.Key() {
		t.Fatalf("expected different fingerprint after binary overwrite")
	}

	app.runBackendDriftCheck(time.Now().UTC())

	if len(stoppedPIDs) != 1 || stoppedPIDs[0] != 4001 {
		t.Fatalf("stoppedPIDs = %v, want [4001]", stoppedPIDs)
	}
	app.mu.Lock()
	_, oldStillPresent := app.managedHeadlessRuntime.Processes["inst-pool-old"]
	totalProcs := len(app.managedHeadlessRuntime.Processes)
	app.mu.Unlock()
	if oldStillPresent {
		t.Fatalf("expected stale prewarm process removed")
	}
	if len(startLaunches) != 1 || totalProcs != 1 {
		t.Fatalf("expected prewarm pool respawn of 1 fresh process, launches=%d totalProcs=%d", len(startLaunches), totalProcs)
	}
}

func TestBackendDriftSilentRecycleAttachedIdleAndQuietRestore(t *testing.T) {
	dir := t.TempDir()
	claudeBin := filepath.Join(dir, executableName("claude"))
	fpOld := writeDriftBinary(t, claudeBin, "#!/bin/sh\necho '2.1.0 (Claude Code)'\n", time.Unix(1700000100, 0))

	app, gateway, _ := setupDriftTestApp(t, agentproto.BackendClaude, config.DefaultAppConfig(), claudeBin)
	workspaceDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	var stoppedPIDs []int
	app.stopProcess = func(pid int, _ time.Duration) error {
		stoppedPIDs = append(stoppedPIDs, pid)
		return nil
	}
	var startLaunches []relayruntime.HeadlessLaunchOptions
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		startLaunches = append(startLaunches, opts)
		return 5002, nil
	}
	app.sendAgentCommand = func(string, agentproto.Command) error { return nil }

	now := time.Now().UTC()
	app.onHello(context.Background(), agentproto.Hello{
		Instance: agentproto.InstanceHello{
			InstanceID:               "inst-claude-old",
			Backend:                  agentproto.BackendClaude,
			DisplayName:              "repo",
			WorkspaceRoot:            workspaceDir,
			WorkspaceKey:             workspaceDir,
			ShortName:                "repo",
			Source:                   "headless",
			Managed:                  true,
			PID:                      4002,
			BackendBinaryPath:        claudeBin,
			BackendBinaryFingerprint: fpOld.Key(),
		},
	})
	app.onEvents(context.Background(), "inst-claude-old", []agentproto.Event{{
		Kind: agentproto.EventThreadsSnapshot,
		Threads: []agentproto.ThreadSnapshotRecord{{
			ThreadID: "thread-1",
			Name:     "Fix auth",
			CWD:      workspaceDir,
			Loaded:   true,
		}},
	}})
	app.service.MaterializeSurfaceResume("surface-1", "app-1", "chat-1", "user-1", state.ProductModeNormal, agentproto.BackendClaude, "", state.SurfaceVerbosityNormal, "")
	attachEvents := app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-claude-old",
	})
	useEvents := app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		ThreadID:         "thread-1",
	})
	app.mu.Lock()
	app.handleUIEventsLocked(context.Background(), attachEvents)
	app.handleUIEventsLocked(context.Background(), useEvents)
	app.mu.Unlock()
	gateway.operations = nil

	fpNew := writeDriftBinary(t, claudeBin, "#!/bin/sh\necho '2.2.0 (Claude Code) updated'\n", time.Unix(1700000200, 0))
	if fpNew.Key() == fpOld.Key() {
		t.Fatalf("expected updated fingerprint")
	}

	app.runBackendDriftCheck(now.Add(2 * time.Minute))
	// Simulate planned disconnect arriving after stop, which must suppress offline notice.
	app.onDisconnect(context.Background(), "inst-claude-old")
	app.runQueuedDaemonAsyncResults()

	if len(stoppedPIDs) != 1 || stoppedPIDs[0] != 4002 {
		t.Fatalf("stoppedPIDs = %v, want [4002]", stoppedPIDs)
	}
	if len(startLaunches) != 1 {
		t.Fatalf("expected surface recovery to launch 1 replacement headless instance, got %d", len(startLaunches))
	}
	app.mu.Lock()
	newInstanceID := ""
	for id, proc := range app.managedHeadlessRuntime.Processes {
		if proc != nil && id != "inst-claude-old" {
			newInstanceID = id
		}
	}
	app.mu.Unlock()
	if newInstanceID == "" {
		t.Fatalf("expected new pending headless instance recorded")
	}

	// Bring replacement instance online and check quiet restore.
	app.onHello(context.Background(), agentproto.Hello{
		Instance: agentproto.InstanceHello{
			InstanceID:               newInstanceID,
			Backend:                  agentproto.BackendClaude,
			DisplayName:              "repo",
			WorkspaceRoot:            workspaceDir,
			WorkspaceKey:             workspaceDir,
			ShortName:                "repo",
			Source:                   "headless",
			Managed:                  true,
			PID:                      5002,
			BackendBinaryPath:        claudeBin,
			BackendBinaryFingerprint: fpNew.Key(),
		},
	})
	app.onEvents(context.Background(), newInstanceID, []agentproto.Event{{
		Kind: agentproto.EventThreadsSnapshot,
		Threads: []agentproto.ThreadSnapshotRecord{{
			ThreadID: "thread-1",
			Name:     "Fix auth",
			CWD:      workspaceDir,
			Loaded:   true,
		}},
	}})

	snapshot := app.service.SurfaceSnapshot("surface-1")
	if snapshot == nil || snapshot.Attachment.InstanceID != newInstanceID {
		t.Fatalf("expected surface reattached to replacement instance %q, got %#v", newInstanceID, snapshot)
	}
	for _, op := range gateway.operations {
		if strings.Contains(op.CardBody, "已下线") ||
			strings.Contains(op.CardBody, "已接管") ||
			strings.Contains(op.CardBody, "已恢复到之前会话") {
			t.Fatalf("expected quiet recycle and restore without offline/takeover notice, got %#v", op)
		}
	}
}

func TestBackendDriftDefersBusyInstanceAndReportsCounts(t *testing.T) {
	dir := t.TempDir()
	claudeBin := filepath.Join(dir, executableName("claude"))
	fpOld := writeDriftBinary(t, claudeBin, "#!/bin/sh\necho '2.1.0 (Claude Code)'\n", time.Unix(1700000100, 0))

	app, _, _ := setupDriftTestApp(t, agentproto.BackendClaude, config.DefaultAppConfig(), claudeBin)
	var stoppedPIDs []int
	app.stopProcess = func(pid int, _ time.Duration) error {
		stoppedPIDs = append(stoppedPIDs, pid)
		return nil
	}

	app.mu.Lock()
	app.managedHeadlessRuntime.Processes["inst-idle"] = &headlessruntime.Process{
		InstanceID:               "inst-idle",
		Backend:                  agentproto.BackendClaude,
		PID:                      4101,
		Status:                   headlessruntime.StatusIdle,
		BackendBinaryFingerprint: fpOld.Key(),
	}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:               "inst-idle",
		Backend:                  agentproto.BackendClaude,
		Managed:                  true,
		Online:                   true,
		PID:                      4101,
		Source:                   "headless",
		BackendBinaryFingerprint: fpOld.Key(),
	})

	app.managedHeadlessRuntime.Processes["inst-busy"] = &headlessruntime.Process{
		InstanceID:               "inst-busy",
		Backend:                  agentproto.BackendClaude,
		PID:                      4102,
		Status:                   headlessruntime.StatusBusy,
		BackendBinaryFingerprint: fpOld.Key(),
	}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:               "inst-busy",
		Backend:                  agentproto.BackendClaude,
		Managed:                  true,
		Online:                   true,
		PID:                      4102,
		ActiveTurnID:             "turn-busy-1",
		Source:                   "headless",
		BackendBinaryFingerprint: fpOld.Key(),
	})
	app.mu.Unlock()

	_ = writeDriftBinary(t, claudeBin, "#!/bin/sh\necho '2.2.0 (Claude Code) updated'\n", time.Unix(1700000200, 0))

	detectRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if detectRec.Code != http.StatusOK {
		t.Fatalf("detect status = %d body=%s", detectRec.Code, detectRec.Body.String())
	}
	var detectPayload runtimeRequirementsResponse
	if err := json.NewDecoder(detectRec.Body).Decode(&detectPayload); err != nil {
		t.Fatalf("decode detect: %v", err)
	}
	var claudeInfo *backendRuntimeInfo
	for i := range detectPayload.Backends {
		if detectPayload.Backends[i].Backend == "claude" {
			claudeInfo = &detectPayload.Backends[i]
			break
		}
	}
	if claudeInfo == nil {
		t.Fatalf("missing claude backend info")
	}
	if claudeInfo.RunningManagedCount != 2 || claudeInfo.StaleIdleCount != 1 || claudeInfo.StaleBusyCount != 1 {
		t.Fatalf("claude counts = running:%d staleIdle:%d staleBusy:%d, want 2/1/1",
			claudeInfo.RunningManagedCount, claudeInfo.StaleIdleCount, claudeInfo.StaleBusyCount)
	}
	if strings.TrimSpace(claudeInfo.UpdateHint) == "" {
		t.Fatalf("expected non-empty updateHint on claude backend info")
	}

	app.runBackendDriftCheck(time.Now().UTC())

	if len(stoppedPIDs) != 1 || stoppedPIDs[0] != 4101 {
		t.Fatalf("stoppedPIDs = %v, want [4101] (busy instance 4102 must not be interrupted)", stoppedPIDs)
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.managedHeadlessRuntime.Processes["inst-idle"] != nil {
		t.Fatalf("expected inst-idle stopped and removed")
	}
	if app.managedHeadlessRuntime.Processes["inst-busy"] == nil {
		t.Fatalf("expected inst-busy preserved while busy")
	}
}

func TestTeamCarrierStopStaleIdleSlotsByBinaryFingerprint(t *testing.T) {
	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	var stoppedPIDs []int
	app.stopProcess = func(pid int, _ time.Duration) error {
		stoppedPIDs = append(stoppedPIDs, pid)
		return nil
	}

	rt := &TeamCarrierRuntime{
		app:          app,
		idleSlots:    map[string]*teamCarrierSlot{},
		carrierSlots: map[string]*teamCarrierSlot{},
		slots:        map[string]*teamCarrierSlot{},
	}
	rt.idleSlots[warmRoleKey("proj-1", "stale-role")] = &teamCarrierSlot{
		projectID:         "proj-1",
		roleID:            "stale-role",
		instanceID:        "team-stale",
		carrierInstanceID: "team-stale",
		backend:           agentproto.BackendClaude,
		binaryFingerprint: "fp-old",
		pid:               7001,
		idle:              true,
	}
	rt.idleSlots[warmRoleKey("proj-1", "fresh-role")] = &teamCarrierSlot{
		projectID:         "proj-1",
		roleID:            "fresh-role",
		instanceID:        "team-fresh",
		carrierInstanceID: "team-fresh",
		backend:           agentproto.BackendClaude,
		binaryFingerprint: "fp-new",
		pid:               7002,
		idle:              true,
	}

	stopped := rt.StopStaleIdleSlots(map[agentproto.Backend]string{
		agentproto.BackendClaude: "fp-new",
	}, time.Second)

	if stopped != 1 {
		t.Fatalf("stopped = %d, want 1", stopped)
	}
	if len(stoppedPIDs) != 1 || stoppedPIDs[0] != 7001 {
		t.Fatalf("stoppedPIDs = %v, want [7001]", stoppedPIDs)
	}
	if _, hasStale := rt.idleSlots[warmRoleKey("proj-1", "stale-role")]; hasStale {
		t.Fatalf("expected stale idle slot deleted")
	}
	if _, hasFresh := rt.idleSlots[warmRoleKey("proj-1", "fresh-role")]; !hasFresh {
		t.Fatalf("expected matching fresh idle slot preserved")
	}
}

func TestAdminRuntimeRequirementsReloadEndpoint(t *testing.T) {
	dir := t.TempDir()
	claudeBin := filepath.Join(dir, executableName("claude"))
	fpOld := writeDriftBinary(t, claudeBin, "#!/bin/sh\necho '2.1.0 (Claude Code)'\n", time.Unix(1700000100, 0))

	app, _, _ := setupDriftTestApp(t, agentproto.BackendClaude, config.DefaultAppConfig(), claudeBin)
	var stoppedPIDs []int
	app.stopProcess = func(pid int, _ time.Duration) error {
		stoppedPIDs = append(stoppedPIDs, pid)
		return nil
	}

	rt := &TeamCarrierRuntime{
		app:          app,
		idleSlots:    map[string]*teamCarrierSlot{},
		carrierSlots: map[string]*teamCarrierSlot{},
		slots:        map[string]*teamCarrierSlot{},
	}
	rt.idleSlots[warmRoleKey("proj-1", "coder")] = &teamCarrierSlot{
		projectID:         "proj-1",
		roleID:            "coder",
		instanceID:        "team-idle-stale",
		carrierInstanceID: "team-idle-stale",
		backend:           agentproto.BackendClaude,
		binaryFingerprint: fpOld.Key(),
		pid:               8001,
		idle:              true,
	}
	app.teamRuntimeMu.Lock()
	app.teamRuntime = &TeamRuntime{Carrier: rt}
	app.teamRuntimeMu.Unlock()

	app.mu.Lock()
	app.managedHeadlessRuntime.Processes["inst-idle"] = &headlessruntime.Process{
		InstanceID:               "inst-idle",
		Backend:                  agentproto.BackendClaude,
		PID:                      4201,
		Status:                   headlessruntime.StatusIdle,
		BackendBinaryFingerprint: fpOld.Key(),
	}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:               "inst-idle",
		Backend:                  agentproto.BackendClaude,
		Managed:                  true,
		Online:                   true,
		PID:                      4201,
		Source:                   "headless",
		BackendBinaryFingerprint: fpOld.Key(),
	})

	app.managedHeadlessRuntime.Processes["inst-busy"] = &headlessruntime.Process{
		InstanceID:               "inst-busy",
		Backend:                  agentproto.BackendClaude,
		PID:                      4202,
		Status:                   headlessruntime.StatusBusy,
		BackendBinaryFingerprint: fpOld.Key(),
	}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:               "inst-busy",
		Backend:                  agentproto.BackendClaude,
		Managed:                  true,
		Online:                   true,
		PID:                      4202,
		ActiveTurnID:             "turn-busy-2",
		Source:                   "headless",
		BackendBinaryFingerprint: fpOld.Key(),
	})
	app.mu.Unlock()

	_ = writeDriftBinary(t, claudeBin, "#!/bin/sh\necho '2.2.0 (Claude Code) updated'\n", time.Unix(1700000200, 0))

	rec := performAdminRequest(t, app, http.MethodPost, "/api/admin/runtime-requirements/reload", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("reload status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload runtimeRequirementsReloadResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode reload: %v", err)
	}
	if payload.Reload.ReloadedManagedCount != 1 || payload.Reload.ReloadedTeamCount != 1 || payload.Reload.DeferredBusyCount != 1 {
		t.Fatalf("reload stats = %#v, want 1/1/1", payload.Reload)
	}
	if len(stoppedPIDs) != 2 {
		t.Fatalf("stoppedPIDs = %v, want 2 stops (4201 and 8001)", stoppedPIDs)
	}
	var claudeInfo *backendRuntimeInfo
	for i := range payload.Detect.Backends {
		if payload.Detect.Backends[i].Backend == "claude" {
			claudeInfo = &payload.Detect.Backends[i]
			break
		}
	}
	if claudeInfo == nil || claudeInfo.StaleIdleCount != 0 || claudeInfo.StaleBusyCount != 1 {
		t.Fatalf("expected updated detect claude staleIdle=0 staleBusy=1, got %#v", claudeInfo)
	}
}

func TestBackendDriftAntiLoopCooldown(t *testing.T) {
	app, _, _ := setupDriftTestApp(t, agentproto.BackendClaude, config.DefaultAppConfig(), "/tmp/fake-claude")
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	app.mu.Lock()
	app.backendDriftRuntime.Expected[agentproto.BackendClaude] = config.BinaryFingerprint{
		ResolvedPath: "/tmp/fake-claude",
		RealPath:     "/tmp/fake-claude",
		Size:         200,
	}
	app.managedHeadlessRuntime.Processes["inst-1"] = &headlessruntime.Process{
		InstanceID:               "inst-1",
		Backend:                  agentproto.BackendClaude,
		PID:                      9101,
		Status:                   headlessruntime.StatusIdle,
		BackendBinaryFingerprint: "real=/tmp/fake-claude|sz=100|mt=0|dev=0|ino=0|nat=|nsz=0|nmt=0|ndev=0|nino=0|ver=",
	}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID: "inst-1",
		Backend:    agentproto.BackendClaude,
		Managed:    true,
		Online:     true,
		PID:        9101,
		Source:     "headless",
	})

	targets1, _ := app.collectStaleBackendRecycleTargetsLocked(t0, "", false)
	targets2, _ := app.collectStaleBackendRecycleTargetsLocked(t0.Add(15*time.Second), "", false)
	targets3, _ := app.collectStaleBackendRecycleTargetsLocked(t0.Add(65*time.Second), "", false)
	targetsManual, _ := app.collectStaleBackendRecycleTargetsLocked(t0.Add(70*time.Second), "", true)
	app.mu.Unlock()

	if len(targets1) != 1 || targets1[0].InstanceID != "inst-1" {
		t.Fatalf("first collection = %#v, want [inst-1]", targets1)
	}
	if len(targets2) != 0 {
		t.Fatalf("second collection inside cooldown = %#v, want empty", targets2)
	}
	if len(targets3) != 1 || targets3[0].InstanceID != "inst-1" {
		t.Fatalf("third collection after cooldown = %#v, want [inst-1]", targets3)
	}
	if len(targetsManual) != 1 || targetsManual[0].InstanceID != "inst-1" {
		t.Fatalf("manual collection ignoring cooldown = %#v, want [inst-1]", targetsManual)
	}
}
