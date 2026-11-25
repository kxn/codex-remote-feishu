package daemon

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type recordingGroupHandler struct {
	calls atomic.Int32
	last  control.Action
}

func (h *recordingGroupHandler) HandleGroupAction(_ context.Context, action control.Action) *feishu.ActionResult {
	h.calls.Add(1)
	h.last = action
	return &feishu.ActionResult{
		ReplaceCurrentCard: &feishu.Operation{Kind: feishu.OperationSendText, Text: "group-handled"},
	}
}

func TestGroupRouterDispatchesGroupAndBotAddedOutsideAppLock(t *testing.T) {
	t.Parallel()

	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	handler := &recordingGroupHandler{}
	app.SetGroupActionHandler(handler)

	// Hold a.mu while dispatching group actions to prove group routing does not acquire a.mu.
	app.mu.Lock()
	defer app.mu.Unlock()

	chatRes := app.handleAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "main",
		SurfaceSessionID: "feishu:main:chat:oc_group1",
		ChatID:           "oc_group1",
		ActorUserID:      "ou_user1",
		Text:             "hello team",
	})
	if chatRes == nil || chatRes.ReplaceCurrentCard == nil || chatRes.ReplaceCurrentCard.Text != "group-handled" {
		t.Fatalf("expected group handler result for chat action, got %#v", chatRes)
	}
	if handler.calls.Load() != 1 || handler.last.SurfaceSessionID != "feishu:main:chat:oc_group1" {
		t.Fatalf("unexpected group handler state: calls=%d last=%#v", handler.calls.Load(), handler.last)
	}

	addedRes := app.handleAction(context.Background(), control.Action{
		Kind:        control.ActionFeishuBotAddedToGroup,
		GatewayID:   "main",
		ChatID:      "oc_group2",
		ActorUserID: "ou_user1",
	})
	if addedRes == nil || handler.calls.Load() != 2 || handler.last.Kind != control.ActionFeishuBotAddedToGroup {
		t.Fatalf("expected bot-added action to route through group handler, calls=%d last=%#v", handler.calls.Load(), handler.last)
	}
}

func TestGroupRouterLeavesP2PPrivateChatOnDirectPipeline(t *testing.T) {
	t.Parallel()

	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{})
	handler := &recordingGroupHandler{}
	app.SetGroupActionHandler(handler)

	action := control.Action{
		Kind:             control.ActionShowCommandHelp,
		GatewayID:        "main",
		SurfaceSessionID: "feishu:main:user:ou_p2p1",
		ChatID:           "oc_p2p1",
		ActorUserID:      "ou_p2p1",
		Text:             "/help",
	}
	if isGroupAction(action) {
		t.Fatal("expected p2p action not to classify as group action")
	}
	_ = app.handleAction(context.Background(), action)
	if handler.calls.Load() != 0 {
		t.Fatalf("p2p action unexpectedly dispatched to group handler: calls=%d", handler.calls.Load())
	}
	if app.service.Surface("feishu:main:user:ou_p2p1") == nil {
		t.Fatal("expected p2p action to materialize on direct single-chat service")
	}
}
