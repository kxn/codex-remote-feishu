package orchestrator

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestVSCodeModeListHeadlessOnlyReturnsNoVSCodeNotice(t *testing.T) {
	now := time.Date(2026, 4, 3, 12, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-headless-1",
		DisplayName:   "headless",
		WorkspaceRoot: "/data/dl/runtime/headless",
		WorkspaceKey:  "/data/dl/runtime/headless",
		ShortName:     "headless",
		Source:        "headless",
		Managed:       true,
		Online:        true,
	})
	modeEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		Text:             "/mode vscode",
	})
	if len(modeEvents) != 1 || modeEvents[0].Notice == nil || modeEvents[0].Notice.Code != "mode_vscode_retired" {
		t.Fatalf("expected /mode vscode to fail closed as retired, got %#v", modeEvents)
	}

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionListInstances,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
	})

	if len(events) != 1 || events[0].TargetPickerView == nil {
		t.Fatalf("expected headless /list to open target picker after retired /mode vscode, got %#v", events)
	}
	view := targetPickerFromEvent(t, events[0])
	if view.Source != control.TargetPickerRequestSourceList {
		t.Fatalf("expected /list picker source, got %#v", view)
	}
	if _, ok := targetPickerWorkspaceOption(view, "/data/dl/runtime/headless"); !ok {
		t.Fatalf("expected headless workspace option in target picker, got %#v", view.WorkspaceOptions)
	}
}
