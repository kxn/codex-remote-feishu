package gateway

import (
	"testing"

	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
)

func TestParseCardActionTriggerEventPromptSuggestionSubmit(t *testing.T) {
	makeEvent := func(optionID string, formValue map[string]any, inputValue string) *larkcallback.CardActionTriggerEvent {
		value := map[string]any{
			frontstagecontract.CardActionPayloadKeyKind:              frontstagecontract.CardActionKindPromptSuggestionSubmit,
			frontstagecontract.CardActionPayloadKeyInstanceID:        "inst-1",
			frontstagecontract.CardActionPayloadKeyThreadID:          "thread-1",
			frontstagecontract.CardActionPayloadKeyTurnID:            "turn-1",
			frontstagecontract.CardActionPayloadKeyFieldName:         frontstagecontract.CardPromptSuggestionInputFieldName,
			frontstagecontract.CardActionPayloadKeySurfaceSessionID:  "surface-1",
			frontstagecontract.CardActionPayloadKeyDaemonLifecycleID: "life-1",
		}
		if optionID != "" {
			value[frontstagecontract.CardActionPayloadKeyOptionID] = optionID
		}
		return &larkcallback.CardActionTriggerEvent{
			Event: &larkcallback.CardActionTriggerRequest{
				Operator: &larkcallback.Operator{OpenID: "ou_human_1"},
				Context: &larkcallback.Context{
					OpenChatID:    "oc_chat_1",
					OpenMessageID: "om_final_1",
				},
				Action: &larkcallback.CallBackAction{
					FormValue:  formValue,
					InputValue: inputValue,
					Value:      value,
				},
			},
		}
	}
	env := RoutingEnv{
		GatewayID: "gw-1",
		SurfaceForCardAction: func(lookup CardActionSurfaceLookup) string {
			return lookup.PayloadSurfaceSessionID
		},
	}

	t.Run("direct send button and edit mode transitions preserve OptionID", func(t *testing.T) {
		for _, opt := range []string{
			frontstagecontract.PromptSuggestionOptionSend,
			frontstagecontract.PromptSuggestionOptionEdit,
			frontstagecontract.PromptSuggestionOptionCancel,
		} {
			action, ok := ParseCardActionTriggerEvent(env, makeEvent(opt, nil, ""))
			if !ok {
				t.Fatalf("expected option %q callback to parse", opt)
			}
			if action.Kind != control.ActionSubmitPromptSuggestion || action.OptionID != opt {
				t.Fatalf("option %q: got Kind=%q OptionID=%q", opt, action.Kind, action.OptionID)
			}
		}
	})

	t.Run("edited form text", func(t *testing.T) {
		action, ok := ParseCardActionTriggerEvent(env, makeEvent(frontstagecontract.PromptSuggestionOptionSubmitEdit, map[string]any{
			frontstagecontract.CardPromptSuggestionInputFieldName: "  Run tests carefully  ",
		}, ""))
		if !ok {
			t.Fatal("expected callback to parse")
		}
		if action.Kind != control.ActionSubmitPromptSuggestion ||
			action.OptionID != frontstagecontract.PromptSuggestionOptionSubmitEdit ||
			!action.PromptSuggestionInputPresent ||
			action.Text != "Run tests carefully" {
			t.Fatalf("unexpected parsed action: %+v", action)
		}
		if action.InstanceID != "inst-1" || action.ThreadID != "thread-1" || action.TurnID != "turn-1" || action.MessageID != "om_final_1" {
			t.Fatalf("unexpected routing identifiers: %+v", action)
		}
	})

	t.Run("explicit empty clearing marks input present with empty text", func(t *testing.T) {
		action, ok := ParseCardActionTriggerEvent(env, makeEvent(frontstagecontract.PromptSuggestionOptionSubmitEdit, map[string]any{
			frontstagecontract.CardPromptSuggestionInputFieldName: "   ",
		}, ""))
		if !ok {
			t.Fatal("expected callback to parse")
		}
		if !action.PromptSuggestionInputPresent || action.Text != "" {
			t.Fatalf("expected PromptSuggestionInputPresent=true Text=\"\", got %+v", action)
		}
	})

	t.Run("untouched missing form field falls back to default", func(t *testing.T) {
		action, ok := ParseCardActionTriggerEvent(env, makeEvent(frontstagecontract.PromptSuggestionOptionSubmitEdit, nil, ""))
		if !ok {
			t.Fatal("expected callback to parse")
		}
		if action.PromptSuggestionInputPresent || action.Text != "" {
			t.Fatalf("expected PromptSuggestionInputPresent=false Text=\"\", got %+v", action)
		}
	})
}
