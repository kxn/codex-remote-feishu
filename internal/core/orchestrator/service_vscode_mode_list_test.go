package orchestrator

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestClaudeModeListUsesHeadlessWorkspacePicker(t *testing.T) {
	now := time.Date(2026, 4, 30, 9, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-claude-1",
		DisplayName:   "repo",
		WorkspaceRoot: "/data/dl/repo",
		WorkspaceKey:  "/data/dl/repo",
		ShortName:     "repo",
		Backend:       agentproto.BackendClaude,
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "Claude 会话", CWD: "/data/dl/repo", Loaded: true},
		},
	})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-claude",
		ChatID:           "chat-claude",
		ActorUserID:      "user-claude",
		Text:             "/mode claude",
	})

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionListInstances,
		SurfaceSessionID: "surface-claude",
		ChatID:           "chat-claude",
		ActorUserID:      "user-claude",
	})

	if len(events) != 1 || events[0].TargetPickerView == nil {
		t.Fatalf("expected headless /list to open target picker in claude mode, got %#v", events)
	}
	view := events[0].TargetPickerView
	if view.Source != control.TargetPickerRequestSourceList {
		t.Fatalf("expected claude /list to keep headless source, got %#v", view)
	}
	if _, ok := targetPickerWorkspaceOption(view, "/data/dl/repo"); !ok {
		t.Fatalf("expected claude /list to include workspace option, got %#v", view.WorkspaceOptions)
	}
}

func TestVSCodeModeListFiltersOutHeadlessInstances(t *testing.T) {
	now := time.Date(2026, 4, 3, 12, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-vscode-1",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		ShortName:     "droid",
		Source:        "vscode",
		Online:        true,
	})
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

	if len(events) != 1 {
		t.Fatalf("expected one target picker event, got %#v", events)
	}
	view := targetPickerFromEvent(t, events[0])
	if view.Source != control.TargetPickerRequestSourceList {
		t.Fatalf("expected /list picker source, got %#v", view)
	}
	if _, ok := targetPickerWorkspaceOption(view, "/data/dl/droid"); !ok {
		t.Fatalf("expected /data/dl/droid workspace option, got %#v", view.WorkspaceOptions)
	}
	if _, ok := targetPickerWorkspaceOption(view, "/data/dl/runtime/headless"); !ok {
		t.Fatalf("expected headless workspace option, got %#v", view.WorkspaceOptions)
	}
}

func TestVSCodeModeListShowsCurrentInstanceSummaryAndFocusSortedCandidates(t *testing.T) {
	now := time.Date(2026, 4, 10, 14, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	materializeVSCodeSurfaceForTest(svc, "surface-main")
	materializeVSCodeSurfaceForTest(svc, "surface-busy")
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-current",
		DisplayName:             "droid",
		WorkspaceRoot:           "/data/dl/droid",
		WorkspaceKey:            "/data/dl/droid",
		ShortName:               "droid",
		Source:                  "vscode",
		Online:                  true,
		ObservedFocusedThreadID: "thread-current",
		Threads: map[string]*state.ThreadRecord{
			"thread-current": {ThreadID: "thread-current", Name: "当前实例会话", CWD: "/data/dl/droid", LastUsedAt: now.Add(-5 * time.Minute)},
		},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-focus",
		DisplayName:             "web",
		WorkspaceRoot:           "/data/dl/web",
		WorkspaceKey:            "/data/dl/web",
		ShortName:               "web",
		Source:                  "vscode",
		Online:                  true,
		ObservedFocusedThreadID: "thread-focus",
		Threads: map[string]*state.ThreadRecord{
			"thread-focus": {ThreadID: "thread-focus", Name: "当前焦点线程", CWD: "/data/dl/web", LastUsedAt: now.Add(-2 * time.Minute)},
		},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-wait",
		DisplayName:   "admin",
		WorkspaceRoot: "/data/dl/admin",
		WorkspaceKey:  "/data/dl/admin",
		ShortName:     "admin",
		Source:        "vscode",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-wait": {ThreadID: "thread-wait", Name: "旧会话", CWD: "/data/dl/admin", LastUsedAt: now.Add(-1 * time.Hour)},
		},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-busy",
		DisplayName:   "ops",
		WorkspaceRoot: "/data/dl/ops",
		WorkspaceKey:  "/data/dl/ops",
		ShortName:     "ops",
		Source:        "vscode",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-busy": {ThreadID: "thread-busy", Name: "值班处理", CWD: "/data/dl/ops", LastUsedAt: now.Add(-30 * time.Minute)},
		},
	})

	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-main", ChatID: "chat-main", ActorUserID: "user-main", InstanceID: "inst-current"})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-busy", ChatID: "chat-busy", ActorUserID: "user-busy", InstanceID: "inst-busy"})

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionListInstances,
		SurfaceSessionID: "surface-main",
		ChatID:           "chat-main",
		ActorUserID:      "user-main",
	})

	if len(events) != 1 {
		t.Fatalf("expected one target picker event, got %#v", events)
	}
	view := targetPickerFromEvent(t, events[0])
	if view.Source != control.TargetPickerRequestSourceList || view.SelectedWorkspaceKey != "/data/dl/droid" {
		t.Fatalf("expected headless /list picker rooted at current workspace, got %#v", view)
	}
	if _, ok := targetPickerWorkspaceOption(view, "/data/dl/droid"); !ok {
		t.Fatalf("expected current workspace option in picker, got %#v", view.WorkspaceOptions)
	}
	if _, ok := targetPickerWorkspaceOption(view, "/data/dl/web"); !ok {
		t.Fatalf("expected web workspace option in picker, got %#v", view.WorkspaceOptions)
	}
	if _, ok := targetPickerWorkspaceOption(view, "/data/dl/admin"); !ok {
		t.Fatalf("expected admin workspace option in picker, got %#v", view.WorkspaceOptions)
	}
	if _, ok := targetPickerWorkspaceOption(view, "/data/dl/ops"); ok {
		t.Fatalf("expected busy workspace option to be filtered out, got %#v", view.WorkspaceOptions)
	}
}

func TestVSCodeModeListBuildsStructuredInstanceSelectionView(t *testing.T) {
	now := time.Date(2026, 4, 10, 14, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	materializeVSCodeSurfaceForTest(svc, "surface-main")
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-current",
		DisplayName:             "droid",
		WorkspaceRoot:           "/data/dl/droid",
		WorkspaceKey:            "/data/dl/droid",
		ShortName:               "droid",
		Source:                  "vscode",
		Online:                  true,
		ObservedFocusedThreadID: "thread-current",
		Threads: map[string]*state.ThreadRecord{
			"thread-current": {ThreadID: "thread-current", Name: "当前实例会话", CWD: "/data/dl/droid", LastUsedAt: now.Add(-5 * time.Minute)},
		},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:              "inst-focus",
		DisplayName:             "web",
		WorkspaceRoot:           "/data/dl/web",
		WorkspaceKey:            "/data/dl/web",
		ShortName:               "web",
		Source:                  "vscode",
		Online:                  true,
		ObservedFocusedThreadID: "thread-focus",
		Threads: map[string]*state.ThreadRecord{
			"thread-focus": {ThreadID: "thread-focus", Name: "当前焦点线程", CWD: "/data/dl/web", LastUsedAt: now.Add(-2 * time.Minute)},
		},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface-main", ChatID: "chat-main", ActorUserID: "user-main", InstanceID: "inst-current"})

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionListInstances,
		SurfaceSessionID: "surface-main",
		ChatID:           "chat-main",
		ActorUserID:      "user-main",
	})

	if len(events) != 1 {
		t.Fatalf("expected one target picker event, got %#v", events)
	}
	view := targetPickerFromEvent(t, events[0])
	if view.Source != control.TargetPickerRequestSourceList || view.SelectedWorkspaceKey != "/data/dl/droid" {
		t.Fatalf("expected headless /list target picker view, got %#v", view)
	}
	if len(view.WorkspaceOptions) != 2 {
		t.Fatalf("expected 2 workspace options in target picker, got %#v", view.WorkspaceOptions)
	}
}
