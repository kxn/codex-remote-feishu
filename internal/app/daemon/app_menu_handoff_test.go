package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestHandleGatewayActionReplacesMenuCardForListHandoffInNormalMode(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 10, 10, 0, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "proj1",
		WorkspaceRoot: "/data/dl/proj1",
		WorkspaceKey:  "/data/dl/proj1",
		ShortName:     "proj1",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "会话1", CWD: "/data/dl/proj1", LastUsedAt: time.Date(2026, 4, 10, 10, 2, 0, 0, time.UTC)},
		},
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionListInstances,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected inline replacement result, got %#v", result)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
	if result.ReplaceCurrentCard.CardTitle != "切换工作区与会话" {
		t.Fatalf("unexpected replacement card title: %#v", result.ReplaceCurrentCard)
	}
}

func TestHandleGatewayActionWorkspaceMenuFlowKeepsParentBackNavigation(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 27, 10, 0, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")

	menuResult := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionShowCommandMenu,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-root-1",
		Text:             "/menu",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if menuResult == nil || menuResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected menu root replacement result, got %#v", menuResult)
	}

	workspaceResult := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionWorkspaceRoot,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-root-1",
		Text:             "/workspace",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if workspaceResult == nil || workspaceResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected workspace root replacement result, got %#v", workspaceResult)
	}
	if !operationHasActionValue(*workspaceResult.ReplaceCurrentCard, "page_local_action", "action_kind", string(control.ActionShowCommandMenu)) {
		t.Fatalf("expected workspace root opened from menu to keep menu back action, got %#v", workspaceResult.ReplaceCurrentCard.CardElements)
	}

	targetPickerResult := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionWorkspaceNewDir,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-root-1",
		Text:             "/workspace new dir",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if targetPickerResult == nil || targetPickerResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected target picker replacement result, got %#v", targetPickerResult)
	}

	hasWorkspaceBack := false
	hasPickerBack := false
	for _, button := range operationCardButtons(*targetPickerResult.ReplaceCurrentCard) {
		value := cardButtonPayload(button)
		switch value["kind"] {
		case "page_local_action":
			if value["action_kind"] == string(control.ActionWorkspaceRoot) {
				hasWorkspaceBack = true
			}
		case "target_picker_back":
			hasPickerBack = true
		}
	}
	if !hasWorkspaceBack {
		t.Fatalf("expected workspace create card to keep page-level back action, got %#v", targetPickerResult.ReplaceCurrentCard.CardElements)
	}
	if hasPickerBack {
		t.Fatalf("did not expect workspace create card to fall back to target-picker back, got %#v", targetPickerResult.ReplaceCurrentCard.CardElements)
	}
}

func TestHandleGatewayActionMenuConfigFlowKeepsReturnToGroupAfterApply(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 27, 10, 5, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")

	menuResult := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionShowCommandMenu,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-settings-1",
		Text:             "/menu send_settings",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if menuResult == nil || menuResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected menu settings replacement result, got %#v", menuResult)
	}

	configResult := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionAutoContinueCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-settings-1",
		Text:             "/autocontinue",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if configResult == nil || configResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected autocontinue config replacement result, got %#v", configResult)
	}
	if !operationHasActionValue(*configResult.ReplaceCurrentCard, "page_local_action", "action_kind", string(control.ActionShowCommandMenu)) ||
		!operationHasActionValue(*configResult.ReplaceCurrentCard, "page_local_action", "action_arg", "send_settings") {
		t.Fatalf("expected config page to keep return-to-group action, got %#v", configResult.ReplaceCurrentCard.CardElements)
	}

	applyResult := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionAutoContinueCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-settings-1",
		Text:             "/autocontinue on",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if applyResult == nil || applyResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected autocontinue apply replacement result, got %#v", applyResult)
	}
	if !operationHasActionValue(*applyResult.ReplaceCurrentCard, "page_local_action", "action_kind", string(control.ActionShowCommandMenu)) ||
		!operationHasActionValue(*applyResult.ReplaceCurrentCard, "page_local_action", "action_arg", "send_settings") {
		t.Fatalf("expected applied config card to keep return-to-group action, got %#v", applyResult.ReplaceCurrentCard.CardElements)
	}
}

func TestHandleGatewayActionMenuGoalDispatchesAndRendersResultCard(t *testing.T) {
	gateway := newLifecycleGateway()
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC),
	})
	workspaceDir := evalSymlinkForTest(t, t.TempDir())
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "proj1",
		WorkspaceRoot: workspaceDir,
		WorkspaceKey:  workspaceDir,
		ShortName:     "proj1",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "会话1", CWD: workspaceDir, Loaded: true},
		},
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-1",
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		ThreadID:         "thread-1",
	})

	var captured *agentproto.Command
	app.sendAgentCommand = func(_ string, command agentproto.Command) error {
		captured = &command
		return nil
	}

	menuResult := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionShowCommandMenu,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-goal-1",
		Text:             "/menu send_settings",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if menuResult == nil || menuResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected send_settings submenu replacement, got %#v", menuResult)
	}

	goalResult := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionGoalCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-goal-1",
		Text:             "/goal",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if goalResult != nil && goalResult.ReplaceCurrentCard != nil {
		t.Fatalf("goal get is async and must not replace the menu card synchronously, got %#v", goalResult.ReplaceCurrentCard)
	}
	if captured == nil || captured.Kind != agentproto.CommandThreadGoalGet || captured.Goal.Purpose != "user_control" {
		t.Fatalf("expected user_control goal get dispatched from menu, got %#v", captured)
	}

	resultEvents := app.service.ApplyAgentEvent("inst-1", agentproto.Event{
		Kind:      agentproto.EventThreadGoalCommandResult,
		CommandID: captured.CommandID,
		ThreadID:  "thread-1",
		ThreadGoal: &agentproto.ThreadGoalUpdate{
			ThreadID:   "thread-1",
			Objective:  "完成登录流程重构",
			Status:     "active",
			TokensUsed: 12,
		},
	})
	app.handleUIEvents(context.Background(), resultEvents)

	var sawGoalCard bool
	for _, op := range gateway.snapshotOperations() {
		if op.CardTitle == "Goal" && strings.Contains(operationCardText(op), "完成登录流程重构") {
			sawGoalCard = true
			break
		}
	}
	if !sawGoalCard {
		t.Fatalf("expected goal status result card after menu dispatch, got %#v", gateway.snapshotOperations())
	}
}

func TestHandleGatewayActionReplacesMenuCardForListHandoffInVSCodeMode(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 10, 10, 0, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/mode vscode",
	})
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-vscode-1",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		ShortName:     "droid",
		Source:        "vscode",
		Online:        true,
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionListInstances,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected inline replacement result, got %#v", result)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
	if result.ReplaceCurrentCard.CardTitle != "在线 VS Code 实例" {
		t.Fatalf("unexpected replacement card title: %#v", result.ReplaceCurrentCard)
	}
}

func TestHandleGatewayActionReplacesMenuCardForVSCodeListEmptyState(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 10, 0, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/mode vscode",
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionListInstances,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-list-empty-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected list empty-state to replace current card, got %#v", result)
	}
	if !strings.Contains(operationCardText(*result.ReplaceCurrentCard), "当前没有在线 VS Code 实例") {
		t.Fatalf("expected empty-state text in replacement card, got %#v", result.ReplaceCurrentCard.CardElements)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
}

func TestHandleGatewayActionReplacesMenuCardForVSCodeDetachedThreadCommands(t *testing.T) {
	tests := []struct {
		name  string
		kind  control.ActionKind
		text  string
		msgID string
	}{
		{name: "use", kind: control.ActionShowThreads, text: "/use", msgID: "om-menu-use-detached-1"},
		{name: "useall", kind: control.ActionShowAllThreads, text: "/useall", msgID: "om-menu-useall-detached-1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gateway := &recordingGateway{}
			app := New(":0", ":0", gateway, agentproto.ServerIdentity{
				PID:       42,
				StartedAt: time.Date(2026, 4, 19, 10, 1, 0, 0, time.UTC),
			})
			app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
			app.service.ApplySurfaceAction(control.Action{
				Kind:             control.ActionModeCommand,
				SurfaceSessionID: "surface-1",
				ChatID:           "chat-1",
				ActorUserID:      "user-1",
				Text:             "/mode vscode",
			})

			result := handleGatewayActionForTest(context.Background(), app, control.Action{
				Kind:             tt.kind,
				GatewayID:        "app-1",
				SurfaceSessionID: "surface-1",
				ChatID:           "chat-1",
				ActorUserID:      "user-1",
				MessageID:        tt.msgID,
				Text:             tt.text,
				Inbound: &control.ActionInboundMeta{
					CardDaemonLifecycleID: app.daemonLifecycleID,
				},
			})

			if result == nil || result.ReplaceCurrentCard == nil {
				t.Fatalf("expected detached %s to replace current card, got %#v", tt.text, result)
			}
			if result.ReplaceCurrentCard.CardTitle == "命令已提交" {
				t.Fatalf("did not expect %s detached state to fall back to submission anchor, got %#v", tt.text, result.ReplaceCurrentCard)
			}
			if !strings.Contains(operationCardText(*result.ReplaceCurrentCard), "请先 /list 选择一个 VS Code 实例") {
				t.Fatalf("expected detached %s guidance in replacement card, got %#v", tt.text, result.ReplaceCurrentCard.CardElements)
			}
			if len(gateway.operations) != 0 {
				t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
			}
		})
	}
}

func TestHandleGatewayActionReplacesVSCodeInstanceSelectionCardForAttachResult(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 10, 2, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/mode vscode",
	})
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-vscode-1",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		ShortName:     "droid",
		Source:        "vscode",
		Online:        true,
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionAttachInstance,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-vscode-list-1",
		InstanceID:       "inst-vscode-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected attach result to replace current selection card, got %#v", result)
	}
	if !strings.Contains(operationCardText(*result.ReplaceCurrentCard), "已接管 droid") {
		t.Fatalf("expected attach success text in replacement card, got %#v", result.ReplaceCurrentCard.CardElements)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
}

func TestHandleGatewayActionReplacesVSCodeThreadSelectionCardForUseResult(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 10, 3, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/mode vscode",
	})
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-vscode-1",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		ShortName:     "droid",
		Source:        "vscode",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "会话1", CWD: "/data/dl/droid", Loaded: true},
		},
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-vscode-1",
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionUseThread,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-vscode-use-1",
		ThreadID:         "thread-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected /use result to replace current selection card, got %#v", result)
	}
	cardText := operationCardText(*result.ReplaceCurrentCard)
	if !strings.Contains(cardText, "当前输入目标") || !strings.Contains(cardText, "droid · 会话1") {
		t.Fatalf("expected notice-family thread-selection result in replacement card, got %q / %#v", cardText, result.ReplaceCurrentCard.CardElements)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
}

func TestHandleGatewayActionReplacesMenuCardForSendFileHandoff(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 10, 10, 0, 0, 0, time.UTC),
	})
	workspaceRoot := t.TempDir()
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "headless",
		WorkspaceRoot: workspaceRoot,
		WorkspaceKey:  workspaceRoot,
		Source:        "headless",
		Managed:       true,
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-1",
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionSendFile,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected inline replacement result, got %#v", result)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
	if result.ReplaceCurrentCard.CardTitle != "选择要发送的文件" {
		t.Fatalf("unexpected replacement card title: %#v", result.ReplaceCurrentCard)
	}
}

func TestHandleGatewayActionReplacesMenuCardForHelpHandoff(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 9, 10, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionShowCommandHelp,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-help-1",
		Text:             "/help",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected inline replacement result, got %#v", result)
	}
	if result.ReplaceCurrentCard.CardTitle != "命令帮助" {
		t.Fatalf("unexpected help replacement title: %#v", result.ReplaceCurrentCard)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
}

func TestHandleGatewayActionReplacesMenuCardForCoworkersStatusHandoff(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 9, 10, 30, 0, time.UTC),
	})
	app.service.MaterializeSurface("feishu:app-1:chat:oc_room", "app-1", "oc_room", "ou_user")

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionCoworkersCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: "feishu:app-1:chat:oc_room",
		ChatID:           "oc_room",
		ActorUserID:      "ou_user",
		MessageID:        "om-menu-coworkers-1",
		Text:             "/coworkers status",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected coworkers status to replace current card, got %#v", result)
	}
	cardText := operationCardText(*result.ReplaceCurrentCard)
	if !strings.Contains(cardText, "本群机器人当前 active 数量：0") || !strings.Contains(cardText, "并发上限：1") {
		t.Fatalf("unexpected coworkers status replacement text: %q", cardText)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
}

func TestHandleGatewayActionUpdatesMenuCardForSteerAllNoopHandoff(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 9, 11, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionSteerAll,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-steer-1",
		Text:             "/steerall",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result != nil {
		t.Fatalf("expected steerall noop handoff to patch current card asynchronously, got %#v", result)
	}
	if len(gateway.operations) != 1 {
		t.Fatalf("expected one gateway patch op, got %#v", gateway.operations)
	}
	if gateway.operations[0].Kind != feishu.OperationUpdateCard || gateway.operations[0].CardTitle != "没有可并入的排队输入" {
		t.Fatalf("unexpected steerall noop patch: %#v", gateway.operations[0])
	}
}

func TestHandleGatewayActionSealsMenuCardForStopHandoff(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 9, 12, 0, 0, time.UTC),
	})
	var sent []agentproto.Command
	app.sendAgentCommand = func(_ string, command agentproto.Command) error {
		sent = append(sent, command)
		return nil
	}
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "proj1",
		WorkspaceRoot: "/data/dl/proj1",
		WorkspaceKey:  "/data/dl/proj1",
		ShortName:     "proj1",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "会话1", CWD: "/data/dl/proj1", Loaded: true},
		},
		ActiveThreadID: "thread-1",
		ActiveTurnID:   "turn-1",
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-1",
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: "surface-1",
		ThreadID:         "thread-1",
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionStop,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-stop-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected stop handoff to seal current card, got %#v", result)
	}
	if !strings.Contains(operationCardText(*result.ReplaceCurrentCard), "已向当前运行中的 turn 发送停止请求。") {
		t.Fatalf("expected stop replacement card text, got %#v", result.ReplaceCurrentCard.CardElements)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
	if len(sent) != 1 || sent[0].Kind != agentproto.CommandTurnInterrupt {
		t.Fatalf("expected one interrupt command, got %#v", sent)
	}
}

func TestHandleGatewayActionSealsMenuCardForNewThreadHandoff(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 9, 14, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "proj1",
		WorkspaceRoot: "/data/dl/proj1",
		WorkspaceKey:  "/data/dl/proj1",
		ShortName:     "proj1",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "会话1", CWD: "/data/dl/proj1", Loaded: true},
		},
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-1",
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: "surface-1",
		ThreadID:         "thread-1",
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionNewThread,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-new-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected new-thread handoff to seal current card, got %#v", result)
	}
	if !strings.Contains(operationCardText(*result.ReplaceCurrentCard), "已准备新建会话") {
		t.Fatalf("expected new-thread replacement card text, got %#v", result.ReplaceCurrentCard.CardElements)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
	snapshot := app.service.SurfaceSnapshot("surface-1")
	if snapshot == nil || snapshot.Attachment.RouteMode != string(state.RouteModeNewThreadReady) {
		t.Fatalf("expected surface to enter new-thread-ready route, got %#v", snapshot)
	}
}

func TestHandleGatewayActionSealsMenuCardForFollowHandoff(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 9, 16, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/mode vscode",
	})
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-1",
		DisplayName:             "vscode-1",
		WorkspaceRoot:           "/data/dl/proj1",
		WorkspaceKey:            "/data/dl/proj1",
		ShortName:               "vscode-1",
		Source:                  "vscode",
		Online:                  true,
		ObservedFocusedThreadID: "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "会话1", CWD: "/data/dl/proj1", Loaded: true},
		},
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-1",
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionFollowLocal,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-follow-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected follow handoff to seal current card, got %#v", result)
	}
	if result.ReplaceCurrentCard.CardTitle == "命令已提交" {
		t.Fatalf("did not expect follow handoff to fall back to submitted-anchor card, got %#v", result.ReplaceCurrentCard)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
	snapshot := app.service.SurfaceSnapshot("surface-1")
	if snapshot == nil || snapshot.Attachment.RouteMode != string(state.RouteModeFollowLocal) || snapshot.Attachment.SelectedThreadID != "thread-1" {
		t.Fatalf("expected surface to enter follow-local route, got %#v", snapshot)
	}
}

func TestHandleGatewayActionSealsMenuCardForDetachHandoff(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 9, 18, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "proj1",
		WorkspaceRoot: "/data/dl/proj1",
		WorkspaceKey:  "/data/dl/proj1",
		ShortName:     "proj1",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "会话1", CWD: "/data/dl/proj1", Loaded: true},
		},
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-1",
	})

	for _, tt := range []struct {
		name      string
		kind      control.ActionKind
		messageID string
	}{
		{name: "detach", kind: control.ActionDetach, messageID: "om-menu-detach-1"},
		{name: "workspace_detach", kind: control.ActionWorkspaceDetach, messageID: "om-menu-workspace-detach-1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result := handleGatewayActionForTest(context.Background(), app, control.Action{
				Kind:             tt.kind,
				GatewayID:        "app-1",
				SurfaceSessionID: "surface-1",
				ChatID:           "chat-1",
				ActorUserID:      "user-1",
				MessageID:        tt.messageID,
				Inbound: &control.ActionInboundMeta{
					CardDaemonLifecycleID: app.daemonLifecycleID,
				},
			})

			if result == nil || result.ReplaceCurrentCard == nil {
				t.Fatalf("expected %s handoff to seal current card, got %#v", tt.name, result)
			}
			if !strings.Contains(operationCardText(*result.ReplaceCurrentCard), "已解除对当前工作区的接管") {
				t.Fatalf("expected %s replacement card text, got %#v", tt.name, result.ReplaceCurrentCard.CardElements)
			}
			if len(gateway.operations) != 0 {
				t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
			}
			snapshot := app.service.SurfaceSnapshot("surface-1")
			if snapshot == nil || snapshot.Attachment.InstanceID != "" {
				t.Fatalf("expected %s to clear current attachment, got %#v", tt.name, snapshot)
			}

			app.service.ApplySurfaceAction(control.Action{
				Kind:             control.ActionAttachInstance,
				SurfaceSessionID: "surface-1",
				ChatID:           "chat-1",
				ActorUserID:      "user-1",
				InstanceID:       "inst-1",
			})
		})
	}
}

func TestHandleGatewayActionUpdatesMenuCardForCompactOwnerFlow(t *testing.T) {
	gateway := newLifecycleGateway()
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 9, 0, 0, 0, time.UTC),
	})
	app.sendAgentCommand = func(_ string, command agentproto.Command) error {
		if command.Kind != agentproto.CommandThreadCompactStart {
			t.Fatalf("unexpected command dispatched during compact menu handoff: %#v", command)
		}
		return nil
	}
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "proj1",
		WorkspaceRoot: "/data/dl/proj1",
		WorkspaceKey:  "/data/dl/proj1",
		ShortName:     "proj1",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "会话1", CWD: "/data/dl/proj1", Loaded: true},
		},
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-1",
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: "surface-1",
		ThreadID:         "thread-1",
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionCompact,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-compact-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result != nil {
		t.Fatalf("expected compact menu handoff to stream through gateway updates, got %#v", result)
	}
	ops := gateway.snapshotOperations()
	if len(ops) != 1 {
		t.Fatalf("expected one in-place compact card update, got %#v", ops)
	}
	if ops[0].Kind != feishu.OperationUpdateCard || ops[0].MessageID != "om-menu-compact-1" || ops[0].CardTitle != "正在压缩上下文" {
		t.Fatalf("unexpected compact owner-card update: %#v", ops[0])
	}
}

func TestHandleGatewayActionReplacesMenuCardForReviewHandoff(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 30, 10, 0, 0, 0, time.UTC),
	})
	repoRoot := initReviewModeRepo(t)
	writeReviewModeRepoFile(t, repoRoot, "docs/guide.md", "pending review change\n")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "proj1",
		WorkspaceRoot: repoRoot,
		WorkspaceKey:  repoRoot,
		ShortName:     "proj1",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "会话1", CWD: repoRoot, Loaded: true},
		},
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-1",
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionUseThread,
		SurfaceSessionID: "surface-1",
		ThreadID:         "thread-1",
	})

	menuResult := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionShowCommandMenu,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-review-1",
		Text:             "/menu common_tools",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if menuResult == nil || menuResult.ReplaceCurrentCard == nil {
		t.Fatalf("expected menu group replacement result, got %#v", menuResult)
	}

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionReviewCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-review-1",
		Text:             "/review",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected menu review handoff to replace current card, got %#v", result)
	}
	if result.ReplaceCurrentCard.CardTitle != "审阅代码变更" {
		t.Fatalf("unexpected review replacement title: %#v", result.ReplaceCurrentCard)
	}
	if !operationHasActionValue(*result.ReplaceCurrentCard, "page_local_action", "action_kind", string(control.ActionReviewStartUncommitted)) {
		t.Fatalf("expected review root to keep local uncommitted-review action, got %#v", result.ReplaceCurrentCard.CardElements)
	}
	if !operationHasActionValue(*result.ReplaceCurrentCard, "page_local_action", "action_kind", string(control.ActionReviewOpenCommitPicker)) {
		t.Fatalf("expected review root to keep local commit-picker action, got %#v", result.ReplaceCurrentCard.CardElements)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
}

func TestHandleGatewayActionReplacesMenuCardWhenSendFileUnavailable(t *testing.T) {
	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 4, 19, 9, 5, 0, 0, time.UTC),
	})
	app.service.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/mode vscode",
	})

	result := handleGatewayActionForTest(context.Background(), app, control.Action{
		Kind:             control.ActionSendFile,
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		MessageID:        "om-menu-sendfile-1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})

	if result == nil || result.ReplaceCurrentCard == nil {
		t.Fatalf("expected inline replacement result, got %#v", result)
	}
	if result.ReplaceCurrentCard.CardTitle != "当前不能发送文件" {
		t.Fatalf("unexpected unavailable replacement title: %#v", result.ReplaceCurrentCard)
	}
	if len(gateway.operations) != 0 {
		t.Fatalf("expected no appended gateway operations, got %#v", gateway.operations)
	}
}
