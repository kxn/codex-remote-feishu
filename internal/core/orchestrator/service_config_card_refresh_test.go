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

func attachConfigRefreshBackendTestInstance(
	t *testing.T,
	svc *Service,
	backend agentproto.Backend,
	instanceID string,
	workspaceRoot string,
	capabilities agentproto.Capabilities,
) (*state.SurfaceConsoleRecord, *state.InstanceRecord) {
	t.Helper()
	backend = agentproto.NormalizeBackend(backend)
	svc.MaterializeSurfaceResume("surface-1", "app-1", "chat-1", "user-1", state.ProductModeNormal, backend, "", "", "")
	inst := &state.InstanceRecord{
		InstanceID:              instanceID,
		DisplayName:             string(backend),
		WorkspaceRoot:           workspaceRoot,
		WorkspaceKey:            workspaceRoot,
		ShortName:               string(backend),
		Backend:                 backend,
		Source:                  "headless",
		Managed:                 true,
		Online:                  true,
		Capabilities:            capabilities,
		CapabilitiesDeclared:    true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "主会话", CWD: workspaceRoot},
		},
	}
	svc.UpsertInstance(inst)
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       instanceID,
	})
	return svc.root.Surfaces["surface-1"], inst
}

func collectPageEvents(events []eventcontract.Event) []*control.FeishuPageView {
	var pages []*control.FeishuPageView
	for _, ev := range events {
		if ev.PageView != nil {
			pages = append(pages, ev.PageView)
		}
	}
	return pages
}

func hasConfigRefreshCommand(events []eventcontract.Event, kind agentproto.CommandKind) bool {
	for _, ev := range events {
		if ev.Command == nil {
			continue
		}
		if ev.Command.Kind == kind {
			return true
		}
	}
	return false
}

func formFieldOptionValues(page *control.FeishuPageView) []string {
	if page == nil {
		return nil
	}
	var out []string
	for _, sec := range page.Sections {
		for _, entry := range sec.Entries {
			if entry.Form == nil {
				continue
			}
			for _, opt := range entry.Form.Field.Options {
				out = append(out, opt.Value)
			}
		}
	}
	return out
}

func collectButtonValues(page *control.FeishuPageView) []string {
	if page == nil {
		return nil
	}
	var out []string
	for _, sec := range page.Sections {
		for _, entry := range sec.Entries {
			for _, btn := range entry.Buttons {
				out = append(out, btn.CommandText)
			}
		}
	}
	return out
}

func TestConfigCardLiveRefreshModelCatalogAcrossBackends(t *testing.T) {
	backends := []struct {
		name       string
		backend    agentproto.Backend
		instanceID string
		models     []agentproto.ModelCatalogEntry
	}{
		{
			name:       "antigravity",
			backend:    agentproto.BackendAntigravity,
			instanceID: "inst-agy-1",
			models: []agentproto.ModelCatalogEntry{
				{ID: "gemini-2.5-pro", Model: "gemini-2.5-pro", DisplayName: "Gemini 2.5 Pro", IsDefault: true},
				{ID: "claude-sonnet-4", Model: "claude-sonnet-4", DisplayName: "Claude Sonnet 4"},
			},
		},
		{
			name:       "deepseek",
			backend:    agentproto.BackendDeepSeek,
			instanceID: "inst-dsh-1",
			models: []agentproto.ModelCatalogEntry{
				{ID: "deepseek-chat", Model: "deepseek-chat", DisplayName: "DeepSeek Chat", IsDefault: true},
				{ID: "deepseek-reasoner", Model: "deepseek-reasoner", DisplayName: "DeepSeek Reasoner"},
			},
		},
		{
			name:       "codex",
			backend:    agentproto.BackendCodex,
			instanceID: "inst-codex-1",
			models: []agentproto.ModelCatalogEntry{
				{ID: "gpt-5.4", Model: "gpt-5.4", DisplayName: "GPT-5.4", IsDefault: true},
				{ID: "gpt-5.4-mini", Model: "gpt-5.4-mini", DisplayName: "GPT-5.4 Mini"},
			},
		},
	}

	for _, tc := range backends {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
			svc := newServiceForTest(&now)
			caps := agentproto.DefaultCapabilitiesForBackend(tc.backend)
			caps.ModelCatalog = true
			_, _ = attachConfigRefreshBackendTestInstance(t, svc, tc.backend, tc.instanceID, "/tmp/ws-"+tc.name, caps)

			openEvents := svc.ApplySurfaceAction(control.Action{
				Kind:             control.ActionModelCommand,
				SurfaceSessionID: "surface-1",
				GatewayID:        "app-1",
				ChatID:           "chat-1",
				ActorUserID:      "user-1",
				Text:             "/model",
			})
			if !hasConfigRefreshCommand(openEvents, agentproto.CommandModelList) {
				t.Fatalf("expected /model to dispatch CommandModelList for %s", tc.name)
			}
			pages := collectPageEvents(openEvents)
			if len(pages) != 1 {
				t.Fatalf("expected 1 page event on /model open, got %d", len(pages))
			}
			opened := pages[0]
			if !opened.Patchable || strings.TrimSpace(opened.TrackingKey) == "" {
				t.Fatalf("expected opened /model page to be patchable with TrackingKey, got patchable=%v key=%q", opened.Patchable, opened.TrackingKey)
			}

			svc.RecordPageTrackingMessage("surface-1", opened.TrackingKey, "om_model_1")

			updateEvents := svc.ApplyAgentEvent(tc.instanceID, agentproto.Event{
				Kind: agentproto.EventModelCatalogUpdated,
				ModelCatalog: &agentproto.ModelCatalogSnapshot{
					Entries: tc.models,
				},
			})
			updatedPages := collectPageEvents(updateEvents)
			if len(updatedPages) != 1 {
				t.Fatalf("expected 1 KindPage update event after EventModelCatalogUpdated, got %d", len(updatedPages))
			}
			patched := updatedPages[0]
			if patched.MessageID != "om_model_1" || !patched.Patchable {
				t.Fatalf("expected patched /model page on om_model_1, got msg=%q patchable=%v", patched.MessageID, patched.Patchable)
			}
			opts := formFieldOptionValues(patched)
			if len(opts) < len(tc.models) {
				t.Fatalf("expected dropdown options %v to include catalog models %v", opts, tc.models)
			}
			for _, m := range tc.models {
				found := false
				for _, opt := range opts {
					if opt == m.Model {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("expected model %q in dropdown options %v", m.Model, opts)
				}
			}

			// Re-delivering identical catalog should be suppressed as a no-op.
			dupEvents := svc.ApplyAgentEvent(tc.instanceID, agentproto.Event{
				Kind: agentproto.EventModelCatalogUpdated,
				ModelCatalog: &agentproto.ModelCatalogSnapshot{
					Entries: tc.models,
				},
			})
			if dupPages := collectPageEvents(dupEvents); len(dupPages) != 0 {
				t.Fatalf("expected identical catalog event to suppress redundant patch, got %d", len(dupPages))
			}
		})
	}
}

func TestConfigCardMenuNavigationAndLifecycleStopRefresh(t *testing.T) {
	now := time.Date(2026, 12, 8, 2, 10, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	caps := agentproto.DefaultCapabilitiesForBackend(agentproto.BackendAntigravity)
	caps.ModelCatalog = true
	_, _ = attachConfigRefreshBackendTestInstance(t, svc, agentproto.BackendAntigravity, "inst-agy-1", "/tmp/ws-menu", caps)

	menuEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionShowCommandMenu,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/menu",
	})
	menuPages := collectPageEvents(menuEvents)
	if len(menuPages) != 1 || !menuPages[0].Patchable || menuPages[0].TrackingKey == "" {
		t.Fatalf("expected /menu page to be patchable with TrackingKey, got %+v", menuPages)
	}
	svc.RecordPageTrackingMessage("surface-1", menuPages[0].TrackingKey, "om_menu_1")

	ctx := svc.buildCatalogContext(svc.root.Surfaces["surface-1"])
	modelVariant := control.FeishuCommandVariantIDForContext(control.FeishuCommandModel, ctx)
	menuVariant := control.FeishuCommandVariantIDForContext(control.FeishuCommandMenu, ctx)

	modelEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om_menu_1",
		Text:             "/model",
		CatalogFamilyID:  control.FeishuCommandModel,
		CatalogVariantID: modelVariant,
		CatalogBackend:   agentproto.BackendAntigravity,
		Inbound:          &control.ActionInboundMeta{CardCallback: true, CardDaemonLifecycleID: "life-1"},
	})
	modelPages := collectPageEvents(modelEvents)
	if len(modelPages) != 1 || !modelEvents[0].InlineReplaceCurrentCard {
		t.Fatalf("expected menu -> /model to inline replace card, got pages=%+v events=%+v", modelPages, modelEvents)
	}

	catalogUpdate := svc.ApplyAgentEvent("inst-agy-1", agentproto.Event{
		Kind: agentproto.EventModelCatalogUpdated,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{
				{ID: "gemini-2.5-pro", Model: "gemini-2.5-pro", DisplayName: "Gemini 2.5 Pro", IsDefault: true},
				{ID: "gpt-oss-120b", Model: "gpt-oss-120b", DisplayName: "GPT-OSS 120B"},
			},
		},
	})
	patchedPages := collectPageEvents(catalogUpdate)
	if len(patchedPages) != 1 || patchedPages[0].MessageID != "om_menu_1" {
		t.Fatalf("expected live catalog update on om_menu_1, got %+v", patchedPages)
	}
	hasBackToMenu := false
	for _, btn := range patchedPages[0].RelatedButtons {
		if btn.Label == "返回菜单" {
			hasBackToMenu = true
			break
		}
	}
	if !hasBackToMenu {
		t.Fatalf("expected live patched menu config page to preserve 返回菜单 button, got %+v", patchedPages[0].RelatedButtons)
	}

	// Returning to /menu stops further config card refreshes.
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionShowCommandMenu,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om_menu_1",
		Text:             "/menu",
		CatalogFamilyID:  control.FeishuCommandMenu,
		CatalogVariantID: menuVariant,
		CatalogBackend:   agentproto.BackendAntigravity,
		Inbound:          &control.ActionInboundMeta{CardCallback: true, CardDaemonLifecycleID: "life-1"},
	})
	afterMenuUpdate := svc.ApplyAgentEvent("inst-agy-1", agentproto.Event{
		Kind: agentproto.EventModelCatalogUpdated,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{
				{ID: "gemini-2.5-flash", Model: "gemini-2.5-flash", DisplayName: "Gemini 2.5 Flash"},
			},
		},
	})
	if len(collectPageEvents(afterMenuUpdate)) != 0 {
		t.Fatalf("expected no config card refresh after returning to /menu")
	}

	// Submitting /model seals the config card and stops further refreshes.
	directOpen := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/model",
	})
	directPages := collectPageEvents(directOpen)
	if len(directPages) != 1 {
		t.Fatalf("expected direct /model page")
	}
	svc.RecordPageTrackingMessage("surface-1", directPages[0].TrackingKey, "om_direct_2")
	submitEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om_direct_2",
		Text:             "/model gemini-2.5-pro",
		CatalogFamilyID:  control.FeishuCommandModel,
		CatalogVariantID: modelVariant,
		CatalogBackend:   agentproto.BackendAntigravity,
		Inbound:          &control.ActionInboundMeta{CardCallback: true, CardDaemonLifecycleID: "life-1"},
	})
	if len(collectPageEvents(submitEvents)) != 1 {
		t.Fatalf("expected sealed page on submit")
	}
	afterSubmit := svc.ApplyAgentEvent("inst-agy-1", agentproto.Event{
		Kind: agentproto.EventModelCatalogUpdated,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{
				{ID: "gemini-3-pro", Model: "gemini-3-pro", DisplayName: "Gemini 3 Pro"},
			},
		},
	})
	if len(collectPageEvents(afterSubmit)) != 0 {
		t.Fatalf("expected no config card refresh after submitting /model")
	}
}

func TestReasoningCommandRefreshAndDefaultModelFallbackWithoutOverrideMutation(t *testing.T) {
	backends := []struct {
		name       string
		backend    agentproto.Backend
		instanceID string
	}{
		{name: "antigravity", backend: agentproto.BackendAntigravity, instanceID: "inst-agy-1"},
		{name: "deepseek", backend: agentproto.BackendDeepSeek, instanceID: "inst-dsh-1"},
		{name: "codex", backend: agentproto.BackendCodex, instanceID: "inst-codex-1"},
		{name: "opencode", backend: agentproto.BackendOpenCode, instanceID: "inst-opencode-1"},
	}

	for _, tc := range backends {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("CODEX_HOME", t.TempDir())
			now := time.Date(2026, 12, 8, 2, 20, 0, 0, time.UTC)
			svc := newServiceForTest(&now)
			caps := agentproto.DefaultCapabilitiesForBackend(tc.backend)
			caps.ModelCatalog = true
			surface, inst := attachConfigRefreshBackendTestInstance(t, svc, tc.backend, tc.instanceID, "/tmp/ws-"+tc.name, caps)

			catalogModel := "default-model"
			switch tc.backend {
			case agentproto.BackendCodex:
				catalogModel = defaultModel
			case agentproto.BackendOpenCode:
				inst.Threads["thread-1"].ThreadSettings = &agentproto.ThreadSettingsUpdate{
					ThreadID: "thread-1",
					Model:    "default-model",
				}
			}

			openEvents := svc.ApplySurfaceAction(control.Action{
				Kind:             control.ActionReasoningCommand,
				SurfaceSessionID: "surface-1",
				GatewayID:        "app-1",
				ChatID:           "chat-1",
				ActorUserID:      "user-1",
				Text:             "/reasoning",
			})
			if !hasConfigRefreshCommand(openEvents, agentproto.CommandModelList) {
				t.Fatalf("expected /reasoning to dispatch CommandModelList for %s", tc.name)
			}
			opened := collectPageEvents(openEvents)
			if len(opened) != 1 || !opened[0].Patchable {
				t.Fatalf("expected patchable /reasoning page, got %+v", opened)
			}
			svc.RecordPageTrackingMessage("surface-1", opened[0].TrackingKey, "om_reason_1")

			updateEvents := svc.ApplyAgentEvent(tc.instanceID, agentproto.Event{
				Kind: agentproto.EventModelCatalogUpdated,
				ModelCatalog: &agentproto.ModelCatalogSnapshot{
					Entries: []agentproto.ModelCatalogEntry{
						{
							ID:        catalogModel,
							Model:     catalogModel,
							IsDefault: true,
							SupportedReasoningEfforts: []agentproto.ReasoningEffortOption{
								{ReasoningEffort: "low"},
								{ReasoningEffort: "high"},
							},
						},
					},
				},
			})
			patched := collectPageEvents(updateEvents)
			if len(patched) != 1 || patched[0].MessageID != "om_reason_1" {
				t.Fatalf("expected /reasoning page patch on om_reason_1, got %+v", patched)
			}
			btns := strings.Join(collectButtonValues(patched[0]), " ")
			if !strings.Contains(btns, "/reasoning low") || !strings.Contains(btns, "/reasoning high") {
				t.Fatalf("expected effort buttons after catalog update, got %q", btns)
			}

			// Default catalog fallback MUST NOT inject model into resolveFrozenPromptOverride.
			if tc.backend != agentproto.BackendCodex {
				frozen := svc.resolveFrozenPromptOverride(inst, surface, "thread-1", inst.WorkspaceRoot, surface.PromptOverride)
				if frozen.Model != "" {
					t.Fatalf("expected resolveFrozenPromptOverride.Model to stay empty when using catalog fallback, got %q", frozen.Model)
				}
			}
		})
	}
}

func TestThreadSettingsAndConfigObservedRefreshConfigCardsAndPreserveModelOnPlanUpdate(t *testing.T) {
	now := time.Date(2026, 12, 8, 2, 30, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	caps := agentproto.DefaultCapabilitiesForBackend(agentproto.BackendAntigravity)
	caps.ModelCatalog = true
	surface, inst := attachConfigRefreshBackendTestInstance(t, svc, agentproto.BackendAntigravity, "inst-agy-1", "/tmp/ws-settings", caps)
	svc.ApplyAgentEvent("inst-agy-1", agentproto.Event{
		Kind: agentproto.EventModelCatalogUpdated,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{
				{
					ID:        "gemini-2.5-pro",
					Model:     "gemini-2.5-pro",
					IsDefault: true,
					SupportedReasoningEfforts: []agentproto.ReasoningEffortOption{
						{ReasoningEffort: "low"},
						{ReasoningEffort: "medium"},
					},
				},
			},
		},
	})

	// 1) Open /model, bind message, receive EventThreadSettingsUpdated (model) + PlanMode-only update.
	openModel := collectPageEvents(svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/model",
	}))
	svc.RecordPageTrackingMessage("surface-1", openModel[0].TrackingKey, "om_model_ts")

	tsEvents := svc.ApplyAgentEvent("inst-agy-1", agentproto.Event{
		Kind:     agentproto.EventThreadSettingsUpdated,
		ThreadID: "thread-1",
		ThreadSettings: &agentproto.ThreadSettingsUpdate{
			ThreadID:        "thread-1",
			Model:           "gemini-2.5-pro",
			ReasoningEffort: "medium",
		},
	})
	if len(collectPageEvents(tsEvents)) != 1 {
		t.Fatalf("expected /model page refresh on EventThreadSettingsUpdated")
	}

	// PlanMode-only update must preserve existing ThreadSettings.Model.
	planOnlyEvents := svc.ApplyAgentEvent("inst-agy-1", agentproto.Event{
		Kind:     agentproto.EventThreadSettingsUpdated,
		ThreadID: "thread-1",
		PlanMode: "plan",
	})
	thread := inst.Threads["thread-1"]
	if thread == nil || thread.ThreadSettings.Model != "gemini-2.5-pro" || thread.ThreadSettings.ReasoningEffort != "medium" {
		t.Fatalf("expected PlanMode-only update to preserve ThreadSettings.Model/ReasoningEffort, got %+v", thread)
	}
	if thread.ObservedPlanMode != state.PlanModeSettingOn {
		t.Fatalf("expected ObservedPlanMode=on on thread, got %q", thread.ObservedPlanMode)
	}
	// PlanMode didn't alter /model view -> no redundant patch.
	if len(collectPageEvents(planOnlyEvents)) != 0 {
		t.Fatalf("expected identical /model page not to re-emit on PlanMode-only change")
	}

	// 2) Open /access and refresh via EventConfigObserved, then suppress identical replay.
	openAccess := collectPageEvents(svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAccessCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/access",
	}))
	svc.RecordPageTrackingMessage("surface-1", openAccess[0].TrackingKey, "om_access_1")
	obsEvents := svc.ApplyAgentEvent("inst-agy-1", agentproto.Event{
		Kind:       agentproto.EventConfigObserved,
		ThreadID:   "thread-1",
		AccessMode: "auto",
	})
	obsPages := collectPageEvents(obsEvents)
	if len(obsPages) != 1 || obsPages[0].MessageID != "om_access_1" {
		t.Fatalf("expected /access page refresh on EventConfigObserved, got %+v", obsPages)
	}
	if len(collectPageEvents(svc.ApplyAgentEvent("inst-agy-1", agentproto.Event{
		Kind:       agentproto.EventConfigObserved,
		ThreadID:   "thread-1",
		AccessMode: "auto",
	}))) != 0 {
		t.Fatalf("expected identical EventConfigObserved not to emit duplicate /access patch")
	}

	// 3) Open /plan and refresh when EventThreadSettingsUpdated flips PlanMode back to default.
	_ = surface
	openPlan := collectPageEvents(svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionPlanCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/plan",
	}))
	svc.RecordPageTrackingMessage("surface-1", openPlan[0].TrackingKey, "om_plan_1")
	planToggle := collectPageEvents(svc.ApplyAgentEvent("inst-agy-1", agentproto.Event{
		Kind:     agentproto.EventThreadSettingsUpdated,
		ThreadID: "thread-1",
		PlanMode: "default",
	}))
	if len(planToggle) != 1 || planToggle[0].MessageID != "om_plan_1" {
		t.Fatalf("expected /plan page refresh on EventThreadSettingsUpdated PlanMode change, got %+v", planToggle)
	}
}

func TestDetachedCodexAndAntigravityModelCatalogLivePatchAndIsolation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	now := time.Date(2026, 12, 8, 2, 15, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeCodexProfiles([]state.CodexProfileSummary{
		{ID: state.DefaultCodexProfileID, Kind: state.CodexProfileKindNative, Name: "本机默认", BuiltIn: true, Available: true},
		{ID: "cp_fixed_api", Kind: state.CodexProfileKindAPI, Name: "Fixed", BaseURL: "https://example.invalid/v1", Model: "custom-fixed-model", Available: true},
	})

	// 1. Detached Codex default profile opens /model, binds message, then receives MaterializeDetachedModelCatalog -> live patch.
	codexSurfaceID := "feishu:app-codex:user:user-1"
	svc.MaterializeSurfaceResumeWithCodexProfile(codexSurfaceID, "app-codex", "user-1", "user-1", state.ProductModeNormal, agentproto.BackendCodex, state.DefaultCodexProfileID, "", "", "")
	openModel := collectPageEvents(svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: codexSurfaceID,
		GatewayID:        "app-codex",
		ChatID:           "user-1",
		ActorUserID:      "user-1",
		Text:             "/model",
	}))
	if len(openModel) != 1 || !openModel[0].Patchable || openModel[0].TrackingKey == "" {
		t.Fatalf("expected patchable detached /model card, got %+v", openModel)
	}
	svc.RecordPageTrackingMessage(codexSurfaceID, openModel[0].TrackingKey, "om_detached_codex_1")

	patchEvents := svc.MaterializeDetachedModelCatalog(agentproto.BackendCodex, state.DefaultCodexProfileID, &agentproto.ModelCatalogSnapshot{
		Entries: []agentproto.ModelCatalogEntry{
			{
				ID:          "gpt-6.2-sol",
				Model:       "gpt-6.2-sol",
				DisplayName: "GPT-6.2 Sol",
				IsDefault:   true,
				SupportedReasoningEfforts: []agentproto.ReasoningEffortOption{
					{ReasoningEffort: "low"},
					{ReasoningEffort: "high"},
					{ReasoningEffort: "ultra"},
				},
			},
			{
				ID:          defaultModel,
				Model:       defaultModel,
				DisplayName: "GPT-5.5",
				SupportedReasoningEfforts: []agentproto.ReasoningEffortOption{
					{ReasoningEffort: "low"},
					{ReasoningEffort: "high"},
					{ReasoningEffort: "ultra"},
				},
			},
			{ID: "gpt-6.1-sol", Model: "gpt-6.1-sol", DisplayName: "GPT-6.1 Sol"},
		},
	})
	patched := collectPageEvents(patchEvents)
	if len(patched) != 1 || patched[0].MessageID != "om_detached_codex_1" {
		t.Fatalf("expected live-patch on om_detached_codex_1, got %+v", patched)
	}
	summaryText := commandCatalogSummaryText(patched[0])
	if strings.Contains(summaryText, "当前还没有接管 Codex 实例") {
		t.Fatalf("expected no detached-warning once catalog materialized, got %q", summaryText)
	}
	opts := formFieldOptionValues(patched[0])
	if len(opts) < 3 || opts[0] != "gpt-6.2-sol" || opts[2] != "gpt-6.1-sol" {
		t.Fatalf("expected detached Codex dropdown options, got %v", opts)
	}

	// Detached /reasoning on default Codex uses the materialized catalog efforts without an attached instance.
	reasonPages := collectPageEvents(svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionReasoningCommand,
		SurfaceSessionID: codexSurfaceID,
		GatewayID:        "app-codex",
		ChatID:           "user-1",
		ActorUserID:      "user-1",
		Text:             "/reasoning",
	}))
	btns := strings.Join(collectButtonValues(reasonPages[0]), " ")
	if !strings.Contains(btns, "/reasoning ultra") {
		t.Fatalf("expected detached /reasoning buttons from catalog, got %q", btns)
	}

	// 2. Detached custom fixed-model API profile stays isolated and keeps only its fixed model.
	fixedSurfaceID := "feishu:app-fixed:user:user-1"
	svc.MaterializeSurfaceResumeWithCodexProfile(fixedSurfaceID, "app-fixed", "user-1", "user-1", state.ProductModeNormal, agentproto.BackendCodex, "cp_fixed_api", "", "", "")
	fixedPages := collectPageEvents(svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: fixedSurfaceID,
		GatewayID:        "app-fixed",
		ChatID:           "user-1",
		ActorUserID:      "user-1",
		Text:             "/model",
	}))
	if fixedOpts := formFieldOptionValues(fixedPages[0]); len(fixedOpts) != 1 || fixedOpts[0] != "custom-fixed-model" {
		t.Fatalf("expected fixed API profile to keep only custom-fixed-model, got %v", fixedOpts)
	}

	// 3. Detached Antigravity surface inherits catalog from an online Antigravity instance.
	_, _ = attachConfigRefreshBackendTestInstance(t, svc, agentproto.BackendAntigravity, "inst-agy-online", "/tmp/ws-agy-online", agentproto.DefaultCapabilitiesForBackend(agentproto.BackendAntigravity))
	svc.ApplyAgentEvent("inst-agy-online", agentproto.Event{
		Kind: agentproto.EventModelCatalogUpdated,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{
				{ID: "gemini-4-neon", Model: "gemini-4-neon", DisplayName: "Gemini 4 Neon", IsDefault: true},
			},
		},
	})
	agySurfaceID := "feishu:app-agy:user:user-1"
	svc.MaterializeSurfaceResume(agySurfaceID, "app-agy", "user-1", "user-1", state.ProductModeNormal, agentproto.BackendAntigravity, "", "", "")
	agyDetached := collectPageEvents(svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: agySurfaceID,
		GatewayID:        "app-agy",
		ChatID:           "user-1",
		ActorUserID:      "user-1",
		Text:             "/model",
	}))
	if agyOpts := formFieldOptionValues(agyDetached[0]); len(agyOpts) != 1 || agyOpts[0] != "gemini-4-neon" {
		t.Fatalf("expected detached Antigravity to inherit cached/online catalog, got %v", agyOpts)
	}
}
