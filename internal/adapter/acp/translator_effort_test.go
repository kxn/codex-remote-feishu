package acp

import (
	"encoding/json"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestAntigravityEffortOnlyInitialAppliedOnce(t *testing.T) {
	tr := NewTranslatorWithOptions("inst-1", "/tmp/ws", TranslatorOptions{
		Dialect:       DialectAntigravity,
		InitialEffort: "high",
	})
	tr.currentSessionID = "sess-1"
	tr.openSessions["sess-1"] = true
	tr.sessions["sess-1"] = sessionState{
		ID:             "sess-1",
		ModelConfigID:  "model",
		EffortConfigID: "thought_level",
		CurrentModel:   "gemini-4-neon",
		CurrentEffort:  "medium",
	}

	res1, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		CommandID: "cmd-1",
		Target:    agentproto.Target{ThreadID: "sess-1"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(1): %v", err)
	}
	if len(res1.OutboundToChild) == 0 {
		t.Fatal("expected set_config_option for initial effort")
	}
	var rpc1 map[string]any
	if err := json.Unmarshal(res1.OutboundToChild[0], &rpc1); err != nil {
		t.Fatalf("unmarshal rpc1: %v", err)
	}
	if rpc1["method"] != "session/set_config_option" {
		t.Fatalf("expected session/set_config_option first, got %v", rpc1["method"])
	}

	// Subsequent turn with empty overrides must NOT re-send initial effort.
	delete(tr.activeTurns, "sess-1")
	tr.sessions["sess-1"] = sessionState{
		ID:             "sess-1",
		ModelConfigID:  "model",
		EffortConfigID: "thought_level",
		CurrentModel:   "gemini-4-neon",
		CurrentEffort:  "low",
	}
	res2, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		CommandID: "cmd-2",
		Target:    agentproto.Target{ThreadID: "sess-1"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi again"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(2): %v", err)
	}
	var rpc2 map[string]any
	if err := json.Unmarshal(res2.OutboundToChild[0], &rpc2); err != nil {
		t.Fatalf("unmarshal rpc2: %v", err)
	}
	if rpc2["method"] != "session/prompt" {
		t.Fatalf("expected direct session/prompt on turn 2, got %v", rpc2["method"])
	}
}

func TestOpenCodeInitialEffortAppliedOnce(t *testing.T) {
	tr := NewTranslatorWithOptions("inst-oc", "/tmp/ws", TranslatorOptions{
		Dialect:       DialectOpenCode,
		InitialEffort: "high",
	})
	tr.currentSessionID = "oc-1"
	tr.openSessions["oc-1"] = true
	tr.sessions["oc-1"] = sessionState{ID: "oc-1"}

	res1, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		CommandID: "cmd-1",
		Target:    agentproto.Target{ThreadID: "oc-1"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(1): %v", err)
	}
	var rpc1 map[string]any
	if err := json.Unmarshal(res1.OutboundToChild[0], &rpc1); err != nil {
		t.Fatalf("unmarshal rpc1: %v", err)
	}
	if rpc1["method"] != "session/set_config_option" {
		t.Fatalf("expected session/set_config_option for initial effort, got %v", rpc1["method"])
	}
	params, _ := rpc1["params"].(map[string]any)
	if params["configId"] != "effort" || params["value"] != "high" {
		t.Fatalf("unexpected effort params: %#v", params)
	}

	delete(tr.activeTurns, "oc-1")
	res2, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		CommandID: "cmd-2",
		Target:    agentproto.Target{ThreadID: "oc-1"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "next"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(2): %v", err)
	}
	var rpc2 map[string]any
	if err := json.Unmarshal(res2.OutboundToChild[0], &rpc2); err != nil {
		t.Fatalf("unmarshal rpc2: %v", err)
	}
	if rpc2["method"] != "session/prompt" {
		t.Fatalf("expected direct session/prompt on turn 2, got %v", rpc2["method"])
	}
}

func TestACPInitialModelAndEffortIndependentAfterOverrideAndResume(t *testing.T) {
	// 1. Applying initial effort on turn 1 while explicit model override is set must NOT mark initialModelApplied.
	tr := NewTranslatorWithOptions("inst-agy", "/tmp/ws", TranslatorOptions{
		Dialect:       DialectAntigravity,
		InitialModel:  "gemini-4-neon",
		InitialEffort: "medium",
	})
	tr.currentSessionID = "sess-1"
	tr.openSessions["sess-1"] = true
	tr.sessions["sess-1"] = sessionState{
		ID:             "sess-1",
		ModelConfigID:  "model",
		EffortConfigID: "thought_level",
		ModelOptions: []modelOption{
			{Value: "gemini-4-neon"},
			{Value: "claude-4-sonnet"},
		},
		CurrentModel:  "gemini-4-neon",
		CurrentEffort: "low",
	}
	res1, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		CommandID: "cmd-1",
		Target:    agentproto.Target{ThreadID: "sess-1"},
		Overrides: agentproto.PromptOverrides{Model: "claude-4-sonnet"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "turn 1"}}},
	})
	if err != nil || len(res1.OutboundToChild) == 0 {
		t.Fatalf("TranslateCommand(1) failed: res=%#v err=%v", res1, err)
	}
	// Turn 2 clears explicit model override -> initialModel should still be applied (not blocked by turn 1's initialEffort).
	delete(tr.activeTurns, "sess-1")
	tr.sessions["sess-1"] = sessionState{
		ID:             "sess-1",
		ModelConfigID:  "model",
		EffortConfigID: "thought_level",
		ModelOptions: []modelOption{
			{Value: "gemini-4-neon"},
			{Value: "claude-4-sonnet"},
		},
		CurrentModel:  "claude-4-sonnet",
		CurrentEffort: "medium",
	}
	res2, err := tr.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		CommandID: "cmd-2",
		Target:    agentproto.Target{ThreadID: "sess-1"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "turn 2"}}},
	})
	if err != nil || len(res2.OutboundToChild) == 0 {
		t.Fatalf("TranslateCommand(2) failed: res=%#v err=%v", res2, err)
	}
	var rpc2 map[string]any
	if err := json.Unmarshal(res2.OutboundToChild[0], &rpc2); err != nil {
		t.Fatalf("unmarshal rpc2: %v", err)
	}
	params2, _ := rpc2["params"].(map[string]any)
	if rpc2["method"] != "session/set_config_option" || params2["configId"] != "model" || params2["value"] != "gemini-4-neon" {
		t.Fatalf("expected initialModel to remain unapplied until turn 2, got %#v", rpc2)
	}

	// 2. session/resume for Antigravity must mark both initialModelApplied and initialEffortApplied so resumed state is preserved.
	trResume := NewTranslatorWithOptions("inst-agy-res", "/tmp/ws", TranslatorOptions{
		Dialect:       DialectAntigravity,
		InitialModel:  "gemini-4-neon",
		InitialEffort: "low",
	})
	resumeOut, err := trResume.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		CommandID: "cmd-res",
		Target:    agentproto.Target{ExecutionMode: agentproto.PromptExecutionModeResumeExisting, ThreadID: "sess-res"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "resume"}}},
	})
	if err != nil || len(resumeOut.OutboundToChild) == 0 {
		t.Fatalf("TranslateCommand(resume) failed: %v", err)
	}
	var resumeReq map[string]any
	_ = json.Unmarshal(resumeOut.OutboundToChild[0], &resumeReq)
	readyPayload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      resumeReq["id"],
		"result": map[string]any{
			"sessionId": "sess-res",
			"configOptions": []map[string]any{
				{"id": "model", "currentValue": "claude-4-sonnet", "options": []map[string]any{{"value": "claude-4-sonnet"}, {"value": "gemini-4-neon"}}},
				{"id": "thought_level", "currentValue": "high", "options": []map[string]any{{"value": "low"}, {"value": "high"}}},
			},
		},
	})
	obsRes, err := trResume.ObserveServer(readyPayload)
	if err != nil || len(obsRes.OutboundToChild) == 0 {
		t.Fatalf("ObserveServer(resume) failed: %v", err)
	}
	var nextRPC map[string]any
	_ = json.Unmarshal(obsRes.OutboundToChild[0], &nextRPC)
	if nextRPC["method"] != "session/prompt" {
		t.Fatalf("expected Antigravity session/resume to proceed directly to session/prompt without clobbering resumed model/effort, got %#v", nextRPC)
	}
}

func TestOpenCodeInitialEffortSkipsWhenUnsupportedAndFallsBackOnRPCError(t *testing.T) {
	// 1. When OpenCode advertises configOptions without any effort option, skip initial effort safely.
	trUnsupported := NewTranslatorWithOptions("inst-oc-1", "/tmp/ws", TranslatorOptions{
		Dialect:       DialectOpenCode,
		InitialEffort: "high",
	})
	trUnsupported.currentSessionID = "oc-no-effort"
	trUnsupported.openSessions["oc-no-effort"] = true
	trUnsupported.sessions["oc-no-effort"] = sessionState{
		ID:            "oc-no-effort",
		ModelConfigID: "model",
		ConfigOptions: []map[string]any{{"id": "model", "currentValue": "m1"}},
	}
	resSkip, err := trUnsupported.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		CommandID: "cmd-skip",
		Target:    agentproto.Target{ThreadID: "oc-no-effort"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
	})
	if err != nil || len(resSkip.OutboundToChild) == 0 {
		t.Fatalf("TranslateCommand(skip) failed: %v", err)
	}
	var rpcSkip map[string]any
	_ = json.Unmarshal(resSkip.OutboundToChild[0], &rpcSkip)
	if rpcSkip["method"] != "session/prompt" {
		t.Fatalf("expected direct session/prompt when ConfigOptions exclude effort, got %#v", rpcSkip)
	}

	// 2. When initial effort set_config_option returns an RPC error, fall back non-fatally to session/prompt.
	trFallback := NewTranslatorWithOptions("inst-oc-2", "/tmp/ws", TranslatorOptions{
		Dialect:       DialectOpenCode,
		InitialEffort: "high",
	})
	trFallback.currentSessionID = "oc-fallback"
	trFallback.openSessions["oc-fallback"] = true
	trFallback.sessions["oc-fallback"] = sessionState{ID: "oc-fallback"}
	resInit, err := trFallback.TranslateCommand(agentproto.Command{
		Kind:      agentproto.CommandPromptSend,
		CommandID: "cmd-fb",
		Target:    agentproto.Target{ThreadID: "oc-fallback"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "go"}}},
	})
	if err != nil || len(resInit.OutboundToChild) == 0 {
		t.Fatalf("TranslateCommand(fallback) failed: %v", err)
	}
	var setReq map[string]any
	_ = json.Unmarshal(resInit.OutboundToChild[0], &setReq)
	errResp, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      setReq["id"],
		"error":   map[string]any{"code": -32602, "message": "unsupported configId"},
	})
	fbRes, err := trFallback.ObserveServer(errResp)
	if err != nil || len(fbRes.OutboundToChild) == 0 {
		t.Fatalf("ObserveServer(error fallback) failed: %v", err)
	}
	var promptReq map[string]any
	_ = json.Unmarshal(fbRes.OutboundToChild[0], &promptReq)
	if promptReq["method"] != "session/prompt" {
		t.Fatalf("expected non-fatal fallback to session/prompt on FromInitial error, got %#v", promptReq)
	}
}
