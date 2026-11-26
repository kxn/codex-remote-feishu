package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func setupDaemonPromptSuggestionApp(t *testing.T, backend agentproto.Backend) (*App, *messageIDAssigningGateway, *[]agentproto.Command, *sync.Mutex) {
	t.Helper()
	gateway := &messageIDAssigningGateway{notify: make(chan struct{}, 32)}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{})

	var sentMu sync.Mutex
	var sentCommands []agentproto.Command
	app.sendAgentCommand = func(_ string, cmd agentproto.Command) error {
		sentMu.Lock()
		sentCommands = append(sentCommands, cmd)
		sentMu.Unlock()
		return nil
	}

	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-1",
		DisplayName:             "worker",
		WorkspaceRoot:           "/tmp/work",
		WorkspaceKey:            "/tmp/work",
		ShortName:               "work",
		Backend:                 backend,
		Capabilities:            agentproto.Capabilities{PromptPrediction: backend == agentproto.BackendCodex},
		Online:                  true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "main", CWD: "/tmp/work", Loaded: true},
		},
	})
	materializeAttachedSurfaceForFinalCardTest(app, "surface-1", "gw-1", "oc_chat_1", "ou_user_1", "inst-1", "/tmp/work")
	for _, s := range app.service.Surfaces() {
		if s != nil && s.SurfaceSessionID == "surface-1" {
			s.Backend = backend
		}
	}
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		GatewayID:        "gw-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "oc_chat_1",
		ActorUserID:      "ou_user_1",
		ThreadID:         "thread-1",
	})
	return app, gateway, &sentCommands, &sentMu
}

func cardPayloadJSON(t *testing.T, op feishu.Operation) string {
	t.Helper()
	b, err := json.Marshal(op.CardElements)
	if err != nil {
		t.Fatalf("marshal CardElements: %v", err)
	}
	return string(b)
}

func TestDaemonPromptSuggestionSplitBottomPatchAndInlineSubmit(t *testing.T) {
	app, gateway, sentCommands, sentMu := setupDaemonPromptSuggestionApp(t, agentproto.BackendClaude)

	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "oc_chat_1",
		ActorUserID:      "ou_user_1",
		MessageID:        "om-user-1",
		Text:             "summarize changes",
	})
	app.onEvents(context.Background(), "inst-1", []agentproto.Event{{
		Kind:      agentproto.EventTurnStarted,
		ThreadID:  "thread-1",
		TurnID:    "turn-1",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
	}})

	// Long markdown forces multi-card split across >= 2 OperationSendCard messages.
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&sb, "## Section %d\n\n%s\n\n", i+1, strings.Repeat("Detailed technical prose for card splitting test. ", 10))
	}
	app.onEvents(context.Background(), "inst-1", []agentproto.Event{
		{
			Kind:     agentproto.EventItemDelta,
			ThreadID: "thread-1",
			TurnID:   "turn-1",
			ItemID:   "item-1",
			ItemKind: "agent_message",
			Delta:    sb.String(),
		},
		{
			Kind:     agentproto.EventItemCompleted,
			ThreadID: "thread-1",
			TurnID:   "turn-1",
			ItemID:   "item-1",
			ItemKind: "agent_message",
		},
	})
	app.onEvents(context.Background(), "inst-1", []agentproto.Event{{
		Kind:      agentproto.EventTurnCompleted,
		ThreadID:  "thread-1",
		TurnID:    "turn-1",
		Status:    "completed",
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
	}})

	opsAfterFinal := gateway.snapshotOperations()
	var sendCards []feishu.Operation
	for _, op := range opsAfterFinal {
		if op.Kind == feishu.OperationSendCard {
			sendCards = append(sendCards, op)
		}
	}
	if len(sendCards) < 2 {
		t.Fatalf("expected final reply to split into >= 2 send_card ops, got %d", len(sendCards))
	}
	bottomCardID := sendCards[len(sendCards)-1].MessageID

	// Suggestion arrives and must patch ONLY the bottom-most card!
	app.onEvents(context.Background(), "inst-1", []agentproto.Event{{
		Kind:     agentproto.EventPromptSuggestion,
		ThreadID: "thread-1",
		TurnID:   "turn-1",
		PromptSuggestion: &agentproto.PromptSuggestionEvent{
			SourceTurnID: "turn-1",
			Text:         "Verify edge cases",
		},
	}})

	opsAfterSuggest := gateway.snapshotOperations()
	var patched []feishu.Operation
	for _, op := range opsAfterSuggest[len(opsAfterFinal):] {
		if op.Kind == feishu.OperationUpdateCard {
			patched = append(patched, op)
		}
	}
	if len(patched) != 1 || patched[0].MessageID != bottomCardID {
		t.Fatalf("expected single OperationUpdateCard on bottom card %q, got %#v", bottomCardID, patched)
	}
	previewJSON := cardPayloadJSON(t, patched[0])
	if !strings.Contains(previewJSON, "下一步建议") ||
		!strings.Contains(previewJSON, "Verify edge cases") ||
		!strings.Contains(previewJSON, "直接发送") ||
		!strings.Contains(previewJSON, "编辑后发送") ||
		strings.Contains(previewJSON, `"tag":"form"`) {
		t.Fatalf("expected preview mode (heading + plain text + direct/edit buttons) in patched card elements, got %s", previewJSON)
	}

	// Clicking "编辑后发送" switches card synchronously to multiline edit form.
	editResult := app.HandleGatewayAction(context.Background(), control.Action{
		Kind:             control.ActionSubmitPromptSuggestion,
		GatewayID:        "gw-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "oc_chat_1",
		ActorUserID:      "ou_user_1",
		MessageID:        bottomCardID,
		OptionID:         frontstagecontract.PromptSuggestionOptionEdit,
		InstanceID:       "inst-1",
		ThreadID:         "thread-1",
		TurnID:           "turn-1",
		Inbound: &control.ActionInboundMeta{
			CardCallback:          true,
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if editResult == nil || editResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected synchronous ReplaceCurrentCard for edit toggle, got %#v", editResult)
	}
	editJSON := cardPayloadJSON(t, *editResult.ReplaceCurrentCard)
	if !strings.Contains(editJSON, `"tag":"form"`) ||
		!strings.Contains(editJSON, `"multiline_text"`) ||
		!strings.Contains(editJSON, `"发送"`) ||
		!strings.Contains(editJSON, `"取消"`) {
		t.Fatalf("expected multiline edit form in ReplaceCurrentCard, got %s", editJSON)
	}

	// Clicking "取消" switches card synchronously back to preview mode.
	cancelResult := app.HandleGatewayAction(context.Background(), control.Action{
		Kind:             control.ActionSubmitPromptSuggestion,
		GatewayID:        "gw-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "oc_chat_1",
		ActorUserID:      "ou_user_1",
		MessageID:        bottomCardID,
		OptionID:         frontstagecontract.PromptSuggestionOptionCancel,
		InstanceID:       "inst-1",
		ThreadID:         "thread-1",
		TurnID:           "turn-1",
		Inbound: &control.ActionInboundMeta{
			CardCallback:          true,
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if cancelResult == nil || cancelResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected synchronous ReplaceCurrentCard for cancel toggle, got %#v", cancelResult)
	}
	cancelJSON := cardPayloadJSON(t, *cancelResult.ReplaceCurrentCard)
	if strings.Contains(cancelJSON, `"tag":"form"`) || !strings.Contains(cancelJSON, "直接发送") || !strings.Contains(cancelJSON, "编辑后发送") {
		t.Fatalf("expected cancel to return to preview mode, got %s", cancelJSON)
	}

	// Re-open edit form, test explicit empty clearing keeps reply card intact, then submit edited text.
	_ = app.HandleGatewayAction(context.Background(), control.Action{
		Kind:             control.ActionSubmitPromptSuggestion,
		GatewayID:        "gw-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "oc_chat_1",
		ActorUserID:      "ou_user_1",
		MessageID:        bottomCardID,
		OptionID:         frontstagecontract.PromptSuggestionOptionEdit,
		InstanceID:       "inst-1",
		ThreadID:         "thread-1",
		TurnID:           "turn-1",
		Inbound: &control.ActionInboundMeta{
			CardCallback:          true,
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	// Explicit empty clearing must keep reply card unreplaced (ReplaceCurrentCard == nil).
	emptyResult := app.HandleGatewayAction(context.Background(), control.Action{
		Kind:                         control.ActionSubmitPromptSuggestion,
		GatewayID:                    "gw-1",
		SurfaceSessionID:             "surface-1",
		ChatID:                       "oc_chat_1",
		ActorUserID:                  "ou_user_1",
		MessageID:                    bottomCardID,
		OptionID:                     frontstagecontract.PromptSuggestionOptionSubmitEdit,
		InstanceID:                   "inst-1",
		ThreadID:                     "thread-1",
		TurnID:                       "turn-1",
		Text:                         "",
		PromptSuggestionInputPresent: true,
		Inbound: &control.ActionInboundMeta{
			CardCallback:          true,
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if emptyResult != nil && emptyResult.ReplaceCurrentCard != nil {
		t.Fatalf("empty submission must NOT replace the final reply card, got %#v", emptyResult.ReplaceCurrentCard)
	}

	// Valid edited submission removes the form synchronously via ReplaceCurrentCard and dispatches prompt.
	beforeCmdCount := 0
	sentMu.Lock()
	beforeCmdCount = len(*sentCommands)
	sentMu.Unlock()

	submitResult := app.HandleGatewayAction(context.Background(), control.Action{
		Kind:                         control.ActionSubmitPromptSuggestion,
		GatewayID:                    "gw-1",
		SurfaceSessionID:             "surface-1",
		ChatID:                       "oc_chat_1",
		ActorUserID:                  "ou_user_1",
		MessageID:                    bottomCardID,
		OptionID:                     frontstagecontract.PromptSuggestionOptionSubmitEdit,
		InstanceID:                   "inst-1",
		ThreadID:                     "thread-1",
		TurnID:                       "turn-1",
		Text:                         "Run race tests now",
		PromptSuggestionInputPresent: true,
		Inbound: &control.ActionInboundMeta{
			CardCallback:          true,
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if submitResult == nil || submitResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected synchronous ReplaceCurrentCard on valid submit, got %#v", submitResult)
	}
	replacedJSON := cardPayloadJSON(t, *submitResult.ReplaceCurrentCard)
	if strings.Contains(replacedJSON, `"tag":"form"`) || !strings.Contains(replacedJSON, "Run race tests now") {
		t.Fatalf("expected form removed and submitted footer present, got %s", replacedJSON)
	}

	sentMu.Lock()
	defer sentMu.Unlock()
	if len(*sentCommands) != beforeCmdCount+1 || (*sentCommands)[len(*sentCommands)-1].Prompt.Inputs[0].Text != "Run race tests now" {
		t.Fatalf("expected dispatched CommandPromptSend with edited text, got %#v", *sentCommands)
	}
}

func TestDaemonSecondChancePatchPreservesSuggestionFormAndSkipsOversized(t *testing.T) {
	t.Run("second-chance patch preserves active form", func(t *testing.T) {
		app, gateway, _, _ := setupDaemonPromptSuggestionApp(t, agentproto.BackendClaude)
		app.finalPreviewTimeout = 50 * time.Millisecond
		previewer := &secondChancePreviewer{
			secondText: "Updated **preview** answer",
			secondGate: make(chan struct{}),
			secondDone: make(chan struct{}),
		}
		app.SetFinalBlockPreviewer(previewer)

		app.HandleAction(context.Background(), control.Action{
			Kind:             control.ActionTextMessage,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "oc_chat_1",
			ActorUserID:      "ou_user_1",
			MessageID:        "om-user-1",
			Text:             "hello",
		})
		app.onEvents(context.Background(), "inst-1", []agentproto.Event{{
			Kind:      agentproto.EventTurnStarted,
			ThreadID:  "thread-1",
			TurnID:    "turn-1",
			Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
		}})
		app.onEvents(context.Background(), "inst-1", []agentproto.Event{
			{
				Kind:     agentproto.EventItemDelta,
				ThreadID: "thread-1",
				TurnID:   "turn-1",
				ItemID:   "item-1",
				ItemKind: "agent_message",
				Delta:    "Initial answer",
			},
			{
				Kind:     agentproto.EventItemCompleted,
				ThreadID: "thread-1",
				TurnID:   "turn-1",
				ItemID:   "item-1",
				ItemKind: "agent_message",
			},
			{
				Kind:      agentproto.EventTurnCompleted,
				ThreadID:  "thread-1",
				TurnID:    "turn-1",
				Status:    "completed",
				Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
			},
		})
		app.onEvents(context.Background(), "inst-1", []agentproto.Event{{
			Kind:     agentproto.EventPromptSuggestion,
			ThreadID: "thread-1",
			TurnID:   "turn-1",
			PromptSuggestion: &agentproto.PromptSuggestionEvent{
				SourceTurnID: "turn-1",
				Text:         "Follow-up suggestion",
			},
		}})

		var firstAnchorID string
		for _, op := range gateway.snapshotOperations() {
			if op.Kind == feishu.OperationSendCard && op.MessageID != "" {
				firstAnchorID = op.MessageID
			}
		}
		editRes := app.HandleGatewayAction(context.Background(), control.Action{
			Kind:             control.ActionSubmitPromptSuggestion,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "oc_chat_1",
			ActorUserID:      "ou_user_1",
			MessageID:        firstAnchorID,
			OptionID:         frontstagecontract.PromptSuggestionOptionEdit,
			InstanceID:       "inst-1",
			ThreadID:         "thread-1",
			TurnID:           "turn-1",
			Inbound: &control.ActionInboundMeta{
				CardCallback:          true,
				CardDaemonLifecycleID: app.daemonLifecycleID,
			},
		})
		if editRes == nil || editRes.ReplaceCurrentCard == nil {
			t.Fatalf("expected edit mode toggle before second-chance patch, got %#v", editRes)
		}

		close(previewer.secondGate)
		<-previewer.secondDone

		deadline := time.Now().Add(2 * time.Second)
		var lastUpdate *feishu.Operation
		for time.Now().Before(deadline) {
			ops := gateway.snapshotOperations()
			for i := len(ops) - 1; i >= 0; i-- {
				if ops[i].Kind == feishu.OperationUpdateCard && strings.Contains(ops[i].CardBody, "Updated") {
					opCopy := ops[i]
					lastUpdate = &opCopy
					break
				}
			}
			if lastUpdate != nil {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if lastUpdate == nil {
			t.Fatalf("timed out waiting for second-chance update op: %#v", gateway.snapshotOperations())
		}
		patchedJSON := cardPayloadJSON(t, *lastUpdate)
		if !strings.Contains(patchedJSON, "Follow-up suggestion") || !strings.Contains(patchedJSON, `"multiline_text"`) {
			t.Fatalf("second-chance patch dropped active multiline edit form: %s", patchedJSON)
		}
	})

	t.Run("direct send dispatches suggestion from preview card", func(t *testing.T) {
		app, gateway, sentCommands, sentMu := setupDaemonPromptSuggestionApp(t, agentproto.BackendClaude)
		app.HandleAction(context.Background(), control.Action{
			Kind:             control.ActionTextMessage,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "oc_chat_1",
			ActorUserID:      "ou_user_1",
			MessageID:        "om-user-direct",
			Text:             "check build",
		})
		app.onEvents(context.Background(), "inst-1", []agentproto.Event{
			{
				Kind:      agentproto.EventTurnStarted,
				ThreadID:  "thread-1",
				TurnID:    "turn-direct",
				Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
			},
			{
				Kind:     agentproto.EventItemDelta,
				ThreadID: "thread-1",
				TurnID:   "turn-direct",
				ItemID:   "item-direct",
				ItemKind: "agent_message",
				Delta:    "Build succeeded.",
			},
			{
				Kind:     agentproto.EventItemCompleted,
				ThreadID: "thread-1",
				TurnID:   "turn-direct",
				ItemID:   "item-direct",
				ItemKind: "agent_message",
			},
			{
				Kind:      agentproto.EventTurnCompleted,
				ThreadID:  "thread-1",
				TurnID:    "turn-direct",
				Status:    "completed",
				Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
			},
		})
		app.onEvents(context.Background(), "inst-1", []agentproto.Event{{
			Kind:     agentproto.EventPromptSuggestion,
			ThreadID: "thread-1",
			TurnID:   "turn-direct",
			PromptSuggestion: &agentproto.PromptSuggestionEvent{
				SourceTurnID: "turn-direct",
				Text:         "Run full test suite",
			},
		}})

		var cardID string
		for _, op := range gateway.snapshotOperations() {
			if op.Kind == feishu.OperationSendCard && op.MessageID != "" {
				cardID = op.MessageID
			}
		}

		sentMu.Lock()
		beforeCmds := len(*sentCommands)
		sentMu.Unlock()

		res := app.HandleGatewayAction(context.Background(), control.Action{
			Kind:             control.ActionSubmitPromptSuggestion,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "oc_chat_1",
			ActorUserID:      "ou_user_1",
			MessageID:        cardID,
			OptionID:         frontstagecontract.PromptSuggestionOptionSend,
			InstanceID:       "inst-1",
			ThreadID:         "thread-1",
			TurnID:           "turn-direct",
			Inbound: &control.ActionInboundMeta{
				CardCallback:          true,
				CardDaemonLifecycleID: app.daemonLifecycleID,
			},
		})
		if res == nil || res.ReplaceCurrentCard == nil {
			t.Fatalf("expected synchronous ReplaceCurrentCard for direct send, got %#v", res)
		}
		replacedJSON := cardPayloadJSON(t, *res.ReplaceCurrentCard)
		if strings.Contains(replacedJSON, "直接发送") || !strings.Contains(replacedJSON, "Run full test suite") {
			t.Fatalf("expected preview buttons removed and submitted footer present, got %s", replacedJSON)
		}
		sentMu.Lock()
		defer sentMu.Unlock()
		if len(*sentCommands) != beforeCmds+1 || (*sentCommands)[len(*sentCommands)-1].Prompt.Inputs[0].Text != "Run full test suite" {
			t.Fatalf("expected dispatched CommandPromptSend for direct send, got %#v", *sentCommands)
		}
	})

	t.Run("oversized card silently skips form without notice", func(t *testing.T) {
		app, gateway, _, _ := setupDaemonPromptSuggestionApp(t, agentproto.BackendClaude)
		app.HandleAction(context.Background(), control.Action{
			Kind:             control.ActionTextMessage,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "oc_chat_1",
			ActorUserID:      "ou_user_1",
			MessageID:        "om-user-big",
			Text:             "hello",
		})
		app.onEvents(context.Background(), "inst-1", []agentproto.Event{{
			Kind:      agentproto.EventTurnStarted,
			ThreadID:  "thread-1",
			TurnID:    "turn-big",
			Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
		}})

		// Deliver a card whose BaseOp is already right at the Feishu transport budget.
		app.mu.Lock()
		app.finalSuggestionCards["surface-1"] = &finalSuggestionCardSnapshot{
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			ChatID:           "oc_chat_1",
			InstanceID:       "inst-1",
			ThreadID:         "thread-1",
			TurnID:           "turn-big",
			MessageID:        "om-big-1",
			BaseOp: feishu.Operation{
				Kind:             feishu.OperationSendCard,
				GatewayID:        "gw-1",
				SurfaceSessionID: "surface-1",
				ChatID:           "oc_chat_1",
				MessageID:        "om-big-1",
				CardTitle:        "Final",
				CardBody:         strings.Repeat("B", 31*1024),
				CardThemeKey:     "final",
				CardUpdateMulti:  true,
			},
		}
		app.mu.Unlock()
		app.service.RecordPromptSuggestionAnchor("surface-1", "inst-1", "thread-1", "turn-big", "om-big-1")
		beforeCount := len(gateway.snapshotOperations())
		app.handleUIEvents(context.Background(), []eventcontract.Event{{
			Kind:             eventcontract.KindPromptSuggestionUpdated,
			GatewayID:        "gw-1",
			SurfaceSessionID: "surface-1",
			PromptSuggestion: &control.PromptSuggestionView{
				InstanceID:   "inst-1",
				ThreadID:     "thread-1",
				SourceTurnID: "turn-big",
				MessageID:    "om-big-1",
				Text:         "Should be skipped cleanly",
			},
		}})
		if ops := gateway.snapshotOperations()[beforeCount:]; len(ops) != 0 {
			t.Fatalf("expected oversized suggestion patch to skip silently with 0 ops, got %#v", ops)
		}
		_ = render.Block{}
	})
}
