package daemon

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/backendquota"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestRemoteSingleChatEventWrapCommandUnwrapAndLocalPoolIsolation(t *testing.T) {
	app, _, peer, _, edgeWorkDir, _ := setupRemoteSingleChatIntegration(t)
	surfaceID := "feishu:app-1:user:ou_1"

	// Configure Codex-like remote surface with persisted resume state pointing to win-01,
	// while Hub ALSO has an online local headless pool instance on node:local.
	app.mu.Lock()
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:     "inst-headless-pool-local-1",
		NodeID:         "node:local",
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
		Source:         string(state.InstanceSourceHeadless),
		Managed:        true,
		Online:         true,
		WorkspaceRoot:  "/tmp/local-pool",
		WorkspaceKey:   "/tmp/local-pool",
	})
	app.service.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:      "app-1",
		NodeID:         "win-01",
		NodeLockMode:   state.BotNodeLockModePinned,
		ProductMode:    state.ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
	}})
	app.service.MaterializeSurfaceResumeContract(surfaceID, "app-1", "ou_1", "ou_1", state.SurfaceBackendContract{
		ProductMode:    state.ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
	}, state.SurfaceVerbosityVerbose, state.PlanModeSettingOff)
	app.mu.Unlock()

	remoteWK := state.FormatRemoteWorkspaceKey("win-01", edgeWorkDir)
	app.mu.Lock()
	resEvents, res := app.service.TryAutoResumeHeadlessSurface(surfaceID, orchestrator.SurfaceResumeAttempt{
		InstanceID:     "inst-old-remote",
		ThreadID:       "thr-resume-1",
		ThreadTitle:    "Remote Thread",
		ThreadCWD:      remoteWK,
		WorkspaceKey:   remoteWK,
		Backend:        agentproto.BackendCodex,
		ResumeHeadless: true,
	}, true)
	app.handleUIEventsLocked(context.Background(), resEvents)
	app.mu.Unlock()
	if res.Status != orchestrator.SurfaceResumeStatusStarting {
		t.Fatalf("expected auto resume to start remote session instead of reusing local pool, got status=%q failure=%q", res.Status, res.FailureCode)
	}

	waitUntilRemoteTest(t, 4*time.Second, "remote session start on win-01", func() bool {
		app.mu.Lock()
		snap := app.service.SurfaceSnapshot(surfaceID)
		app.mu.Unlock()
		return snap != nil && snap.Attachment.InstanceID != "" && snap.Dispatch.InstanceOnline
	})

	app.mu.Lock()
	snap := app.service.SurfaceSnapshot(surfaceID)
	inst := app.service.Instance(snap.Attachment.InstanceID)
	app.mu.Unlock()
	if snap.Attachment.InstanceID == "inst-headless-pool-local-1" {
		t.Fatalf("remote surface was hijacked by local pool instance")
	}

	// Simulate an EventThreadsSnapshot from the Edge Node carrying raw unwrapped remote paths.
	rawSubDir := filepath.Join(edgeWorkDir, "sub")
	if err := peer.sendEvent(nodehub.MethodSessionEvents, agentproto.EventBatch{
		InstanceID: snap.Attachment.InstanceID,
		Events: []agentproto.Event{{
			Kind: agentproto.EventThreadsSnapshot,
			Threads: []agentproto.ThreadSnapshotRecord{{
				ThreadID: "thr-resume-1",
				Name:     "Remote Thread",
				CWD:      rawSubDir,
				Loaded:   true,
			}},
		}},
	}); err != nil {
		t.Fatalf("sendEvent: %v", err)
	}

	waitUntilRemoteTest(t, 3*time.Second, "remote thread wrapped in orchestrator", func() bool {
		app.mu.Lock()
		defer app.mu.Unlock()
		cur := app.service.Instance(inst.InstanceID)
		return cur != nil && cur.Threads["thr-resume-1"] != nil && cur.Threads["thr-resume-1"].CWD == state.FormatRemoteWorkspaceKey("win-01", rawSubDir)
	})

	app.mu.Lock()
	cur := app.service.Instance(inst.InstanceID)
	if cur.WorkspaceKey != remoteWK {
		app.mu.Unlock()
		t.Fatalf("inst.WorkspaceKey stripped after EventThreadsSnapshot: got %q, want %q", cur.WorkspaceKey, remoteWK)
	}
	app.mu.Unlock()

	// Send /new + text prompt: dispatchAgentCommand must unwrap node:win-01| before sending over NodeHub.
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionNewThread,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		MessageID:        "msg-new-1",
		Text:             "run on remote",
	})

	waitUntilRemoteTest(t, 3*time.Second, "remote prompt dispatched with unwrapped CWD", func() bool {
		peer.mu.Lock()
		defer peer.mu.Unlock()
		for _, env := range peer.cmds {
			if env.Command.Kind == agentproto.CommandPromptSend {
				return true
			}
		}
		return false
	})

	peer.mu.Lock()
	var promptCWD string
	for _, env := range peer.cmds {
		if env.Command.Kind == agentproto.CommandPromptSend {
			promptCWD = env.Command.Target.CWD
		}
	}
	peer.mu.Unlock()
	if _, _, stillWrapped := state.ParseRemoteWorkspaceKey(promptCWD); stillWrapped || promptCWD == "" {
		t.Fatalf("expected unwrapped Target.CWD sent to edge node, got %q", promptCWD)
	}
}

func TestAccountQuotaSkipsRemoteInstancesAndSnapshots(t *testing.T) {
	app := New(":0", ":0", nil, agentproto.ServerIdentity{})
	mgr := backendquota.NewManager()
	app.SetAccountQuotaManager(mgr)
	rem := 42.0

	app.observeInstanceAccountQuotaLocked("inst-missing", &agentproto.AccountQuotaSnapshot{
		Backend:      agentproto.BackendCodex,
		OfficialPlan: true,
		Groups: []agentproto.AccountQuotaGroup{{
			ID:      "primary",
			Windows: []agentproto.AccountQuotaWindow{{ID: "5h", RemainingPercent: &rem}},
		}},
	})

	app.mu.Lock()
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:   "inst-remote-quota",
		NodeID:       "win-01",
		Backend:      agentproto.BackendCodex,
		WorkspaceKey: "node:win-01|/repo",
	})
	app.observeInstanceAccountQuotaLocked("inst-remote-quota", &agentproto.AccountQuotaSnapshot{
		Backend:      agentproto.BackendCodex,
		OfficialPlan: true,
		Groups: []agentproto.AccountQuotaGroup{{
			ID:      "primary",
			Windows: []agentproto.AccountQuotaWindow{{ID: "5h", RemainingPercent: &rem}},
		}},
	})
	snap := &control.Snapshot{
		NodeID:       "win-01",
		Backend:      agentproto.BackendCodex,
		WorkspaceKey: "node:win-01|/repo",
	}
	app.populateSnapshotAccountQuota(snap, true)
	app.mu.Unlock()

	if snap.AccountQuota != nil {
		t.Fatalf("expected nil AccountQuota for remote snapshot, got %+v", snap.AccountQuota)
	}
	cached := mgr.GetOrScheduleRefresh(context.Background(), backendquota.Target{
		Backend:   agentproto.BackendCodex,
		ProfileID: state.NativeCodexProfileID,
	}, backendquota.ProbeContext{
		ActiveRefreshDisabled: true,
		CodexProfileKind:      state.CodexProfileKindNative,
	})
	if cached != nil {
		t.Fatalf("expected remote passive quota event not to pollute Hub cache, got %+v", cached)
	}
}

func TestRemotePollutedCatalogEventsAndStartHealEmbeddedRemoteKey(t *testing.T) {
	app, _, _, _, edgeWorkDir, _ := setupRemoteSingleChatIntegration(t)
	pollutedPath := filepath.Join(edgeWorkDir, "node:win-01|"+edgeWorkDir)
	cleanRemoteWK := state.FormatRemoteWorkspaceKey("win-01", edgeWorkDir)

	app.remoteDataCache.putWorkspaces("win-01", agentproto.BackendCodex, map[string]time.Time{
		pollutedPath: time.Now().UTC(),
	})
	app.remoteDataCache.putThreads("win-01", agentproto.BackendCodex, []nodehub.CatalogThreadEntry{{
		ThreadID:     "thr-polluted-1",
		Name:         "Polluted Remote Thread",
		WorkspaceKey: pollutedPath,
		CWD:          pollutedPath,
		LastUsedAt:   time.Now().UTC(),
	}})

	provider := daemonRemoteWorkspaceCatalogProvider{app: app}
	workspaces := provider.ListRemoteWorkspaces("win-01", agentproto.BackendCodex)
	if len(workspaces) != 1 || workspaces[0].WorkspaceKey != cleanRemoteWK {
		t.Fatalf("expected healed workspace %q, got %#v", cleanRemoteWK, workspaces)
	}
	threads := provider.ListRemoteThreads("win-01", agentproto.BackendCodex)
	if len(threads) != 1 || threads[0].Thread.WorkspaceKey != cleanRemoteWK || threads[0].Thread.CWD != cleanRemoteWK {
		t.Fatalf("expected healed thread paths %q, got %#v", cleanRemoteWK, threads)
	}

	ev := wrapRemoteAgentEvent("win-01", agentproto.Event{
		Kind: agentproto.EventThreadsSnapshot,
		Threads: []agentproto.ThreadSnapshotRecord{{
			ThreadID: "thr-polluted-1",
			CWD:      pollutedPath,
		}},
	})
	if len(ev.Threads) != 1 || ev.Threads[0].CWD != cleanRemoteWK {
		t.Fatalf("expected wrapRemoteAgentEvent to heal polluted CWD to %q, got %#v", cleanRemoteWK, ev.Threads)
	}

	surfaceID := "feishu:app-1:user:ou_polluted"
	app.mu.Lock()
	app.service.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:      "app-1",
		NodeID:         "win-01",
		NodeLockMode:   state.BotNodeLockModePinned,
		ProductMode:    state.ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
	}})
	app.service.MaterializeSurfaceResumeContract(surfaceID, "app-1", "ou_polluted", "ou_polluted", state.SurfaceBackendContract{
		ProductMode:    state.ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
	}, state.SurfaceVerbosityVerbose, state.PlanModeSettingOff)
	resEvents, res := app.service.TryAutoResumeHeadlessSurface(surfaceID, orchestrator.SurfaceResumeAttempt{
		InstanceID:     "inst-old-polluted",
		ThreadID:       "thr-polluted-1",
		ThreadTitle:    "Polluted Remote Thread",
		ThreadCWD:      "node:win-01|" + pollutedPath,
		WorkspaceKey:   cleanRemoteWK,
		Backend:        agentproto.BackendCodex,
		ResumeHeadless: true,
	}, true)
	app.handleUIEventsLocked(context.Background(), resEvents)
	app.mu.Unlock()
	if res.Status != orchestrator.SurfaceResumeStatusStarting {
		t.Fatalf("expected starting status, got %q failure=%q", res.Status, res.FailureCode)
	}

	waitUntilRemoteTest(t, 4*time.Second, "polluted remote start heals workdir and connects", func() bool {
		app.mu.Lock()
		snap := app.service.SurfaceSnapshot(surfaceID)
		var inst *state.InstanceRecord
		if snap != nil && snap.Attachment.InstanceID != "" {
			inst = app.service.Instance(snap.Attachment.InstanceID)
		}
		app.mu.Unlock()
		return snap != nil && snap.Dispatch.InstanceOnline && inst != nil && inst.WorkspaceKey == cleanRemoteWK && inst.WorkspaceRoot == edgeWorkDir
	})
}

func TestShutdownKillsRemoteSessionsBeforeClosingNodeHub(t *testing.T) {
	app, _, peer, _, edgeWorkDir, _ := setupRemoteSingleChatIntegration(t)
	remoteWK := state.FormatRemoteWorkspaceKey("win-01", edgeWorkDir)
	surfaceID := "feishu:app-1:user:ou_shutdown_remote"

	app.mu.Lock()
	app.service.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:      "app-1",
		NodeID:         "win-01",
		NodeLockMode:   state.BotNodeLockModePinned,
		ProductMode:    state.ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
	}})
	app.service.MaterializeSurfaceResumeContract(surfaceID, "app-1", "ou_shutdown_remote", "ou_shutdown_remote", state.SurfaceBackendContract{
		ProductMode:    state.ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
	}, state.SurfaceVerbosityVerbose, state.PlanModeSettingOff)
	resEvents, res := app.service.TryAutoResumeHeadlessSurface(surfaceID, orchestrator.SurfaceResumeAttempt{
		InstanceID:     "inst-old-shutdown",
		ThreadID:       "thr-shutdown-1",
		ThreadTitle:    "Remote Shutdown Thread",
		ThreadCWD:      remoteWK,
		WorkspaceKey:   remoteWK,
		Backend:        agentproto.BackendCodex,
		ResumeHeadless: true,
	}, true)
	app.handleUIEventsLocked(context.Background(), resEvents)
	app.mu.Unlock()
	if res.Status != orchestrator.SurfaceResumeStatusStarting {
		t.Fatalf("expected starting status, got %q failure=%q", res.Status, res.FailureCode)
	}

	var liveInstanceID string
	waitUntilRemoteTest(t, 4*time.Second, "remote session online before shutdown", func() bool {
		app.mu.Lock()
		snap := app.service.SurfaceSnapshot(surfaceID)
		app.mu.Unlock()
		if snap != nil && snap.Dispatch.InstanceOnline && snap.Attachment.InstanceID != "" {
			liveInstanceID = snap.Attachment.InstanceID
			return true
		}
		return false
	})

	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatalf("app.Shutdown: %v", err)
	}

	peer.mu.Lock()
	kills := append([]nodehub.SessionKillRequest(nil), peer.kills...)
	peer.mu.Unlock()
	found := false
	for _, k := range kills {
		if k.InstanceID == liveInstanceID && k.Reason == "hub_shutdown" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected hub_shutdown KillSession for %q before closing NodeHub, got %+v", liveInstanceID, kills)
	}
}

func TestRemoteKillBeforeStartWaitsForInFlightKill(t *testing.T) {
	app, _, peer, _, edgeWorkDir, _ := setupRemoteSingleChatIntegration(t)
	releaseKill := app.registerRemotePendingKill("win-01")

	cmd := control.DaemonCommand{
		Kind:             control.DaemonCommandStartHeadless,
		GatewayID:        "app-1",
		SurfaceSessionID: "feishu:app-1:user:ou_kill_wait",
		InstanceID:       "inst-after-kill",
		ThreadID:         "thr-kill-wait",
	}
	req := nodehub.SessionStartRequest{
		InstanceID:       "inst-after-kill",
		SurfaceSessionID: cmd.SurfaceSessionID,
		Backend:          string(agentproto.BackendCodex),
		WorkDir:          edgeWorkDir,
		ThreadID:         "thr-kill-wait",
		ModelSource:      team.ModelSourceNodeLocal,
	}

	launchDone := make(chan struct{})
	go func() {
		defer close(launchDone)
		app.launchRemoteSingleChatSessionAsync(cmd, "win-01", agentproto.BackendCodex, team.ModelSourceNodeLocal, req)
	}()

	time.Sleep(50 * time.Millisecond)
	peer.mu.Lock()
	earlyStarts := len(peer.starts)
	peer.mu.Unlock()
	if earlyStarts != 0 {
		t.Fatalf("StartSession dispatched while in-flight kill still pending: %d", earlyStarts)
	}

	releaseKill()
	select {
	case <-launchDone:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for launchRemoteSingleChatSessionAsync after kill release")
	}

	peer.mu.Lock()
	defer peer.mu.Unlock()
	if len(peer.starts) != 1 || peer.starts[0].InstanceID != "inst-after-kill" {
		t.Fatalf("expected StartSession after kill release, got %+v", peer.starts)
	}
}
