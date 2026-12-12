package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestInvalidRemoteSwitchKeepsSessionAndDraft(t *testing.T) {
	for _, a := range []control.Action{
		{Kind: control.ActionNodeCommand, Text: "/node n2"},
		{Kind: control.ActionModeCommand, Text: "/mode antigravity"},
	} {
		t.Run(a.Text, func(t *testing.T) {
			now := time.Now()
			svc := newServiceForTest(&now)
			svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
				provider: HubProviderCapabilities{ID: "codex-provider", HasAPIKey: true, SupportedBackends: []string{"codex"}},
				nodes: []NodeOptionInfo{
					{ID: "n1", Online: true, Backends: []string{"codex", "antigravity"}},
					{ID: "n2", Online: true, Backends: []string{"antigravity"}},
				}})
			const sid = "feishu:gw-1:user:ou_1"
			svc.MaterializeSurfaceResumeContract(sid, "gw-1", "ou_1", "ou_1", state.SurfaceBackendContract{ProductMode: state.ProductModeNormal, Backend: agentproto.BackendCodex}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
			surface := svc.root.Surfaces[sid]
			svc.root.BotCapabilitySettings = map[string]state.BotCapabilitySettingsRecord{
				state.BotCapabilitySettingsKey("gw-1"): {
					GatewayID: "gw-1", NodeID: "n1", ProductMode: state.ProductModeNormal, Backend: agentproto.BackendCodex,
					RemoteModelSource: "hub_dispatch", RemoteHubProviderID: "codex-provider", RemoteHubModel: "codex-model",
				},
			}
			view := svc.buildConfigCommandView(surface, control.FeishuCommandMode)
			if view.Config == nil || len(view.Config.FormOptions) != 1 || view.Config.FormOptions[0].Value != "codex" {
				t.Fatalf("invalid /mode options: %+v", view.Config)
			}
			workspace := state.FormatRemoteWorkspaceKey("n1", "/repo")
			svc.UpsertInstance(&state.InstanceRecord{InstanceID: "i", NodeID: "n1", Backend: agentproto.BackendCodex, Source: "headless", Online: true, WorkspaceKey: workspace})
			surface.AttachedInstanceID = "i"
			surface.ClaimedWorkspaceKey = workspace
			draft := &state.StagedImageRecord{ImageID: "img", State: state.ImageStaged}
			surface.StagedImages = map[string]*state.StagedImageRecord{"img": draft}
			a.GatewayID = "gw-1"
			a.SurfaceSessionID = sid
			a.ChatID = "ou_1"
			a.ActorUserID = "ou_1"
			events := svc.ApplySurfaceAction(a)
			if len(events) != 1 || events[0].Notice == nil || !strings.Contains(events[0].Notice.Text, "node_local") {
				t.Errorf("expected an explanation of the credential constraint, got %v", events)
			}
			cmd := control.DaemonCommand{Backend: svc.surfaceBackend(surface)}
			svc.populateDaemonCommandNodeAndPreferences(surface, &cmd)
			if cmd.Backend != agentproto.BackendCodex || cmd.RemoteModelSource != "hub_dispatch" || cmd.RemoteHubProviderID != "codex-provider" || cmd.NodeID != "n1" {
				t.Errorf("settings changed to %s/%s/%s/%s", cmd.NodeID, cmd.Backend, cmd.RemoteModelSource, cmd.RemoteHubProviderID)
			}
			if surface.ClaimedWorkspaceKey != workspace || surface.AttachedInstanceID != "i" || surface.StagedImages["img"] != draft || draft.State != state.ImageStaged {
				t.Error("rejected switch detached session or discarded draft")
			}
		})
	}
}

func TestNodeSwitchSkipsIncompatibleBackendAndPreservesProvider(t *testing.T) {
	now := time.Now()
	svc := newServiceForTest(&now)
	svc.SetNodeCatalogProvider(&stubNodeCatalogProvider{
		provider: HubProviderCapabilities{ID: "provider", HasAPIKey: true, SupportedBackends: []string{"claude", "deepseek"}},
		nodes: []NodeOptionInfo{
			{ID: "n1", Online: true, Backends: []string{"claude"}},
			{ID: "n2", Online: true, Backends: []string{"codex", "opencode", "antigravity", "deepseek"}},
		},
	})
	const sid = "feishu:gw-1:user:ou_1"
	svc.MaterializeSurfaceResumeContract(sid, "gw-1", "ou_1", "ou_1", state.SurfaceBackendContract{ProductMode: state.ProductModeNormal, Backend: agentproto.BackendClaude}, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	surface := svc.root.Surfaces[sid]
	svc.root.BotCapabilitySettings = map[string]state.BotCapabilitySettingsRecord{
		state.BotCapabilitySettingsKey("gw-1"): {
			GatewayID: "gw-1", NodeID: "n1", ProductMode: state.ProductModeNormal, Backend: agentproto.BackendClaude,
			RemoteModelSource: "hub_dispatch", RemoteHubProviderID: "provider",
		},
	}
	a := control.Action{Kind: control.ActionNodeCommand, Text: "/node n2", GatewayID: "gw-1", SurfaceSessionID: sid, ChatID: "ou_1", ActorUserID: "ou_1"}
	surface.PendingHeadless = &state.HeadlessLaunchRecord{InstanceID: "pending"}
	pending := svc.ApplySurfaceAction(a)
	if len(pending) != 1 || pending[0].Notice == nil || pending[0].Notice.Code != "headless_starting" || surface.PendingHeadless == nil {
		t.Fatalf("should reject without cancelling pending launch: %+v", pending)
	}
	surface.PendingHeadless = nil
	events := svc.ApplySurfaceAction(a)
	cmd := control.DaemonCommand{Backend: svc.surfaceBackend(surface)}
	svc.populateDaemonCommandNodeAndPreferences(surface, &cmd)
	if cmd.NodeID != "n2" || cmd.Backend != agentproto.BackendDeepSeek || cmd.RemoteModelSource != "hub_dispatch" || cmd.RemoteHubProviderID != "provider" {
		t.Fatalf("expected deepseek on n2 with same Hub source, got %s/%s/%s/%s, events=%v", cmd.NodeID, cmd.Backend, cmd.RemoteModelSource, cmd.RemoteHubProviderID, events)
	}
}

func TestNodeModelSelectionWithLocalProfiles(t *testing.T) {
	node := NodeOptionInfo{
		ID: "n1", Backends: []string{"codex", "claude", "opencode"},
		LocalProfiles: map[string]map[string]bool{"codex": {"p": false}, "opencode": {"p": true}},
	}
	selection := node.ModelSelection("node_local", "p", "", nil)
	if b, reason := selection.chooseBackend(agentproto.BackendCodex); b != agentproto.BackendOpenCode || reason != "" {
		t.Fatalf("named profile: %s %s", b, reason)
	}
	if code, _ := node.ModelSelection("node_local", "default", "", nil).Validate(agentproto.BackendClaude); code != "" {
		t.Fatalf("default profile should not require a named entry: %s", code)
	}
	if code, _ := node.ModelSelection("hub_dispatch", "p", "missing", nil).Validate(agentproto.BackendOpenCode); code != "ERR_OAUTH_DISPATCH_FORBIDDEN" {
		t.Fatalf("missing provider did not fail closed: %s", code)
	}
}
