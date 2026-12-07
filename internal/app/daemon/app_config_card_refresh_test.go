package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestDaemonConfigCardRefreshPatchesSentModelCardOnCatalogUpdate(t *testing.T) {
	ctx := context.Background()
	gateway := newLifecycleGateway()
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       101,
		StartedAt: time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC),
	})

	var dispatched []agentproto.Command
	app.sendAgentCommand = func(_ string, cmd agentproto.Command) error {
		dispatched = append(dispatched, cmd)
		return nil
	}

	caps := agentproto.DefaultCapabilitiesForBackend(agentproto.BackendAntigravity)
	caps.ModelCatalog = true
	app.service.MaterializeSurfaceResume("surface-1", "app-1", "chat-1", "user-1", state.ProductModeNormal, agentproto.BackendAntigravity, "", "", "")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-agy-1",
		DisplayName:             "agy",
		WorkspaceRoot:           "/tmp/ws-daemon-refresh",
		WorkspaceKey:            "/tmp/ws-daemon-refresh",
		ShortName:               "agy",
		Backend:                 agentproto.BackendAntigravity,
		Source:                  "headless",
		Managed:                 true,
		Online:                  true,
		Capabilities:            caps,
		CapabilitiesDeclared:    true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "主会话", CWD: "/tmp/ws-daemon-refresh"},
		},
	})
	_ = handleGatewayActionForTest(ctx, app, control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-agy-1",
	})

	_ = handleGatewayActionForTest(ctx, app, control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/model",
	})

	foundModelListCmd := false
	for _, cmd := range dispatched {
		if cmd.Kind == agentproto.CommandModelList {
			foundModelListCmd = true
			break
		}
	}
	if !foundModelListCmd {
		t.Fatalf("expected /model to dispatch CommandModelList, got %+v", dispatched)
	}

	opsBefore := gateway.snapshotOperations()
	var sendOp *feishu.Operation
	for i := range opsBefore {
		if opsBefore[i].Kind == feishu.OperationSendCard && strings.Contains(opsBefore[i].CardTitle, "模型") {
			opCopy := opsBefore[i]
			sendOp = &opCopy
			break
		}
	}
	if sendOp == nil || strings.TrimSpace(sendOp.MessageID) == "" {
		t.Fatalf("expected initial patchable /model OperationSendCard with assigned MessageID, got %+v", opsBefore)
	}

	app.onEvents(ctx, "inst-agy-1", []agentproto.Event{{
		Kind: agentproto.EventModelCatalogUpdated,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{
				{ID: "gemini-2.5-pro", Model: "gemini-2.5-pro", DisplayName: "Gemini 2.5 Pro", IsDefault: true},
				{ID: "claude-sonnet-4", Model: "claude-sonnet-4", DisplayName: "Claude Sonnet 4"},
			},
		},
	}})

	opsAfter := gateway.snapshotOperations()
	var updateOp *feishu.Operation
	for i := range opsAfter {
		if opsAfter[i].Kind == feishu.OperationUpdateCard && opsAfter[i].MessageID == sendOp.MessageID {
			opCopy := opsAfter[i]
			updateOp = &opCopy
			break
		}
	}
	if updateOp == nil {
		t.Fatalf("expected OperationUpdateCard targeting %q after EventModelCatalogUpdated, got %+v", sendOp.MessageID, opsAfter)
	}
	rawElements, err := json.Marshal(updateOp.CardElements)
	if err != nil {
		t.Fatalf("marshal updated CardElements: %v", err)
	}
	payload := operationCardText(*updateOp) + "\n" + string(rawElements)
	if !strings.Contains(payload, "gemini-2.5-pro") || !strings.Contains(payload, "claude-sonnet-4") {
		t.Fatalf("expected updated /model card to include fetched models, got %s", payload)
	}
}
