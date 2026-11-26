package codex

import (
	"encoding/json"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/jsonrpcutil"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const codexPromptSuggestionPrompt = "Based strictly on the user's request and the completed turn above, predict ONE concise single-line follow-up prompt (2-20 words, matching the user's language and tone) that the user would naturally type next. Do NOT include quotes, prefixes, explanations, generic praise, questions, assistant voice, or unsafe actions. Reply with exact NONE if the next step is unclear or the turn failed."

type pendingPredictionRequest struct {
	CommandID    string
	ThreadID     string
	SourceTurnID string
	Initiator    agentproto.Initiator
}

func (t *Translator) resetPredictionStateOnRestart() {
	t.pendingPrediction = map[string]pendingPredictionRequest{}
	t.activePredictionByThread = map[string]string{}
	t.sampleUnsupported = false
}

func (t *Translator) translatePredictionRequest(command agentproto.Command) ([][]byte, error) {
	threadID := strings.TrimSpace(command.Target.ThreadID)
	sourceTurnID := strings.TrimSpace(command.Target.TurnID)
	if threadID == "" || sourceTurnID == "" || t.sampleUnsupported {
		return nil, nil
	}
	if t.currentThreadID == "" || t.currentThreadID != threadID {
		return nil, nil
	}
	outbound := t.cancelActivePredictionFrames(threadID)

	requestID := t.NextRequest("prediction-sample")
	initiator := agentproto.Initiator{
		Kind:             agentproto.InitiatorRemoteSurface,
		SurfaceSessionID: strings.TrimSpace(choose(command.Origin.Surface, command.Origin.ChatID)),
	}
	if initiator.SurfaceSessionID == "" {
		initiator.Kind = agentproto.InitiatorUnknown
	}
	t.pendingPrediction[requestID] = pendingPredictionRequest{
		CommandID:    command.CommandID,
		ThreadID:     threadID,
		SourceTurnID: sourceTurnID,
		Initiator:    initiator,
	}
	t.activePredictionByThread[threadID] = requestID

	payload := map[string]any{
		"id":     requestID,
		"method": "thread/sample",
		"params": map[string]any{
			"threadId":       threadID,
			"expectedTurnId": sourceTurnID,
			"prompt":         codexPromptSuggestionPrompt,
			"disableMcp":     true,
		},
	}
	frame, err := json.Marshal(payload)
	if err != nil {
		delete(t.pendingPrediction, requestID)
		delete(t.activePredictionByThread, threadID)
		return nil, err
	}
	t.Debugf("translate prediction sample: command=%s request=%s thread=%s turn=%s", command.CommandID, requestID, threadID, sourceTurnID)
	return append(outbound, append(frame, '\n')), nil
}

func (t *Translator) translatePredictionCancel(command agentproto.Command) ([][]byte, error) {
	threadID := strings.TrimSpace(command.Target.ThreadID)
	if threadID == "" {
		threadID = strings.TrimSpace(t.currentThreadID)
	}
	return t.cancelActivePredictionFrames(threadID), nil
}

func (t *Translator) cancelActivePredictionFrames(threadID string) [][]byte {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" || len(t.activePredictionByThread) == 0 {
		return nil
	}
	requestID := strings.TrimSpace(t.activePredictionByThread[threadID])
	if requestID == "" {
		return nil
	}
	delete(t.activePredictionByThread, threadID)
	delete(t.pendingPrediction, requestID)

	cancelID := t.NextRequest("prediction-cancel")
	t.pendingSuppressedResponse[cancelID] = suppressedResponseContext{
		Action:   "thread/sample/cancel",
		ThreadID: threadID,
	}
	payload := map[string]any{
		"id":     cancelID,
		"method": "thread/sample/cancel",
		"params": map[string]any{
			"requestId": requestID,
		},
	}
	frame, err := json.Marshal(payload)
	if err != nil {
		delete(t.pendingSuppressedResponse, cancelID)
		return nil
	}
	t.Debugf("cancel prediction sample: thread=%s originalRequest=%s cancelRequest=%s", threadID, requestID, cancelID)
	return [][]byte{append(frame, '\n')}
}

func (t *Translator) clearActivePredictionForThread(threadID string) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" || len(t.activePredictionByThread) == 0 {
		return
	}
	if reqID := strings.TrimSpace(t.activePredictionByThread[threadID]); reqID != "" {
		delete(t.pendingPrediction, reqID)
	}
	delete(t.activePredictionByThread, threadID)
}

func (t *Translator) observePredictionSampleResponse(requestID string, message map[string]any) (Result, bool) {
	pending, exists := t.pendingPrediction[requestID]
	if !exists {
		return Result{}, false
	}
	delete(t.pendingPrediction, requestID)
	if t.activePredictionByThread[pending.ThreadID] == requestID {
		delete(t.activePredictionByThread, pending.ThreadID)
	}
	if errMsg := jsonrpcutil.ExtractErrorMessage(message); errMsg != "" {
		lower := strings.ToLower(errMsg)
		if strings.Contains(lower, "unknown variant") && strings.Contains(lower, "thread/sample") {
			t.sampleUnsupported = true
		}
		t.Debugf("prediction sample ignored error: request=%s thread=%s turn=%s err=%s", requestID, pending.ThreadID, pending.SourceTurnID, errMsg)
		return Result{Suppress: true}, true
	}

	sourceTurnID := strings.TrimSpace(xutil.FirstNonEmpty(lookupString(message, "result", "sourceTurnId"), pending.SourceTurnID))
	if sourceTurnID == "" || sourceTurnID != pending.SourceTurnID {
		return Result{Suppress: true}, true
	}
	text := agentproto.NormalizePromptSuggestionText(lookupString(message, "result", "text"))
	if text == "" {
		return Result{Suppress: true}, true
	}
	return Result{
		Suppress: true,
		Events: []agentproto.Event{{
			Kind:      agentproto.EventPromptSuggestion,
			CommandID: pending.CommandID,
			ThreadID:  pending.ThreadID,
			TurnID:    sourceTurnID,
			Initiator: pending.Initiator,
			PromptSuggestion: &agentproto.PromptSuggestionEvent{
				SourceTurnID: sourceTurnID,
				Text:         text,
			},
		}},
	}, true
}

func (t *Translator) observeThreadPredictionUpdated(message map[string]any) Result {
	threadID := strings.TrimSpace(lookupString(message, "params", "threadId"))
	sourceTurnID := strings.TrimSpace(lookupString(message, "params", "sourceTurnId"))
	resMap := lookupMap(message, "params", "result")
	if threadID == "" || sourceTurnID == "" || !strings.EqualFold(lookupString(resMap, "type"), "completed") {
		return Result{}
	}
	text := agentproto.NormalizePromptSuggestionText(lookupString(resMap, "text"))
	if text == "" {
		return Result{}
	}
	return Result{
		Events: []agentproto.Event{{
			Kind:     agentproto.EventPromptSuggestion,
			ThreadID: threadID,
			TurnID:   sourceTurnID,
			PromptSuggestion: &agentproto.PromptSuggestionEvent{
				SourceTurnID: sourceTurnID,
				Text:         text,
			},
		}},
	}
}
