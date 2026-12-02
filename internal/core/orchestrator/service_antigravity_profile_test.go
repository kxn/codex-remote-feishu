package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func attachAntigravityProfileTestInstance(t *testing.T, svc *Service, workspaceRoot, profileID, accessMode string) (*state.SurfaceConsoleRecord, *state.InstanceRecord) {
	t.Helper()
	profileID = state.NormalizeDesiredAntigravityProfileID(profileID)
	svc.MaterializeSurfaceResumeWithAntigravityProfile("surface-1", "app-1", "chat-1", "user-1", state.ProductModeNormal, agentproto.BackendAntigravity, profileID, "", "")
	surface := svc.root.Surfaces["surface-1"]
	if accessMode != "" {
		surface.PromptOverride = state.ModelConfigRecord{AccessMode: accessMode}
	}
	inst := &state.InstanceRecord{
		InstanceID:                   "inst-agy-1",
		DisplayName:                  "agy",
		WorkspaceRoot:                workspaceRoot,
		WorkspaceKey:                 workspaceRoot,
		ShortName:                    "agy",
		Backend:                      agentproto.BackendAntigravity,
		AntigravityProfileID:         profileID,
		AntigravityRuntimeAccessMode: accessMode,
		Source:                       "headless",
		Managed:                      true,
		Online:                       true,
		Capabilities:                 agentproto.DefaultCapabilitiesForBackend(agentproto.BackendAntigravity),
		CapabilitiesDeclared:         true,
		ObservedFocusedThreadID:      "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "主会话", CWD: workspaceRoot},
		},
	}
	svc.UpsertInstance(inst)
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-agy-1",
	})
	return svc.root.Surfaces["surface-1"], inst
}

func TestAntigravityProfileCatalogAndSwitchRestartsWorkspace(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeAntigravityProfiles([]state.AntigravityProfileSummary{
		{
			ID:              "agp_fast",
			Name:            "极速配置",
			Model:           "gemini-2.5-flash",
			ReasoningEffort: "low",
			Available:       true,
			Editable:        true,
			Deletable:       true,
		},
	})
	surface, _ := attachAntigravityProfileTestInstance(t, svc, "/tmp/ws-agy", state.DefaultAntigravityProfileID, "")
	surface.PromptOverride = state.ModelConfigRecord{Model: "custom-model", ReasoningEffort: "high"}
	if record, ok := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("app-1")]; ok {
		record.PromptOverride = state.ModelConfigRecord{Model: "custom-model", ReasoningEffort: "high"}
		svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("app-1")] = record
	}

	pageEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAntigravityProfileCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/antigravityprofile",
	})
	if len(pageEvents) != 1 || pageEvents[0].PageView == nil || pageEvents[0].PageView.CommandID != control.FeishuCommandAntigravityProfile {
		t.Fatalf("expected antigravity profile page view, got %#v", pageEvents)
	}

	switchEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAntigravityProfileCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/antigravityprofile agp_fast",
	})
	if svc.SurfaceAntigravityProfileID("surface-1") != "agp_fast" {
		t.Fatalf("SurfaceAntigravityProfileID = %q, want agp_fast", svc.SurfaceAntigravityProfileID("surface-1"))
	}
	if surface.PromptOverride.Model != "" || surface.PromptOverride.ReasoningEffort != "" {
		t.Fatalf("expected PromptOverride cleared on profile switch, got %#v", surface.PromptOverride)
	}
	if surface.PendingHeadless == nil || surface.PendingHeadless.AntigravityProfileID != "agp_fast" || !surface.PendingHeadless.PrepareNewThread {
		t.Fatalf("unexpected PendingHeadless = %#v", surface.PendingHeadless)
	}
	var startedProfileID string
	for _, ev := range switchEvents {
		if ev.DaemonCommand != nil && ev.DaemonCommand.Kind == control.DaemonCommandStartHeadless {
			startedProfileID = ev.DaemonCommand.AntigravityProfileID
		}
	}
	if startedProfileID != "agp_fast" {
		t.Fatalf("DaemonCommandStartHeadless AntigravityProfileID = %q, want agp_fast", startedProfileID)
	}
}

func TestAntigravityProfileCompatibilityAndDriftCheck(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetAntigravityAvailability(state.AntigravityAvailability{
		Checked:        true,
		BinaryResolved: true,
	})
	svc.MaterializeAntigravityProfiles([]state.AntigravityProfileSummary{
		{
			ID:        "agp_work",
			Name:      "工作配置",
			Model:     "gemini-2.5-pro",
			Available: true,
		},
	})
	surface, inst := attachAntigravityProfileTestInstance(t, svc, "/tmp/ws-agy", "agp_work", "")
	if issue, ok := svc.validateSurfaceProfileForBackend(surface, agentproto.BackendAntigravity); !ok {
		t.Fatalf("expected valid antigravity profile, got %#v", issue)
	}
	surface.AntigravityProfileID = state.DefaultAntigravityProfileID
	if record, ok := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("app-1")]; ok {
		record.AntigravityProfileID = state.DefaultAntigravityProfileID
		svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("app-1")] = record
	}
	if compat := svc.surfaceInstanceCompatibility(surface, inst); compat.Compatible {
		t.Fatalf("expected instance with agp_work to be incompatible with surface desiring default")
	}
	if antigravityLaunchContractMatches(
		state.HeadlessAntigravityLaunchContractWithProfile("agp_work", ""),
		state.HeadlessAntigravityLaunchContractWithProfile(state.DefaultAntigravityProfileID, ""),
	) {
		t.Fatalf("expected launch contract mismatch when AntigravityProfileID differs")
	}

	surface.AntigravityProfileID = "agp_missing"
	if record, ok := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("app-1")]; ok {
		record.AntigravityProfileID = "agp_missing"
		svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("app-1")] = record
	}
	issue, ok := svc.validateSurfaceProfileForBackend(surface, agentproto.BackendAntigravity)
	if ok || !issue.Missing || issue.SlashCommand != "/antigravityprofile" {
		t.Fatalf("expected missing antigravity drift issue with /antigravityprofile, got ok=%v issue=%#v", ok, issue)
	}
}

func TestCodexProfilesSortOrderAndDerivedProfileClearsPromptOverride(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeCodexProfiles([]state.CodexProfileSummary{
		{ID: "api-1", Kind: state.CodexProfileKindAPI, Name: "Alpha API", Available: true},
		{ID: "native-1", Kind: state.CodexProfileKindNative, Name: "Native Derived", Model: "gpt-5", ReasoningEffort: "medium", Available: true},
		{ID: state.OAuthCodexProfileID, Kind: state.CodexProfileKindOAuth, Name: "ChatGPT 登录", Available: true},
		{ID: "oauth-derived", Kind: state.CodexProfileKindOAuth, Name: "OAuth Pro", Model: "o3", ReasoningEffort: "high", Available: true},
		{ID: state.NativeCodexProfileID, Kind: state.CodexProfileKindNative, Name: "本机默认", Available: true},
	})
	ordered := svc.CodexProfiles()
	wantIDs := []string{state.NativeCodexProfileID, state.OAuthCodexProfileID, "oauth-derived", "native-1", "api-1"}
	if len(ordered) != len(wantIDs) {
		t.Fatalf("len(CodexProfiles) = %d, want %d", len(ordered), len(wantIDs))
	}
	for i, wantID := range wantIDs {
		if ordered[i].ID != wantID {
			t.Fatalf("CodexProfiles[%d].ID = %q, want %q (all=%#v)", i, ordered[i].ID, wantID, ordered)
		}
	}

	svc.MaterializeSurfaceResumeWithCodexProfile("feishu:app-1:user:ou_1", "app-1", "ou_1", "ou_1", state.ProductModeNormal, agentproto.BackendCodex, state.NativeCodexProfileID, "", "", "")
	surface := svc.root.Surfaces["feishu:app-1:user:ou_1"]
	surface.PromptOverride = state.ModelConfigRecord{Model: "gpt-4.1", ReasoningEffort: "low"}
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionCodexProfileCommand,
		SurfaceSessionID: "feishu:app-1:user:ou_1",
		GatewayID:        "app-1",
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/codexprofile oauth-derived",
	})
	if surface.PromptOverride.Model != "" || surface.PromptOverride.ReasoningEffort != "" {
		t.Fatalf("expected switching to derived oauth profile with explicit model/effort to clear PromptOverride, got %#v", surface.PromptOverride)
	}
}

func TestDerivedCodexAndAntigravityProfileFeedPromptSnapshotAndQueueFreeze(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 30, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeCodexProfiles([]state.CodexProfileSummary{
		{ID: state.NativeCodexProfileID, Kind: state.CodexProfileKindNative, Name: "本机默认", Available: true},
		{ID: "cp_fast", Kind: state.CodexProfileKindNative, Name: "Codex Fast", Model: "gpt-5.4", ReasoningEffort: "low", Available: true},
		{ID: "cp_oauth_pro", Kind: state.CodexProfileKindOAuth, Name: "OAuth Pro", Model: "gpt-5.4-mini", ReasoningEffort: "medium", Available: true},
	})
	svc.MaterializeAntigravityProfiles([]state.AntigravityProfileSummary{
		{ID: "agp_flash", Name: "AGY Flash", Model: "gemini-2.5-flash", ReasoningEffort: "low", Available: true},
	})

	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:     "inst-codex-native",
		Backend:        agentproto.BackendCodex,
		CodexProfileID: "cp_fast",
		WorkspaceRoot:  "/tmp/ws-codex",
		WorkspaceKey:   "/tmp/ws-codex",
		Online:         true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "主会话", CWD: "/tmp/ws-codex"},
		},
	})
	svc.MaterializeSurfaceResumeWithCodexProfile("surface-codex", "", "chat-c", "user-c", state.ProductModeNormal, agentproto.BackendCodex, "cp_fast", "", "", "")
	surfaceCodex := svc.root.Surfaces["surface-codex"]
	surfaceCodex.AttachedInstanceID = "inst-codex-native"
	surfaceCodex.SelectedThreadID = "thread-1"
	surfaceCodex.RouteMode = state.RouteModePinned
	if !svc.claimKnownThread(surfaceCodex, svc.root.Instances["inst-codex-native"], "thread-1") {
		t.Fatal("expected test setup to claim codex thread")
	}

	snap := svc.SurfaceSnapshot("surface-codex")
	if snap == nil || snap.NextPrompt.EffectiveModel != "gpt-5.4" || snap.NextPrompt.EffectiveModelSource != "profile" {
		t.Fatalf("expected derived native Codex profile model gpt-5.4 from profile, got %#v", snap)
	}
	if snap.NextPrompt.BaseReasoningEffort != "low" || snap.NextPrompt.BaseReasoningEffortSource != "profile" {
		t.Fatalf("expected derived native Codex profile reasoning low from profile, got %#v", snap.NextPrompt)
	}
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-codex",
		MessageID:        "msg-codex-1",
		Text:             "check frozen model",
	})
	var codexItem *state.QueueItemRecord
	for _, current := range surfaceCodex.QueueItems {
		codexItem = current
	}
	if codexItem == nil || codexItem.FrozenOverride.Model != "gpt-5.4" {
		t.Fatalf("expected queue item to freeze derived Codex profile model gpt-5.4, got %#v", codexItem)
	}

	// Switch to derived OAuth profile before turn 1
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:     "inst-codex-oauth",
		Backend:        agentproto.BackendCodex,
		CodexProfileID: "cp_oauth_pro",
		WorkspaceRoot:  "/tmp/ws-oauth",
		WorkspaceKey:   "/tmp/ws-oauth",
		Online:         true,
	})
	svc.MaterializeSurfaceResumeWithCodexProfile("surface-oauth", "", "chat-o", "user-o", state.ProductModeNormal, agentproto.BackendCodex, "cp_oauth_pro", "", "", "")
	surfaceOAuth := svc.root.Surfaces["surface-oauth"]
	surfaceOAuth.AttachedInstanceID = "inst-codex-oauth"
	snapOAuth := svc.SurfaceSnapshot("surface-oauth")
	if snapOAuth == nil || snapOAuth.NextPrompt.EffectiveModel != "gpt-5.4-mini" || snapOAuth.NextPrompt.BaseReasoningEffort != "medium" {
		t.Fatalf("expected derived OAuth Codex profile model/reasoning, got %#v", snapOAuth)
	}

	// Antigravity profile feeds initial status before turn 1 (both via resolveNextPromptSummary and attached snapshot)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:           "inst-agy-flash",
		Backend:              agentproto.BackendAntigravity,
		AntigravityProfileID: "agp_flash",
		WorkspaceRoot:        "/tmp/ws-agy-flash",
		WorkspaceKey:         "/tmp/ws-agy-flash",
		Online:               true,
	})
	svc.MaterializeSurfaceResumeWithAntigravityProfile("surface-agy", "", "chat-a", "user-a", state.ProductModeNormal, agentproto.BackendAntigravity, "agp_flash", "", "")
	surfaceAgy := svc.root.Surfaces["surface-agy"]
	unattachedSummary := svc.resolveNextPromptSummary(nil, surfaceAgy, "", "", state.ModelConfigRecord{})
	if unattachedSummary.EffectiveModel != "gemini-2.5-flash" || unattachedSummary.BaseModelSource != "profile" {
		t.Fatalf("expected Antigravity profile initial model gemini-2.5-flash before attach, got %#v", unattachedSummary)
	}
	if unattachedSummary.EffectiveReasoningEffort != "low" || unattachedSummary.BaseReasoningEffortSource != "profile" {
		t.Fatalf("expected Antigravity profile initial reasoning low before attach, got %#v", unattachedSummary)
	}
	surfaceAgy.AttachedInstanceID = "inst-agy-flash"
	snapAgy := svc.SurfaceSnapshot("surface-agy")
	if snapAgy == nil || snapAgy.NextPrompt.EffectiveModel != "gemini-2.5-flash" || snapAgy.NextPrompt.BaseModelSource != "profile" {
		t.Fatalf("expected Antigravity profile initial model gemini-2.5-flash before turn 1, got %#v", snapAgy)
	}
	if snapAgy.NextPrompt.EffectiveReasoningEffort != "low" || snapAgy.NextPrompt.BaseReasoningEffortSource != "profile" {
		t.Fatalf("expected Antigravity profile initial reasoning low before turn 1, got %#v", snapAgy.NextPrompt)
	}
}

func TestRememberedFixedCodexProfileDoesNotBlockNonCodexModelOrReasoningCommands(t *testing.T) {
	now := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeCodexProfiles([]state.CodexProfileSummary{
		{ID: state.NativeCodexProfileID, Kind: state.CodexProfileKindNative, Name: "本机默认", Available: true},
		{ID: "codex-fixed", Kind: state.CodexProfileKindAPI, Name: "Fixed API", Model: "glm-4-air", ReasoningEffort: "medium", Available: true},
	})
	svc.MaterializeAntigravityProfiles([]state.AntigravityProfileSummary{
		{ID: state.DefaultAntigravityProfileID, Name: "本机默认", BuiltIn: true, Available: true},
	})
	surface, _ := attachAntigravityProfileTestInstance(t, svc, "/tmp/ws-agy-mixed", state.DefaultAntigravityProfileID, "")
	// Simulate user having previously selected a fixed-model Codex API profile before switching to Antigravity
	surface.CodexProfileID = "codex-fixed"
	if record, ok := svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("app-1")]; ok {
		record.CodexProfileID = "codex-fixed"
		svc.root.BotCapabilitySettings[state.BotCapabilitySettingsKey("app-1")] = record
	}

	modelEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/model gemini-2.5-pro",
	})
	if surface.PromptOverride.Model != "gemini-2.5-pro" {
		t.Fatalf("expected /model on Antigravity to succeed despite remembered fixed Codex profile, got override=%#v events=%#v", surface.PromptOverride, modelEvents)
	}

	reasoningEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionReasoningCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/reasoning high",
	})
	if surface.PromptOverride.ReasoningEffort != "high" {
		t.Fatalf("expected /reasoning on Antigravity to succeed despite remembered fixed Codex profile, got override=%#v events=%#v", surface.PromptOverride, reasoningEvents)
	}
}

func TestDeepSeekProfilePromptResolutionAndUnavailableNotice(t *testing.T) {
	now := time.Date(2026, 12, 2, 11, 30, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeDeepSeekProfiles([]state.DeepSeekProfileSummary{
		{
			ID:              "ds_pro",
			Name:            "DS Pro",
			Model:           "deepseek-reasoner",
			ReasoningEffort: "high",
			Available:       true,
		},
		{
			ID:         "ds_broken",
			Name:       "DS Broken",
			SourceKind: "provider",
			ProviderID: "mp_missing",
			Available:  false,
			StatusCode: "provider_not_found",
		},
	})

	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:        "inst-ds-pro",
		Backend:           agentproto.BackendDeepSeek,
		DeepSeekProfileID: "ds_pro",
		WorkspaceRoot:     "/tmp/ws-ds-pro",
		WorkspaceKey:      "/tmp/ws-ds-pro",
		Online:            true,
		Threads: map[string]*state.ThreadRecord{
			"thread-ds-1": {ThreadID: "thread-ds-1", Name: "主会话", CWD: "/tmp/ws-ds-pro"},
		},
	})
	svc.MaterializeSurfaceResumeWithDeepSeekProfile("surface-ds-pro", "app-ds", "chat-ds", "user-ds", state.ProductModeNormal, agentproto.BackendDeepSeek, "ds_pro", "", "")
	surfaceDS := svc.root.Surfaces["surface-ds-pro"]
	surfaceDS.AttachedInstanceID = "inst-ds-pro"
	surfaceDS.SelectedThreadID = "thread-ds-1"
	surfaceDS.RouteMode = state.RouteModePinned
	if !svc.claimKnownThread(surfaceDS, svc.root.Instances["inst-ds-pro"], "thread-ds-1") {
		t.Fatal("expected test setup to claim deepseek thread")
	}

	snapDS := svc.SurfaceSnapshot("surface-ds-pro")
	if snapDS == nil || snapDS.NextPrompt.EffectiveModel != "deepseek-reasoner" || snapDS.NextPrompt.BaseModelSource != "profile" {
		t.Fatalf("expected DeepSeek profile initial model deepseek-reasoner before turn 1, got %#v", snapDS)
	}
	if snapDS.NextPrompt.EffectiveReasoningEffort != "high" || snapDS.NextPrompt.BaseReasoningEffortSource != "profile" {
		t.Fatalf("expected DeepSeek profile initial reasoning high before turn 1, got %#v", snapDS.NextPrompt)
	}

	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-ds-pro",
		MessageID:        "msg-ds-1",
		Text:             "check frozen ds model",
	})
	var dsItem *state.QueueItemRecord
	for _, current := range surfaceDS.QueueItems {
		dsItem = current
	}
	if dsItem == nil || dsItem.FrozenOverride.Model != "deepseek-reasoner" {
		t.Fatalf("expected queue item to freeze DeepSeek profile model deepseek-reasoner, got %#v", dsItem)
	}

	// Unavailable provider_not_found status uses friendly Chinese explanation rather than raw StatusCode.
	svc.MaterializeSurfaceResumeWithDeepSeekProfile("surface-ds-broken", "app-ds", "chat-ds-b", "user-ds", state.ProductModeNormal, agentproto.BackendDeepSeek, "ds_broken", "", "")
	brokenView := svc.buildConfigCommandView(svc.root.Surfaces["surface-ds-broken"], control.FeishuCommandDeepSeekProfile)
	foundFriendly := false
	if brokenView.Config != nil {
		for _, opt := range brokenView.Config.FormOptions {
			if opt.Value == "ds_broken" {
				if strings.Contains(opt.Label, "provider_not_found") {
					t.Fatalf("expected localized reason rather than raw provider_not_found, got %q", opt.Label)
				}
				if strings.Contains(opt.Label, "不可用") || strings.Contains(opt.Label, "提供方") {
					foundFriendly = true
				}
			}
		}
	}
	if !foundFriendly {
		t.Fatalf("expected friendly UnavailableReason for ds_broken in %#v", brokenView.Config)
	}
}
