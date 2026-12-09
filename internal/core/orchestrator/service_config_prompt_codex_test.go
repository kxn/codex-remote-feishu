package orchestrator

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestCodexHeadlessObservedCWDDefaultsDoNotPersistWorkspaceDefaults(t *testing.T) {
	now := time.Date(2026, 4, 9, 13, 30, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-1",
		DisplayName:             "droid",
		WorkspaceRoot:           "/data/dl/droid",
		WorkspaceKey:            "/data/dl/droid",
		ShortName:               "droid",
		Source:                  "headless",
		Managed:                 true,
		Online:                  true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "修复登录流程", CWD: "/data/dl/droid"},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1", InstanceID: "inst-1"})

	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:            agentproto.EventConfigObserved,
		ThreadID:        "thread-1",
		CWD:             "/data/dl/droid",
		ConfigScope:     "cwd_default",
		Model:           "gpt-5.3-codex",
		ReasoningEffort: "medium",
		AccessMode:      agentproto.AccessModeConfirm,
	})

	if defaults := svc.root.WorkspaceDefaults[state.WorkspaceDefaultsStorageKey("/data/dl/droid", state.InstanceBackendContract{
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.DefaultCodexProfileID,
	})]; defaults != (state.ModelConfigRecord{}) {
		t.Fatalf("expected codex observed cwd defaults not to persist root workspace defaults, got %#v", defaults)
	}
	if defaults := svc.root.Instances["inst-1"].CWDDefaults["/data/dl/droid"]; defaults != (state.ModelConfigRecord{}) {
		t.Fatalf("expected codex observed cwd defaults not to become instance cwd defaults, got %#v", defaults)
	}

	snapshot := svc.SurfaceSnapshot("surface-1")
	if snapshot == nil {
		t.Fatal("expected surface snapshot")
	}
	if snapshot.NextPrompt.EffectiveModel != "" || snapshot.NextPrompt.EffectiveModelSource != "unknown" {
		t.Fatalf("expected codex observed cwd model not to become fallback, got %#v", snapshot.NextPrompt)
	}
	if snapshot.NextPrompt.EffectiveReasoningEffort != "" || snapshot.NextPrompt.EffectiveReasoningEffortSource != "unknown" {
		t.Fatalf("expected codex observed cwd effort not to become fallback, got %#v", snapshot.NextPrompt)
	}
	if snapshot.NextPrompt.EffectiveAccessMode != agentproto.AccessModeFullAccess || snapshot.NextPrompt.EffectiveAccessModeSource != "surface_default" {
		t.Fatalf("expected codex observed cwd access not to affect snapshot, got %#v", snapshot.NextPrompt)
	}

	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-1",
		MessageID:        "msg-1",
		Text:             "你好",
	})

	surface := svc.root.Surfaces["surface-1"]
	var item *state.QueueItemRecord
	for _, current := range surface.QueueItems {
		item = current
	}
	if item == nil {
		t.Fatal("expected queue item")
	}
	if item.FrozenOverride.Model != "" || item.FrozenOverride.ReasoningEffort != "" {
		t.Fatalf("expected queue item not to freeze implicit fallback model or reasoning override, got %#v", item.FrozenOverride)
	}
	if item.FrozenOverride.AccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("expected queue item to freeze fallback access, got %#v", item.FrozenOverride)
	}
}

func TestCodexHeadlessThreadObservedModelReasoningFeedPromptFreeze(t *testing.T) {
	now := time.Date(2026, 4, 9, 13, 45, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-1",
		DisplayName:             "droid",
		WorkspaceRoot:           "/data/dl/droid",
		WorkspaceKey:            "/data/dl/droid",
		ShortName:               "droid",
		Source:                  "headless",
		Managed:                 true,
		Online:                  true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "修复登录流程", CWD: "/data/dl/droid"},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1", InstanceID: "inst-1"})

	svc.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:            agentproto.EventConfigObserved,
		ThreadID:        "thread-1",
		CWD:             "/data/dl/droid",
		ConfigScope:     "thread",
		Model:           "gpt-5.3-codex",
		ReasoningEffort: "medium",
		AccessMode:      agentproto.AccessModeConfirm,
		PlanMode:        "on",
	})

	if defaults := svc.root.WorkspaceDefaults[state.WorkspaceDefaultsStorageKey("/data/dl/droid", state.InstanceBackendContract{
		Backend:        agentproto.BackendCodex,
		CodexProfileID: state.DefaultCodexProfileID,
	})]; defaults != (state.ModelConfigRecord{}) {
		t.Fatalf("expected codex thread observation not to persist workspace defaults, got %#v", defaults)
	}

	snapshot := svc.SurfaceSnapshot("surface-1")
	if snapshot == nil {
		t.Fatal("expected surface snapshot")
	}
	if snapshot.NextPrompt.BaseModel != "gpt-5.3-codex" || snapshot.NextPrompt.BaseModelSource != "thread" {
		t.Fatalf("expected thread observed model in snapshot, got %#v", snapshot.NextPrompt)
	}
	if snapshot.NextPrompt.BaseReasoningEffort != "medium" || snapshot.NextPrompt.BaseReasoningEffortSource != "thread" {
		t.Fatalf("expected thread observed effort in snapshot, got %#v", snapshot.NextPrompt)
	}
	if snapshot.NextPrompt.ObservedThreadPlanMode != "on" || snapshot.NextPrompt.EffectivePlanMode != "off" {
		t.Fatalf("expected observed thread plan without surface plan persistence, got %#v", snapshot.NextPrompt)
	}
	if snapshot.NextPrompt.EffectiveAccessMode != agentproto.AccessModeFullAccess || snapshot.NextPrompt.EffectiveAccessModeSource != "surface_default" {
		t.Fatalf("expected observed thread access not to become default, got %#v", snapshot.NextPrompt)
	}

	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-1",
		MessageID:        "msg-1",
		Text:             "继续",
	})

	surface := svc.root.Surfaces["surface-1"]
	var item *state.QueueItemRecord
	for _, current := range surface.QueueItems {
		item = current
	}
	if item == nil {
		t.Fatal("expected queue item")
	}
	if item.FrozenOverride.Model != "gpt-5.3-codex" || item.FrozenOverride.ReasoningEffort != "" {
		t.Fatalf("expected queue item to freeze thread model without observed reasoning override, got %#v", item.FrozenOverride)
	}
	if item.FrozenOverride.AccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("expected queue item to keep default access, got %#v", item.FrozenOverride)
	}
}

func TestDynamicCodexAPIProfileModelFeedsPromptFreeze(t *testing.T) {
	now := time.Date(2026, 8, 2, 13, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeCodexProfiles([]state.CodexProfileSummary{
		{
			ID:              "deepseek-profile",
			Kind:            state.CodexProfileKindAPI,
			Name:            "DeepSeek",
			BaseURL:         "https://api.deepseek.com/",
			Model:           "deepseek-v4-flash",
			ReasoningEffort: "high",
			Available:       true,
		},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-deepseek",
		Backend:       agentproto.BackendCodex,
		WorkspaceRoot: "/data/dl/repo",
		WorkspaceKey:  "/data/dl/repo",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "默认会话", CWD: "/data/dl/repo"},
		},
	})
	svc.MaterializeSurfaceResumeWithCodexProfile("surface-1", "", "chat-1", "user-1", state.ProductModeNormal, agentproto.BackendCodex, "deepseek-profile", "", "", "")
	surface := svc.root.Surfaces["surface-1"]
	surface.AttachedInstanceID = "inst-deepseek"
	surface.SelectedThreadID = "thread-1"
	surface.RouteMode = state.RouteModePinned
	if !svc.claimKnownThread(surface, svc.root.Instances["inst-deepseek"], "thread-1") {
		t.Fatal("expected test setup to claim thread")
	}

	snapshot := svc.SurfaceSnapshot("surface-1")
	if snapshot == nil {
		t.Fatal("expected surface snapshot")
	}
	if snapshot.NextPrompt.BaseModel != "deepseek-v4-flash" || snapshot.NextPrompt.BaseModelSource != "profile" {
		t.Fatalf("expected dynamic API profile model as prompt base, got %#v", snapshot.NextPrompt)
	}
	if snapshot.NextPrompt.EffectiveModel != "deepseek-v4-flash" || snapshot.NextPrompt.EffectiveModelSource != "profile" {
		t.Fatalf("expected dynamic API profile model as effective model, got %#v", snapshot.NextPrompt)
	}
	if snapshot.NextPrompt.BaseReasoningEffort != "high" || snapshot.NextPrompt.BaseReasoningEffortSource != "profile" {
		t.Fatalf("expected dynamic API profile reasoning as prompt base, got %#v", snapshot.NextPrompt)
	}

	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-1",
		MessageID:        "msg-1",
		Text:             "继续",
	})

	var item *state.QueueItemRecord
	for _, current := range surface.QueueItems {
		item = current
	}
	if item == nil {
		t.Fatal("expected queue item")
	}
	if item.FrozenOverride.Model != "deepseek-v4-flash" || item.FrozenOverride.ReasoningEffort != "" {
		t.Fatalf("expected queue item to freeze API profile model without implicit reasoning override, got %#v", item.FrozenOverride)
	}
}

func TestCodexNativeConfigDefaultsFeedDisplayWithoutForcingWireOverride(t *testing.T) {
	now := time.Date(2026, 12, 9, 11, 20, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.SetCodexNativeDefaults("gpt-5.6", "high")
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-native",
		Backend:       agentproto.BackendCodex,
		WorkspaceRoot: "/data/dl/repo",
		WorkspaceKey:  "/data/dl/repo",
		Online:        true,
	})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-native",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-native",
	})

	snapshot := svc.SurfaceSnapshot("surface-native")
	if snapshot == nil {
		t.Fatal("expected native snapshot")
	}
	if snapshot.NextPrompt.EffectiveModel != "gpt-5.6" || snapshot.NextPrompt.EffectiveModelSource != "codex_config" {
		t.Fatalf("expected config.toml model as codex_config display default, got %#v", snapshot.NextPrompt)
	}
	if snapshot.NextPrompt.EffectiveReasoningEffort != "high" || snapshot.NextPrompt.EffectiveReasoningEffortSource != "codex_config" {
		t.Fatalf("expected config.toml reasoning as codex_config display default, got %#v", snapshot.NextPrompt)
	}

	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-native",
		MessageID:        "msg-native",
		Text:             "hello",
	})
	var item *state.QueueItemRecord
	for _, current := range svc.root.Surfaces["surface-native"].QueueItems {
		item = current
	}
	if item == nil {
		t.Fatal("expected native queue item")
	}
	if item.FrozenOverride.Model != "" || item.FrozenOverride.ReasoningEffort != "" {
		t.Fatalf("codex_config default must not force wire model/reasoning override, got %#v", item.FrozenOverride)
	}

	// Explicit /model overrides codex_config and does freeze on wire.
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: "surface-native",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/model gpt-5.7",
	})
	explicitSnap := svc.SurfaceSnapshot("surface-native")
	if explicitSnap.NextPrompt.EffectiveModel != "gpt-5.7" || explicitSnap.NextPrompt.EffectiveModelSource != "surface_override" {
		t.Fatalf("expected explicit /model to override codex_config, got %#v", explicitSnap.NextPrompt)
	}

	// OAuth profile must NOT inherit native ~/.codex/config.toml defaults.
	svc.MaterializeCodexProfiles([]state.CodexProfileSummary{
		{ID: state.NativeCodexProfileID, Kind: state.CodexProfileKindNative, Name: "本机默认", Available: true},
		{ID: state.OAuthCodexProfileID, Kind: state.CodexProfileKindOAuth, Name: "ChatGPT 登录", Available: true},
	})
	svc.MaterializeSurfaceResumeWithCodexProfile("surface-oauth", "", "chat-2", "user-2", state.ProductModeNormal, agentproto.BackendCodex, state.OAuthCodexProfileID, "", "", "")
	oauthSummary := svc.resolveNextPromptSummary(nil, svc.root.Surfaces["surface-oauth"], "", "", state.ModelConfigRecord{})
	if oauthSummary.EffectiveModel != "" || oauthSummary.EffectiveModelSource != "unknown" {
		t.Fatalf("OAuth profile must not inherit native config.toml defaults, got %#v", oauthSummary)
	}
}

func TestCodexCatalogDefaultFeedsDisplayWhenConfigDefaultsEmpty(t *testing.T) {
	now := time.Date(2026, 12, 9, 11, 25, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-cat",
		Backend:       agentproto.BackendCodex,
		WorkspaceRoot: "/data/dl/repo",
		WorkspaceKey:  "/data/dl/repo",
		Online:        true,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{
				{ID: "gpt-6.0", Model: "gpt-6.0", DisplayName: "GPT-6.0", IsDefault: true, DefaultReasoningEffort: "medium"},
			},
		},
	})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-cat",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-cat",
	})

	snapshot := svc.SurfaceSnapshot("surface-cat")
	if snapshot.NextPrompt.EffectiveModel != "gpt-6.0" || snapshot.NextPrompt.EffectiveModelSource != "catalog_default" {
		t.Fatalf("expected catalog_default model, got %#v", snapshot.NextPrompt)
	}
	if snapshot.NextPrompt.EffectiveReasoningEffort != "medium" || snapshot.NextPrompt.EffectiveReasoningEffortSource != "catalog_default" {
		t.Fatalf("expected catalog_default reasoning, got %#v", snapshot.NextPrompt)
	}

	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-cat",
		MessageID:        "msg-cat",
		Text:             "hello",
	})
	var item *state.QueueItemRecord
	for _, current := range svc.root.Surfaces["surface-cat"].QueueItems {
		item = current
	}
	if item == nil {
		t.Fatal("expected catalog queue item")
	}
	if item.FrozenOverride.Model != "" || item.FrozenOverride.ReasoningEffort != "" {
		t.Fatalf("catalog_default must not force wire model/reasoning override, got %#v", item.FrozenOverride)
	}
}
