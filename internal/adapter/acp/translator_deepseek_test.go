package acp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func deepseekRealInitializePayload() map[string]any {
	return map[string]any{
		"protocolVersion": 1,
		"agentInfo": map[string]any{
			"name":    "DeepSeek Harness",
			"version": "0.2.2-rc.5",
		},
		"agentCapabilities": map[string]any{
			"loadSession": false,
			"promptCapabilities": map[string]any{
				"image":           true,
				"audio":           false,
				"embeddedContext": false,
			},
			"sessionCapabilities": map[string]any{
				"list":   map[string]any{},
				"resume": map[string]any{},
				"close":  map[string]any{},
			},
			"mcpCapabilities": map[string]any{"http": true},
		},
	}
}

func deepseekRealSessionNewPayload(sessionID string) map[string]any {
	return map[string]any{
		"sessionId": sessionID,
		"configOptions": []any{
			map[string]any{
				"type":         "select",
				"id":           "model",
				"name":         "Model",
				"category":     "model",
				"currentValue": `["deepseek-official","deepseek-v4-flash"]`,
				"options": []any{
					map[string]any{
						"group": "deepseek-official",
						"name":  "DeepSeek Official",
						"options": []any{
							map[string]any{"value": `["deepseek-official","deepseek-v4-flash"]`, "name": "DeepSeek V4 Flash"},
							map[string]any{"value": `["deepseek-official","deepseek-v4"]`, "name": "DeepSeek V4"},
						},
					},
					map[string]any{
						"group": "codex-remote-profile",
						"name":  "Volcano Ark",
						"options": []any{
							map[string]any{"value": `["codex-remote-profile","deepseek-v4"]`, "name": "DeepSeek V4 (Ark)"},
							map[string]any{"value": `["codex-remote-profile","plain-chat"]`, "name": "Plain Chat"},
						},
					},
				},
			},
			map[string]any{
				"type":         "select",
				"id":           "reasoning_effort",
				"name":         "Reasoning Effort",
				"category":     "thought_level",
				"currentValue": "medium",
				"options": []any{
					map[string]any{"value": "", "name": "Provider Default"},
					map[string]any{"value": "off", "name": "Off"},
					map[string]any{"value": "low", "name": "Low"},
					map[string]any{"value": "medium", "name": "Medium"},
					map[string]any{"value": "high", "name": "High"},
				},
			},
		},
	}
}

func initDeepSeekTranslator(t *testing.T, opts TranslatorOptions) *Translator {
	t.Helper()
	opts.Dialect = DialectDeepSeek
	tr := NewTranslatorWithOptions("inst-dsh-1", "/tmp/ws-dsh", opts)
	initBytes, err := tr.BuildInitializeFrame()
	if err != nil {
		t.Fatalf("BuildInitializeFrame: %v", err)
	}
	initReq := decodeJSONFrame(t, initBytes)
	respBytes, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      initReq["id"],
		"result":  deepseekRealInitializePayload(),
	})
	if _, err := tr.ObserveServer(append(respBytes, '\n')); err != nil {
		t.Fatalf("ObserveServer(initialize): %v", err)
	}
	return tr
}

func TestDeepSeekInitializeAndGroupedCatalog(t *testing.T) {
	tr := initDeepSeekTranslator(t, TranslatorOptions{})
	if tr.serverCaps.LoadSession {
		t.Fatal("LoadSession should remain false when loadSession=false and sessionCapabilities.load is absent")
	}
	if tr.serverCaps.Fork {
		t.Fatal("Fork should be false for dsh-acp")
	}
	if !tr.serverCaps.Resume || !tr.serverCaps.List || !tr.serverCaps.Close || !tr.serverCaps.HTTPMCP {
		t.Fatalf("unexpected capabilities: %+v", tr.serverCaps)
	}

	catalog := ParseDeepSeekSessionCatalog(deepseekRealSessionNewPayload("dsh-ses-1"))
	if len(catalog.Models) != 4 {
		t.Fatalf("expected 4 flattened models from grouped options, got %d: %#v", len(catalog.Models), catalog.Models)
	}
	if catalog.Models[0].Description != "DeepSeek Official" {
		t.Fatalf("expected group display name as Description, got %q", catalog.Models[0].Description)
	}
	if catalog.DefaultEffort != "medium" {
		t.Fatalf("DefaultEffort = %q, want medium", catalog.DefaultEffort)
	}
	if len(catalog.Models[0].Efforts) != 4 || catalog.Models[0].Efforts[0] != "off" {
		t.Fatalf("expected off/low/medium/high efforts on default model, got %#v", catalog.Models[0].Efforts)
	}

	// Send session/new and inspect cached CommandModelList
	res, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-start",
		Kind:      agentproto.CommandPromptSend,
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand: %v", err)
	}
	req := decodeJSONFrame(t, res.OutboundToChild[0])
	if req["method"] != "session/new" {
		t.Fatalf("method = %v, want session/new", req["method"])
	}
	newResp, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      req["id"],
		"result":  deepseekRealSessionNewPayload("dsh-ses-1"),
	})
	obs, err := tr.ObserveServer(append(newResp, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(session/new): %v", err)
	}
	var sawCatalog, sawSettings bool
	for _, ev := range obs.Events {
		if ev.Kind == agentproto.EventModelCatalogUpdated && ev.ModelCatalog != nil && len(ev.ModelCatalog.Entries) == 4 {
			sawCatalog = true
		}
		if ev.Kind == agentproto.EventThreadSettingsUpdated && ev.ThreadSettings != nil && ev.ThreadSettings.Model != "" {
			sawSettings = true
		}
	}
	if !sawCatalog || !sawSettings {
		t.Fatalf("expected catalog (%v) and settings (%v) events", sawCatalog, sawSettings)
	}

	listRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-models",
		Kind:      agentproto.CommandModelList,
	})
	if err != nil {
		t.Fatalf("CommandModelList: %v", err)
	}
	if len(listRes.Events) != 1 || listRes.Events[0].ModelCatalog == nil || len(listRes.Events[0].ModelCatalog.Entries) != 4 {
		t.Fatalf("unexpected CommandModelList result: %#v", listRes.Events)
	}
}

func TestDeepSeekFriendlyModelAndEffortSkipping(t *testing.T) {
	tr := initDeepSeekTranslator(t, TranslatorOptions{
		InitialProvider: "codex-remote-profile",
		InitialModel:    "deepseek-v4",
		InitialEffort:   "off",
	})
	tr.upsertSession("dsh-ses-1", "/tmp/ws-dsh", deepseekRealSessionNewPayload("dsh-ses-1"))
	tr.currentSessionID = "dsh-ses-1"
	tr.openSessions["dsh-ses-1"] = true

	// Ambiguous bare model "deepseek-v4" should resolve using preferredProvider ("codex-remote-profile").
	res, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-initial",
		Kind:      agentproto.CommandPromptSend,
		Target:    agentproto.Target{ThreadID: "dsh-ses-1"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "test"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand: %v", err)
	}
	setModelReq := decodeJSONFrame(t, res.OutboundToChild[0])
	if setModelReq["method"] != "session/set_config_option" {
		t.Fatalf("method = %v, want session/set_config_option", setModelReq["method"])
	}
	params := setModelReq["params"].(map[string]any)
	if params["configId"] != "model" || params["value"] != `["codex-remote-profile","deepseek-v4"]` {
		t.Fatalf("unexpected initial model resolution params: %#v", params)
	}

	// Simulate switching to plain-chat which removes reasoning_effort configOption;
	// queued InitialEffort ("off") should be skipped cleanly and advance directly to session/prompt.
	tr2 := initDeepSeekTranslator(t, TranslatorOptions{
		InitialProvider: "codex-remote-profile",
		InitialModel:    "plain-chat",
		InitialEffort:   "off",
	})
	tr2.upsertSession("dsh-ses-2", "/tmp/ws-dsh", deepseekRealSessionNewPayload("dsh-ses-2"))
	tr2.currentSessionID = "dsh-ses-2"
	tr2.openSessions["dsh-ses-2"] = true

	r2, err := tr2.TranslateCommand(agentproto.Command{
		CommandID: "cmd-plain",
		Kind:      agentproto.CommandPromptSend,
		Target:    agentproto.Target{ThreadID: "dsh-ses-2"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand plain-chat: %v", err)
	}
	req2 := decodeJSONFrame(t, r2.OutboundToChild[0])
	resp2, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      req2["id"],
		"result": map[string]any{
			"configOptions": []any{
				map[string]any{
					"type":         "select",
					"id":           "model",
					"category":     "model",
					"currentValue": `["codex-remote-profile","plain-chat"]`,
					"options": []any{
						map[string]any{"value": `["codex-remote-profile","plain-chat"]`, "name": "Plain Chat"},
					},
				},
			},
		},
	})
	obs2, err := tr2.ObserveServer(append(resp2, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(set_config_option): %v", err)
	}
	if len(obs2.OutboundToChild) != 1 {
		t.Fatalf("expected direct session/prompt after skipping unsupported effort, got %d frames", len(obs2.OutboundToChild))
	}
	promptReq := decodeJSONFrame(t, obs2.OutboundToChild[0])
	if promptReq["method"] != "session/prompt" {
		t.Fatalf("expected session/prompt, got %v", promptReq["method"])
	}

	// Unknown model returns deepseek_model_unavailable
	if _, err := resolveDeepSeekModelValue(tr.sessions["dsh-ses-1"], "nonexistent-model", "", false); err == nil {
		t.Fatal("expected error for unknown model")
	} else if info, ok := err.(agentproto.ErrorInfo); !ok || info.Code != agentproto.ErrCodeDeepSeekModelUnavailable {
		t.Fatalf("unexpected error: %#v", err)
	}
}

func TestDeepSeekOpenSessionsSkipResumeAndListAndHistoryAndUnsupported(t *testing.T) {
	tr := initDeepSeekTranslator(t, TranslatorOptions{})
	tr.upsertSession("dsh-ses-1", "/tmp/ws-dsh", deepseekRealSessionNewPayload("dsh-ses-1"))
	tr.openSessions["dsh-ses-1"] = true
	tr.upsertSession("dsh-ses-2", "/tmp/ws-dsh", deepseekRealSessionNewPayload("dsh-ses-2"))
	tr.openSessions["dsh-ses-2"] = true
	tr.currentSessionID = "dsh-ses-1"

	// Switching to an already-open session skips session/resume (which dsh rejects as already active).
	res, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-switch",
		Kind:      agentproto.CommandPromptSend,
		Target:    agentproto.Target{ThreadID: "dsh-ses-2", CWD: "/tmp/ws-dsh"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "ping"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand: %v", err)
	}
	req := decodeJSONFrame(t, res.OutboundToChild[0])
	if req["method"] != "session/prompt" {
		t.Fatalf("expected session/prompt directly for already-open session, got %v", req["method"])
	}
	if len(res.Events) < 2 || res.Events[0].Kind != agentproto.EventThreadFocused || res.Events[0].ThreadID != "dsh-ses-2" {
		t.Fatalf("expected EventThreadFocused for dsh-ses-2, got %#v", res.Events)
	}

	// CommandThreadHistoryRead returns synthetic empty history without sending session/load.
	histRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-hist",
		Kind:      agentproto.CommandThreadHistoryRead,
		Target:    agentproto.Target{ThreadID: "dsh-ses-2"},
	})
	if err != nil {
		t.Fatalf("CommandThreadHistoryRead: %v", err)
	}
	if len(histRes.OutboundToChild) != 0 {
		t.Fatalf("expected 0 outbound frames for history read, got %d", len(histRes.OutboundToChild))
	}
	if len(histRes.Events) != 1 || histRes.Events[0].Kind != agentproto.EventThreadHistoryRead || histRes.Events[0].ThreadHistory == nil {
		t.Fatalf("expected synthetic EventThreadHistoryRead, got %#v", histRes.Events)
	}

	// session/list merges openSessions that dsh-acp omits while in memory.
	listCmdRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-list",
		Kind:      agentproto.CommandThreadsRefresh,
		Target:    agentproto.Target{CWD: "/tmp/ws-dsh"},
	})
	if err != nil {
		t.Fatalf("CommandThreadsRefresh: %v", err)
	}
	listReq := decodeJSONFrame(t, listCmdRes.OutboundToChild[0])
	listResp, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      listReq["id"],
		"result": map[string]any{
			"sessions": []any{
				map[string]any{"sessionId": "dsh-closed-3", "cwd": "/tmp/ws-dsh", "title": "Closed One"},
				map[string]any{"sessionId": "dsh-other-ws", "cwd": "/tmp/other-ws", "title": "Wrong Workspace"},
			},
		},
	})
	listObs, err := tr.ObserveServer(append(listResp, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(session/list): %v", err)
	}
	threads := listObs.Events[0].Threads
	foundOpen := false
	for _, th := range threads {
		if th.ThreadID == "dsh-other-ws" {
			t.Fatal("expected other-workspace session to be filtered out")
		}
		if th.ThreadID == "dsh-ses-2" {
			foundOpen = true
		}
	}
	if !foundOpen {
		t.Fatalf("expected active open session dsh-ses-2 merged into threads: %#v", threads)
	}

	// session/close clears openSessions.
	if _, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-close",
		Kind:      agentproto.CommandSessionClose,
		Target:    agentproto.Target{ThreadID: "dsh-ses-2"},
	}); err != nil {
		t.Fatalf("CommandSessionClose: %v", err)
	}
	if tr.openSessions["dsh-ses-2"] {
		t.Fatal("expected dsh-ses-2 removed from openSessions after close")
	}

	// fork_ephemeral and steer return deepseek_* structured errors.
	if _, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-fork",
		Kind:      agentproto.CommandPromptSend,
		Target:    agentproto.Target{ExecutionMode: agentproto.PromptExecutionModeForkEphemeral, SourceThreadID: "dsh-ses-1"},
	}); err == nil {
		t.Fatal("expected deepseek_fork_not_supported")
	} else if info, ok := err.(agentproto.ErrorInfo); !ok || info.Code != "deepseek_fork_not_supported" {
		t.Fatalf("expected deepseek_fork_not_supported, got %#v", err)
	}
	if _, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-steer",
		Kind:      agentproto.CommandTurnSteer,
		Target:    agentproto.Target{ThreadID: "dsh-ses-1"},
	}); err == nil {
		t.Fatal("expected deepseek_steer_not_supported")
	} else if info, ok := err.(agentproto.ErrorInfo); !ok || info.Code != "deepseek_steer_not_supported" {
		t.Fatalf("expected deepseek_steer_not_supported, got %#v", err)
	}
}

func TestDeepSeekToolKindInferencePermissionAndErrors(t *testing.T) {
	tr := initDeepSeekTranslator(t, TranslatorOptions{})
	tr.upsertSession("dsh-ses-1", "/tmp/ws-dsh", deepseekRealSessionNewPayload("dsh-ses-1"))
	tr.currentSessionID = "dsh-ses-1"

	// bash tool with kind:"other" -> command_execution
	bashNotif, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": "dsh-ses-1",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "tc-bash-1",
				"kind":          "other",
				"title":         "bash",
				"status":        "in_progress",
				"rawInput":      map[string]any{"command": "go test ./..."},
			},
		},
	})
	bashRes, err := tr.ObserveServer(append(bashNotif, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(bash): %v", err)
	}
	if len(bashRes.Events) != 1 || bashRes.Events[0].ItemKind != "command_execution" {
		t.Fatalf("expected command_execution for kind=other title=bash, got %#v", bashRes.Events)
	}

	// write tool with kind:"other" -> file_change
	writeNotif, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": "dsh-ses-1",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "tc-write-1",
				"kind":          "other",
				"title":         "write",
				"status":        "in_progress",
				"rawInput":      map[string]any{"file_path": "main.go", "content": "package main"},
			},
		},
	})
	writeRes, err := tr.ObserveServer(append(writeNotif, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(write): %v", err)
	}
	if len(writeRes.Events) != 1 || writeRes.Events[0].ItemKind != "file_change" {
		t.Fatalf("expected file_change for kind=other title=write, got %#v", writeRes.Events)
	}

	// read tool with kind:"other" -> dynamic_tool_call + exploration action
	readNotif, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": "dsh-ses-1",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "tc-read-1",
				"kind":          "other",
				"title":         "read",
				"status":        "completed",
				"rawInput":      map[string]any{"file_path": "README.md"},
			},
		},
	})
	readRes, err := tr.ObserveServer(append(readNotif, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(read): %v", err)
	}
	if len(readRes.Events) == 0 || readRes.Events[0].Exploration == nil || len(readRes.Events[0].Exploration.Actions) != 1 {
		t.Fatalf("expected exploration action for kind=other title=read, got %#v", readRes.Events)
	}

	// mcp tool with kind:"other" -> mcp_tool_call with server + tool
	mcpNotif, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": "dsh-ses-1",
			"update": map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    "tc-mcp-1",
				"kind":          "other",
				"title":         "mcp__codex_remote_feishu__feishu_send_file",
				"status":        "in_progress",
				"rawInput":      map[string]any{"file_path": "/tmp/a.png"},
			},
		},
	})
	mcpRes, err := tr.ObserveServer(append(mcpNotif, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(mcp): %v", err)
	}
	if len(mcpRes.Events) != 1 || mcpRes.Events[0].ItemKind != "mcp_tool_call" ||
		mcpRes.Events[0].Metadata["server"] != "codex_remote_feishu" ||
		mcpRes.Events[0].Metadata["tool"] != "feishu_send_file" {
		t.Fatalf("expected mcp_tool_call with parsed server/tool, got %#v", mcpRes.Events)
	}

	// permission request with allow-once / reject-once + generic decision approve fallback
	permReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "perm-rpc-1",
		"method":  "session/request_permission",
		"params": map[string]any{
			"sessionId": "dsh-ses-1",
			"toolCall": map[string]any{
				"toolCallId": "tc-esc-1",
				"kind":       "other",
				"title":      "bash",
				"rawInput": map[string]any{
					"command":       "curl https://example.com",
					"justification": "fetch release notes",
				},
			},
			"options": []any{
				map[string]any{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"},
				map[string]any{"optionId": "reject-once", "name": "Reject", "kind": "reject_once"},
			},
		},
	})
	permObs, err := tr.ObserveServer(append(permReq, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(permission): %v", err)
	}
	if len(permObs.Events) != 1 || permObs.Events[0].Kind != agentproto.EventRequestStarted {
		t.Fatalf("expected EventRequestStarted, got %#v", permObs.Events)
	}
	if !strings.Contains(permObs.Events[0].RequestPrompt.Body, "DeepSeek Harness 请求执行命令") ||
		!strings.Contains(permObs.Events[0].RequestPrompt.Body, "fetch release notes") {
		t.Fatalf("unexpected permission body: %s", permObs.Events[0].RequestPrompt.Body)
	}
	replyRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-perm-reply",
		Kind:      agentproto.CommandRequestRespond,
		Request: agentproto.Request{
			RequestID: permObs.Events[0].RequestID,
			Response:  map[string]any{"approved": true},
		},
	})
	if err != nil {
		t.Fatalf("CommandRequestRespond: %v", err)
	}
	replyFrame := decodeJSONFrame(t, replyRes.OutboundToChild[0])
	outcome := replyFrame["result"].(map[string]any)["outcome"].(map[string]any)
	if outcome["optionId"] != "allow-once" {
		t.Fatalf("optionId = %v, want allow-once", outcome["optionId"])
	}

	// RPC error normalization for image unsupported & auth required
	imgErr := normalizeACPRPCError(DialectDeepSeek, map[string]any{"code": -32602, "message": "Active model does not support image input"}, agentproto.ErrorInfo{})
	if imgErr.Code != "deepseek_image_not_supported" {
		t.Fatalf("imgErr.Code = %q, want deepseek_image_not_supported", imgErr.Code)
	}
	authErr := normalizeACPRPCError(DialectDeepSeek, map[string]any{"code": -32000, "message": "Authentication required"}, agentproto.ErrorInfo{})
	if authErr.Code != agentproto.ErrCodeDeepSeekAuthRequired {
		t.Fatalf("authErr.Code = %q, want %q", authErr.Code, agentproto.ErrCodeDeepSeekAuthRequired)
	}
}

func TestDeepSeekTranslatorAuditRegressions(t *testing.T) {
	tr := NewTranslatorWithOptions("inst-dsh-reg", "/tmp/ws", TranslatorOptions{
		Dialect:      DialectDeepSeek,
		InitialModel: "deepseek-v4-flash",
	})

	// 1. Fresh instance /model triggers a lightweight session/new catalog probe.
	freshModelRes, err := tr.TranslateCommand(agentproto.Command{CommandID: "cmd-fresh-model", Kind: agentproto.CommandModelList})
	if err != nil || len(freshModelRes.Events) != 0 || len(freshModelRes.OutboundToChild) != 1 {
		t.Fatalf("expected fresh DeepSeek model.list to emit session/new catalog probe, got %#v err=%v", freshModelRes, err)
	}
	probeReq := decodeJSONFrame(t, freshModelRes.OutboundToChild[0])
	if probeReq["method"] != "session/new" {
		t.Fatalf("expected session/new probe, got %#v", probeReq)
	}
	// Concurrent model.list while probe is in-flight is deduplicated.
	dupRes, err := tr.TranslateCommand(agentproto.Command{CommandID: "cmd-fresh-model-dup", Kind: agentproto.CommandModelList})
	if err != nil || len(dupRes.Events) != 0 || len(dupRes.OutboundToChild) != 0 {
		t.Fatalf("expected duplicate probe to be suppressed, got %#v err=%v", dupRes, err)
	}
	probeRespBytes, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      probeReq["id"],
		"result":  deepseekRealSessionNewPayload("dsh-probe-1"),
	})
	probeReady, err := tr.ObserveServer(append(probeRespBytes, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(probe): %v", err)
	}
	assertEventKinds(t, probeReady.Events, agentproto.EventModelCatalogUpdated)
	if len(probeReady.OutboundToChild) != 1 || decodeJSONFrame(t, probeReady.OutboundToChild[0])["method"] != "session/close" {
		t.Fatalf("expected session/close after DeepSeek catalog probe, got %#v", probeReady.OutboundToChild)
	}
	if tr.currentSessionID != "" || len(tr.sessions) != 0 {
		t.Fatalf("DeepSeek catalog probe must not pollute active sessions: current=%q sessions=%d", tr.currentSessionID, len(tr.sessions))
	}

	// Open session via session/new.
	sendRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-p1",
		Kind:      agentproto.CommandPromptSend,
		Target:    agentproto.Target{ExecutionMode: agentproto.PromptExecutionModeStartNew},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "step test"}}},
	})
	if err != nil {
		t.Fatalf("PromptSend: %v", err)
	}
	newReq := decodeJSONFrame(t, sendRes.OutboundToChild[0])
	sessionReady, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      newReq["id"],
		"result": map[string]any{
			"sessionId": "dsh-reg-1",
			"configOptions": []any{
				map[string]any{
					"id": "model", "category": "model", "currentValue": `["deepseek-official","deepseek-v4-flash"]`,
					"options": []any{
						map[string]any{"value": `["deepseek-official","deepseek-v4-flash"]`, "name": "DeepSeek V4 Flash"},
						map[string]any{"value": `["codex-remote-profile","claude-sonnet-4"]`, "name": "Claude Sonnet 4"},
					},
				},
				map[string]any{
					"id": "reasoning_effort", "category": "thought_level", "currentValue": "high",
					"options": []any{map[string]any{"value": "high", "name": "High"}},
				},
			},
		},
	})
	readyRes, err := tr.ObserveServer(append(sessionReady, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(ready): %v", err)
	}
	// modelCatalogEventForConfigOptions only populates efforts for active model.
	var catEv *agentproto.ModelCatalogSnapshot
	for _, ev := range readyRes.Events {
		if ev.Kind == agentproto.EventModelCatalogUpdated && ev.ModelCatalog != nil {
			catEv = ev.ModelCatalog
		}
	}
	if catEv == nil || len(catEv.Entries) != 2 || len(catEv.Entries[1].SupportedReasoningEfforts) != 0 {
		t.Fatalf("expected non-active model effort list empty on DeepSeek, got %#v", catEv)
	}

	// 2. Multi-step random UUID ordering + cleanup, todo_write kindless completion, terminal content, pwsh/workdir, subagent_fork.
	for _, raw := range []map[string]any{
		{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "dsh-reg-1", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "zzzz-first", "content": map[string]any{"type": "text", "text": "Checking files..."}}}},
		{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "dsh-reg-1", "update": map[string]any{"sessionUpdate": "tool_call", "toolCallId": "todo-1", "kind": "other", "title": "todo_write", "status": "in_progress", "rawInput": map[string]any{"todos": []any{map[string]any{"content": "Fix bug", "status": "in_progress"}}}}}},
		{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "dsh-reg-1", "update": map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "todo-1", "status": "completed", "content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "ok"}}}}}},
		{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "dsh-reg-1", "update": map[string]any{"sessionUpdate": "tool_call", "toolCallId": "pw-1", "kind": "other", "title": "pwsh", "status": "in_progress", "rawInput": map[string]any{"command": "Get-ChildItem", "workdir": "C:/repo"}}}},
		{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "dsh-reg-1", "update": map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "pw-1", "status": "failed", "content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "pwsh stderr boom"}}}}}},
		{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "dsh-reg-1", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "aaaa-final", "content": map[string]any{"type": "text", "text": "Final summary."}}}},
	} {
		b, _ := json.Marshal(raw)
		evRes, err := tr.ObserveServer(append(b, '\n'))
		if err != nil {
			t.Fatalf("ObserveServer update: %v", err)
		}
		if raw["params"].(map[string]any)["update"].(map[string]any)["toolCallId"] == "todo-1" &&
			raw["params"].(map[string]any)["update"].(map[string]any)["sessionUpdate"] == "tool_call_update" {
			if len(evRes.Events) != 1 || evRes.Events[0].Kind != agentproto.EventTurnPlanUpdated {
				t.Fatalf("expected EventTurnPlanUpdated on kindless todo_write completion, got %#v", evRes.Events)
			}
		}
		if raw["params"].(map[string]any)["update"].(map[string]any)["toolCallId"] == "pw-1" &&
			raw["params"].(map[string]any)["update"].(map[string]any)["sessionUpdate"] == "tool_call_update" {
			if len(evRes.Events) != 1 || evRes.Events[0].ItemKind != "command_execution" ||
				evRes.Events[0].Metadata["cwd"] != "C:/repo" ||
				evRes.Events[0].Metadata["output"] != "pwsh stderr boom" ||
				evRes.Events[0].Metadata["error"] != "pwsh stderr boom" {
				t.Fatalf("expected pwsh command_execution with workdir + terminal content, got %#v", evRes.Events)
			}
		}
	}

	// Finish prompt and verify message completion order ("zzzz-first" before "aaaa-final") and map cleanup.
	promptReq := decodeJSONFrame(t, readyRes.OutboundToChild[0])
	promptDone, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": promptReq["id"], "result": map[string]any{"stopReason": "end_turn"}})
	doneRes, err := tr.ObserveServer(append(promptDone, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(prompt done): %v", err)
	}
	var completedMsgIDs []string
	for _, ev := range doneRes.Events {
		if ev.Kind == agentproto.EventItemCompleted && ev.ItemKind == "agent_message" {
			completedMsgIDs = append(completedMsgIDs, ev.ItemID)
		}
	}
	if len(completedMsgIDs) != 2 || !strings.HasSuffix(completedMsgIDs[0], "zzzz-first") || !strings.HasSuffix(completedMsgIDs[1], "aaaa-final") {
		t.Fatalf("expected arrival-ordered completion, got %#v", completedMsgIDs)
	}
	if len(tr.messageItems) != 0 {
		t.Fatalf("expected messageItems cleaned up after turn, left=%d", len(tr.messageItems))
	}

	// 3. config_option_update plural configOptions array updates catalog & settings.
	cfgNotif, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": "dsh-reg-1",
			"update": map[string]any{
				"sessionUpdate": "config_option_update",
				"configOptions": []any{
					map[string]any{
						"id": "model", "category": "model", "currentValue": `["codex-remote-profile","claude-sonnet-4"]`,
						"options": []any{map[string]any{"value": `["codex-remote-profile","claude-sonnet-4"]`, "name": "Claude Sonnet 4"}},
					},
				},
			},
		},
	})
	cfgRes, err := tr.ObserveServer(append(cfgNotif, '\n'))
	if err != nil || len(cfgRes.Events) < 2 {
		t.Fatalf("expected settings+catalog events on plural config_option_update, got %#v err=%v", cfgRes, err)
	}

	// 4. Permission acceptForSession -> allow-once, cancel -> outcome.outcome="cancelled".
	for _, tc := range []struct {
		name     string
		decision string
		wantOut  string
		wantID   string
	}{
		{name: "acceptForSession", decision: "acceptForSession", wantOut: "selected", wantID: "allow-once"},
		{name: "cancel", decision: "cancel", wantOut: "cancelled", wantID: ""},
	} {
		reqID := "perm-reg-" + tc.name
		pFrame, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": reqID, "method": "session/request_permission",
			"params": map[string]any{
				"sessionId": "dsh-reg-1",
				"toolCall":  map[string]any{"toolCallId": "tc-" + tc.name},
				"options": []any{
					map[string]any{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"},
					map[string]any{"optionId": "reject-once", "name": "Reject", "kind": "reject_once"},
				},
			},
		})
		obsP, _ := tr.ObserveServer(append(pFrame, '\n'))
		rep, err := tr.TranslateCommand(agentproto.Command{
			CommandID: "cmd-" + tc.name, Kind: agentproto.CommandRequestRespond,
			Request: agentproto.Request{RequestID: obsP.Events[0].RequestID, Response: map[string]any{"decision": tc.decision}},
		})
		if err != nil {
			t.Fatalf("%s CommandRequestRespond: %v", tc.name, err)
		}
		gotOut := decodeJSONFrame(t, rep.OutboundToChild[0])["result"].(map[string]any)["outcome"].(map[string]any)
		if gotOut["outcome"] != tc.wantOut || (tc.wantID != "" && gotOut["optionId"] != tc.wantID) {
			t.Fatalf("%s outcome = %#v, want %s/%s", tc.name, gotOut, tc.wantOut, tc.wantID)
		}
	}

	// 5. Resumed session preserves persisted model instead of resetting to InitialModel.
	tr.ResetForChildRestart()
	if len(tr.openSessions) != 0 || tr.currentSessionID != "" {
		t.Fatalf("expected ResetForChildRestart to clear openSessions and currentSessionID")
	}
	resCmd, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-res-1", Kind: agentproto.CommandPromptSend,
		Target: agentproto.Target{ThreadID: "dsh-resumed-1"},
		Prompt: agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "keep model"}}},
	})
	if err != nil {
		t.Fatalf("resume PromptSend: %v", err)
	}
	resReq := decodeJSONFrame(t, resCmd.OutboundToChild[0])
	resReadyFrame, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": resReq["id"],
		"result": map[string]any{
			"sessionId": "dsh-resumed-1",
			"configOptions": []any{
				map[string]any{
					"id": "model", "category": "model", "currentValue": `["codex-remote-profile","custom-kept"]`,
					"options": []any{
						map[string]any{"value": `["codex-remote-profile","custom-kept"]`, "name": "Custom Kept"},
						map[string]any{"value": `["deepseek-official","deepseek-v4-flash"]`, "name": "Flash"},
					},
				},
			},
		},
	})
	resReady, err := tr.ObserveServer(append(resReadyFrame, '\n'))
	if err != nil {
		t.Fatalf("ObserveServer(resume ready): %v", err)
	}
	resPrompt := decodeJSONFrame(t, resReady.OutboundToChild[0])
	if resPrompt["method"] != "session/prompt" {
		t.Fatalf("expected session/resume to keep custom-kept without overwriting with initialModel, got %s", resPrompt["method"])
	}

	// 6. Error normalization for real dsh-acp strings & symlink CWD check.
	if c := normalizeACPRPCError(DialectDeepSeek, map[string]any{"code": -32602, "message": "inline image prompts were not advertised by this connection"}, agentproto.ErrorInfo{}).Code; c != "deepseek_image_not_supported" {
		t.Fatalf("image error code = %q", c)
	}
	if c := normalizeACPRPCError(DialectDeepSeek, map[string]any{"code": -32602, "message": "session is not resumable: s1"}, agentproto.ErrorInfo{}).Code; c != "deepseek_session_not_found" {
		t.Fatalf("resumable error code = %q", c)
	}
	if c := normalizeACPRPCError(DialectDeepSeek, map[string]any{"code": -32603, "message": "SessionAlreadyOwnedError: session.lock writer-held"}, agentproto.ErrorInfo{}).Code; c != "deepseek_session_busy" {
		t.Fatalf("lock error code = %q", c)
	}

	tmpReal := t.TempDir()
	symParent := t.TempDir()
	realWS := filepath.Join(tmpReal, "real-ws")
	_ = os.MkdirAll(realWS, 0o755)
	symWS := filepath.Join(symParent, "link-ws")
	if err := os.Symlink(realWS, symWS); err == nil {
		trSym := NewTranslatorWithOptions("inst-sym", realWS, TranslatorOptions{Dialect: DialectDeepSeek})
		if !trSym.filterSessionListCWDAllowed(symWS) {
			t.Fatalf("expected symlinked CWD %q to match real workspace %q", symWS, realWS)
		}
	}
}
