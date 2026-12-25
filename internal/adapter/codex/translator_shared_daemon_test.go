package codex

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestSharedDaemonSubscribeDoesNotOverrideAndDefersZeroTurn(t *testing.T) {
	tr := NewSharedDaemonTranslator("inst-live")

	// 1. Subscribe emits thread/resume with excludeTurns=true and NO model/sandbox overrides.
	frames, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-sub-1",
		Kind:      agentproto.CommandThreadSubscribe,
		Target:    agentproto.Target{ThreadID: "thr-zero", CWD: "/tmp/proj"},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(subscribe): %v", err)
	}
	if len(frames) != 1 {
		t.Fatalf("expected 1 frame, got %d", len(frames))
	}
	var req map[string]any
	if err := json.Unmarshal(frames[0], &req); err != nil {
		t.Fatalf("unmarshal frame: %v", err)
	}
	if req["method"] != "thread/resume" {
		t.Fatalf("expected thread/resume, got %v", req["method"])
	}
	params, _ := req["params"].(map[string]any)
	if params["threadId"] != "thr-zero" || params["excludeTurns"] != true {
		t.Fatalf("unexpected subscribe params: %+v", params)
	}
	for _, forbidden := range []string{"model", "sandbox", "approvalPolicy", "developerInstructions"} {
		if _, exists := params[forbidden]; exists {
			t.Fatalf("subscribe must not send override key %q: %+v", forbidden, params)
		}
	}

	// 2. Simulate 0-turn no rollout error -> defers subscription without hard error.
	errResp, _ := json.Marshal(map[string]any{
		"id": req["id"],
		"error": map[string]any{
			"code":    -32600,
			"message": "no rollout found for thread id thr-zero",
		},
	})
	res, err := tr.ObserveServer(errResp)
	if err != nil {
		t.Fatalf("ObserveServer(no rollout): %v", err)
	}
	if len(res.Events) != 1 || res.Events[0].Kind != agentproto.EventProtocolNotice {
		t.Fatalf("expected deferred protocol notice, got %+v", res.Events)
	}

	// 3. When thread/status/changed reports active/idle, translator automatically re-subscribes.
	statusNotif, _ := json.Marshal(map[string]any{
		"method": "thread/status/changed",
		"params": map[string]any{
			"threadId": "thr-zero",
			"status":   map[string]any{"type": "active", "activeFlags": []string{}},
		},
	})
	res, err = tr.ObserveServer(statusNotif)
	if err != nil {
		t.Fatalf("ObserveServer(status changed): %v", err)
	}
	if len(res.OutboundToCodex) != 1 {
		t.Fatalf("expected automatic resubscribe frame, got %d", len(res.OutboundToCodex))
	}
	var retryReq map[string]any
	_ = json.Unmarshal(res.OutboundToCodex[0], &retryReq)
	if retryReq["method"] != "thread/resume" {
		t.Fatalf("expected thread/resume retry, got %v", retryReq["method"])
	}

	// 4. Successful thread/resume response marks subscribed and syncs settings.
	okResp, _ := json.Marshal(map[string]any{
		"id": retryReq["id"],
		"result": map[string]any{
			"cwd":             "/tmp/proj",
			"model":           "gpt-5.4",
			"modelProvider":   "openai",
			"reasoningEffort": "high",
			"approvalPolicy":  "on-request",
			"sandbox":         map[string]any{"type": "workspaceWrite"},
			"thread":          map[string]any{"id": "thr-zero"},
		},
	})
	res, err = tr.ObserveServer(okResp)
	if err != nil {
		t.Fatalf("ObserveServer(subscribe ok): %v", err)
	}
	if len(res.Events) < 2 {
		t.Fatalf("expected config observed + thread settings events, got %+v", res.Events)
	}

	// 5. Once subscribed, prompt.send goes straight to turn/start without repeating thread/resume,
	// and without explicit overrides leaves model/approvalPolicy nil.
	promptFrames, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-prompt-1",
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{Surface: "feishu:gw1:user:u1"},
		Target:    agentproto.Target{ThreadID: "thr-zero", CWD: "/tmp/proj"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hello"}}},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(prompt): %v", err)
	}
	var turnReq map[string]any
	_ = json.Unmarshal(promptFrames[0], &turnReq)
	if turnReq["method"] != "turn/start" {
		t.Fatalf("expected direct turn/start on subscribed thread, got %v", turnReq["method"])
	}
	turnParams, _ := turnReq["params"].(map[string]any)
	if turnParams["model"] != nil || turnParams["approvalPolicy"] != nil || turnParams["sandboxPolicy"] != nil {
		t.Fatalf("expected nil unoverridden turn params, got %+v", turnParams)
	}

	// 6. Unsubscribe sends thread/unsubscribe.
	unsubFrames, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-unsub-1",
		Kind:      agentproto.CommandThreadUnsubscribe,
		Target:    agentproto.Target{ThreadID: "thr-zero"},
	})
	if err != nil {
		t.Fatalf("TranslateCommand(unsubscribe): %v", err)
	}
	if len(unsubFrames) != 1 || !strings.Contains(string(unsubFrames[0]), `"thread/unsubscribe"`) {
		t.Fatalf("expected thread/unsubscribe frame, got %q", unsubFrames)
	}
}

func TestSharedDaemonExternalTurnInitiatorAndThreadSettingsNotification(t *testing.T) {
	tr := NewSharedDaemonTranslator("inst-live")

	// External turn/started (not triggered by our remote pendingRemoteTurnByThread) must classify as InitiatorLocalUI.
	turnStarted, _ := json.Marshal(map[string]any{
		"method": "turn/started",
		"params": map[string]any{
			"threadId": "thr-1",
			"turn":     map[string]any{"id": "turn-ext-1"},
		},
	})
	res, err := tr.ObserveServer(turnStarted)
	if err != nil || len(res.Events) != 1 {
		t.Fatalf("ObserveServer(turn/started): err=%v events=%+v", err, res.Events)
	}
	if res.Events[0].Initiator.Kind != agentproto.InitiatorLocalUI {
		t.Fatalf("expected InitiatorLocalUI for external turn, got %+v", res.Events[0].Initiator)
	}

	// External userMessage item extracts text and carries InitiatorLocalUI.
	userItem, _ := json.Marshal(map[string]any{
		"method": "item/started",
		"params": map[string]any{
			"threadId": "thr-1",
			"turnId":   "turn-ext-1",
			"item": map[string]any{
				"id":   "item-user-1",
				"type": "userMessage",
				"content": []map[string]any{
					{"type": "text", "text": "desktop question"},
				},
			},
		},
	})
	res, err = tr.ObserveServer(userItem)
	if err != nil || len(res.Events) != 1 {
		t.Fatalf("ObserveServer(userMessage): err=%v events=%+v", err, res.Events)
	}
	if res.Events[0].ItemKind != "user_message" || res.Events[0].Metadata["text"] != "desktop question" {
		t.Fatalf("unexpected user_message event: %+v", res.Events[0])
	}
	if res.Events[0].Initiator.Kind != agentproto.InitiatorLocalUI {
		t.Fatalf("expected InitiatorLocalUI on user_message, got %+v", res.Events[0].Initiator)
	}

	// Codex 0.177.3 thread/settings/updated uses params.threadSettings.
	settingsNotif, _ := json.Marshal(map[string]any{
		"method": "thread/settings/updated",
		"params": map[string]any{
			"threadId": "thr-1",
			"threadSettings": map[string]any{
				"model":           "gpt-5.4-mini",
				"reasoningEffort": "medium",
				"approvalPolicy":  "never",
			},
		},
	})
	res, err = tr.ObserveServer(settingsNotif)
	if err != nil || len(res.Events) != 1 {
		t.Fatalf("ObserveServer(thread/settings/updated): err=%v events=%+v", err, res.Events)
	}
	if res.Events[0].ThreadSettings == nil || res.Events[0].ThreadSettings.Model != "gpt-5.4-mini" || res.Events[0].ThreadSettings.ReasoningEffort != "medium" {
		t.Fatalf("unexpected ThreadSettings: %+v", res.Events[0].ThreadSettings)
	}
}

func TestSharedDaemonSubscribeEmitsActiveRuntimeStatus(t *testing.T) {
	tr := NewSharedDaemonTranslator("inst-live")

	frames, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-sub-active",
		Kind:      agentproto.CommandThreadSubscribe,
		Target:    agentproto.Target{ThreadID: "thr-active", CWD: "/tmp/proj"},
	})
	if err != nil || len(frames) != 1 {
		t.Fatalf("TranslateCommand(subscribe): err=%v frames=%d", err, len(frames))
	}
	var req map[string]any
	_ = json.Unmarshal(frames[0], &req)

	resp, _ := json.Marshal(map[string]any{
		"id": req["id"],
		"result": map[string]any{
			"cwd": "/tmp/proj",
			"thread": map[string]any{
				"id":     "thr-active",
				"status": map[string]any{"type": "active", "activeFlags": []string{}},
			},
		},
	})
	res, err := tr.ObserveServer(resp)
	if err != nil {
		t.Fatalf("ObserveServer(subscribe active): %v", err)
	}
	var sawActiveStatus bool
	for _, ev := range res.Events {
		if ev.Kind == agentproto.EventThreadRuntimeStatusUpdated && ev.ThreadID == "thr-active" && ev.RuntimeStatus != nil && ev.RuntimeStatus.Type == agentproto.ThreadRuntimeStatusTypeActive {
			sawActiveStatus = true
		}
	}
	if !sawActiveStatus {
		t.Fatalf("expected active EventThreadRuntimeStatusUpdated on mid-turn subscribe, got %+v", res.Events)
	}
}

func TestSharedDaemonThreadsRefreshFiltersHiddenMarksLoadedAndHandlesOrdering(t *testing.T) {
	t.Run("loaded_list_arrives_before_thread_list_with_pending_reads", func(t *testing.T) {
		tr := NewSharedDaemonTranslator("inst-live")
		frames, err := tr.TranslateCommand(agentproto.Command{
			CommandID: "cmd-refresh-1",
			Kind:      agentproto.CommandThreadsRefresh,
		})
		if err != nil || len(frames) != 2 {
			t.Fatalf("expected 2 frames (thread/list + thread/loaded/list), got err=%v len=%d", err, len(frames))
		}
		var listReq, loadedReq map[string]any
		_ = json.Unmarshal(frames[0], &listReq)
		_ = json.Unmarshal(frames[1], &loadedReq)
		listParams, _ := listReq["params"].(map[string]any)
		if listParams["sortKey"] != "updated_at" {
			t.Fatalf("expected sharedDaemon thread/list sortKey=updated_at, got %+v", listParams)
		}

		// 1. thread/loaded/list returns BEFORE thread/list.
		loadedResp, _ := json.Marshal(map[string]any{
			"id": loadedReq["id"],
			"result": map[string]any{
				"data": []string{"t-loaded-missing", "t-hidden-loaded-subagent"},
			},
		})
		res, err := tr.ObserveServer(loadedResp)
		if err != nil || len(res.Events) != 0 || len(res.OutboundToCodex) != 0 {
			t.Fatalf("expected loaded/list to wait for thread/list, got err=%v res=%+v", err, res)
		}

		// 2. thread/list returns:
		//    - t-hist-needs-read (missing CWD -> triggers pendingRead!)
		//    - t-subagent-list (hidden in thread/list)
		listResp, _ := json.Marshal(map[string]any{
			"id": listReq["id"],
			"result": map[string]any{
				"data": []map[string]any{
					{
						"id":     "t-hist-needs-read",
						"name":   "Historical Thread",
						"status": map[string]any{"type": "notLoaded"},
					},
					{
						"id":             "t-subagent-list",
						"parentThreadId": "t-hist-needs-read",
						"name":           "Hidden Subagent",
						"cwd":            "/tmp/proj",
					},
				},
			},
		})
		res, err = tr.ObserveServer(listResp)
		if err != nil || len(res.OutboundToCodex) != 1 || len(res.Events) != 0 {
			t.Fatalf("expected pending thread/read for t-hist-needs-read, got err=%v res=%+v", err, res)
		}
		var readHistReq map[string]any
		_ = json.Unmarshal(res.OutboundToCodex[0], &readHistReq)

		// 3. Completing t-hist-needs-read pendingRead must trigger enqueueMissingLoadedReads for t-loaded-missing & t-hidden-loaded-subagent.
		readHistResp, _ := json.Marshal(map[string]any{
			"id": readHistReq["id"],
			"result": map[string]any{
				"thread": map[string]any{
					"id":     "t-hist-needs-read",
					"name":   "Historical Thread",
					"cwd":    "/tmp/proj",
					"status": map[string]any{"type": "notLoaded"},
				},
			},
		})
		res, err = tr.ObserveServer(readHistResp)
		if err != nil || len(res.OutboundToCodex) != 2 || len(res.Events) != 0 {
			t.Fatalf("expected 2 missing loaded thread/read followups, got err=%v outbound=%d events=%d", err, len(res.OutboundToCodex), len(res.Events))
		}

		var snapRes Result
		for _, frame := range res.OutboundToCodex {
			var rReq map[string]any
			_ = json.Unmarshal(frame, &rReq)
			tid, _ := rReq["params"].(map[string]any)["threadId"].(string)
			var payload map[string]any
			if tid == "t-hidden-loaded-subagent" {
				payload = map[string]any{
					"id": rReq["id"],
					"result": map[string]any{
						"thread": map[string]any{
							"id":        tid,
							"cwd":       "/tmp/proj",
							"ephemeral": true,
						},
					},
				}
			} else {
				payload = map[string]any{
					"id": rReq["id"],
					"result": map[string]any{
						"thread": map[string]any{
							"id":     tid,
							"name":   "Loaded Thread",
							"cwd":    "/tmp/proj",
							"status": map[string]any{"type": "idle"},
						},
					},
				}
			}
			raw, _ := json.Marshal(payload)
			snapRes, err = tr.ObserveServer(raw)
			if err != nil {
				t.Fatalf("ObserveServer(read %s): %v", tid, err)
			}
		}
		if len(snapRes.Events) != 1 || snapRes.Events[0].Kind != agentproto.EventThreadsSnapshot {
			t.Fatalf("expected final EventThreadsSnapshot, got %+v", snapRes.Events)
		}
		got := map[string]agentproto.ThreadSnapshotRecord{}
		for _, th := range snapRes.Events[0].Threads {
			got[th.ThreadID] = th
		}
		if _, hidden := got["t-subagent-list"]; hidden {
			t.Fatalf("expected t-subagent-list filtered out")
		}
		if _, hidden := got["t-hidden-loaded-subagent"]; hidden {
			t.Fatalf("expected t-hidden-loaded-subagent filtered out")
		}
		if th, ok := got["t-hist-needs-read"]; !ok || th.Loaded {
			t.Fatalf("expected historical thread preserved with Loaded=false, got %+v", th)
		}
		if th, ok := got["t-loaded-missing"]; !ok || !th.Loaded || th.Name != "Loaded Thread" {
			t.Fatalf("expected missing loaded thread preserved with Loaded=true, got %+v", th)
		}
	})

	t.Run("empty_loaded_list_clears_stale_loaded_flags", func(t *testing.T) {
		tr := NewSharedDaemonTranslator("inst-live")
		frames, err := tr.TranslateCommand(agentproto.Command{
			CommandID: "cmd-refresh-2",
			Kind:      agentproto.CommandThreadsRefresh,
		})
		if err != nil || len(frames) != 2 {
			t.Fatalf("TranslateCommand(refresh): err=%v len=%d", err, len(frames))
		}
		var listReq, loadedReq map[string]any
		_ = json.Unmarshal(frames[0], &listReq)
		_ = json.Unmarshal(frames[1], &loadedReq)

		listResp, _ := json.Marshal(map[string]any{
			"id": listReq["id"],
			"result": map[string]any{
				"data": []map[string]any{
					{
						"id":     "t-cold",
						"name":   "Cold History",
						"cwd":    "/tmp/proj",
						"status": map[string]any{"type": "notLoaded"},
					},
				},
			},
		})
		res, err := tr.ObserveServer(listResp)
		if err != nil || len(res.Events) != 0 {
			t.Fatalf("expected wait for loaded/list, got err=%v res=%+v", err, res)
		}

		loadedResp, _ := json.Marshal(map[string]any{
			"id":     loadedReq["id"],
			"result": map[string]any{"data": []string{}},
		})
		res, err = tr.ObserveServer(loadedResp)
		if err != nil || len(res.Events) != 1 || len(res.Events[0].Threads) != 1 {
			t.Fatalf("expected 1 thread in snapshot, got err=%v res=%+v", err, res)
		}
		if res.Events[0].Threads[0].Loaded || res.Events[0].Threads[0].State != "notLoaded" {
			t.Fatalf("expected empty loaded/list to keep cold thread notLoaded, got %+v", res.Events[0].Threads[0])
		}
	})
}

func TestSharedDaemonSubagentTurnsStayUnderRoot(t *testing.T) {
	tr := NewSharedDaemonTranslator("live")
	tr.pendingRemoteTurnByThread["main"] = "surface"
	observe := func(frame string) agentproto.Event {
		t.Helper()
		result, err := tr.ObserveServer([]byte(frame))
		if err != nil || len(result.Events) != 1 || result.Suppress {
			t.Fatalf("expected one visible protocol event for %s: %+v, %v", frame, result, err)
		}
		return result.Events[0]
	}
	observe(`{"method":"turn/started","params":{"threadId":"main","turn":{"id":"root","rootTurnId":"root"}}}`)
	observe(`{"method":"item/started","params":{"threadId":"main","turnId":"root","item":{"type":"subAgentActivity","kind":"started","agentThreadId":"child"}}}`)
	for _, frame := range []string{
		`{"method":"turn/started","params":{"threadId":"child","turn":{"id":"a","rootTurnId":"root"}}}`,
		`{"method":"item/started","params":{"threadId":"child","turnId":"a","item":{"type":"subAgentActivity","kind":"interacted","agentThreadId":"main"}}}`,
		`{"method":"item/completed","params":{"threadId":"child","turnId":"a","item":{"type":"subAgentActivity","kind":"started","agentThreadId":"nested"}}}`,
		`{"method":"turn/started","params":{"threadId":"nested","turn":{"id":"c","rootTurnId":"root"}}}`,
		`{"method":"turn/completed","params":{"threadId":"nested","turn":{"id":"c"}}}`,
		`{"method":"turn/completed","params":{"threadId":"child","turn":{"id":"a","rootTurnId":"root"}}}`,
		`{"method":"turn/started","params":{"threadId":"child","turn":{"id":"b","rootTurnId":"root"}}}`,
		`{"method":"turn/completed","params":{"threadId":"child","turn":{"id":"b","rootTurnId":"root"}}}`,
	} {
		ev := observe(frame)
		if ev.TrafficClass != agentproto.TrafficClassInternalHelper || ev.Initiator.Kind != agentproto.InitiatorInternalHelper {
			t.Errorf("subagent %s/%s classified as %s/%s", ev.Kind, ev.TurnID, ev.TrafficClass, ev.Initiator.Kind)
		}
	}
	if tr.subagentRootByThread["main"] != "" {
		t.Fatal("interaction back to parent was mistaken for a spawn")
	}
	review := observe(`{"method":"turn/started","params":{"threadId":"review","turn":{"id":"review-turn","rootTurnId":"root"}}}`)
	if review.TrafficClass != agentproto.TrafficClassPrimary {
		t.Fatal("rootTurnId alone is not evidence of a subagent spawn")
	}
	external := observe(`{"method":"turn/started","params":{"threadId":"child","turn":{"id":"independent","rootTurnId":"independent"}}}`)
	if external.Initiator.Kind != agentproto.InitiatorLocalUI || external.TrafficClass != agentproto.TrafficClassPrimary {
		t.Fatal("an independent turn must not inherit a child classification")
	}
	parent := observe(`{"method":"turn/completed","params":{"threadId":"main","turn":{"id":"root","rootTurnId":"root"}}}`)
	if parent.Initiator.SurfaceSessionID != "surface" || parent.TrafficClass != agentproto.TrafficClassPrimary {
		t.Fatal("child interaction changed the parent turn")
	}
	if len(tr.subagentRootByThread) != 0 || len(tr.internalTurnIDs) != 0 {
		t.Fatal("subagent correlations survived root and child completion")
	}
}
