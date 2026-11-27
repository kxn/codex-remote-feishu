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

func TestModeSwitchZeroAvailableProfilesRendersSealedAdminGuidanceCard(t *testing.T) {
	now := time.Date(2026, 11, 26, 14, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeClaudeProfiles([]state.ClaudeProfileRecord{{
		ID:         state.DefaultClaudeProfileID,
		Name:       state.DefaultClaudeProfileName,
		StatusCode: "claude_native_unconfigured",
		Available:  false,
		BuiltIn:    true,
	}})
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:       "codex-6",
		ProductMode:     state.ProductModeNormal,
		Backend:         agentproto.BackendCodex,
		CodexProfileID:  state.NativeCodexProfileID,
		ClaudeProfileID: state.DefaultClaudeProfileID,
	}})

	events := svc.ApplySurfaceAction(privateCapabilityAction(control.ActionModeCommand, "codex-6", "ou_user", "/mode claude"))
	var page *control.FeishuPageView
	for _, event := range events {
		if event.DaemonCommand != nil && event.DaemonCommand.Kind == control.DaemonCommandStartHeadless {
			t.Fatalf("expected no headless launch when default profile unavailable, got %#v", event)
		}
		if event.Kind == eventcontract.KindPage && event.PageView != nil {
			page = event.PageView
		}
	}
	if page == nil || page.CommandID != control.FeishuCommandClaudeProfile {
		t.Fatalf("expected claude profile repair page, got %#v", events)
	}
	if !page.Sealed {
		t.Fatalf("expected repair card to be sealed when zero profiles are available, got %#v", page)
	}
	for _, section := range page.Sections {
		for _, entry := range section.Entries {
			if entry.Form != nil {
				t.Fatalf("expected no empty dropdown form when zero profiles available, got %#v", entry.Form)
			}
		}
	}
	joined := strings.Join(page.NoticeSections[0].Lines, "\n")
	if !strings.Contains(joined, "/admin/") {
		t.Fatalf("expected /admin/ guidance in repair card notice, got %q", joined)
	}
}

func TestSelectingCurrentAvailableProfileLaunchesDetachedWorkspace(t *testing.T) {
	now := time.Date(2026, 11, 26, 14, 10, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeClaudeProfiles([]state.ClaudeProfileRecord{{
		ID:        state.DefaultClaudeProfileID,
		Name:      state.DefaultClaudeProfileName,
		Available: true,
		BuiltIn:   true,
	}})
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:       "codex-6",
		ProductMode:     state.ProductModeNormal,
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: state.DefaultClaudeProfileID,
	}})
	svc.ApplySurfaceAction(privateCapabilityAction(control.ActionStatus, "codex-6", "ou_user", "/status"))
	surface := svc.root.Surfaces["feishu:codex-6:user:ou_user"]
	surface.ClaimedWorkspaceKey = "/data/dl/repo"

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionClaudeProfileCommand,
		SurfaceSessionID: "feishu:codex-6:user:ou_user",
		GatewayID:        "codex-6",
		ChatID:           "ou_user",
		ActorUserID:      "ou_user",
		Text:             "/claudeprofile default",
	})
	var launched bool
	for _, event := range events {
		if event.DaemonCommand != nil && event.DaemonCommand.Kind == control.DaemonCommandStartHeadless && event.DaemonCommand.WorkspaceKey == "/data/dl/repo" {
			launched = true
		}
	}
	if !launched {
		t.Fatalf("expected selecting current available profile on detached workspace to launch headless, got %#v", events)
	}
}

func TestDispatchPreflightBlocksStaleProfileDMvsGroupChat(t *testing.T) {
	now := time.Date(2026, 11, 26, 14, 20, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeClaudeProfiles([]state.ClaudeProfileRecord{{
		ID:        state.DefaultClaudeProfileID,
		Name:      state.DefaultClaudeProfileName,
		Available: true,
		BuiltIn:   true,
	}})
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:       "codex-6",
		ProductMode:     state.ProductModeNormal,
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: "deleted-profile",
	}})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:      "inst-claude-dm",
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: "deleted-profile",
		WorkspaceRoot:   "/data/dl/repo",
		WorkspaceKey:    "/data/dl/repo",
		Online:          true,
		Managed:         true,
		Source:          "headless",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", CWD: "/data/dl/repo", Loaded: true},
		},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:      "inst-claude-room",
		Backend:         agentproto.BackendClaude,
		ClaudeProfileID: "deleted-profile",
		WorkspaceRoot:   "/data/dl/repo-room",
		WorkspaceKey:    "/data/dl/repo-room",
		Online:          true,
		Managed:         true,
		Source:          "headless",
		Threads: map[string]*state.ThreadRecord{
			"thread-2": {ThreadID: "thread-2", CWD: "/data/dl/repo-room", Loaded: true},
		},
	})

	dmAction := control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "feishu:codex-6:user:ou_user",
		GatewayID:        "codex-6",
		ChatID:           "ou_user",
		ActorUserID:      "ou_user",
		InstanceID:       "inst-claude-dm",
	}
	svc.ApplySurfaceAction(dmAction)
	dmSurface := svc.root.Surfaces["feishu:codex-6:user:ou_user"]
	dmSurface.RouteMode = state.RouteModeNewThreadReady
	dmSurface.PreparedThreadCWD = "/data/dl/repo"
	dmEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "feishu:codex-6:user:ou_user",
		GatewayID:        "codex-6",
		ChatID:           "ou_user",
		ActorUserID:      "ou_user",
		MessageID:        "msg-dm-1",
		Text:             "hello",
	})
	var dmHasRepairPage bool
	for _, event := range dmEvents {
		if event.Command != nil && event.Command.Kind == agentproto.CommandPromptSend {
			t.Fatalf("expected DM prompt send blocked for missing profile, got %#v", event)
		}
		if event.Kind == eventcontract.KindPage && event.PageView != nil && event.PageView.CommandID == control.FeishuCommandClaudeProfile {
			dmHasRepairPage = true
		}
	}
	if !dmHasRepairPage {
		t.Fatalf("expected interactive repair PageView on DM dispatch block, got %#v", dmEvents)
	}

	// Group chat surface must get read-only DM guidance (no KindPage, no ActionButtons).
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "feishu:codex-6:chat:oc_room",
		GatewayID:        "codex-6",
		ChatID:           "oc_room",
		ActorUserID:      "ou_user",
		InstanceID:       "inst-claude-room",
	})
	groupSurface := svc.root.Surfaces["feishu:codex-6:chat:oc_room"]
	groupSurface.RouteMode = state.RouteModeNewThreadReady
	groupSurface.PreparedThreadCWD = "/data/dl/repo-room"
	groupEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "feishu:codex-6:chat:oc_room",
		GatewayID:        "codex-6",
		ChatID:           "oc_room",
		ActorUserID:      "ou_user",
		MessageID:        "msg-room-1",
		Text:             "hello group",
	})
	var groupNotice *control.Notice
	for _, event := range groupEvents {
		if event.Command != nil && event.Command.Kind == agentproto.CommandPromptSend {
			t.Fatalf("expected group prompt send blocked for missing profile, got %#v", event)
		}
		if event.Kind == eventcontract.KindPage {
			t.Fatalf("expected no writable KindPage repair card in group chat, got %#v", event)
		}
		if event.Kind == eventcontract.KindNotice && event.Notice != nil {
			groupNotice = event.Notice
		}
	}
	if groupNotice == nil || len(groupNotice.ActionButtons) != 0 || !strings.Contains(groupNotice.Text, "私聊") || !strings.Contains(groupNotice.Text, "/claudeprofile") {
		t.Fatalf("expected read-only DM guidance notice in group chat, got %#v", groupEvents)
	}
}

func TestDynamicCodexCatalogDriftDropsAndPersistsModelAndReasoningOnUpdateAndDispatch(t *testing.T) {
	now := time.Date(2026, 11, 26, 14, 30, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeCodexProfiles([]state.CodexProfileSummary{{
		ID:        state.NativeCodexProfileID,
		Kind:      state.CodexProfileKindNative,
		Name:      "本机默认",
		Available: true,
	}})
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:      "codex-6",
		ProductMode:    state.ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
		PromptOverride: state.ModelConfigRecord{
			Model:           "gpt-removed",
			ReasoningEffort: "xhigh",
		},
	}})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-codex",
		Backend:       agentproto.BackendCodex,
		WorkspaceRoot: "/data/dl/repo",
		WorkspaceKey:  "/data/dl/repo",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {
				ThreadID:      "thread-1",
				CWD:           "/data/dl/repo",
				Loaded:        true,
				ExplicitModel: "gpt-current",
			},
		},
	})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "feishu:codex-6:user:ou_user",
		GatewayID:        "codex-6",
		ChatID:           "ou_user",
		ActorUserID:      "ou_user",
		InstanceID:       "inst-codex",
	})
	dmSurface := svc.root.Surfaces["feishu:codex-6:user:ou_user"]
	dmSurface.SelectedThreadID = "thread-1"
	dmSurface.RouteMode = state.RouteModePinned

	events := svc.ApplyAgentEvent("inst-codex", agentproto.Event{
		Kind: agentproto.EventModelCatalogUpdated,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{{
				Model: "gpt-current",
				SupportedReasoningEfforts: []agentproto.ReasoningEffortOption{
					{ReasoningEffort: "medium"},
					{ReasoningEffort: "high"},
				},
			}},
		},
	})

	record := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("codex-6")]
	if record.PromptOverride != (state.ModelConfigRecord{}) || record.CodexPromptOverride != (state.ModelConfigRecord{}) {
		t.Fatalf("expected catalog drift to durably clear removed model & unsupported xhigh reasoning, got %#v / %#v", record.PromptOverride, record.CodexPromptOverride)
	}
	if dmSurface.PromptOverride.Model != "" || dmSurface.PromptOverride.ReasoningEffort != "" {
		t.Fatalf("expected projected surface overrides cleared, got %#v", dmSurface.PromptOverride)
	}
	var sawModelNotice, sawReasoningNotice bool
	for _, event := range events {
		if event.Notice == nil {
			continue
		}
		if event.Notice.Code == "prompt_override_model_dropped" {
			sawModelNotice = true
			if len(event.Notice.ActionButtons) != 1 || event.Notice.ActionButtons[0].CommandText != "/model" {
				t.Fatalf("expected DM /model action button, got %#v", event.Notice)
			}
		}
		if event.Notice.Code == "prompt_override_reasoning_dropped" {
			sawReasoningNotice = true
			if len(event.Notice.ActionButtons) != 1 || event.Notice.ActionButtons[0].CommandText != "/reasoning" {
				t.Fatalf("expected DM /reasoning action button, got %#v", event.Notice)
			}
		}
	}
	if !sawModelNotice || !sawReasoningNotice {
		t.Fatalf("expected both model and reasoning guard notices on catalog update, got %#v", events)
	}

	// Group chat surface with attached instance must receive read-only notices without ActionButtons.
	svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("codex-6")] = state.BotCapabilitySettingsRecord{
		GatewayID:      "codex-6",
		ProductMode:    state.ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.NativeCodexProfileID,
		PromptOverride: state.ModelConfigRecord{Model: "gpt-removed"},
	}
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-codex-room",
		Backend:       agentproto.BackendCodex,
		WorkspaceRoot: "/data/dl/repo-room",
		WorkspaceKey:  "/data/dl/repo-room",
		Online:        true,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{{
				Model: "gpt-current",
			}},
		},
		Threads: map[string]*state.ThreadRecord{},
	})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "feishu:codex-6:chat:oc_room",
		GatewayID:        "codex-6",
		ChatID:           "oc_room",
		ActorUserID:      "ou_user",
		InstanceID:       "inst-codex-room",
	})
	groupSurface := svc.root.Surfaces["feishu:codex-6:chat:oc_room"]
	item := &state.QueueItemRecord{
		ID:               "q-1",
		SurfaceSessionID: groupSurface.SurfaceSessionID,
		FrozenOverride:   state.ModelConfigRecord{Model: "gpt-removed", AccessMode: agentproto.AccessModeFullAccess},
	}
	cmd, guardEvents := svc.promptSendCommandAndGuardEventsFromQueueItem(groupSurface, item, "ou_user", "msg-1")
	if cmd.Overrides.Model != "" || cmd.Overrides.AccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("expected missing model cleared on dispatch while access preserved, got %#v", cmd.Overrides)
	}
	if len(guardEvents) != 1 || guardEvents[0].Notice == nil || len(guardEvents[0].Notice.ActionButtons) != 0 || !strings.Contains(guardEvents[0].Notice.Text, "私聊") {
		t.Fatalf("expected read-only DM guidance notice without buttons in group chat, got %#v", guardEvents)
	}
	afterGroup := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("codex-6")]
	if afterGroup.PromptOverride.Model != "" {
		t.Fatalf("expected dispatch guard to durably clear dropped model even in group surface, got %#v", afterGroup)
	}
}

func TestAutoRestoreWorkspaceMissingRepairBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 26, 14, 40, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID:   "codex-6",
		ProductMode: state.ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	}})

	// DM gets [选择工作区] (/list) button.
	svc.ApplySurfaceAction(privateCapabilityAction(control.ActionStatus, "codex-6", "ou_user", "/status"))
	dmEvents := svc.BuildAutoRestoreRepairEvents("feishu:codex-6:user:ou_user", "headless_restore_workspace_missing")
	if len(dmEvents) != 1 || dmEvents[0].Notice == nil || len(dmEvents[0].Notice.ActionButtons) != 1 || dmEvents[0].Notice.ActionButtons[0].CommandText != "/list" {
		t.Fatalf("expected DM workspace missing notice with /list button, got %#v", dmEvents)
	}

	// Room primary bot gets [选择工作区] (/list) button; non-primary gets read-only primary guidance.
	svc.root.FeishuRoomContexts["feishu:chat:oc_room"] = &state.FeishuRoomContextRecord{
		ChatID:           "oc_room",
		PrimaryGatewayID: "codex-6",
	}
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionStatus,
		SurfaceSessionID: "feishu:codex-6:chat:oc_room",
		GatewayID:        "codex-6",
		ChatID:           "oc_room",
		ActorUserID:      "ou_user",
	})
	primaryEvents := svc.BuildAutoRestoreRepairEvents("feishu:codex-6:chat:oc_room", "headless_restore_workspace_missing")
	if len(primaryEvents) != 1 || primaryEvents[0].Notice == nil || len(primaryEvents[0].Notice.ActionButtons) != 1 || primaryEvents[0].Notice.ActionButtons[0].CommandText != "/list" {
		t.Fatalf("expected primary group bot to get /list button, got %#v", primaryEvents)
	}

	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionStatus,
		SurfaceSessionID: "feishu:codex-other:chat:oc_room",
		GatewayID:        "codex-other",
		ChatID:           "oc_room",
		ActorUserID:      "ou_user",
	})
	otherEvents := svc.BuildAutoRestoreRepairEvents("feishu:codex-other:chat:oc_room", "headless_restore_workspace_missing")
	if len(otherEvents) != 1 || otherEvents[0].Notice == nil || len(otherEvents[0].Notice.ActionButtons) != 0 || !strings.Contains(otherEvents[0].Notice.Text, "主机器人") {
		t.Fatalf("expected non-primary group bot to get read-only notice without buttons, got %#v", otherEvents)
	}
}

func TestAntigravityDefaultPromptConfigEmptyAccessModeAndPlanPreserved(t *testing.T) {
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeSurface("surface-agy", "app-agy", "chat-agy", "user-agy")
	surface := svc.root.Surfaces["surface-agy"]
	surface.ProductMode = state.ProductModeNormal
	surface.Backend = agentproto.BackendAntigravity

	resDefault := svc.resolvePromptConfig(nil, surface, "", "", state.ModelConfigRecord{})
	if resDefault.EffectiveAccessMode != "" {
		t.Fatalf("Antigravity default EffectiveAccessMode = %q, want empty (confirm/default)", resDefault.EffectiveAccessMode)
	}

	resPlan := svc.resolvePromptConfig(nil, surface, "", "", state.ModelConfigRecord{AccessMode: "plan"})
	if resPlan.EffectiveAccessMode != "plan" {
		t.Fatalf("Antigravity plan EffectiveAccessMode = %q, want plan", resPlan.EffectiveAccessMode)
	}
}

func TestAntigravityModeRepairCardRemainsInteractive(t *testing.T) {
	now := time.Date(2026, 11, 27, 10, 5, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetAntigravityAvailability(state.AntigravityAvailability{
		Checked:        true,
		BinaryResolved: false,
		ErrorMessage:   "antigravity (agy) executable not found",
	})
	svc.MaterializeSurface("feishu:app-agy:user:ou_user", "app-agy", "ou_user", "ou_user")
	surface := svc.root.Surfaces["feishu:app-agy:user:ou_user"]

	issue, valid := svc.validateSurfaceProfileForBackend(surface, agentproto.BackendAntigravity)
	if valid || issue.CommandID != control.FeishuCommandMode {
		t.Fatalf("validateSurfaceProfileForBackend = (%#v, %v), want invalid mode issue", issue, valid)
	}
	events := svc.profileRepairEvents(surface, issue, "", "antigravity_unavailable", "需要切换模式")
	if len(events) != 1 || events[0].PageView == nil {
		t.Fatalf("expected interactive PageView repair card, got %#v", events)
	}
	page := events[0].PageView
	var modeButtons int
	for _, section := range page.Sections {
		for _, entry := range section.Entries {
			for _, btn := range entry.Buttons {
				if strings.HasPrefix(btn.CommandText, "/mode ") {
					modeButtons++
				}
			}
		}
	}
	if page.Sealed || !page.Interactive || modeButtons < 4 {
		t.Fatalf("expected /mode repair card to remain interactive with switch buttons, got sealed=%v interactive=%v modeButtons=%d sections=%#v", page.Sealed, page.Interactive, modeButtons, page.Sections)
	}
}
