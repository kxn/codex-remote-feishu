package acp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func decodeJSONFrame(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var frame map[string]any
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("unmarshal frame %s: %v", string(raw), err)
	}
	return frame
}

func antigravityRealInitializePayload() map[string]any {
	return map[string]any{
		"protocolVersion": 1,
		"agentInfo": map[string]any{
			"name":    "Antigravity ACP Server",
			"version": "1.5.18",
		},
		"agentCapabilities": map[string]any{
			"loadSession": true,
			"promptCapabilities": map[string]any{
				"image":           true,
				"audio":           false,
				"embeddedContext": true,
			},
			"sessionCapabilities": map[string]any{
				"resume":                map[string]any{},
				"close":                 map[string]any{},
				"load":                  map[string]any{},
				"list":                  map[string]any{},
				"additionalDirectories": map[string]any{},
			},
			"mcpCapabilities": map[string]any{"http": true},
			"_meta": map[string]any{
				"antigravity": map[string]any{
					"tier": true,
					"systemPrompt": map[string]any{
						"append": true,
					},
				},
			},
		},
	}
}

func antigravityRealSessionNewPayload() map[string]any {
	return map[string]any{
		"sessionId": "agy-ses-1",
		"models": map[string]any{
			"currentModelId": "gemini-4-neon-high",
			"availableModels": []any{
				map[string]any{"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon (High)"},
				map[string]any{"modelId": "gemini-4-neon-xhigh", "name": "Gemini 4 Neon (XHigh)"},
				map[string]any{"modelId": "gemini-4-neon-medium", "name": "Gemini 4 Neon (Medium)"},
				map[string]any{"modelId": "gemini-4-neon-low", "name": "Gemini 4 Neon (Low)"},
				map[string]any{"modelId": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
				map[string]any{"modelId": "claude-opus-5-5-low", "name": "Claude Opus 5.5 (Low)"},
				map[string]any{"modelId": "claude-opus-5-5-medium", "name": "Claude Opus 5.5 (Medium)"},
				map[string]any{"modelId": "claude-opus-5-5-high", "name": "Claude Opus 5.5 (High)"},
				map[string]any{"modelId": "gpt-oss-120b-medium", "name": "GPT-OSS 120B (Medium)"},
			},
		},
		"modes": map[string]any{
			"currentModeId": "default",
			"availableModes": []any{
				map[string]any{"id": "default", "name": "Default"},
				map[string]any{"id": "accept-edits", "name": "Accept edits"},
				map[string]any{"id": "auto", "name": "Auto"},
				map[string]any{"id": "plan", "name": "Plan"},
			},
		},
		"configOptions": []any{
			map[string]any{
				"id":           "model",
				"name":         "Model",
				"category":     "model",
				"type":         "select",
				"currentValue": "gemini-4-neon",
				"options": []any{
					map[string]any{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
					map[string]any{"value": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
					map[string]any{"value": "claude-opus-5-5", "name": "Claude Opus 5.5"},
					map[string]any{"value": "gpt-oss-120b-medium", "name": "GPT-OSS 120B (Medium)"},
				},
			},
			map[string]any{
				"id":           "thought_level",
				"name":         "Thinking Level",
				"category":     "thought_level",
				"type":         "select",
				"currentValue": "high",
				"options": []any{
					map[string]any{"value": "low", "name": "Low"},
					map[string]any{"value": "medium", "name": "Medium"},
					map[string]any{"value": "high", "name": "High"},
					map[string]any{"value": "xhigh", "name": "Extra"},
				},
			},
			map[string]any{
				"id":           "mode",
				"name":         "Mode",
				"category":     "mode",
				"type":         "select",
				"currentValue": "default",
				"options": []any{
					map[string]any{"value": "default", "name": "Default"},
					map[string]any{"value": "accept-edits", "name": "Accept edits"},
					map[string]any{"value": "auto", "name": "Auto"},
					map[string]any{"value": "plan", "name": "Plan"},
				},
			},
		},
	}
}

func initAntigravityTranslator(t *testing.T, opts TranslatorOptions) *Translator {
	t.Helper()
	opts.Dialect = DialectAntigravity
	tr := NewTranslatorWithOptions("inst-agy-1", "/tmp/ws-main", opts)
	initFrame, err := tr.BuildInitializeFrame()
	if err != nil {
		t.Fatalf("BuildInitializeFrame: %v", err)
	}
	initReq := decodeJSONFrame(t, initFrame)
	if _, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      initReq["id"],
		"result":  antigravityRealInitializePayload(),
	})); err != nil {
		t.Fatalf("ObserveServer(initialize): %v", err)
	}
	return tr
}

func TestAntigravityHandshakeModelCatalogSystemPromptAndConfigOptions(t *testing.T) {
	tr := initAntigravityTranslator(t, TranslatorOptions{
		PromptInjectionMode: "system_prompt_append",
		AppendSystemPrompt:  "# Standing Rule\nUse teamctl.",
		InitialModel:        "claude-opus-5-5-medium",
	})

	startRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-1",
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{Surface: "s-1"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
		Overrides: agentproto.PromptOverrides{AccessMode: "auto"},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(prompt): %v", err)
	}
	if len(startRes.OutboundToChild) != 1 {
		t.Fatalf("expected 1 frame, got %d", len(startRes.OutboundToChild))
	}
	newReq := decodeJSONFrame(t, startRes.OutboundToChild[0])
	if newReq["method"] != "session/new" {
		t.Fatalf("method = %v, want session/new", newReq["method"])
	}
	params := asMap(t, newReq["params"])
	meta := asMap(t, params["_meta"])
	agyMeta := asMap(t, meta["antigravity"])
	sysPrompt := asMap(t, agyMeta["systemPrompt"])
	if got := sysPrompt["append"]; got != "# Standing Rule\nUse teamctl." {
		t.Fatalf("systemPrompt.append = %v", got)
	}

	readyRes, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      newReq["id"],
		"result":  antigravityRealSessionNewPayload(),
	}))
	if err != nil {
		t.Fatalf("ObserveServer(session/new): %v", err)
	}

	var catalog *agentproto.ModelCatalogSnapshot
	for _, ev := range readyRes.Events {
		if ev.ModelCatalog != nil {
			catalog = ev.ModelCatalog
		}
	}
	if catalog == nil || len(catalog.Entries) != 4 {
		t.Fatalf("expected 4 model catalog entries, got %#v", catalog)
	}
	effortMap := map[string][]string{}
	for _, entry := range catalog.Entries {
		for _, opt := range entry.SupportedReasoningEfforts {
			effortMap[entry.Model] = append(effortMap[entry.Model], opt.ReasoningEffort)
		}
	}
	if len(effortMap["gemini-4-neon"]) != 4 {
		t.Fatalf("gemini-4-neon efforts = %v, want 4", effortMap["gemini-4-neon"])
	}
	if len(effortMap["claude-opus-5-5"]) != 3 {
		t.Fatalf("claude-opus-5-5 efforts = %v, want 3", effortMap["claude-opus-5-5"])
	}
	if len(effortMap["gemini-pro-orchestrator-neon"]) != 0 {
		t.Fatalf("orchestrator should have 0 separate efforts, got %v", effortMap["gemini-pro-orchestrator-neon"])
	}

	// Verify config option chain: model=claude-opus-5-5 -> thought_level=medium -> mode=auto -> session/prompt.
	step1 := decodeJSONFrame(t, readyRes.OutboundToChild[0])
	if step1["method"] != "session/set_config_option" || asMap(t, step1["params"])["configId"] != "model" || asMap(t, step1["params"])["value"] != "claude-opus-5-5" {
		t.Fatalf("unexpected step1: %#v", step1)
	}
	r2, err := tr.ObserveServer(mustLine(t, map[string]any{"jsonrpc": "2.0", "id": step1["id"], "result": map[string]any{}}))
	if err != nil {
		t.Fatal(err)
	}
	step2 := decodeJSONFrame(t, r2.OutboundToChild[0])
	if asMap(t, step2["params"])["configId"] != "thought_level" || asMap(t, step2["params"])["value"] != "medium" {
		t.Fatalf("unexpected step2: %#v", step2)
	}
	r3, err := tr.ObserveServer(mustLine(t, map[string]any{"jsonrpc": "2.0", "id": step2["id"], "result": map[string]any{}}))
	if err != nil {
		t.Fatal(err)
	}
	step3 := decodeJSONFrame(t, r3.OutboundToChild[0])
	if asMap(t, step3["params"])["configId"] != "mode" || asMap(t, step3["params"])["value"] != "auto" {
		t.Fatalf("unexpected step3: %#v", step3)
	}
	r4, err := tr.ObserveServer(mustLine(t, map[string]any{"jsonrpc": "2.0", "id": step3["id"], "result": map[string]any{}}))
	if err != nil {
		t.Fatal(err)
	}
	promptFrame := decodeJSONFrame(t, r4.OutboundToChild[0])
	if promptFrame["method"] != "session/prompt" {
		t.Fatalf("expected session/prompt after config chain, got %#v", promptFrame)
	}
}

func TestAntigravityInvalidInitialModelFailsFast(t *testing.T) {
	for _, badModel := range []string{"does-not-exist-model", "claude-opus-5-5-xhigh"} {
		t.Run(badModel, func(t *testing.T) {
			tr := initAntigravityTranslator(t, TranslatorOptions{
				InitialModel: badModel,
			})
			startRes, err := tr.TranslateCommand(agentproto.Command{
				CommandID: "cmd-bad-model",
				Kind:      agentproto.CommandPromptSend,
				Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			newReq := decodeJSONFrame(t, startRes.OutboundToChild[0])
			readyRes, err := tr.ObserveServer(mustLine(t, map[string]any{
				"jsonrpc": "2.0",
				"id":      newReq["id"],
				"result":  antigravityRealSessionNewPayload(),
			}))
			if err != nil {
				t.Fatal(err)
			}
			var problem *agentproto.ErrorInfo
			for _, ev := range readyRes.Events {
				if ev.Kind == agentproto.EventSystemError && ev.Problem != nil {
					problem = ev.Problem
					break
				}
			}
			if problem == nil || problem.Code != "antigravity_model_unavailable" || problem.Retryable ||
				!strings.Contains(problem.Message, badModel) || !strings.Contains(problem.Message, "gemini-4-neon") ||
				len(readyRes.OutboundToChild) != 0 {
				t.Fatalf("expected fail-fast antigravity_model_unavailable with no outbound prompt, got problem=%#v outbound=%d", problem, len(readyRes.OutboundToChild))
			}
		})
	}
}

func TestAntigravitySteerRefCountUsageRawInputCWDFilterCompactCloseAndErrors(t *testing.T) {
	tr := initAntigravityTranslator(t, TranslatorOptions{})

	// 1. Start active session & main turn.
	startRes, _ := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-main",
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{Surface: "s-1"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "work"}}},
	})
	newReq := decodeJSONFrame(t, startRes.OutboundToChild[0])
	readyRes, _ := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      newReq["id"],
		"result":  antigravityRealSessionNewPayload(),
	}))
	mainPromptReq := decodeJSONFrame(t, readyRes.OutboundToChild[0])
	mainPromptID := mainPromptReq["id"]

	// 2. usage_update emits EventThreadTokenUsageUpdated for Antigravity.
	usageRes, err := tr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
		"sessionUpdate": "usage_update",
		"used":          11119,
		"size":          1048576,
	})))
	if err != nil {
		t.Fatal(err)
	}
	assertEventKinds(t, usageRes.Events, agentproto.EventThreadTokenUsageUpdated)
	if usageRes.Events[0].TokenUsage.ModelContextWindow == nil || *usageRes.Events[0].TokenUsage.ModelContextWindow != 1048576 || usageRes.Events[0].TokenUsage.Last.TotalTokens != 11119 {
		t.Fatalf("unexpected usage event: %#v", usageRes.Events[0].TokenUsage)
	}

	// 3. Tool call with CommandLine rawInput extracts metadata["command"] & permission body.
	toolRes, err := tr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    "call_1",
		"name":          "run_command",
		"kind":          "execute",
		"status":        "in_progress",
		"title":         "teamctl msg send --to #group hi",
		"rawInput":      map[string]any{"CommandLine": "teamctl msg send --to #group hi"},
	})))
	if err != nil {
		t.Fatal(err)
	}
	assertEventKinds(t, toolRes.Events, agentproto.EventItemStarted)
	if got := toolRes.Events[0].Metadata["command"]; got != "teamctl msg send --to #group hi" {
		t.Fatalf("metadata command = %v, want CommandLine value", got)
	}
	permRes, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      "perm-1",
		"method":  "session/request_permission",
		"params": map[string]any{
			"sessionId": "agy-ses-1",
			"toolCall": map[string]any{
				"toolCallId": "call_1",
				"kind":       "execute",
				"rawInput":   map[string]any{"CommandLine": "teamctl msg send --to #group hi"},
			},
			"options": []any{
				map[string]any{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
				map[string]any{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
			},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(permRes.Events[0].RequestPrompt.Body, "Antigravity 请求执行命令") || !strings.Contains(permRes.Events[0].RequestPrompt.Body, "teamctl msg send") {
		t.Fatalf("unexpected permission body: %q", permRes.Events[0].RequestPrompt.Body)
	}

	// 4. Steer concurrently while main turn is running; first response must NOT end turn!
	steerRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-steer",
		Kind:      agentproto.CommandTurnSteer,
		Target:    agentproto.Target{ThreadID: "agy-ses-1"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "adjust"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(steer): %v", err)
	}
	steerReq := decodeJSONFrame(t, steerRes.OutboundToChild[0])

	midRes, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      steerReq["id"],
		"result": map[string]any{
			"stopReason": "end_turn",
			"usage":      map[string]any{"inputTokens": 200, "outputTokens": 20, "cachedReadTokens": 100, "thoughtTokens": 5, "totalTokens": 220},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	assertEventKinds(t, midRes.Events, agentproto.EventThreadTokenUsageUpdated)

	// Main response finishes turn and keeps ModelContextWindow.
	finalRes, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      mainPromptID,
		"result":  map[string]any{"stopReason": "end_turn"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	assertEventKinds(t, finalRes.Events, agentproto.EventTurnCompleted)
	if tr.threadUsage["agy-ses-1"].ModelContextWindow == nil || *tr.threadUsage["agy-ses-1"].ModelContextWindow != 1048576 {
		t.Fatalf("lost context window after prompt usage merge: %#v", tr.threadUsage["agy-ses-1"])
	}

	// 5. session/list filters out sessions from unrelated cwds.
	listRes, err := tr.TranslateCommand(agentproto.Command{CommandID: "cmd-list", Kind: agentproto.CommandThreadsRefresh})
	if err != nil {
		t.Fatal(err)
	}
	listReq := decodeJSONFrame(t, listRes.OutboundToChild[0])
	listed, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      listReq["id"],
		"result": map[string]any{
			"sessions": []any{
				map[string]any{"sessionId": "agy-ses-1", "cwd": "/tmp/ws-main", "title": "Current"},
				map[string]any{"sessionId": "agy-other", "cwd": "/tmp/ws-other", "title": "Other"},
			},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Events[0].Threads) != 1 || listed.Events[0].Threads[0].ThreadID != "agy-ses-1" {
		t.Fatalf("expected CWD filter to keep only agy-ses-1, got %#v", listed.Events[0].Threads)
	}

	// 6. Compact passthrough, fork rejection, auth error, and session/close.
	compactRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-compact",
		Kind:      agentproto.CommandThreadCompactStart,
		Target:    agentproto.Target{ThreadID: "agy-ses-1"},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(compact): %v", err)
	}
	compactReq := decodeJSONFrame(t, compactRes.OutboundToChild[0])
	if compactReq["method"] != "session/prompt" || asMap(t, compactReq["params"])["prompt"].([]any)[0].(map[string]any)["text"] != "/compact" {
		t.Fatalf("unexpected compact frame: %#v", compactReq)
	}

	// Finish compact turn then close.
	_, _ = tr.ObserveServer(mustLine(t, map[string]any{"jsonrpc": "2.0", "id": compactReq["id"], "result": map[string]any{"stopReason": "end_turn"}}))

	if _, forkErr := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-fork",
		Kind:      agentproto.CommandPromptSend,
		Target:    agentproto.Target{ExecutionMode: agentproto.PromptExecutionModeForkEphemeral, SourceThreadID: "agy-ses-1"},
	}); forkErr == nil || !strings.Contains(forkErr.Error(), "不支持") {
		t.Fatalf("expected fork unsupported error, got %v", forkErr)
	}

	// Review session injects read-only append when system_prompt_append is enabled & sets mode=plan.
	trAppendReview := initAntigravityTranslator(t, TranslatorOptions{
		PromptInjectionMode: "system_prompt_append",
	})
	revRes, err := trAppendReview.TranslateCommand(agentproto.Command{
		CommandID: "cmd-rev",
		Kind:      agentproto.CommandPromptSend,
		Target:    agentproto.Target{ExecutionMode: agentproto.PromptExecutionModeStartEphemeral, Purpose: agentproto.PromptPurposeReview},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "review"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	revNew := decodeJSONFrame(t, revRes.OutboundToChild[0])
	revAppend := asMap(t, asMap(t, asMap(t, asMap(t, revNew["params"])["_meta"])["antigravity"])["systemPrompt"])["append"].(string)
	if !strings.Contains(revAppend, "STRICT READ-ONLY CODE REVIEW MODE") {
		t.Fatalf("review session missing read-only system append: %q", revAppend)
	}

	closeRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-close",
		Kind:      agentproto.CommandSessionClose,
		Target:    agentproto.Target{ThreadID: "agy-ses-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	closeReq := decodeJSONFrame(t, closeRes.OutboundToChild[0])
	if closeReq["method"] != "session/close" {
		t.Fatalf("expected session/close, got %#v", closeReq)
	}

	// -32000 Auth required error maps cleanly and is explicitly non-retryable.
	authProblem := normalizeACPRPCError(DialectAntigravity, map[string]any{"code": -32000, "message": "Authentication required"}, agentproto.ErrorInfo{Operation: "session/new"})
	if authProblem.Code != "antigravity_auth_required" || authProblem.Retryable || !strings.Contains(authProblem.Message, "agy acp --login") {
		t.Fatalf("unexpected auth problem: %#v", authProblem)
	}
}

func TestAntigravityMinimalEffortAndLiveConfigOptionUpdate(t *testing.T) {
	tr := initAntigravityTranslator(t, TranslatorOptions{
		InitialModel: "gemini-3-flash-minimal",
	})

	startRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-flash",
		Kind:      agentproto.CommandPromptSend,
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "quick check"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand: %v", err)
	}
	newReq := decodeJSONFrame(t, startRes.OutboundToChild[0])

	payload := antigravityRealSessionNewPayload()
	models := payload["models"].(map[string]any)
	models["availableModels"] = append(models["availableModels"].([]any),
		map[string]any{"modelId": "gemini-3-flash-minimal", "name": "Gemini 3 Flash (Minimal)"},
		map[string]any{"modelId": "gemini-3-flash-low", "name": "Gemini 3 Flash (Low)"},
	)
	configOpts := payload["configOptions"].([]any)
	configOpts[0].(map[string]any)["options"] = append(configOpts[0].(map[string]any)["options"].([]any),
		map[string]any{"value": "gemini-3-flash", "name": "Gemini 3 Flash"},
	)
	configOpts[1].(map[string]any)["options"] = append(configOpts[1].(map[string]any)["options"].([]any),
		map[string]any{"value": "minimal", "name": "Minimal"},
	)

	readyRes, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      newReq["id"],
		"result":  payload,
	}))
	if err != nil {
		t.Fatalf("ObserveServer(session/new): %v", err)
	}

	var catalog *agentproto.ModelCatalogSnapshot
	for _, ev := range readyRes.Events {
		if ev.ModelCatalog != nil {
			catalog = ev.ModelCatalog
		}
	}
	if catalog == nil {
		t.Fatal("expected initial ModelCatalogUpdated")
	}
	var flashEfforts []string
	for _, entry := range catalog.Entries {
		if entry.Model == "gemini-3-flash" {
			for _, eff := range entry.SupportedReasoningEfforts {
				flashEfforts = append(flashEfforts, eff.ReasoningEffort)
			}
		}
	}
	if len(flashEfforts) != 2 || flashEfforts[0] != "minimal" || flashEfforts[1] != "low" {
		t.Fatalf("gemini-3-flash efforts = %v, want [minimal low]", flashEfforts)
	}

	// Set config chain: model=gemini-3-flash -> thought_level=minimal -> session/prompt.
	step1 := decodeJSONFrame(t, readyRes.OutboundToChild[0])
	if asMap(t, step1["params"])["configId"] != "model" || asMap(t, step1["params"])["value"] != "gemini-3-flash" {
		t.Fatalf("unexpected step1: %#v", step1)
	}
	r2, err := tr.ObserveServer(mustLine(t, map[string]any{"jsonrpc": "2.0", "id": step1["id"], "result": map[string]any{}}))
	if err != nil {
		t.Fatal(err)
	}
	step2 := decodeJSONFrame(t, r2.OutboundToChild[0])
	if asMap(t, step2["params"])["configId"] != "thought_level" || asMap(t, step2["params"])["value"] != "minimal" {
		t.Fatalf("unexpected step2 (expected minimal thought_level): %#v", step2)
	}
	r3, err := tr.ObserveServer(mustLine(t, map[string]any{"jsonrpc": "2.0", "id": step2["id"], "result": map[string]any{}}))
	if err != nil {
		t.Fatal(err)
	}
	promptFrame := decodeJSONFrame(t, r3.OutboundToChild[0])
	if promptFrame["method"] != "session/prompt" {
		t.Fatalf("expected session/prompt after minimal config chain, got %#v", promptFrame)
	}

	// Simulate live config_option_update updating thought_level options for current model (gemini-4-neon).
	updRes, err := tr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
		"sessionUpdate": "config_option_update",
		"configOption": map[string]any{
			"id":           "thought_level",
			"name":         "Thinking Level",
			"category":     "thought_level",
			"type":         "select",
			"currentValue": "minimal",
			"options": []any{
				map[string]any{"value": "minimal", "name": "Minimal"},
				map[string]any{"value": "medium", "name": "Medium"},
			},
		},
	})))
	if err != nil {
		t.Fatalf("ObserveServer(config_option_update): %v", err)
	}
	var updatedCatalog *agentproto.ModelCatalogSnapshot
	var updatedSettings *agentproto.ThreadSettingsUpdate
	for _, ev := range updRes.Events {
		if ev.ModelCatalog != nil {
			updatedCatalog = ev.ModelCatalog
		}
		if ev.ThreadSettings != nil {
			updatedSettings = ev.ThreadSettings
		}
	}
	if updatedSettings == nil || updatedSettings.ReasoningEffort != "minimal" {
		t.Fatalf("expected ThreadSettingsUpdated with minimal, got %#v", updatedSettings)
	}
	if updatedCatalog == nil {
		t.Fatal("expected EventModelCatalogUpdated on live config_option_update")
	}
	var currentEfforts []string
	for _, entry := range updatedCatalog.Entries {
		if entry.Model == "gemini-4-neon" {
			for _, eff := range entry.SupportedReasoningEfforts {
				currentEfforts = append(currentEfforts, eff.ReasoningEffort)
			}
		}
	}
	if len(currentEfforts) != 2 || currentEfforts[0] != "minimal" || currentEfforts[1] != "medium" {
		t.Fatalf("live updated gemini-4-neon efforts = %v, want [minimal medium]", currentEfforts)
	}
}

func TestAntigravityRuleFileModeNeverSendsSystemPromptMeta(t *testing.T) {
	for _, mode := range []string{"", "rule_file"} {
		t.Run("mode="+mode, func(t *testing.T) {
			tr := initAntigravityTranslator(t, TranslatorOptions{
				PromptInjectionMode: mode,
				AppendSystemPrompt:  "# Should Never Leak Via _meta",
			})

			newRes, err := tr.TranslateCommand(agentproto.Command{
				CommandID: "cmd-new",
				Kind:      agentproto.CommandPromptSend,
				Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
			})
			if err != nil {
				t.Fatalf("session/new: %v", err)
			}
			newFrame := decodeJSONFrame(t, newRes.OutboundToChild[0])
			if _, hasMeta := asMap(t, newFrame["params"])["_meta"]; hasMeta {
				t.Fatalf("rule_file session/new must not emit _meta, got %#v", newFrame["params"])
			}

			resumeRes, err := tr.TranslateCommand(agentproto.Command{
				CommandID: "cmd-resume",
				Kind:      agentproto.CommandPromptSend,
				Target:    agentproto.Target{ExecutionMode: agentproto.PromptExecutionModeResumeExisting, ThreadID: "agy-ses-existing"},
				Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "continue"}}},
			})
			if err != nil {
				t.Fatalf("session/resume: %v", err)
			}
			resumeFrame := decodeJSONFrame(t, resumeRes.OutboundToChild[0])
			if resumeFrame["method"] != "session/resume" {
				t.Fatalf("expected session/resume, got %#v", resumeFrame)
			}
			if _, hasMeta := asMap(t, resumeFrame["params"])["_meta"]; hasMeta {
				t.Fatalf("rule_file session/resume must not emit _meta, got %#v", resumeFrame["params"])
			}

			revRes, err := tr.TranslateCommand(agentproto.Command{
				CommandID: "cmd-rev",
				Kind:      agentproto.CommandPromptSend,
				Target:    agentproto.Target{ExecutionMode: agentproto.PromptExecutionModeStartEphemeral, Purpose: agentproto.PromptPurposeReview},
				Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "review"}}},
			})
			if err != nil {
				t.Fatalf("review: %v", err)
			}
			revFrame := decodeJSONFrame(t, revRes.OutboundToChild[0])
			if _, hasMeta := asMap(t, revFrame["params"])["_meta"]; hasMeta {
				t.Fatalf("rule_file review session/new must not emit _meta, got %#v", revFrame["params"])
			}
			readyRes, err := tr.ObserveServer(mustLine(t, map[string]any{
				"jsonrpc": "2.0",
				"id":      revFrame["id"],
				"result":  antigravityRealSessionNewPayload(),
			}))
			if err != nil {
				t.Fatalf("ObserveServer(review): %v", err)
			}
			modeFrame := decodeJSONFrame(t, readyRes.OutboundToChild[0])
			if modeFrame["method"] != "session/set_config_option" || asMap(t, modeFrame["params"])["configId"] != "mode" || asMap(t, modeFrame["params"])["value"] != "plan" {
				t.Fatalf("expected review mode=plan without _meta, got %#v", modeFrame)
			}
		})
	}
}

func TestAntigravityModelListSkipsBeforeSessionAndPreservesCacheAfterClose(t *testing.T) {
	tr := initAntigravityTranslator(t, TranslatorOptions{})

	// 1. Fresh instance before any session opens: initiates a background session/new catalog probe (and no immediate Events).
	initialRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-models-initial",
		Kind:      agentproto.CommandModelList,
	})
	if err != nil {
		t.Fatalf("initial TranslateCommand(model.list): %v", err)
	}
	if len(initialRes.Events) != 0 || len(initialRes.OutboundToChild) != 1 {
		t.Fatalf("expected catalog probe outbound frame and no immediate events, got %#v", initialRes)
	}
	probeReq := decodeJSONFrame(t, initialRes.OutboundToChild[0])
	if probeReq["method"] != "session/new" {
		t.Fatalf("expected session/new catalog probe, got %#v", probeReq)
	}
	probeReady, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      probeReq["id"],
		"result":  antigravityRealSessionNewPayload(),
	}))
	if err != nil {
		t.Fatalf("ObserveServer(catalog probe): %v", err)
	}
	assertEventKinds(t, probeReady.Events, agentproto.EventModelCatalogUpdated)
	if tr.currentSessionID != "" || len(tr.sessions) != 0 {
		t.Fatalf("catalog probe must not mutate active session state: current=%q sessions=%d", tr.currentSessionID, len(tr.sessions))
	}
	if len(probeReady.OutboundToChild) != 1 || decodeJSONFrame(t, probeReady.OutboundToChild[0])["method"] != "session/close" {
		t.Fatalf("expected catalog probe to close temporary session, got %#v", probeReady.OutboundToChild)
	}

	// 2. Open session to populate cached catalog, then close session (clearing currentSessionID).
	startRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-start",
		Kind:      agentproto.CommandPromptSend,
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	newReq := decodeJSONFrame(t, startRes.OutboundToChild[0])
	if _, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      newReq["id"],
		"result":  antigravityRealSessionNewPayload(),
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-close",
		Kind:      agentproto.CommandSessionClose,
		Target:    agentproto.Target{ThreadID: "agy-ses-1"},
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Subsequent CommandModelList after session close must reuse cached catalog cleanly.
	afterRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-models-after-close",
		Kind:      agentproto.CommandModelList,
		ModelList: agentproto.ModelListCommand{IncludeHidden: true},
	})
	if err != nil {
		t.Fatalf("after-close TranslateCommand(model.list): %v", err)
	}
	assertEventKinds(t, afterRes.Events, agentproto.EventModelCatalogUpdated)
	cat := afterRes.Events[0].ModelCatalog
	if cat == nil || cat.Unsupported || cat.ErrorMessage != "" || len(cat.Entries) == 0 || !cat.IncludeHidden {
		t.Fatalf("expected preserved non-unsupported model catalog after session close, got %#v", cat)
	}
}

func antigravitySessionUpdateConfigWithoutEffortPayload() map[string]any {
	return map[string]any{
		"sessionId": "agy-ses-1",
		"update": map[string]any{
			"sessionUpdate": "config_option_update",
			"configOptions": []any{
				map[string]any{
					"id":           "model",
					"category":     "model",
					"currentValue": "gemini-pro-orchestrator-neon",
					"options": []any{
						map[string]any{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
						map[string]any{"value": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
					},
				},
				map[string]any{
					"id":           "mode",
					"category":     "mode",
					"currentValue": "default",
					"options": []any{
						map[string]any{"value": "default", "name": "Default"},
					},
				},
			},
		},
	}
}

func TestAntigravityTranslatorClearsEffortAndSkipsInitialEffortWhenModelOmitsThoughtLevel(t *testing.T) {
	tr := initAntigravityTranslator(t, TranslatorOptions{
		InitialModel:  "gemini-pro-orchestrator-neon",
		InitialEffort: "high",
	})
	initResp, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-prompt-1",
		Kind:      agentproto.CommandPromptSend,
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(prompt): %v", err)
	}
	newReq := decodeJSONFrame(t, initResp.OutboundToChild[0])
	sessionPayload := antigravityRealSessionNewPayload()
	// Start session on gemini-4-neon (which has thought_level=high), then step 1 switches model to orchestrator-neon.
	obsNew, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      newReq["id"],
		"result":  sessionPayload,
	}))
	if err != nil {
		t.Fatalf("ObserveServer(session/new): %v", err)
	}
	if len(obsNew.OutboundToChild) != 1 {
		t.Fatalf("expected initial model set_config_option, got %d frames", len(obsNew.OutboundToChild))
	}
	setModelReq := decodeJSONFrame(t, obsNew.OutboundToChild[0])
	if params, _ := setModelReq["params"].(map[string]any); params["value"] != "gemini-pro-orchestrator-neon" {
		t.Fatalf("expected set model to orchestrator-neon, got %#v", setModelReq)
	}

	// Model switch response returns configOptions WITHOUT thought_level (and update event also omits it).
	if _, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params":  antigravitySessionUpdateConfigWithoutEffortPayload(),
	})); err != nil {
		t.Fatalf("ObserveServer(config_option_update): %v", err)
	}
	setModelResp, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      setModelReq["id"],
		"result": map[string]any{
			"configOptions": antigravitySessionUpdateConfigWithoutEffortPayload()["update"].(map[string]any)["configOptions"],
		},
	}))
	if err != nil {
		t.Fatalf("ObserveServer(set_config model): %v", err)
	}
	// Initial effort ("high") must be skipped instead of sent and rejected, proceeding straight to session/prompt.
	if len(setModelResp.OutboundToChild) != 1 || decodeJSONFrame(t, setModelResp.OutboundToChild[0])["method"] != "session/prompt" {
		t.Fatalf("expected FromInitial effort to be skipped and proceed to session/prompt, got %#v", setModelResp.OutboundToChild)
	}
	var gotSettings *agentproto.ThreadSettingsUpdate
	var gotCatalog *agentproto.ModelCatalogSnapshot
	for _, ev := range setModelResp.Events {
		if ev.Kind == agentproto.EventThreadSettingsUpdated && ev.ThreadSettings != nil {
			gotSettings = ev.ThreadSettings
		}
		if ev.Kind == agentproto.EventModelCatalogUpdated && ev.ModelCatalog != nil {
			gotCatalog = ev.ModelCatalog
		}
	}
	if gotSettings == nil || gotSettings.Model != "gemini-pro-orchestrator-neon" || gotSettings.ReasoningEffort != "" {
		t.Fatalf("expected cleared ReasoningEffort for orchestrator model, got %#v", gotSettings)
	}
	if gotCatalog == nil {
		t.Fatalf("expected ModelCatalogUpdated")
	}
	for _, entry := range gotCatalog.Entries {
		if entry.Model == "gemini-pro-orchestrator-neon" && (entry.DefaultReasoningEffort != "" || len(entry.SupportedReasoningEfforts) != 0) {
			t.Fatalf("expected empty effort options/default for orchestrator-neon, got %#v", entry)
		}
	}

	// Explicit incompatible effort override still emits EventSystemError with top-level CommandID + ThreadID matching Problem.
	explicitRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-prompt-2",
		Kind:      agentproto.CommandPromptSend,
		Target:    agentproto.Target{ThreadID: "agy-ses-1"},
		Overrides: agentproto.PromptOverrides{Model: "gemini-pro-orchestrator-neon", ReasoningEffort: "high"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(explicit prompt): %v", err)
	}
	explicitReq := decodeJSONFrame(t, explicitRes.OutboundToChild[0])
	errObs, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      explicitReq["id"],
		"error": map[string]any{
			"code":    -32602,
			"message": `Thinking level "high" is not offered for model "Orchestrator (Neon)"`,
		},
	}))
	if err != nil {
		t.Fatalf("ObserveServer(rpc error): %v", err)
	}
	if len(errObs.Events) != 1 || errObs.Events[0].Kind != agentproto.EventSystemError {
		t.Fatalf("expected EventSystemError, got %#v", errObs.Events)
	}
	ev := errObs.Events[0]
	if ev.CommandID != "cmd-prompt-2" || ev.ThreadID != "agy-ses-1" || ev.Problem == nil || ev.Problem.CommandID != "cmd-prompt-2" {
		t.Fatalf("expected EventSystemError top-level CommandID and ThreadID matching Problem, got %#v", ev)
	}
}

func TestAntigravityPromptUsagePreservesContextOccupancyFromUsageUpdate(t *testing.T) {
	tr := initAntigravityTranslator(t, TranslatorOptions{})
	newRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-new",
		Kind:      agentproto.CommandPromptSend,
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "go"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand: %v", err)
	}
	newReq := decodeJSONFrame(t, newRes.OutboundToChild[0])
	readyRes, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      newReq["id"],
		"result":  antigravityRealSessionNewPayload(),
	}))
	if err != nil {
		t.Fatalf("ObserveServer(session/new): %v", err)
	}
	promptReq := decodeJSONFrame(t, readyRes.OutboundToChild[0])

	if _, err := tr.ObserveServer(mustLine(t, sessionUpdate("agy-ses-1", map[string]any{
		"sessionUpdate": "usage_update",
		"used":          180000,
		"size":          1048576,
	}))); err != nil {
		t.Fatalf("ObserveServer(usage_update): %v", err)
	}

	doneRes, err := tr.ObserveServer(mustLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      promptReq["id"],
		"result": map[string]any{
			"stopReason": "end_turn",
			"usage": map[string]any{
				"inputTokens":      9600000,
				"cachedReadTokens": 9200000,
				"outputTokens":     80000,
				"thoughtTokens":    20000,
				"totalTokens":      9680000,
			},
		},
	}))
	if err != nil {
		t.Fatalf("ObserveServer(prompt done): %v", err)
	}
	var usageEv *agentproto.ThreadTokenUsage
	for _, item := range doneRes.Events {
		if item.Kind == agentproto.EventThreadTokenUsageUpdated && item.TokenUsage != nil {
			usageEv = item.TokenUsage
		}
	}
	if usageEv == nil || usageEv.ModelContextWindow == nil || *usageEv.ModelContextWindow != 1048576 {
		t.Fatalf("missing context window on usage event: %#v", usageEv)
	}
	if usageEv.Last.TotalTokens != 180000 {
		t.Fatalf("Last.TotalTokens = %d, want preserved 180000 from usage_update", usageEv.Last.TotalTokens)
	}
	if usageEv.Total.TotalTokens != 9680000 || usageEv.Total.InputTokens != 9600000 ||
		usageEv.Total.CachedInputTokens != 9200000 || usageEv.Total.OutputTokens != 80000 ||
		usageEv.Total.ReasoningOutputTokens != 20000 {
		t.Fatalf("unexpected cumulative Total usage: %#v", usageEv.Total)
	}
}
