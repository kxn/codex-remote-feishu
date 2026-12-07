package acp

import (
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestCatalogProbeUsesProbeCWDAndDegradesWithoutSystemError(t *testing.T) {
	tr := initAntigravityTranslator(t, TranslatorOptions{
		ProbeCWD:            "/tmp/codex-remote-catalog-probe",
		PromptInjectionMode: "system_prompt_append",
		AppendSystemPrompt:  "# Must Not Inject On Probe",
	})

	res, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-probe-1",
		Kind:      agentproto.CommandModelList,
	})
	if err != nil || len(res.OutboundToChild) != 1 {
		t.Fatalf("TranslateCommand(model.list) = %#v err=%v", res, err)
	}
	req := decodeJSONFrame(t, res.OutboundToChild[0])
	params := asMap(t, req["params"])
	if params["cwd"] != "/tmp/codex-remote-catalog-probe" {
		t.Fatalf("probe cwd = %#v, want /tmp/codex-remote-catalog-probe", params["cwd"])
	}
	if _, hasMeta := params["_meta"]; hasMeta {
		t.Fatalf("catalog probe must not inject _meta system prompt: %#v", params)
	}

	errRes, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      req["id"],
		"error":   map[string]any{"code": -32000, "message": "Authentication required"},
	}))
	if err != nil {
		t.Fatalf("ObserveServer(probe error): %v", err)
	}
	assertEventKinds(t, errRes.Events, agentproto.EventModelCatalogUpdated)
	if errRes.Events[0].ModelCatalog == nil || errRes.Events[0].ModelCatalog.Unsupported || errRes.Events[0].ModelCatalog.ErrorMessage == "" {
		t.Fatalf("expected non-unsupported ModelCatalog ErrorMessage on probe error, got %#v", errRes.Events[0].ModelCatalog)
	}

	// Subsequent ResetForChildRestart must clear cached catalog.
	tr.lastModelCatalog = &agentproto.ModelCatalogSnapshot{
		Entries: []agentproto.ModelCatalogEntry{{Model: "stale-model"}},
	}
	tr.ResetForChildRestart()
	if tr.lastModelCatalog != nil {
		t.Fatalf("ResetForChildRestart must clear lastModelCatalog, got %#v", tr.lastModelCatalog)
	}
}

func TestSessionLoadAndCurrentModeUpdateAndSetConfigOptionPropagate(t *testing.T) {
	tr, _ := startPromptedSession(t)

	// 1. session/load with configOptions & replay updates propagates model/mode/effort & catalog.
	histRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-hist",
		Kind:      agentproto.CommandThreadHistoryRead,
		Target:    agentproto.Target{ThreadID: "ses_1", CWD: "/tmp/work"},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(history): %v", err)
	}
	loadReq := decodeJSONFrame(t, histRes.OutboundToChild[0])

	replayUpdate, err := tr.ObserveServer(mustLine(t, sessionUpdate("ses_1", map[string]any{
		"sessionUpdate": "current_mode_update",
		"currentMode":   "plan",
	})))
	if err != nil {
		t.Fatalf("ObserveServer(replay current_mode_update): %v", err)
	}
	assertEventKinds(t, replayUpdate.Events, agentproto.EventThreadSettingsUpdated)
	if replayUpdate.Events[0].PlanMode != "on" {
		t.Fatalf("expected PlanMode=on from replay current_mode_update, got %#v", replayUpdate.Events[0])
	}

	loadDone, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      loadReq["id"],
		"result": map[string]any{
			"configOptions": []any{
				map[string]any{
					"id":           "model",
					"category":     "model",
					"currentValue": "test/default",
					"options": []any{
						map[string]any{"value": "test/default", "name": "Default"},
					},
				},
				map[string]any{
					"id":           "effort",
					"category":     "thought_level",
					"currentValue": "high",
					"options": []any{
						map[string]any{"value": "low", "name": "Low"},
						map[string]any{"value": "high", "name": "High"},
					},
				},
			},
		},
	}))
	if err != nil {
		t.Fatalf("ObserveServer(session/load): %v", err)
	}
	var sawSettings, sawCatalog, sawHistory bool
	for _, ev := range loadDone.Events {
		switch ev.Kind {
		case agentproto.EventThreadSettingsUpdated:
			if ev.ThreadSettings != nil && ev.ThreadSettings.Model == "test/default" {
				sawSettings = true
			}
		case agentproto.EventModelCatalogUpdated:
			if ev.ModelCatalog != nil && len(ev.ModelCatalog.Entries) == 1 {
				sawCatalog = true
			}
		case agentproto.EventThreadHistoryRead:
			sawHistory = true
		}
	}
	if !sawSettings || !sawCatalog || !sawHistory {
		t.Fatalf("session/load missing expected events: settings=%v catalog=%v history=%v events=%#v", sawSettings, sawCatalog, sawHistory, loadDone.Events)
	}

	// 2. Live current_mode_update emits EventThreadSettingsUpdated.
	liveMode, err := tr.ObserveServer(mustLine(t, sessionUpdate("ses_1", map[string]any{
		"sessionUpdate": "current_mode_update",
		"currentMode":   "build",
	})))
	if err != nil {
		t.Fatalf("ObserveServer(live current_mode_update): %v", err)
	}
	assertEventKinds(t, liveMode.Events, agentproto.EventThreadSettingsUpdated)
	if liveMode.Events[0].PlanMode != "off" {
		t.Fatalf("expected PlanMode=off for build mode, got %#v", liveMode.Events[0])
	}

	// 3. Clearing thought_level options on Antigravity clears stale ModelSupportedEfforts.
	agyTr := initAntigravityTranslator(t, TranslatorOptions{})
	startRes, err := agyTr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-agy",
		Kind:      agentproto.CommandPromptSend,
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	newReq := decodeJSONFrame(t, startRes.OutboundToChild[0])
	if _, err := agyTr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      newReq["id"],
		"result":  antigravityRealSessionNewPayload(),
	})); err != nil {
		t.Fatal(err)
	}
	clearedRes, err := agyTr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
		"sessionUpdate": "config_option_update",
		"configOption": map[string]any{
			"id":           "thought_level",
			"category":     "thought_level",
			"currentValue": "",
			"options":      []any{},
		},
	})))
	if err != nil {
		t.Fatal(err)
	}
	var updatedCat *agentproto.ModelCatalogSnapshot
	for _, ev := range clearedRes.Events {
		if ev.ModelCatalog != nil {
			updatedCat = ev.ModelCatalog
		}
	}
	if updatedCat == nil {
		t.Fatal("expected EventModelCatalogUpdated when thought_level cleared")
	}
	for _, entry := range updatedCat.Entries {
		if entry.Model == "gemini-4-neon" && len(entry.SupportedReasoningEfforts) != 0 {
			t.Fatalf("expected cleared efforts for gemini-4-neon, got %#v", entry.SupportedReasoningEfforts)
		}
	}
}
