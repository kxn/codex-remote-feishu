package feishu

import (
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
)

func TestBuildPromptSuggestionPreviewAndMultilineEditElements(t *testing.T) {
	t.Run("preview mode shows heading, plain text body, and direct/edit buttons", func(t *testing.T) {
		elems := BuildPromptSuggestionElements(control.PromptSuggestionView{
			InstanceID:   "inst-1",
			ThreadID:     "thread-1",
			SourceTurnID: "turn-1",
			Text:         "Run focused unit tests and check coverage",
			Editing:      false,
		}, "life-99")
		if len(elems) != 4 {
			t.Fatalf("expected [hr, markdown, div, buttons], got %d: %#v", len(elems), elems)
		}
		if elems[0]["tag"] != "hr" {
			t.Fatalf("elems[0].tag = %v, want hr", elems[0]["tag"])
		}
		if elems[1]["tag"] != "markdown" || elems[1]["content"] != promptSuggestionPreviewHeading {
			t.Fatalf("unexpected heading element: %#v", elems[1])
		}
		if elems[2]["tag"] != "div" {
			t.Fatalf("elems[2].tag = %v, want div", elems[2]["tag"])
		}
		textObj, _ := elems[2]["text"].(map[string]any)
		if textObj["tag"] != "plain_text" || textObj["content"] != "Run focused unit tests and check coverage" {
			t.Fatalf("unexpected preview body: %#v", elems[2])
		}
		if elems[3]["tag"] != "column_set" {
			t.Fatalf("elems[3].tag = %v, want column_set button row", elems[3]["tag"])
		}
		cols, _ := elems[3]["columns"].([]map[string]any)
		if len(cols) != 2 {
			t.Fatalf("expected 2 preview buttons, got %d", len(cols))
		}
		sendBtn := cols[0]["elements"].([]map[string]any)[0]
		editBtn := cols[1]["elements"].([]map[string]any)[0]
		if sendBtn["type"] != "primary" || sendBtn["text"].(map[string]any)["content"] != "直接发送" {
			t.Fatalf("unexpected send button: %#v", sendBtn)
		}
		if editBtn["type"] != "default" || editBtn["text"].(map[string]any)["content"] != "编辑后发送" {
			t.Fatalf("unexpected edit button: %#v", editBtn)
		}
		sendVal := sendBtn["behaviors"].([]map[string]any)[0]["value"].(map[string]any)
		editVal := editBtn["behaviors"].([]map[string]any)[0]["value"].(map[string]any)
		if sendVal[frontstagecontract.CardActionPayloadKeyOptionID] != frontstagecontract.PromptSuggestionOptionSend ||
			editVal[frontstagecontract.CardActionPayloadKeyOptionID] != frontstagecontract.PromptSuggestionOptionEdit ||
			sendVal[frontstagecontract.CardActionPayloadKeyDaemonLifecycleID] != "life-99" {
			t.Fatalf("unexpected preview callback payloads: send=%#v edit=%#v", sendVal, editVal)
		}
	})

	t.Run("edit mode uses full-width multiline_text with button row below", func(t *testing.T) {
		longText := strings.Repeat("Review the migration script and verify every index carefully. ", 2)
		elems := BuildPromptSuggestionElements(control.PromptSuggestionView{
			InstanceID:   "inst-1",
			ThreadID:     "thread-1",
			SourceTurnID: "turn-1",
			Text:         longText,
			Editing:      true,
		}, "life-99")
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
		if len(formChildren) != 2 {
			t.Fatalf("expected vertical [input, buttonRow] in form, got %#v", form["elements"])
		}
		inputElem := formChildren[0]
		if inputElem["tag"] != "input" ||
			inputElem["name"] != frontstagecontract.CardPromptSuggestionInputFieldName ||
			inputElem["input_type"] != "multiline_text" ||
			inputElem["width"] != "fill" ||
			inputElem["auto_resize"] != true ||
			inputElem["max_rows"] != 6 ||
			inputElem["rows"] != 5 ||
			inputElem["label_position"] != "top" ||
			inputElem["default_value"] != strings.TrimSpace(longText) {
			t.Fatalf("unexpected multiline input element: %#v", inputElem)
		}
		btnRow := formChildren[1]
		if btnRow["tag"] != "column_set" {
			t.Fatalf("expected separate button row below input, got %#v", btnRow)
		}
		cols, _ := btnRow["columns"].([]map[string]any)
		if len(cols) != 2 {
			t.Fatalf("expected [发送, 取消] buttons in row, got %d", len(cols))
		}
		submitBtn := cols[0]["elements"].([]map[string]any)[0]
		cancelBtn := cols[1]["elements"].([]map[string]any)[0]
		if submitBtn["tag"] != "button" || submitBtn["type"] != "primary" || submitBtn["form_action_type"] != "submit" || submitBtn["text"].(map[string]any)["content"] != "发送" {
			t.Fatalf("unexpected submit button element: %#v", submitBtn)
		}
		if cancelBtn["tag"] != "button" || cancelBtn["type"] != "default" || cancelBtn["form_action_type"] != "submit" || cancelBtn["text"].(map[string]any)["content"] != "取消" {
			t.Fatalf("unexpected cancel button element: %#v", cancelBtn)
		}
		submitVal := submitBtn["behaviors"].([]map[string]any)[0]["value"].(map[string]any)
		cancelVal := cancelBtn["behaviors"].([]map[string]any)[0]["value"].(map[string]any)
		if submitVal[frontstagecontract.CardActionPayloadKeyKind] != frontstagecontract.CardActionKindPromptSuggestionSubmit ||
			submitVal[frontstagecontract.CardActionPayloadKeyOptionID] != frontstagecontract.PromptSuggestionOptionSubmitEdit ||
			cancelVal[frontstagecontract.CardActionPayloadKeyOptionID] != frontstagecontract.PromptSuggestionOptionCancel ||
			submitVal[frontstagecontract.CardActionPayloadKeyDaemonLifecycleID] != "life-99" {
			t.Fatalf("unexpected callback payloads: submit=%#v cancel=%#v", submitVal, cancelVal)
		}

		if empty := BuildPromptSuggestionPreviewElements("inst-1", "thread-1", "turn-1", "NONE", "life-99"); len(empty) != 0 {
			t.Fatalf("expected empty elements for NONE suggestion, got %#v", empty)
		}
	})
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
	base.CardElements = append(base.CardElements, BuildPromptSuggestionPreviewElements("inst-1", "thread-1", "turn-1", "Next prompt", "life-1")...)
	InvalidateOperationCard(&base)
	if !OperationCardFitsMessageTransport(base) {
		t.Fatal("expected small patched final card to fit transport budget")
	}

	huge := CloneOperationForCardMutation(ops[0])
	huge.CardBody = strings.Repeat("A", 35*1024)
	huge.CardElements = append(huge.CardElements, BuildPromptSuggestionPreviewElements("inst-1", "thread-1", "turn-1", "Next prompt", "life-1")...)
	InvalidateOperationCard(&huge)
	if OperationCardFitsMessageTransport(huge) {
		t.Fatal("expected oversized >30KB final card to exceed transport budget")
	}
}
