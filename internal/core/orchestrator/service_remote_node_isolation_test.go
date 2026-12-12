package orchestrator

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestTryAutoResumeHeadlessSurfaceIsolatesLocalPoolFromRemoteSurface(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
		nodes: []NodeOptionInfo{
			{ID: "node:local", DisplayName: "本机", OS: "linux", Online: true, Backends: []string{"codex"}},
			{ID: "linux-deepl2", DisplayName: "Linux-deepl2", OS: "linux", Online: true, Backends: []string{"codex"}},
		},
	})
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{
		{
			GatewayID:      "Codex-6",
			NodeID:         "linux-deepl2",
			NodeLockMode:   state.BotNodeLockModePinned,
			ProductMode:    state.ProductModeNormal,
			Backend:        agentproto.BackendCodex,
			CodexProfileID: state.NativeCodexProfileID,
		},
	})
	surfaceID := "feishu:Codex-6:user:ou_1"
	svc.MaterializeSurfaceResumeContract(surfaceID, "Codex-6", "oc_1", "ou_1", state.SurfaceBackendContract{
		ProductMode:    state.ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
	}, state.SurfaceVerbosityVerbose, state.PlanModeSettingOff)

	// Hub has an idle local pool instance matching backend/profile, which MUST NOT hijack the remote surface.
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:     "inst-headless-pool-1",
		NodeID:         "node:local",
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
		Source:         string(state.InstanceSourceHeadless),
		Managed:        true,
		Online:         true,
		WorkspaceRoot:  "/srv/demo/.local/state/codex-remote",
		WorkspaceKey:   "/srv/demo/.local/state/codex-remote",
	})

	events, res := svc.TryAutoResumeHeadlessSurface(surfaceID, SurfaceResumeAttempt{
		InstanceID:     "inst-old-remote",
		ThreadID:       "01a268f6-ad71-7b42-9982-19f33b11cb19",
		ThreadTitle:    "app-gateway",
		ThreadCWD:      "node:linux-deepl2|/home/demo/app-gateway",
		WorkspaceKey:   "node:linux-deepl2|/home/demo/app-gateway",
		Backend:        agentproto.BackendCodex,
		ResumeHeadless: true,
	}, true)

	if res.Status != SurfaceResumeStatusStarting {
		t.Fatalf("TryAutoResumeHeadlessSurface status = %q (failure=%q), want %q", res.Status, res.FailureCode, SurfaceResumeStatusStarting)
	}
	var startCmd *control.DaemonCommand
	for _, ev := range events {
		if ev.DaemonCommand != nil && ev.DaemonCommand.Kind == control.DaemonCommandStartHeadless {
			startCmd = ev.DaemonCommand
			break
		}
	}
	if startCmd == nil {
		t.Fatalf("expected DaemonCommandStartHeadless, got %+v", events)
	}
	if startCmd.NodeID != "linux-deepl2" {
		t.Fatalf("startCmd.NodeID = %q, want linux-deepl2", startCmd.NodeID)
	}
	if snap := svc.SurfaceSnapshot(surfaceID); snap != nil && snap.Attachment.InstanceID == "inst-headless-pool-1" {
		t.Fatalf("remote surface was hijacked by local pool instance")
	}
}

func TestTryAutoResumeHeadlessSurfaceIsolatesRemoteInstanceFromLocalSurface(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	surfaceID := "feishu:local-bot:user:ou_1"
	svc.MaterializeSurfaceResumeContract(surfaceID, "local-bot", "oc_1", "ou_1", state.SurfaceBackendContract{
		ProductMode:    state.ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)

	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:     "inst-remote-idle-1",
		NodeID:         "linux-deepl2",
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
		Source:         string(state.InstanceSourceHeadless),
		Managed:        true,
		Online:         true,
		WorkspaceRoot:  "/home/demo/app-gateway",
		WorkspaceKey:   "node:linux-deepl2|/home/demo/app-gateway",
	})

	events, res := svc.TryAutoResumeHeadlessSurface(surfaceID, SurfaceResumeAttempt{
		ThreadID:       "local-thread-1",
		ThreadCWD:      "/tmp/local-repo",
		WorkspaceKey:   "/tmp/local-repo",
		Backend:        agentproto.BackendCodex,
		ResumeHeadless: true,
	}, true)
	if res.Status != SurfaceResumeStatusStarting {
		t.Fatalf("status = %q, want starting", res.Status)
	}
	for _, ev := range events {
		if ev.DaemonCommand != nil && ev.DaemonCommand.InstanceID == "inst-remote-idle-1" {
			t.Fatalf("local surface hijacked or killed remote instance: %+v", ev.DaemonCommand)
		}
	}
}

func TestRemoteWorkspaceKeyPreservedOnEventsAndRouteFreeze(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	surfaceID := "feishu:gw-1:user:ou_1"
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{
		{
			GatewayID:   "gw-1",
			NodeID:      "win-01",
			ProductMode: state.ProductModeNormal,
			Backend:     agentproto.BackendClaude,
		},
	})
	svc.MaterializeSurfaceResumeContract(surfaceID, "gw-1", "oc_1", "ou_1", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendClaude,
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)

	inst := &state.InstanceRecord{
		InstanceID:    "inst-win-claude",
		NodeID:        "win-01",
		Backend:       agentproto.BackendClaude,
		Source:        string(state.InstanceSourceHeadless),
		Managed:       true,
		Online:        true,
		WorkspaceRoot: `C:\work\Demo\Repo`,
		WorkspaceKey:  "node:win-01|C:/work/Demo/Repo",
	}
	svc.UpsertInstance(inst)

	svc.ApplyAgentEvent(inst.InstanceID, agentproto.Event{
		Kind: agentproto.EventThreadsSnapshot,
		Threads: []agentproto.ThreadSnapshotRecord{{
			ThreadID:     "thr-win-1",
			Name:         "Win Thread",
			CWD:          "node:win-01|c:/work/demo/repo/sub",
			WorkspaceKey: "node:win-01|C:/work/Demo/Repo",
			Loaded:       true,
		}},
	})
	if inst.WorkspaceKey != "node:win-01|C:/work/Demo/Repo" {
		t.Fatalf("inst.WorkspaceKey mutated to %q", inst.WorkspaceKey)
	}

	svc.retargetManagedHeadlessInstance(inst, "node:win-01|C:/work/Demo/Other")
	if inst.WorkspaceKey != "node:win-01|C:/work/Demo/Other" || inst.WorkspaceRoot != "C:/work/Demo/Other" {
		t.Fatalf("retargetManagedHeadlessInstance corrupted fields: root=%q key=%q", inst.WorkspaceRoot, inst.WorkspaceKey)
	}
	svc.retargetManagedHeadlessInstance(inst, "node:win-01|C:/work/Demo/Repo")

	if !cwdBelongsToInstanceWorkspace(inst, "node:win-01|c:/work/demo/repo/sub") {
		t.Fatal("expected Windows case-insensitive remote child CWD to belong to remote workspace")
	}
	if cwdBelongsToInstanceWorkspace(inst, "/work/Demo/Repo") {
		t.Fatal("unwrapped local CWD must NOT belong to remote workspace")
	}
	if cwdBelongsToInstanceWorkspace(inst, "node:win-02|C:/work/Demo/Repo") {
		t.Fatal("other remote node CWD must NOT belong to win-01 workspace")
	}

	useEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		GatewayID:        "gw-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
		ThreadID:         "thr-win-1",
	})
	if snap := svc.SurfaceSnapshot(surfaceID); snap == nil || snap.Attachment.InstanceID != inst.InstanceID || snap.Attachment.SelectedThreadID != "thr-win-1" {
		t.Fatalf("expected ActionUseThread to attach thr-win-1 on remote Claude instance, snap=%+v events=%+v", snap, useEvents)
	}
	textEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
		MessageID:        "msg-1",
		Text:             "hello",
	})
	var sent *agentproto.Command
	for _, ev := range textEvents {
		if ev.Kind == eventcontract.KindAgentCommand && ev.Command != nil && ev.Command.Kind == agentproto.CommandPromptSend {
			sent = ev.Command
			break
		}
	}
	if sent == nil || sent.Target.ThreadID != "thr-win-1" {
		t.Fatalf("expected PromptSend for thr-win-1, got %+v", textEvents)
	}
}

func TestRemoteClaudeReasoningNoRestartLoopAndLocalIsolation(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
		nodes: []NodeOptionInfo{
			{ID: "node:local", Online: true, Backends: []string{"codex", "claude"}},
			{ID: "linux-deepl2", Online: true, Backends: []string{"codex", "claude"}},
		},
	})
	svc.SetSingleChatDefaults("", "high")

	// Seed a local persisted thread/workspace and a local online instance; remote surface must see neither.
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-local-only",
		NodeID:        "node:local",
		Backend:       agentproto.BackendCodex,
		Source:        string(state.InstanceSourceHeadless),
		Online:        true,
		WorkspaceRoot: "/local/secret/repo",
		WorkspaceKey:  "/local/secret/repo",
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{{ID: "gpt-local", Model: "gpt-local"}},
		},
	})

	surfaceID := "feishu:gw-remote:user:ou_1"
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{
		{
			GatewayID:              "gw-remote",
			NodeID:                 "linux-deepl2",
			ProductMode:            state.ProductModeNormal,
			Backend:                agentproto.BackendClaude,
			ClaudeProfileID:        "hub-only-profile",
			DesiredReasoningEffort: "high",
			PromptOverride:         state.ModelConfigRecord{ReasoningEffort: "high"},
		},
	})
	svc.MaterializeSurfaceResumeContract(surfaceID, "gw-remote", "oc_1", "ou_1", state.SurfaceBackendContract{
		ProductMode:     state.ProductModeNormal,
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: "hub-only-profile",
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)

	surface := svc.root.Surfaces[surfaceID]
	if _, _, ok := svc.detachedModelCatalogTargetForSurface(surface, agentproto.BackendCodex); ok {
		t.Fatal("detachedModelCatalogTargetForSurface must return false for remote surface")
	}
	if modelInst := svc.modelCatalogInstanceForSurface(surface, nil, agentproto.BackendCodex); modelInst != nil {
		t.Fatalf("modelCatalogInstanceForSurface leaked local catalog to remote surface: %+v", modelInst)
	}
	if wsModel, _ := svc.buildWorkspaceSelectionModel(surface, 1); wsModel != nil && len(wsModel.Entries) > 0 {
		t.Fatalf("buildWorkspaceSelectionModel leaked local workspaces to remote surface: %+v", wsModel.Entries)
	}

	// Simulate remote Claude pending launch + connect with ClaudeReasoningEffort.
	remoteInst := &state.InstanceRecord{
		InstanceID:    "inst-remote-claude-1",
		NodeID:        "linux-deepl2",
		Backend:       agentproto.BackendClaude,
		Source:        string(state.InstanceSourceHeadless),
		Managed:       true,
		Online:        true,
		WorkspaceRoot: "/home/demo/repo",
		WorkspaceKey:  "node:linux-deepl2|/home/demo/repo",
	}
	pending := &state.HeadlessLaunchRecord{
		InstanceID:            remoteInst.InstanceID,
		Backend:               agentproto.BackendClaude,
		ClaudeProfileID:       "hub-only-profile",
		ClaudeReasoningEffort: "high",
		WorkspaceKey:          "node:linux-deepl2|/home/demo/repo",
		ThreadCWD:             "node:linux-deepl2|/home/demo/repo",
	}
	svc.applyPendingHeadlessRuntimeToInstance(surface, remoteInst, pending)
	if remoteInst.ClaudeReasoningEffort != "high" {
		t.Fatalf("expected ClaudeReasoningEffort copied to remote instance, got %q", remoteInst.ClaudeReasoningEffort)
	}
	// Even if a Hub-local ClaudeProfileID differs from remoteInst.ClaudeProfileID, preflight must not loop.
	remoteInst.ClaudeProfileID = ""
	if events, restarted := svc.maybeRestartHeadlessForPrompt(surface, remoteInst, state.ModelConfigRecord{ReasoningEffort: "high"}, ""); restarted {
		t.Fatalf("remote Claude entered unexpected restart loop: %+v", events)
	}
}
