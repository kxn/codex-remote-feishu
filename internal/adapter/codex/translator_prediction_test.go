package codex

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestCodexTranslatorPredictionSampleAndResponse(t *testing.T) {
	tr := NewTranslator("inst-1")
	tr.ObserveClient([]byte(`{"method":"turn/start","params":{"threadId":"thread-1"}}`))

	frames, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "cmd-pred-1",
		Kind:      agentproto.CommandThreadPredictionRequest,
		Origin:    agentproto.Origin{Surface: "surface-1"},
		Target:    agentproto.Target{ThreadID: "thread-1", TurnID: "turn-1"},
	})
	if err != nil {
		t.Fatalf("TranslateCommand prediction request: %v", err)
	}
	if len(frames) != 1 {
		t.Fatalf("expected 1 frame, got %d", len(frames))
	}

	var req map[string]any
	if err := json.Unmarshal(frames[0], &req); err != nil {
		t.Fatalf("unmarshal request: %v", err)
	}
	if req["method"] != "thread/sample" {
		t.Fatalf("method = %v, want thread/sample", req["method"])
	}
	params, _ := req["params"].(map[string]any)
	if params["threadId"] != "thread-1" || params["expectedTurnId"] != "turn-1" || params["disableMcp"] != true {
		t.Fatalf("unexpected params: %#v", params)
	}

	reqID, _ := req["id"].(string)
	respBytes, _ := json.Marshal(map[string]any{
		"id": reqID,
		"result": map[string]any{
			"sourceTurnId": "turn-1",
			"text":         "Run go test on package",
		},
	})
	res, err := tr.ObserveServer(respBytes)
	if err != nil {
		t.Fatalf("ObserveServer prediction response: %v", err)
	}
	if !res.Suppress {
		t.Fatal("expected thread/sample response to be suppressed from client")
	}
	if len(res.Events) != 1 || res.Events[0].Kind != agentproto.EventPromptSuggestion {
		t.Fatalf("expected EventPromptSuggestion, got %#v", res.Events)
	}
	ev := res.Events[0]
	if ev.Initiator.SurfaceSessionID != "surface-1" || ev.ThreadID != "thread-1" || ev.TurnID != "turn-1" {
		t.Fatalf("unexpected suggestion event envelope: %#v", ev)
	}
	if ev.PromptSuggestion == nil || ev.PromptSuggestion.Text != "Run go test on package" {
		t.Fatalf("unexpected suggestion payload: %#v", ev.PromptSuggestion)
	}
}

func TestCodexTranslatorPredictionUnsupportedLatchesAndCancels(t *testing.T) {
	t.Run("unknown variant thread/sample latches unsupported", func(t *testing.T) {
		tr := NewTranslator("inst-1")
		tr.ObserveClient([]byte(`{"method":"turn/start","params":{"threadId":"thread-1"}}`))

		frames, err := tr.TranslateCommand(agentproto.Command{
			CommandID: "cmd-pred-1",
			Kind:      agentproto.CommandThreadPredictionRequest,
			Target:    agentproto.Target{ThreadID: "thread-1", TurnID: "turn-1"},
		})
		if err != nil || len(frames) != 1 {
			t.Fatalf("TranslateCommand: frames=%d err=%v", len(frames), err)
		}
		var req map[string]any
		_ = json.Unmarshal(frames[0], &req)
		reqID, _ := req["id"].(string)

		errResp, _ := json.Marshal(map[string]any{
			"id": reqID,
			"error": map[string]any{
				"code":    -32601,
				"message": "unknown variant `thread/sample`, expected one of ...",
			},
		})
		res, err := tr.ObserveServer(errResp)
		if err != nil {
			t.Fatalf("ObserveServer error response: %v", err)
		}
		if !res.Suppress || len(res.Events) != 0 {
			t.Fatalf("expected suppressed empty result, got %#v", res)
		}

		nextFrames, err := tr.TranslateCommand(agentproto.Command{
			CommandID: "cmd-pred-2",
			Kind:      agentproto.CommandThreadPredictionRequest,
			Target:    agentproto.Target{ThreadID: "thread-1", TurnID: "turn-2"},
		})
		if err != nil {
			t.Fatalf("second TranslateCommand: %v", err)
		}
		if len(nextFrames) != 0 {
			t.Fatalf("expected zero frames after sampleUnsupported latched, got %d", len(nextFrames))
		}
	})

	t.Run("cancel command and new prompt send emit thread/sample/cancel", func(t *testing.T) {
		tr := NewTranslator("inst-1")
		tr.ObserveClient([]byte(`{"method":"turn/start","params":{"threadId":"thread-1"}}`))

		frames, err := tr.TranslateCommand(agentproto.Command{
			CommandID: "cmd-pred-1",
			Kind:      agentproto.CommandThreadPredictionRequest,
			Target:    agentproto.Target{ThreadID: "thread-1", TurnID: "turn-1"},
		})
		if err != nil || len(frames) != 1 {
			t.Fatalf("TranslateCommand: frames=%d err=%v", len(frames), err)
		}
		var req map[string]any
		_ = json.Unmarshal(frames[0], &req)
		reqID, _ := req["id"].(string)

		cancelFrames, err := tr.TranslateCommand(agentproto.Command{
			CommandID: "cmd-cancel-1",
			Kind:      agentproto.CommandThreadPredictionCancel,
			Target:    agentproto.Target{ThreadID: "thread-1", TurnID: "turn-1"},
		})
		if err != nil || len(cancelFrames) != 1 {
			t.Fatalf("TranslateCommand cancel: frames=%d err=%v", len(cancelFrames), err)
		}
		var cancelReq map[string]any
		_ = json.Unmarshal(cancelFrames[0], &cancelReq)
		if cancelReq["method"] != "thread/sample/cancel" {
			t.Fatalf("cancel method = %v, want thread/sample/cancel", cancelReq["method"])
		}
		cancelParams, _ := cancelReq["params"].(map[string]any)
		if cancelParams["requestId"] != reqID {
			t.Fatalf("cancel requestId = %v, want %q", cancelParams["requestId"], reqID)
		}

		frames2, err := tr.TranslateCommand(agentproto.Command{
			CommandID: "cmd-pred-2",
			Kind:      agentproto.CommandThreadPredictionRequest,
			Target:    agentproto.Target{ThreadID: "thread-1", TurnID: "turn-2"},
		})
		if err != nil || len(frames2) != 1 {
			t.Fatalf("TranslateCommand second request: frames=%d err=%v", len(frames2), err)
		}
		var req2 map[string]any
		_ = json.Unmarshal(frames2[0], &req2)
		reqID2, _ := req2["id"].(string)

		sendFrames, err := tr.TranslateCommand(agentproto.Command{
			CommandID: "cmd-send-1",
			Kind:      agentproto.CommandPromptSend,
			Target:    agentproto.Target{ExecutionMode: agentproto.PromptExecutionModeResumeExisting, ThreadID: "thread-1", CWD: "/tmp/work"},
			Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "manual prompt"}}},
		})
		if err != nil || len(sendFrames) < 2 {
			t.Fatalf("TranslateCommand PromptSend: frames=%d err=%v", len(sendFrames), err)
		}
		firstRaw := string(sendFrames[0])
		if !strings.Contains(firstRaw, "thread/sample/cancel") || !strings.Contains(firstRaw, reqID2) {
			t.Fatalf("expected PromptSend to prepend thread/sample/cancel for %s, got %s", reqID2, firstRaw)
		}
	})
}

func TestCodexTranslatorPassiveThreadPredictionUpdated(t *testing.T) {
	tr := NewTranslator("inst-1")

	res, err := tr.ObserveServer([]byte(`{
		"method":"thread/prediction/updated",
		"params":{
			"threadId":"thread-1",
			"sourceTurnId":"turn-9",
			"result":{"type":"completed","text":"Inspect failing test logs"}
		}
	}`))
	if err != nil {
		t.Fatalf("ObserveServer notification: %v", err)
	}
	if len(res.Events) != 1 || res.Events[0].Kind != agentproto.EventPromptSuggestion {
		t.Fatalf("expected passive EventPromptSuggestion, got %#v", res.Events)
	}
	if res.Events[0].PromptSuggestion == nil || res.Events[0].PromptSuggestion.Text != "Inspect failing test logs" {
		t.Fatalf("unexpected passive suggestion: %#v", res.Events[0].PromptSuggestion)
	}

	ignored, err := tr.ObserveServer([]byte(`{
		"method":"thread/prediction/updated",
		"params":{
			"threadId":"thread-1",
			"sourceTurnId":"turn-10",
			"result":{"type":"cancelled","text":"NONE"}
		}
	}`))
	if err != nil || len(ignored.Events) != 0 {
		t.Fatalf("expected non-completed passive notification to be ignored, got %#v err=%v", ignored.Events, err)
	}
}
