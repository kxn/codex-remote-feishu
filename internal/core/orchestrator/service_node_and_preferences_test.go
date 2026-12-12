package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type stubNodeCatalogProvider struct {
	nodes    []NodeOptionInfo
	provider HubProviderCapabilities
}

func (s *stubNodeCatalogProvider) HubProvider(id string) HubProviderCapabilities {
	if s.provider.ID == id {
		return s.provider
	}
	return HubProviderCapabilities{}
}

func (s *stubNodeCatalogProvider) ListNodes() []NodeOptionInfo {
	return append([]NodeOptionInfo(nil), s.nodes...)
}

func (s *stubNodeCatalogProvider) GetNode(nodeID string) (NodeOptionInfo, bool) {
	target := state.NormalizeBotNodeID(nodeID)
	for _, n := range s.nodes {
		if state.NormalizeBotNodeID(n.ID) == target {
			return n, true
		}
	}
	return NodeOptionInfo{}, false
}

type stubRemoteDirectoryLister struct {
	dirs  map[string][]RemoteDirectoryEntry
	calls []string
}

func (s *stubRemoteDirectoryLister) ListRemoteDirectory(nodeID, dirPath string) (string, string, []RemoteDirectoryEntry, error) {
	s.calls = append(s.calls, nodeID+":"+dirPath)
	entries, ok := s.dirs[nodeID+"|"+dirPath]
	if !ok {
		entries, ok = s.dirs[nodeID+"|"+strings.ReplaceAll(dirPath, `\`, "/")]
	}
	if !ok {
		entries, ok = s.dirs[nodeID+"|"+strings.ReplaceAll(dirPath, "/", `\`)]
	}
	if !ok {
		return "", "", nil, &stubRemoteDirErr{path: dirPath}
	}
	return dirPath, remotePathParent(dirPath), append([]RemoteDirectoryEntry(nil), entries...), nil
}

type stubRemoteDirErr struct{ path string }

func (e *stubRemoteDirErr) Error() string { return "not found: " + e.path }

type stubRemoteWorkspaceCatalog struct {
	workspaces map[string][]RemoteWorkspaceInfo
	threads    map[string][]RemoteThreadEntry
}

func (s *stubRemoteWorkspaceCatalog) ListRemoteWorkspaces(nodeID string, backend agentproto.Backend) []RemoteWorkspaceInfo {
	_ = backend
	return append([]RemoteWorkspaceInfo(nil), s.workspaces[nodeID]...)
}

func (s *stubRemoteWorkspaceCatalog) ListRemoteThreads(nodeID string, backend agentproto.Backend) []RemoteThreadEntry {
	_ = backend
	return append([]RemoteThreadEntry(nil), s.threads[nodeID]...)
}

func TestNodeSwitchModeFilteringAndPinnedRejection(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
		nodes: []NodeOptionInfo{
			{ID: "node:local", DisplayName: "本机", OS: "linux", Online: true, DefaultWorkspaceRoot: "/data/dl", Backends: []string{"codex", "claude"}},
			{ID: "mac-01", DisplayName: "Mac mini", OS: "darwin", Online: true, DefaultWorkspaceRoot: "/Users/demo", Backends: []string{"claude", "opencode"}},
		},
	})
	svc.MaterializeSurfaceResumeContract("feishu:gw-1:user:ou_1", "gw-1", "ou_1", "ou_1", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	surface := svc.root.Surfaces["feishu:gw-1:user:ou_1"]
	surface.ClaimedWorkspaceKey = "/data/dl/local-repo"

	// Switch node to mac-01 (only has claude & opencode) -> auto-switches backend from codex to claude and clears stale local workspace.
	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "gw-1",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/node mac-01",
	})
	if got := svc.surfaceTargetNodeID(surface); got != "mac-01" {
		t.Fatalf("targetNodeID = %q, want mac-01", got)
	}
	if surface.ClaimedWorkspaceKey != "" {
		t.Fatalf("expected old local workspace claim cleared, got %q", surface.ClaimedWorkspaceKey)
	}
	if svc.surfaceBackend(surface) != agentproto.BackendClaude {
		t.Fatalf("expected auto-switch to claude on mac-01, got %q", svc.surfaceBackend(surface))
	}
	if len(events) == 0 || events[len(events)-1].Notice == nil || !strings.Contains(strings.ToLower(events[len(events)-1].Notice.Text), "claude") {
		t.Fatalf("expected switch notice mentioning auto-switch, got %+v", events)
	}

	// Bare /mode on mac-01 only exposes claude and opencode.
	modeView := svc.buildConfigCommandView(surface, control.FeishuCommandMode)
	if modeView.Config == nil || modeView.Config.OverrideValue != "node_backends_filtered" || len(modeView.Config.FormOptions) != 2 {
		t.Fatalf("expected 2 filtered mode options on mac-01, got %+v", modeView.Config)
	}

	// Manual /mode deepseek on mac-01 fails cleanly.
	rejectMode := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "gw-1",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/mode deepseek",
	})
	if len(rejectMode) != 1 || rejectMode[0].Notice == nil || rejectMode[0].Notice.Code != "mode_backend_not_installed" {
		t.Fatalf("expected mode_backend_not_installed rejection, got %+v", rejectMode)
	}

	// Locking the bot to pinned rejects /node local.
	rec := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("gw-1")]
	rec.NodeLockMode = state.BotNodeLockModePinned
	svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("gw-1")] = rec
	pinnedReject := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "gw-1",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/node local",
	})
	if len(pinnedReject) != 1 || pinnedReject[0].Notice == nil || pinnedReject[0].Notice.Code != "node_switch_pinned" {
		t.Fatalf("expected node_switch_pinned rejection, got %+v", pinnedReject)
	}
}

func TestDesiredPreferencesPreservedAndMappedAcrossBackendSwitches(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 10, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetSingleChatDefaults("full_access", "max")
	svc.MaterializeSurfaceResumeContract("feishu:gw-pref:user:ou_p", "gw-pref", "ou_p", "ou_p", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	surface := svc.root.Surfaces["feishu:gw-pref:user:ou_p"]

	// Global defaults resolve onto fresh Codex surface without touching PromptOverride in bot record.
	if surface.PromptOverride.AccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("initial Codex surface access = %q, want full_access", surface.PromptOverride.AccessMode)
	}
	if surface.PromptOverride.ReasoningEffort != "xhigh" {
		t.Fatalf("expected global max mapped to closest Codex tier xhigh, got %q", surface.PromptOverride.ReasoningEffort)
	}

	// User sets /access full and switches to opencode/antigravity/deepseek -> full_access stays intact!
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAccessCommand,
		GatewayID:        "gw-pref",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_p",
		ActorUserID:      "ou_p",
		Text:             "/access full",
	})
	for _, cmd := range []string{"/mode opencode", "/mode agy", "/mode deepseek"} {
		events := svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionModeCommand,
			GatewayID:        "gw-pref",
			SurfaceSessionID: surface.SurfaceSessionID,
			ChatID:           "ou_p",
			ActorUserID:      "ou_p",
			Text:             cmd,
		})
		_ = events
		if surface.PromptOverride.AccessMode != agentproto.AccessModeFullAccess {
			t.Fatalf("after %s access = %q, want full_access", cmd, surface.PromptOverride.AccessMode)
		}
		if rec := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("gw-pref")]; rec.DesiredAccessMode != agentproto.AccessModeFullAccess || rec.PromptOverride.AccessMode != "" {
			t.Fatalf("DesiredAccessMode or PromptOverride contract broken: %#v", rec)
		}
	}

	// Antigravity accept_edits maps to confirm on Codex with inline note while preserving DesiredAccessMode.
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "gw-pref",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_p",
		ActorUserID:      "ou_p",
		Text:             "/mode antigravity",
	})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAccessCommand,
		GatewayID:        "gw-pref",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_p",
		ActorUserID:      "ou_p",
		Text:             "/access accept-edits",
	})
	codexEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "gw-pref",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_p",
		ActorUserID:      "ou_p",
		Text:             "/mode codex",
	})
	if surface.PromptOverride.AccessMode != agentproto.AccessModeConfirm {
		t.Fatalf("expected mapped confirm on codex, got %q", surface.PromptOverride.AccessMode)
	}
	if len(codexEvents) == 0 || codexEvents[len(codexEvents)-1].Notice == nil || !strings.Contains(codexEvents[len(codexEvents)-1].Notice.Text, "accept_edits") {
		t.Fatalf("expected inline mapping note on /mode codex, got %+v", codexEvents)
	}
	if rec := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("gw-pref")]; rec.DesiredAccessMode != agentproto.AccessModeAcceptEdits {
		t.Fatalf("DesiredAccessMode was overwritten to %q, want accept_edits preserved", rec.DesiredAccessMode)
	}
	// Switching back to antigravity restores accept_edits automatically.
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "gw-pref",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_p",
		ActorUserID:      "ou_p",
		Text:             "/mode antigravity",
	})
	if surface.PromptOverride.AccessMode != agentproto.AccessModeAcceptEdits {
		t.Fatalf("expected accept_edits restored on antigravity, got %q", surface.PromptOverride.AccessMode)
	}
}

func TestRemoteOfflineLazyNoticeQuickSwitchAndSilentIdleDisconnect(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 20, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
		nodes: []NodeOptionInfo{
			{ID: "node:local", DisplayName: "本机", OS: "linux", Online: true, Backends: []string{"codex"}},
			{ID: "win-01", DisplayName: "Windows 主机", OS: "windows", Online: false, DefaultWorkspaceRoot: `C:\Users\demo`, Backends: []string{"codex"}},
		},
	})
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:    "gw-remote",
		ProductMode:  state.ProductModeNormal,
		Backend:      agentproto.BackendCodex,
		NodeID:       "win-01",
		NodeLockMode: state.BotNodeLockModeFlexible,
	}})
	svc.MaterializeSurfaceResumeContract("feishu:gw-remote:user:ou_r", "gw-remote", "ou_r", "ou_r", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	surface := svc.root.Surfaces["feishu:gw-remote:user:ou_r"]

	// Sending prompt while win-01 is offline gives lazy offline notice with /node local quick-switch button.
	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-remote",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_r",
		ActorUserID:      "ou_r",
		Text:             "hello",
	})
	if len(events) != 1 || events[0].Notice == nil || events[0].Notice.Code != "remote_node_offline" {
		t.Fatalf("expected remote_node_offline notice, got %+v", events)
	}
	if len(events[0].Notice.ActionButtons) != 1 || events[0].Notice.ActionButtons[0].CommandText != "/node local" {
		t.Fatalf("expected /node local quick switch button, got %+v", events[0].Notice.ActionButtons)
	}

	// Pinned bot omits quick switch button.
	rec := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("gw-remote")]
	rec.NodeLockMode = state.BotNodeLockModePinned
	svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("gw-remote")] = rec
	pinnedEvents := svc.checkRemoteNodeAvailableForDispatch(surface)
	if len(pinnedEvents[0].Notice.ActionButtons) != 0 {
		t.Fatalf("expected pinned bot to omit /node local button, got %+v", pinnedEvents[0].Notice.ActionButtons)
	}

	// Idle disconnect with SuppressOfflineNotice emits zero offline notices.
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:   "inst-remote-1",
		NodeID:       "win-01",
		WorkspaceKey: `node:win-01|C:\repo`,
		Online:       true,
		Managed:      true,
		Threads:      map[string]*state.ThreadRecord{},
	})
	surface.AttachedInstanceID = "inst-remote-1"
	silent := svc.ApplyInstanceDisconnectedWithOptions("inst-remote-1", InstanceDisconnectOptions{SuppressOfflineNotice: true})
	for _, ev := range silent {
		if ev.Kind == eventcontract.KindNotice && ev.Notice != nil && ev.Notice.Code == "attached_instance_offline" {
			t.Fatalf("expected silent idle disconnect with no offline notice, got %+v", silent)
		}
	}
}

func TestRemoteWindowsPathPickerSendFileAndCatalogIsolation(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 30, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
		nodes: []NodeOptionInfo{
			{ID: "node:local", DisplayName: "本机", OS: "linux", Online: true, Backends: []string{"codex"}},
			{ID: "win-01", DisplayName: "Windows", OS: "windows", Online: true, DefaultWorkspaceRoot: `C:\Users\demo`, Backends: []string{"codex"}},
		},
	})
	lister := &stubRemoteDirectoryLister{
		dirs: map[string][]RemoteDirectoryEntry{
			`win-01|C:\Users\demo\repo`: {
				{Name: "report.pdf", Path: `C:\Users\demo\repo\report.pdf`, IsDir: false, SizeBytes: 42},
			},
		},
	}
	svc.SetRemoteDirectoryLister(lister)
	svc.SetRemoteWorkspaceCatalogProvider(&stubRemoteWorkspaceCatalog{
		workspaces: map[string][]RemoteWorkspaceInfo{
			"win-01": {{WorkspaceKey: `node:win-01|C:\Users\demo\repo`, LastUsedAt: now}},
		},
	})
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:   "gw-win",
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
		NodeID:      "win-01",
	}})
	svc.MaterializeSurfaceResumeContract("feishu:gw-win:user:ou_w", "gw-win", "ou_w", "ou_w", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	surface := svc.root.Surfaces["feishu:gw-win:user:ou_w"]
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-local-only",
		NodeID:        "node:local",
		WorkspaceRoot: "/data/dl/hub-local",
		WorkspaceKey:  "/data/dl/hub-local",
		Backend:       agentproto.BackendCodex,
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-win-1",
		NodeID:        "win-01",
		WorkspaceRoot: `node:win-01|C:\Users\demo\repo`,
		WorkspaceKey:  `node:win-01|C:\Users\demo\repo`,
		Backend:       agentproto.BackendCodex,
		Online:        true,
		Managed:       true,
		Threads:       map[string]*state.ThreadRecord{},
	})

	// Remote /list isolates workspaces to win-01 and excludes Hub-local instances.
	entries := svc.targetPickerWorkspaceEntriesForMode(surface, targetPickerWorkspaceEntryModeList)
	if len(entries) != 1 || entries[0].workspaceKey != `node:win-01|C:/Users/demo/repo` {
		t.Fatalf("unexpected remote workspace entries: %+v", entries)
	}

	// Open remote /sendfile path picker on Windows remote path from Linux Hub.
	surface.AttachedInstanceID = "inst-win-1"
	surface.ClaimedWorkspaceKey = `node:win-01|C:\Users\demo\repo`
	openEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionSendFile,
		GatewayID:        "gw-win",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_w",
		ActorUserID:      "ou_w",
		Text:             "/sendfile",
	})
	if len(openEvents) == 0 || openEvents[0].PathPickerView == nil {
		t.Fatalf("expected remote PathPicker page, got %+v", openEvents)
	}
	picker := openEvents[0].PathPickerView
	if picker.CurrentPath != `C:\Users\demo\repo` || len(picker.Entries) != 1 || picker.Entries[0].Name != "report.pdf" {
		t.Fatalf("unexpected remote PathPicker view: %+v", picker)
	}
	if len(lister.calls) == 0 {
		t.Fatal("expected RemoteDirectoryLister to be invoked")
	}

	// Select and confirm report.pdf -> emits DaemonCommandSendIMFile with NodeID=win-01 & remote LocalPath.
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionPathPickerSelect,
		GatewayID:        "gw-win",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_w",
		ActorUserID:      "ou_w",
		PickerID:         picker.PickerID,
		PickerEntry:      "report.pdf",
	})
	confirmEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionPathPickerConfirm,
		GatewayID:        "gw-win",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_w",
		ActorUserID:      "ou_w",
		PickerID:         picker.PickerID,
	})
	if len(confirmEvents) != 1 || confirmEvents[0].DaemonCommand == nil || confirmEvents[0].DaemonCommand.Kind != control.DaemonCommandSendIMFile {
		t.Fatalf("expected DaemonCommandSendIMFile, got %+v", confirmEvents)
	}
	cmd := confirmEvents[0].DaemonCommand
	if cmd.NodeID != "win-01" || cmd.LocalPath != `C:\Users\demo\repo\report.pdf` {
		t.Fatalf("unexpected remote SendIMFile command: %+v", cmd)
	}

	// Snapshot includes node display/online/lock fields.
	snap := svc.buildSnapshot(surface)
	if snap.NodeID != "win-01" || snap.NodeDisplayName != "Windows" || !snap.NodeOnline {
		t.Fatalf("unexpected Snapshot node metadata: %+v", snap)
	}
}

func TestIncompatibleNodeWarningsBlocksAndEmptyPickerMessages(t *testing.T) {
	now := time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
		nodes: []NodeOptionInfo{
			{ID: "node:local", DisplayName: "本机", OS: "linux", Online: true, Backends: []string{"codex"}},
			{
				ID:                  "edge-v1",
				DisplayName:         "Legacy Edge",
				OS:                  "linux",
				Online:              true,
				Backends:            []string{"codex"},
				CompatibilityStatus: "incompatible",
				CompatibilityReason: "node protocol v1 < min supported v2",
			},
		},
	})
	svc.MaterializeSurfaceResumeContract("feishu:gw-compat:user:ou_1", "gw-compat", "ou_1", "ou_1", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	surface := svc.root.Surfaces["feishu:gw-compat:user:ou_1"]

	// 1. /node edge-v1 warns clearly that version is incompatible.
	nodeEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "gw-compat",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/node edge-v1",
	})
	if len(nodeEvents) == 0 || nodeEvents[0].Notice == nil || !strings.Contains(nodeEvents[0].Notice.Text, "版本与 Hub 不兼容") {
		t.Fatalf("expected version incompatibility notice on /node, got %+v", nodeEvents)
	}

	// 2. Dispatch, sendfile (when workspace claimed), open_path_picker, and workspace_new_dir all block with remote_node_incompatible + upgrade & local buttons.
	surface.ClaimedWorkspaceKey = state.FormatRemoteWorkspaceKey("edge-v1", "/home/demo/repo")
	for _, kind := range []control.ActionKind{
		control.ActionTextMessage,
		control.ActionSendFile,
		control.ActionTargetPickerOpenPathPicker,
		control.ActionWorkspaceNewDir,
	} {
		evs := svc.ApplySurfaceAction(control.Action{
			Kind:             kind,
			GatewayID:        "gw-compat",
			SurfaceSessionID: surface.SurfaceSessionID,
			ChatID:           "ou_1",
			ActorUserID:      "ou_1",
			Text:             "hello",
		})
		if len(evs) != 1 || evs[0].Notice == nil || evs[0].Notice.Code != "remote_node_incompatible" {
			t.Fatalf("action %s: expected remote_node_incompatible notice, got %+v", kind, evs)
		}
		btns := evs[0].Notice.ActionButtons
		if len(btns) != 2 || btns[0].CommandText != "/node upgrade edge-v1" || btns[1].CommandText != "/node local" {
			t.Fatalf("action %s: expected [/node upgrade edge-v1, /node local] buttons for flexible bot, got %+v", kind, btns)
		}
	}

	// Pinned bot keeps /node upgrade button and omits /node local button.
	rec := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("gw-compat")]
	rec.NodeLockMode = state.BotNodeLockModePinned
	svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("gw-compat")] = rec
	pinned := svc.checkRemoteNodeAvailableForDispatch(surface)
	if len(pinned) != 1 || pinned[0].Notice == nil || len(pinned[0].Notice.ActionButtons) != 1 || pinned[0].Notice.ActionButtons[0].CommandText != "/node upgrade edge-v1" {
		t.Fatalf("expected pinned bot to have only /node upgrade button, got %+v", pinned)
	}

	// /node upgrade works even when pinned, accepts --force, and rejects local.
	upgEv := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "gw-compat",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/node upgrade --force",
	})
	if len(upgEv) != 1 || upgEv[0].DaemonCommand == nil || upgEv[0].DaemonCommand.Kind != control.DaemonCommandNodeSelfUpgrade || upgEv[0].DaemonCommand.NodeID != "edge-v1" || !upgEv[0].DaemonCommand.Force {
		t.Fatalf("expected DaemonCommandNodeSelfUpgrade with Force=true, got %+v", upgEv)
	}
	localUpgEv := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "gw-compat",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/node upgrade local",
	})
	if len(localUpgEv) != 1 || localUpgEv[0].Notice == nil || localUpgEv[0].Notice.Code != "node_upgrade_local_unsupported" {
		t.Fatalf("expected /node upgrade local rejection, got %+v", localUpgEv)
	}

	// 3. /list on incompatible node explains incompatibility both when workspace list is non-empty and when empty.
	extractPickerMsgs := func(evs []eventcontract.Event) string {
		if len(evs) == 0 || evs[0].TargetPickerView == nil {
			t.Fatalf("expected TargetPickerView on /list, got %+v", evs)
		}
		var b strings.Builder
		for _, msg := range evs[0].TargetPickerView.Messages {
			b.WriteString(msg.Text)
		}
		return b.String()
	}
	nonEmptyMsgs := extractPickerMsgs(svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionListInstances,
		GatewayID:        "gw-compat",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/list",
	}))
	if !strings.Contains(nonEmptyMsgs, "版本不兼容") {
		t.Fatalf("expected TargetPicker warning when workspace present to mention version incompatibility, got %q", nonEmptyMsgs)
	}

	surface.ClaimedWorkspaceKey = ""
	svc.clearSurfaceTargetPicker(surface)
	emptyMsgs := extractPickerMsgs(svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionListInstances,
		GatewayID:        "gw-compat",
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/list",
	}))
	if !strings.Contains(emptyMsgs, "版本不兼容") {
		t.Fatalf("expected TargetPicker empty warning to mention version incompatibility, got %q", emptyMsgs)
	}
}

func TestRemotePathPickerFallbackAndWindowsNormalization(t *testing.T) {
	now := time.Date(2026, 12, 9, 13, 15, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
		nodes: []NodeOptionInfo{
			{ID: "node:local", DisplayName: "本机", OS: "linux", Online: true, Backends: []string{"codex"}},
			{ID: "linux-remote", DisplayName: "Remote Linux", OS: "linux", Online: true, DefaultWorkspaceRoot: "", Backends: []string{"codex"}},
			{ID: "win-01", DisplayName: "Remote Win", OS: "windows", Online: true, DefaultWorkspaceRoot: "", Backends: []string{"codex"}},
		},
	})
	lister := &stubRemoteDirectoryLister{
		dirs: map[string][]RemoteDirectoryEntry{
			"linux-remote|": {
				{Name: "projects", Path: "/home/demo/projects", IsDir: true},
			},
			"linux-remote|/home/demo": {
				{Name: "projects", Path: "/home/demo/projects", IsDir: true},
			},
			"win-01|": {
				{Name: `C:\`, Path: `C:\`, IsDir: true},
			},
			`win-01|C:\`: {
				{Name: "work", Path: `C:\work`, IsDir: true},
			},
		},
	}
	svc.SetRemoteDirectoryLister(lister)
	svc.SetRemoteWorkspaceCatalogProvider(&stubRemoteWorkspaceCatalog{
		workspaces: map[string][]RemoteWorkspaceInfo{
			"win-01": {{WorkspaceKey: `C:\work\app`, LastUsedAt: now}},
		},
		threads: map[string][]RemoteThreadEntry{
			"win-01": {{
				Backend: agentproto.BackendCodex,
				Thread: state.ThreadRecord{
					ThreadID:     "thr-win-1",
					Name:         "Win Session",
					WorkspaceKey: `C:\work\app`,
					CWD:          `C:\work\app`,
					LastUsedAt:   now,
				},
			}},
		},
	})

	// 1. Linux remote with empty DefaultWorkspaceRoot and stale Hub-local workspace claim falls back cleanly via "" ("/home/demo")
	// and never exposes "/tmp/hub-local" in remote /list.
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID: "gw-linux",
		Backend:   agentproto.BackendCodex,
		NodeID:    "linux-remote",
	}})
	svc.MaterializeSurfaceResumeContract("feishu:gw-linux:user:ou_l", "gw-linux", "ou_l", "ou_l", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	linuxSurf := svc.root.Surfaces["feishu:gw-linux:user:ou_l"]
	linuxSurf.ClaimedWorkspaceKey = "/tmp/hub-local"

	if entries := svc.targetPickerWorkspaceEntriesForMode(linuxSurf, targetPickerWorkspaceEntryModeList); len(entries) != 0 {
		t.Fatalf("expected stale hub-local ClaimedWorkspaceKey excluded on remote node, got %+v", entries)
	}
	rootPath, initPath := svc.remoteNodeWorkspacePickerPaths("linux-remote", "/tmp/hub-local")
	if rootPath != "/" || initPath != "/" {
		t.Fatalf("expected stale hub-local initialPath ignored, got root=%q init=%q", rootPath, initPath)
	}
	svc.SetRemoteDirectoryLister(&customCurRemoteDirLister{
		inner: lister,
		curOverride: map[string]string{
			"linux-remote|": "/home/demo",
		},
	})
	cur, sel, err := svc.resolvePathPickerInitialStateForNode("linux-remote", rootPath, pathPickerModeDirectory, initPath)
	if err != nil || cur != "/home/demo" || sel != "/home/demo" {
		t.Fatalf("expected fallback to /home/demo, got cur=%q sel=%q err=%v", cur, sel, err)
	}

	// 2. Windows remote with empty DefaultWorkspaceRoot derives C:\ root, and normalizes backslash workspace keys.
	svc.SetRemoteDirectoryLister(lister)
	winRoot, winInit := svc.remoteNodeWorkspacePickerPaths("win-01", "")
	if winRoot != `C:\` || winInit != `C:\` {
		t.Fatalf("expected Windows root/init = C:\\, got root=%q init=%q", winRoot, winInit)
	}
	winCur, _, err := svc.resolvePathPickerInitialStateForNode("win-01", winRoot, pathPickerModeDirectory, winInit)
	if err != nil || winCur != `C:\` {
		t.Fatalf("expected Windows picker initial C:\\, got cur=%q err=%v", winCur, err)
	}

	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID: "gw-win2",
		Backend:   agentproto.BackendCodex,
		NodeID:    "win-01",
	}})
	svc.MaterializeSurfaceResumeContract("feishu:gw-win2:user:ou_w2", "gw-win2", "ou_w2", "ou_w2", state.SurfaceBackendContract{
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	winSurf := svc.root.Surfaces["feishu:gw-win2:user:ou_w2"]
	winEntries := svc.targetPickerWorkspaceEntriesForMode(winSurf, targetPickerWorkspaceEntryModeList)
	if len(winEntries) != 1 || winEntries[0].workspaceKey != "node:win-01|C:/work/app" || !winEntries[0].recoverableOnly || !winEntries[0].worktreeBase {
		t.Fatalf("expected normalized recoverable Windows remote workspace, got %+v", winEntries)
	}
	sessOpts := svc.targetPickerSessionOptions(winSurf, winEntries[0], control.TargetPickerRequestSourceList, true)
	var foundThread bool
	for _, opt := range sessOpts {
		if strings.Contains(opt.Label, "Win Session") {
			foundThread = true
		}
	}
	if !foundThread {
		t.Fatalf("expected remote Windows thread in normalized workspace, got %+v", sessOpts)
	}
}

type customCurRemoteDirLister struct {
	inner       RemoteDirectoryLister
	curOverride map[string]string
}

func (c *customCurRemoteDirLister) ListRemoteDirectory(nodeID, dirPath string) (string, string, []RemoteDirectoryEntry, error) {
	cur, parent, entries, err := c.inner.ListRemoteDirectory(nodeID, dirPath)
	if err == nil {
		if override, ok := c.curOverride[nodeID+"|"+dirPath]; ok {
			cur = override
		}
	}
	return cur, parent, entries, err
}
