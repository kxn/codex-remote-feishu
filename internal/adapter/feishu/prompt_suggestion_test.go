package feishu

import (
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
)

func TestBuildPromptSuggestionFormElementsV2Structure(t *testing.T) {
	elems := BuildPromptSuggestionFormElements("inst-1", "thread-1", "turn-1", "Run focused unit tests", "life-99")
	if len(elems) != 2 {
		t.Fatalf("expected [hr, form], got %d elements: %#v", len(elems), elems)
	}
	if elems[0]["tag"] != "hr" {
		t.Fatalf("first element tag = %v, want hr", elems[0]["tag"])
	}
	form := elems[1]
	if form["tag"] != "form" || form["name"] != "prompt_suggestion_form_turn_1" {
		t.Fatalf("unexpected form metadata: %#v", form)
	}
	formChildren, _ := form["elements"].([]map[string]any)
	if len(formChildren) != 1 || formChildren[0]["tag"] != "column_set" {
		t.Fatalf("expected column_set inside form, got %#v", form["elements"])
	}
	cols, _ := formChildren[0]["columns"].([]map[string]any)
	if len(cols) != 2 {
		t.Fatalf("expected 2 columns in column_set, got %d", len(cols))
	}
	inputElem := cols[0]["elements"].([]map[string]any)[0]
	if inputElem["tag"] != "input" ||
		inputElem["name"] != frontstagecontract.CardPromptSuggestionInputFieldName ||
		inputElem["default_value"] != "Run focused unit tests" {
		t.Fatalf("unexpected input element: %#v", inputElem)
	}
	btnElem := cols[1]["elements"].([]map[string]any)[0]
	if btnElem["tag"] != "button" || btnElem["type"] != "primary" || btnElem["form_action_type"] != "submit" {
		t.Fatalf("unexpected submit button element: %#v", btnElem)
	}
	behaviors, _ := btnElem["behaviors"].([]map[string]any)
	val, _ := behaviors[0]["value"].(map[string]any)
	if val[frontstagecontract.CardActionPayloadKeyKind] != frontstagecontract.CardActionKindPromptSuggestionSubmit ||
		val[frontstagecontract.CardActionPayloadKeyInstanceID] != "inst-1" ||
		val[frontstagecontract.CardActionPayloadKeyThreadID] != "thread-1" ||
		val[frontstagecontract.CardActionPayloadKeyTurnID] != "turn-1" ||
		val[frontstagecontract.CardActionPayloadKeyDaemonLifecycleID] != "life-99" {
		t.Fatalf("unexpected callback payload: %#v", val)
	}

	if empty := BuildPromptSuggestionFormElements("inst-1", "thread-1", "turn-1", "NONE", "life-99"); len(empty) != 0 {
		t.Fatalf("expected empty elements for NONE suggestion, got %#v", empty)
	}
}

func TestProjectFinalReplyCardsSetsCardUpdateMultiAndTransportBudgetCheck(t *testing.T) {
	p := NewProjector()
	ops := p.ProjectEvent("oc_chat", eventcontract.Event{
		Kind:              eventcontract.KindBlockCommitted,
		GatewayID:         "gw-1",
		SurfaceSessionID:  "surface-1",
		DaemonLifecycleID: "life-1",
		Block: &render.Block{
			Kind:     render.BlockAssistantMarkdown,
			ThreadID: "thread-1",
			TurnID:   "turn-1",
			ItemID:   "item-1",
			Final:    true,
			Text:     "Short reply body.",
		},
	}.Normalized())
	if len(ops) == 0 {
		t.Fatal("expected projected final reply operation")
	}
	for i, op := range ops {
		if op.Kind == OperationSendCard && !op.CardUpdateMulti {
			t.Fatalf("ops[%d].CardUpdateMulti = false, want true", i)
		}
	}

	base := CloneOperationForCardMutation(ops[0])
	base.CardElements = append(base.CardElements, BuildPromptSuggestionFormElements("inst-1", "thread-1", "turn-1", "Next prompt", "life-1")...)
	InvalidateOperationCard(&base)
	if !OperationCardFitsMessageTransport(base) {
		t.Fatal("expected small patched final card to fit transport budget")
	}

	huge := CloneOperationForCardMutation(ops[0])
	huge.CardBody = strings.Repeat("A", 35*1024)
	huge.CardElements = append(huge.CardElements, BuildPromptSuggestionFormElements("inst-1", "thread-1", "turn-1", "Next prompt", "life-1")...)
	InvalidateOperationCard(&huge)
	if OperationCardFitsMessageTransport(huge) {
		t.Fatal("expected oversized >30KB final card to exceed transport budget")
	}
}
