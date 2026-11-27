package gateway

import (
	"testing"

	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
)

func TestParseCardActionTriggerEventTeamDecision(t *testing.T) {
	openID := "ou_human_1"
	action, ok := ParseCardActionTriggerEvent(RoutingEnv{
		GatewayID: "gw-leader",
		SurfaceForCardAction: func(lookup CardActionSurfaceLookup) string {
			return lookup.PayloadSurfaceSessionID
		},
	}, &larkcallback.CardActionTriggerEvent{
		Event: &larkcallback.CardActionTriggerRequest{
			Operator: &larkcallback.Operator{OpenID: openID},
			Context: &larkcallback.Context{
				OpenChatID:    "oc_team_1",
				OpenMessageID: "om_card_1",
			},
			Action: &larkcallback.CallBackAction{
				Value: map[string]any{
					frontstagecontract.CardActionPayloadKeyKind:             frontstagecontract.CardActionKindTeamDecision,
					frontstagecontract.CardActionPayloadKeyDecisionID:       "dec_123",
					frontstagecontract.CardActionPayloadKeyOptionID:         "SQLite",
					frontstagecontract.CardActionPayloadKeySurfaceSessionID: "feishu:gw-leader:chat:oc_team_1",
				},
			},
		},
	})
	if !ok {
		t.Fatal("expected ActionTeamDecision parsed")
	}
	if action.Kind != control.ActionTeamDecision || action.TeamDecision == nil ||
		action.TeamDecision.DecisionID != "dec_123" || action.TeamDecision.OptionID != "SQLite" {
		t.Fatalf("unexpected action: %+v", action)
	}
	if !control.SupportsFeishuSynchronousCurrentCardReplacement(action) {
		t.Fatal("expected ActionTeamDecision to support synchronous card replacement")
	}
}

func TestParseCardActionTriggerEventTeamStatusControl(t *testing.T) {
	action, ok := ParseCardActionTriggerEvent(RoutingEnv{
		GatewayID: "gw-leader",
		SurfaceForCardAction: func(lookup CardActionSurfaceLookup) string {
			return lookup.PayloadSurfaceSessionID
		},
	}, &larkcallback.CardActionTriggerEvent{
		Event: &larkcallback.CardActionTriggerRequest{
			Operator: &larkcallback.Operator{OpenID: "ou_human_1"},
			Context: &larkcallback.Context{
				OpenChatID:    "oc_team_1",
				OpenMessageID: "om_status_card_1",
			},
			Action: &larkcallback.CallBackAction{
				Value: map[string]any{
					frontstagecontract.CardActionPayloadKeyKind:             frontstagecontract.CardActionKindTeamStatusControl,
					frontstagecontract.CardActionPayloadKeyTargetValue:      "proj_123",
					frontstagecontract.CardActionPayloadKeyActionArg:        "pause",
					frontstagecontract.CardActionPayloadKeySurfaceSessionID: "feishu:gw-leader:chat:oc_team_1",
				},
			},
		},
	})
	if !ok {
		t.Fatal("expected ActionTeamStatusControl parsed")
	}
	if action.Kind != control.ActionTeamStatusControl || action.TeamStatusControl == nil ||
		action.TeamStatusControl.ProjectID != "proj_123" || action.TeamStatusControl.Operation != "pause" {
		t.Fatalf("unexpected action: %+v", action)
	}
	if !control.SupportsFeishuSynchronousCurrentCardReplacement(action) {
		t.Fatal("expected ActionTeamStatusControl to support synchronous card replacement")
	}
}
