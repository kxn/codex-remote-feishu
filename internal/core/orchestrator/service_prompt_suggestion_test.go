package orchestrator

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func setupPromptSuggestionSurface(t *testing.T, instanceID, surfaceID string, backend agentproto.Backend, caps agentproto.Capabilities) (*Service, *state.SurfaceConsoleRecord) {
	t.Helper()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              instanceID,
		DisplayName:             "worker",
		WorkspaceRoot:           "/tmp/work",
		WorkspaceKey:            "/tmp/work",
		ShortName:               "work",
		Backend:                 backend,
		Capabilities:            caps,
		Online:                  true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "main", CWD: "/tmp/work", Loaded: true},
		},
	})
	svc.MaterializeSurface(surfaceID, "gw-1", "chat-1", "user-1")
	if surface := svc.root.Surfaces[surfaceID]; surface != nil {
		surface.Backend = backend
	}
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		GatewayID:        "gw-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       instanceID,
	})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		GatewayID:        "gw-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		ThreadID:         "thread-1",
	})
	return svc, svc.root.Surfaces[surfaceID]
}

func runSingleCompletedTurn(t *testing.T, svc *Service, instanceID, surfaceID, turnID string) []eventcontract.Event {
	t.Helper()
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-user-" + turnID,
		Text:             "hello",
	})
	svc.ApplyAgentEvent(instanceID, agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		ThreadID:  "thread-1",
		TurnID:    turnID,
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: surfaceID},
	})
	svc.ApplyAgentEvent(instanceID, agentproto.Event{
		Kind:     agentproto.EventItemDelta,
		ThreadID: "thread-1",
		TurnID:   turnID,
		ItemID:   "item-" + turnID,
		ItemKind: "agent_message",
		Delta:    "All done.",
	})
	svc.ApplyAgentEvent(instanceID, agentproto.Event{
		Kind:     agentproto.EventItemCompleted,
		ThreadID: "thread-1",
		TurnID:   turnID,
		ItemID:   "item-" + turnID,
		ItemKind: "agent_message",
	})
	return svc.ApplyAgentEvent(instanceID, agentproto.Event{
		Kind:      agentproto.EventTurnCompleted,
		ThreadID:  "thread-1",
		TurnID:    turnID,
		Status:    "completed",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: surfaceID},
	})
}

func TestOrchestratorCodexPromptSuggestionRequestAndEligibility(t *testing.T) {
	svc, surface := setupPromptSuggestionSurface(t, "inst-codex", "surface-1", agentproto.BackendCodex, agentproto.Capabilities{PromptPrediction: true})
	events := runSingleCompletedTurn(t, svc, "inst-codex", "surface-1", "turn-1")

	var foundReq *agentproto.Command
	for _, ev := range events {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandThreadPredictionRequest {
			foundReq = ev.Command
		}
	}
	if foundReq == nil {
		t.Fatalf("expected CommandThreadPredictionRequest after normal Codex completion, got %#v", events)
	}
	if foundReq.Target.ThreadID != "thread-1" || foundReq.Target.TurnID != "turn-1" {
		t.Fatalf("unexpected prediction target: %#v", foundReq.Target)
	}
	if surface.PromptSuggestion == nil || surface.PromptSuggestion.PendingCodexTurn != "turn-1" {
		t.Fatalf("expected pending codex turn recorded on surface, got %#v", surface.PromptSuggestion)
	}

	// OpenCode must not emit prediction requests.
	svcOpenCode, _ := setupPromptSuggestionSurface(t, "inst-oc", "surface-oc", agentproto.BackendOpenCode, agentproto.Capabilities{PromptPrediction: true})
	ocEvents := runSingleCompletedTurn(t, svcOpenCode, "inst-oc", "surface-oc", "turn-1")
	for _, ev := range ocEvents {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandThreadPredictionRequest {
			t.Fatalf("opencode must not emit prediction requests: %#v", ev.Command)
		}
	}

	// Team surfaces must not emit prediction requests.
	svcTeam, _ := setupPromptSuggestionSurface(t, "team-inst-1", "team-surface-1", agentproto.BackendCodex, agentproto.Capabilities{PromptPrediction: true})
	teamEvents := runSingleCompletedTurn(t, svcTeam, "team-inst-1", "team-surface-1", "turn-1")
	for _, ev := range teamEvents {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandThreadPredictionRequest {
			t.Fatalf("team scope must not emit prediction requests: %#v", ev.Command)
		}
	}

	// Interrupted/failed turn must not emit prediction requests.
	svcFail, _ := setupPromptSuggestionSurface(t, "inst-codex-2", "surface-2", agentproto.BackendCodex, agentproto.Capabilities{PromptPrediction: true})
	svcFail.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-1",
		SurfaceSessionID: "surface-2",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-user-fail",
		Text:             "hello",
	})
	svcFail.ApplyAgentEvent("inst-codex-2", agentproto.Event{
		Kind:      agentproto.EventTurnStarted,
		ThreadID:  "thread-1",
		TurnID:    "turn-fail",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-2"},
	})
	failEvents := svcFail.ApplyAgentEvent("inst-codex-2", agentproto.Event{
		Kind:      agentproto.EventTurnCompleted,
		ThreadID:  "thread-1",
		TurnID:    "turn-fail",
		Status:    "interrupted",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-2"},
	})
	for _, ev := range failEvents {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandThreadPredictionRequest {
			t.Fatalf("interrupted turn must not emit prediction requests: %#v", ev.Command)
		}
	}
}

func TestOrchestratorPromptSuggestionBothArrivalOrderingsAndSubmit(t *testing.T) {
	t.Run("anchor before suggestion emits update and submit clears inline", func(t *testing.T) {
		svc, surface := setupPromptSuggestionSurface(t, "inst-claude", "surface-1", agentproto.BackendClaude, agentproto.Capabilities{})
		runSingleCompletedTurn(t, svc, "inst-claude", "surface-1", "turn-1")

		if followup := svc.RecordPromptSuggestionAnchor("surface-1", "inst-claude", "thread-1", "turn-1", "om-final-1"); len(followup) != 0 {
			t.Fatalf("expected no immediate update before suggestion arrives, got %#v", followup)
		}

		events := svc.ApplyAgentEvent("inst-claude", agentproto.Event{
			Kind:     agentproto.EventPromptSuggestion,
			ThreadID: "thread-1",
			TurnID:   "turn-1",
			PromptSuggestion: &agentproto.PromptSuggestionEvent{
				SourceTurnID: "turn-1",
				Text:         "Run go test ./... next",
			},
		})
		if len(events) != 1 || events[0].Kind != eventcontract.KindPromptSuggestionUpdated || events[0].PromptSuggestion == nil {
			t.Fatalf("expected KindPromptSuggestionUpdated, got %#v", events)
		}
		if events[0].PromptSuggestion.MessageID != "om-final-1" || events[0].PromptSuggestion.Text != "Run go test ./... next" || events[0].PromptSuggestion.Editing {
			t.Fatalf("unexpected PromptSuggestionView: %#v", events[0].PromptSuggestion)
		}

		// Edit button toggles inline multiline edit mode without clearing active suggestion.
		editRes := svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionSubmitPromptSuggestion,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			MessageID:        "om-final-1",
			OptionID:         frontstagecontract.PromptSuggestionOptionEdit,
			InstanceID:       "inst-claude",
			ThreadID:         "thread-1",
			TurnID:           "turn-1",
		})
		if len(editRes) != 1 || editRes[0].Kind != eventcontract.KindPromptSuggestionUpdated || !editRes[0].InlineReplaceCurrentCard || editRes[0].PromptSuggestion == nil || !editRes[0].PromptSuggestion.Editing || editRes[0].PromptSuggestion.Clear {
			t.Fatalf("expected inline edit mode event, got %#v", editRes)
		}
		if surface.PromptSuggestion == nil || !surface.PromptSuggestion.Editing {
			t.Fatalf("expected surface.PromptSuggestion.Editing=true, got %#v", surface.PromptSuggestion)
		}

		// Cancel button returns cleanly to preview mode.
		cancelRes := svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionSubmitPromptSuggestion,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			MessageID:        "om-final-1",
			OptionID:         frontstagecontract.PromptSuggestionOptionCancel,
			InstanceID:       "inst-claude",
			ThreadID:         "thread-1",
			TurnID:           "turn-1",
		})
		if len(cancelRes) != 1 || cancelRes[0].Kind != eventcontract.KindPromptSuggestionUpdated || !cancelRes[0].InlineReplaceCurrentCard || cancelRes[0].PromptSuggestion == nil || cancelRes[0].PromptSuggestion.Editing || cancelRes[0].PromptSuggestion.Clear {
			t.Fatalf("expected inline cancel returning to preview mode, got %#v", cancelRes)
		}
		if surface.PromptSuggestion == nil || surface.PromptSuggestion.Editing {
			t.Fatalf("expected surface.PromptSuggestion.Editing=false, got %#v", surface.PromptSuggestion)
		}

		// Re-enter edit mode and verify explicit empty clearing keeps PromptSuggestion intact in edit mode.
		svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionSubmitPromptSuggestion,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			MessageID:        "om-final-1",
			OptionID:         frontstagecontract.PromptSuggestionOptionEdit,
			InstanceID:       "inst-claude",
			ThreadID:         "thread-1",
			TurnID:           "turn-1",
		})
		emptyRes := svc.ApplySurfaceAction(control.Action{
			Kind:                         control.ActionSubmitPromptSuggestion,
			GatewayID:                    "gw-1",
			SurfaceSessionID:             "surface-1",
			ChatID:                       "chat-1",
			ActorUserID:                  "user-1",
			MessageID:                    "om-final-1",
			OptionID:                     frontstagecontract.PromptSuggestionOptionSubmitEdit,
			InstanceID:                   "inst-claude",
			ThreadID:                     "thread-1",
			TurnID:                       "turn-1",
			Text:                         "",
			PromptSuggestionInputPresent: true,
		})
		if len(emptyRes) != 1 || emptyRes[0].Kind != eventcontract.KindNotice || emptyRes[0].Notice.Code != "prompt_suggestion_empty" {
			t.Fatalf("expected prompt_suggestion_empty notice, got %#v", emptyRes)
		}
		if surface.PromptSuggestion == nil || surface.PromptSuggestion.Submitted || !surface.PromptSuggestion.Editing {
			t.Fatalf("empty submit must preserve active PromptSuggestion in editing mode, got %#v", surface.PromptSuggestion)
		}

		// Valid edited submit emits inline replace clear event + dispatches edited text.
		submitRes := svc.ApplySurfaceAction(control.Action{
			Kind:                         control.ActionSubmitPromptSuggestion,
			GatewayID:                    "gw-1",
			SurfaceSessionID:             "surface-1",
			ChatID:                       "chat-1",
			ActorUserID:                  "user-1",
			MessageID:                    "om-final-1",
			OptionID:                     frontstagecontract.PromptSuggestionOptionSubmitEdit,
			InstanceID:                   "inst-claude",
			ThreadID:                     "thread-1",
			TurnID:                       "turn-1",
			Text:                         "Run focused tests only",
			PromptSuggestionInputPresent: true,
		})
		if len(submitRes) < 2 {
			t.Fatalf("expected clear event + prompt dispatch events, got %#v", submitRes)
		}
		if submitRes[0].Kind != eventcontract.KindPromptSuggestionUpdated || !submitRes[0].InlineReplaceCurrentCard || submitRes[0].PromptSuggestion == nil || !submitRes[0].PromptSuggestion.Clear || submitRes[0].PromptSuggestion.SubmittedText != "Run focused tests only" {
			t.Fatalf("unexpected inline clear event: %#v", submitRes[0])
		}
		var dispatchedText string
		for _, ev := range submitRes[1:] {
			if ev.Command != nil && ev.Command.Kind == agentproto.CommandPromptSend && len(ev.Command.Prompt.Inputs) > 0 {
				dispatchedText = ev.Command.Prompt.Inputs[0].Text
			}
		}
		if dispatchedText != "Run focused tests only" {
			t.Fatalf("expected dispatched CommandPromptSend text, got %q in %#v", dispatchedText, submitRes[1:])
		}
		if surface.PromptSuggestion != nil {
			t.Fatalf("expected PromptSuggestion cleared after submit, got %#v", surface.PromptSuggestion)
		}

		// Re-submitting same card is rejected as stale.
		staleRes := svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionSubmitPromptSuggestion,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			MessageID:        "om-final-1",
			InstanceID:       "inst-claude",
			ThreadID:         "thread-1",
			TurnID:           "turn-1",
		})
		if len(staleRes) != 1 || staleRes[0].Kind != eventcontract.KindNotice || staleRes[0].Notice.Code != "prompt_suggestion_stale" {
			t.Fatalf("expected prompt_suggestion_stale notice, got %#v", staleRes)
		}
	})

	t.Run("suggestion before anchor emits update when anchor recorded", func(t *testing.T) {
		svc, _ := setupPromptSuggestionSurface(t, "inst-claude", "surface-1", agentproto.BackendClaude, agentproto.Capabilities{})
		runSingleCompletedTurn(t, svc, "inst-claude", "surface-1", "turn-1")

		events := svc.ApplyAgentEvent("inst-claude", agentproto.Event{
			Kind:     agentproto.EventPromptSuggestion,
			ThreadID: "thread-1",
			TurnID:   "turn-1",
			PromptSuggestion: &agentproto.PromptSuggestionEvent{
				SourceTurnID: "turn-1",
				Text:         "Check git diff",
			},
		})
		if len(events) != 0 {
			t.Fatalf("expected buffered suggestion before anchor to emit nothing yet, got %#v", events)
		}

		followup := svc.RecordPromptSuggestionAnchor("surface-1", "inst-claude", "thread-1", "turn-1", "om-final-late")
		if len(followup) != 1 || followup[0].Kind != eventcontract.KindPromptSuggestionUpdated || followup[0].PromptSuggestion == nil {
			t.Fatalf("expected RecordPromptSuggestionAnchor to flush buffered suggestion, got %#v", followup)
		}
		if followup[0].PromptSuggestion.MessageID != "om-final-late" || followup[0].PromptSuggestion.Text != "Check git diff" {
			t.Fatalf("unexpected flushed suggestion: %#v", followup[0].PromptSuggestion)
		}
	})

	t.Run("direct send button dispatches suggestion without opening edit form", func(t *testing.T) {
		svc, surface := setupPromptSuggestionSurface(t, "inst-claude", "surface-1", agentproto.BackendClaude, agentproto.Capabilities{})
		runSingleCompletedTurn(t, svc, "inst-claude", "surface-1", "turn-1")
		svc.RecordPromptSuggestionAnchor("surface-1", "inst-claude", "thread-1", "turn-1", "om-final-direct")
		svc.ApplyAgentEvent("inst-claude", agentproto.Event{
			Kind:     agentproto.EventPromptSuggestion,
			ThreadID: "thread-1",
			TurnID:   "turn-1",
			PromptSuggestion: &agentproto.PromptSuggestionEvent{
				SourceTurnID: "turn-1",
				Text:         "Run linter now",
			},
		})

		directRes := svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionSubmitPromptSuggestion,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			MessageID:        "om-final-direct",
			OptionID:         frontstagecontract.PromptSuggestionOptionSend,
			InstanceID:       "inst-claude",
			ThreadID:         "thread-1",
			TurnID:           "turn-1",
		})
		if len(directRes) < 2 || directRes[0].Kind != eventcontract.KindPromptSuggestionUpdated || !directRes[0].InlineReplaceCurrentCard || !directRes[0].PromptSuggestion.Clear || directRes[0].PromptSuggestion.SubmittedText != "Run linter now" {
			t.Fatalf("unexpected direct send result: %#v", directRes)
		}
		var dispatchedText string
		for _, ev := range directRes[1:] {
			if ev.Command != nil && ev.Command.Kind == agentproto.CommandPromptSend && len(ev.Command.Prompt.Inputs) > 0 {
				dispatchedText = ev.Command.Prompt.Inputs[0].Text
			}
		}
		if dispatchedText != "Run linter now" || surface.PromptSuggestion != nil {
			t.Fatalf("expected direct send to dispatch 'Run linter now' and clear record, got %q record=%#v", dispatchedText, surface.PromptSuggestion)
		}
	})
}

func TestOrchestratorPromptSuggestionInvalidationAndCancel(t *testing.T) {
	triggerWithSuggestion := func(t *testing.T, withActiveText bool) (*Service, *state.SurfaceConsoleRecord) {
		t.Helper()
		svc, surface := setupPromptSuggestionSurface(t, "inst-codex", "surface-1", agentproto.BackendCodex, agentproto.Capabilities{PromptPrediction: true})
		runSingleCompletedTurn(t, svc, "inst-codex", "surface-1", "turn-1")
		svc.RecordPromptSuggestionAnchor("surface-1", "inst-codex", "thread-1", "turn-1", "om-final-1")
		if withActiveText {
			svc.ApplyAgentEvent("inst-codex", agentproto.Event{
				Kind:      agentproto.EventPromptSuggestion,
				ThreadID:  "thread-1",
				TurnID:    "turn-1",
				Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
				PromptSuggestion: &agentproto.PromptSuggestionEvent{
					SourceTurnID: "turn-1",
					Text:         "Next step",
				},
			})
		}
		return svc, surface
	}

	assertClearsRenderedSuggestion := func(t *testing.T, events []eventcontract.Event) {
		t.Helper()
		for _, ev := range events {
			if ev.Kind == eventcontract.KindPromptSuggestionUpdated && ev.PromptSuggestion != nil && ev.PromptSuggestion.Clear && ev.PromptSuggestion.MessageID == "om-final-1" {
				return
			}
		}
		t.Fatalf("expected clear KindPromptSuggestionUpdated event, got %#v", events)
	}

	assertEmitsPredictionCancel := func(t *testing.T, events []eventcontract.Event) {
		t.Helper()
		for _, ev := range events {
			if ev.Command != nil && ev.Command.Kind == agentproto.CommandThreadPredictionCancel {
				return
			}
		}
		t.Fatalf("expected CommandThreadPredictionCancel event, got %#v", events)
	}

	t.Run("manual text clears suggestion and cancels pending codex prediction", func(t *testing.T) {
		svc, _ := triggerWithSuggestion(t, false)
		events := svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionTextMessage,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			MessageID:        "om-user-2",
			Text:             "manual text",
		})
		assertEmitsPredictionCancel(t, events)

		svc2, _ := triggerWithSuggestion(t, true)
		events2 := svc2.ApplySurfaceAction(control.Action{
			Kind:             control.ActionTextMessage,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			MessageID:        "om-user-3",
			Text:             "manual text",
		})
		assertClearsRenderedSuggestion(t, events2)
	})

	t.Run("stop, new, detach clear suggestion", func(t *testing.T) {
		svcStop, surfaceStop := triggerWithSuggestion(t, true)
		stopEvents := svcStop.ApplySurfaceAction(control.Action{
			Kind:             control.ActionStop,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
		})
		assertClearsRenderedSuggestion(t, stopEvents)
		if surfaceStop.PromptSuggestion != nil {
			t.Fatalf("expected /stop to clear PromptSuggestion")
		}

		svcNew, _ := triggerWithSuggestion(t, true)
		newEvents := svcNew.ApplySurfaceAction(control.Action{
			Kind:             control.ActionNewThread,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
		})
		assertClearsRenderedSuggestion(t, newEvents)

		svcDetach, _ := triggerWithSuggestion(t, true)
		detachEvents := svcDetach.ApplySurfaceAction(control.Action{
			Kind:             control.ActionDetach,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
		})
		assertClearsRenderedSuggestion(t, detachEvents)

		svcImg, _ := triggerWithSuggestion(t, true)
		imgEvents := svcImg.ApplySurfaceAction(control.Action{
			Kind:             control.ActionImageMessage,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			MessageID:        "om-img-1",
			LocalPath:        "/tmp/img.png",
		})
		assertClearsRenderedSuggestion(t, imgEvents)

		svcFile, _ := triggerWithSuggestion(t, true)
		fileEvents := svcFile.ApplySurfaceAction(control.Action{
			Kind:             control.ActionFileMessage,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			MessageID:        "om-file-1",
			LocalPath:        "/tmp/doc.txt",
			FileName:         "doc.txt",
		})
		assertClearsRenderedSuggestion(t, fileEvents)

		svcUse, _ := triggerWithSuggestion(t, true)
		if inst := svcUse.root.Instances["inst-codex"]; inst != nil {
			inst.Threads["thread-2"] = &state.ThreadRecord{ThreadID: "thread-2", Name: "other", CWD: "/tmp/work", Loaded: true}
		}
		useEvents := svcUse.ApplySurfaceAction(control.Action{
			Kind:             control.ActionUseThread,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ThreadID:         "thread-2",
		})
		assertClearsRenderedSuggestion(t, useEvents)

		svcCompact, _ := triggerWithSuggestion(t, true)
		compactEvents := svcCompact.ApplySurfaceAction(control.Action{
			Kind:             control.ActionCompact,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			MessageID:        "om-compact-1",
		})
		assertClearsRenderedSuggestion(t, compactEvents)

		svcDisc, _ := triggerWithSuggestion(t, true)
		discEvents := svcDisc.ApplyInstanceDisconnected("inst-codex")
		assertClearsRenderedSuggestion(t, discEvents)
	})
}
