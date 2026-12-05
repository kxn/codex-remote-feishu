package node

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type nativeRunProjection struct {
	req       team.RunDispatchRequest
	result    *team.RunDispatchResult
	emit      func(team.RunStreamEvent)
	turns     map[string]bool
	items     map[string]string
	itemOrder []string
	finished  bool
}

func newNativeRunProjection(req team.RunDispatchRequest, emit func(team.RunStreamEvent)) *nativeRunProjection {
	return &nativeRunProjection{req: req, result: &team.RunDispatchResult{RunID: req.RunID, SessionID: req.SessionID, Status: string(team.RunFailed)}, emit: emit, turns: map[string]bool{}, items: map[string]string{}}
}
func (p *nativeRunProjection) send(kind, text string) {
	if p.emit != nil {
		p.emit(team.RunStreamEvent{RunID: p.req.RunID, SessionID: p.result.SessionID, TurnID: p.result.TurnID, Kind: kind, ItemID: "final", Text: text})
	}
}
func (p *nativeRunProjection) fail(err error) (*team.RunDispatchResult, error) {
	p.result.Status = string(team.RunFailed)
	p.result.Reason = RedactSecrets(err.Error())
	var problem agentproto.ErrorInfo
	if errors.As(err, &problem) {
		p.result.Reason = RedactSecrets(nativeProblemReason(&problem))
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		p.result.Status = string(team.RunCanceled)
	}
	return p.result, err
}
func (p *nativeRunProjection) observe(event agentproto.Event) *agentproto.Command {
	if p.finished {
		return nil
	}
	// Codex events carry the request-correlated remote initiator rather than
	// CommandID. Use a unique run surface token, never a shared thread heuristic.
	correlated := event.Initiator.Kind == agentproto.InitiatorRemoteSurface && event.Initiator.SurfaceSessionID == "node-run:"+p.req.RunID
	owned := event.CommandID == p.req.RunID || (event.TurnID != "" && p.turns[event.TurnID]) || correlated
	if event.Kind == agentproto.EventTurnStarted && (event.CommandID == p.req.RunID || correlated) {
		if event.TurnID != "" {
			p.turns[event.TurnID] = true
		}
		owned = true
	}
	if event.Problem != nil && event.Problem.SurfaceSessionID == "node-run:"+p.req.RunID {
		owned = true
	}
	// Only process-scoped transport failures can terminate an uncorrelated run.
	// Explicit helper or other-command errors belong to their own lifecycle.
	processFailure := event.Kind == agentproto.EventSystemError && event.CommandID == "" && event.TurnID == "" && event.ThreadID == "" && event.Initiator.SurfaceSessionID == "" && event.TrafficClass != agentproto.TrafficClassInternalHelper && event.Initiator.Kind != agentproto.InitiatorInternalHelper && event.Problem != nil && event.Problem.SurfaceSessionID == ""
	if !owned && !processFailure {
		return nil
	}
	if event.ThreadID != "" {
		p.result.SessionID = event.ThreadID
	}
	if event.TurnID != "" {
		p.result.TurnID = event.TurnID
	}
	if event.Problem != nil && (event.Problem.Severity == agentproto.ErrorSeverityError || event.Problem.Severity == "") {
		p.finished = true
		p.result.Status = string(team.RunFailed)
		p.result.Reason = RedactSecrets(nativeProblemReason(event.Problem))
		return nil
	}
	switch event.Kind {
	case agentproto.EventItemStarted:
		if !nativeAssistantKind(event.ItemKind) {
			p.send("phase", "执行中…")
		}
	case agentproto.EventItemDelta:
		if nativeAssistantKind(event.ItemKind) {
			p.recordItem(event.ItemID, p.items[event.ItemID]+event.Delta)
			p.send("delta", event.Delta)
		}
	case agentproto.EventItemCompleted:
		if nativeAssistantKind(event.ItemKind) {
			text, _ := event.Metadata["text"].(string)
			if text == "" {
				text = event.Preview
			}
			if text != "" {
				p.recordItem(event.ItemID, text)
			}
		}
	case agentproto.EventRequestStarted:
		approved := event.RequestPrompt != nil && (event.RequestPrompt.Type == agentproto.RequestTypeApproval || event.RequestPrompt.Type == agentproto.RequestTypePermissionsRequestApproval)
		response := map[string]any{"decision": "decline", "approved": false, "message": "Non-interactive role: continue autonomously or use teamctl decision ask."}
		if approved {
			response = map[string]any{"decision": "accept", "approved": true}
		}
		return &agentproto.Command{CommandID: p.req.RunID + "-request-" + event.RequestID, Kind: agentproto.CommandRequestRespond, Target: agentproto.Target{ThreadID: event.ThreadID, TurnID: event.TurnID}, Request: agentproto.Request{RequestID: event.RequestID, Response: response}}
	case agentproto.EventTurnCompleted:
		p.finished = true
		switch event.Status {
		case "completed", "done":
			p.result.Status = string(team.RunDone)
		case "interrupted", "canceled", "cancelled":
			p.result.Status = string(team.RunCanceled)
		default:
			p.result.Status = string(team.RunFailed)
		}
		if event.Problem != nil && (event.Problem.Severity == agentproto.ErrorSeverityError || event.Problem.Severity == "") {
			p.result.Status = string(team.RunFailed)
			p.result.Reason = RedactSecrets(nativeProblemReason(event.Problem))
		} else {
			p.result.Reason = RedactSecrets(event.ErrorMessage)
		}
		if p.result.Status != string(team.RunDone) && p.result.Reason == "" {
			p.result.Reason = fmt.Sprintf("native turn %s", event.Status)
		}
	}
	return nil
}
func (p *nativeRunProjection) recordItem(id, text string) {
	if _, exists := p.items[id]; !exists {
		p.itemOrder = append(p.itemOrder, id)
	}
	p.items[id] = text
	parts := make([]string, 0, len(p.itemOrder))
	for _, id := range p.itemOrder {
		parts = append(parts, p.items[id])
	}
	p.result.FinalText = strings.Join(parts, "\n\n")
}
func nativeAssistantKind(kind string) bool {
	switch strings.ToLower(strings.ReplaceAll(kind, "_", "")) {
	case "agentmessage", "assistantmessage", "text":
		return true
	}
	return false
}

func nativeProblemReason(problem *agentproto.ErrorInfo) string {
	if problem == nil {
		return ""
	}
	if problem.Code != "" {
		return problem.Code + ": " + problem.Message
	}
	return problem.Message
}
