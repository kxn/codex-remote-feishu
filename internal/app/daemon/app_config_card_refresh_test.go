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

func TestDaemonNewThreadPromptErrorNotClobberedByThreadsRefreshUnblocksQueue(t *testing.T) {
	ctx := context.Background()
	gateway := newLifecycleGateway()
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       102,
		StartedAt: time.Date(2026, 12, 8, 2, 5, 0, 0, time.UTC),
	})

	var dispatched []agentproto.Command
	app.sendAgentCommand = func(_ string, cmd agentproto.Command) error {
		dispatched = append(dispatched, cmd)
		return nil
	}

	wsDir := t.TempDir()
	caps := agentproto.DefaultCapabilitiesForBackend(agentproto.BackendAntigravity)
	caps.ModelCatalog = true
	app.service.MaterializeSurfaceResume("surface-1", "app-1", "chat-1", "user-1", state.ProductModeNormal, agentproto.BackendAntigravity, "", "", "")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:           "inst-agy-1",
		DisplayName:          "agy",
		WorkspaceRoot:        wsDir,
		WorkspaceKey:         wsDir,
		ShortName:            "agy",
		Backend:              agentproto.BackendAntigravity,
		Source:               "headless",
		Managed:              true,
		Online:               true,
		Capabilities:         caps,
		CapabilitiesDeclared: true,
		Threads:              map[string]*state.ThreadRecord{},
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
		Kind:             control.ActionNewThread,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
	})

	if surf := app.service.Surface("surface-1"); surf == nil || surf.RouteMode != state.RouteModeNewThreadReady {
		t.Fatalf("expected RouteModeNewThreadReady before first prompt, got %+v", surf)
	}

	// 1. User sends first text prompt -> dispatches cmd prompt.send.
	_ = handleGatewayActionForTest(ctx, app, control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om_msg_1",
		Text:             "first prompt",
	})
	var prompt1CmdID string
	for _, cmd := range dispatched {
		if cmd.Kind == agentproto.CommandPromptSend {
			prompt1CmdID = cmd.CommandID
		}
	}
	if prompt1CmdID == "" {
		t.Fatalf("expected prompt.send dispatched, got %+v", dispatched)
	}

	// 2. Backend emits EventThreadDiscovered, which causes daemon to auto-dispatch threads.refresh.
	app.onEvents(ctx, "inst-agy-1", []agentproto.Event{{
		Kind:      agentproto.EventThreadDiscovered,
		CommandID: prompt1CmdID,
		ThreadID:  "agy-thread-1",
		CWD:       wsDir,
		Initiator: agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: "surface-1"},
	}})
	foundRefresh := false
	for _, cmd := range dispatched {
		if cmd.Kind == agentproto.CommandThreadsRefresh {
			foundRefresh = true
			break
		}
	}
	if !foundRefresh {
		t.Fatalf("expected threads.refresh to be auto-dispatched after EventThreadDiscovered, got %+v", dispatched)
	}

	// 3. session/set_config_option fails for prompt1CmdID -> queue must fail & clear, NOT stay stuck.
	app.onEvents(ctx, "inst-agy-1", []agentproto.Event{{
		Kind:      agentproto.EventSystemError,
		CommandID: prompt1CmdID,
		ThreadID:  "agy-thread-1",
		Problem: &agentproto.ErrorInfo{
			Code:             "antigravity_acp_request_failed",
			CommandID:        prompt1CmdID,
			Layer:            "wrapper",
			Stage:            "observe_server",
			Operation:        "session/set_config_option",
			Message:          `Thinking level "high" is not offered for model "Orchestrator (Neon)"`,
			SurfaceSessionID: "surface-1",
			ThreadID:         "agy-thread-1",
		},
	}})

	// 4. Subsequent text message must NOT hit new_thread_first_input_pending; it must dispatch a 2nd prompt.send.
	dispatchedBefore := len(dispatched)
	_ = handleGatewayActionForTest(ctx, app, control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-1",
		GatewayID:        "app-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om_msg_2",
		Text:             "second prompt after failure",
	})
	prompt2Dispatched := false
	for _, cmd := range dispatched[dispatchedBefore:] {
		if cmd.Kind == agentproto.CommandPromptSend {
			prompt2Dispatched = true
			break
		}
	}
	if !prompt2Dispatched {
		t.Fatalf("expected second prompt.send to dispatch cleanly after first prompt error; ops=%+v dispatched=%+v", gateway.snapshotOperations(), dispatched)
	}
}

func TestDaemonDetachedCodexModelCommandProbesAndLivePatchesCard(t *testing.T) {
	ctx := context.Background()
	gateway := newLifecycleGateway()
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       103,
		StartedAt: time.Date(2026, 12, 8, 2, 15, 0, 0, time.UTC),
	})

	probeDone := make(chan struct{})
	app.probeDetachedModelCatalog = func(_ context.Context, backend agentproto.Backend, profileID string) (*agentproto.ModelCatalogSnapshot, error) {
		defer close(probeDone)
		if backend != agentproto.BackendCodex || profileID != state.DefaultCodexProfileID {
			t.Fatalf("unexpected detached probe target: backend=%s profile=%s", backend, profileID)
		}
		return &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{
				{
					ID:          "gpt-6.2-sol",
					Model:       "gpt-6.2-sol",
					DisplayName: "GPT-6.2 Sol",
					IsDefault:   true,
					SupportedReasoningEfforts: []agentproto.ReasoningEffortOption{
						{ReasoningEffort: "low"},
						{ReasoningEffort: "high"},
					},
				},
			},
		}, nil
	}

	surfaceID := "feishu:app-1:user:user-1"
	app.service.MaterializeSurfaceResume(surfaceID, "app-1", "user-1", "user-1", state.ProductModeNormal, agentproto.BackendCodex, "", "", "")
	_ = handleGatewayActionForTest(ctx, app, control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: surfaceID,
		GatewayID:        "app-1",
		ChatID:           "user-1",
		ActorUserID:      "user-1",
		Text:             "/model",
	})

	select {
	case <-probeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for detached model catalog probe")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ops := gateway.snapshotOperations()
		var sendID string
		for _, op := range ops {
			if op.Kind == feishu.OperationSendCard && strings.Contains(op.CardTitle, "模型") {
				sendID = op.MessageID
			}
			if op.Kind == feishu.OperationUpdateCard && sendID != "" && op.MessageID == sendID {
				rawElements, err := json.Marshal(op.CardElements)
				if err != nil {
					t.Fatalf("marshal CardElements: %v", err)
				}
				if strings.Contains(operationCardText(op)+"\n"+string(rawElements), "gpt-6.2-sol") {
					return
				}
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected OperationUpdateCard patching detached /model card with gpt-6.2-sol, got ops=%+v", gateway.snapshotOperations())
}
