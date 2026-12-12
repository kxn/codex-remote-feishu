package orchestrator

import (
	"errors"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestHeadlessSlowStartNoticeEmittedOnceAndErrorsStillReported(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	svc := NewService(func() time.Time { return now }, Config{
		HeadlessLaunchWait:            30 * time.Second,
		HeadlessLaunchSlowNoticeDelay: 8 * time.Second,
	}, nil)
	svc.MaterializeSurfaceResumeContract("surface-1", "app-1", "chat-1", "user-1", state.HeadlessCodexSurfaceBackendContract("default"), state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	svc.root.Surfaces["surface-1"].PendingHeadless = &state.HeadlessLaunchRecord{
		InstanceID:   "inst-headless-1",
		ThreadID:     "thread-1",
		ThreadTitle:  "测试会话",
		WorkspaceKey: "/tmp/workspace/app",
		ThreadCWD:    "/tmp/workspace/app",
		RequestedAt:  now,
		ExpiresAt:    now.Add(30 * time.Second),
		Status:       state.HeadlessLaunchStarting,
		Purpose:      state.HeadlessLaunchPurposeThreadRestore,
		AutoRestore:  true,
	}

	// Before delay: no notice.
	now = now.Add(5 * time.Second)
	if events := svc.Tick(now); len(events) != 0 {
		t.Fatalf("expected no notice before slow delay, got %#v", events)
	}

	// At/after delay: emits headless_start_slow once.
	now = now.Add(4 * time.Second)
	events := svc.Tick(now)
	if len(events) != 1 || events[0].Notice == nil || events[0].Notice.Code != "headless_start_slow" {
		t.Fatalf("expected single headless_start_slow notice, got %#v", events)
	}

	// Subsequent ticks before expiry do not repeat slow notice.
	now = now.Add(5 * time.Second)
	if repeat := svc.Tick(now); len(repeat) != 0 {
		t.Fatalf("expected slow notice not to repeat, got %#v", repeat)
	}

	// Timeout still emits failure notice.
	now = now.Add(20 * time.Second)
	timeoutEvents := svc.Tick(now)
	sawTimeout := false
	for _, ev := range timeoutEvents {
		if ev.Notice != nil && ev.Notice.Code == "headless_restore_start_timeout" {
			sawTimeout = true
		}
	}
	if !sawTimeout {
		t.Fatalf("expected timeout error notice on expiry, got %#v", timeoutEvents)
	}

	// Explicit launch failure still emits failure notice.
	svc.root.Surfaces["surface-1"].PendingHeadless = &state.HeadlessLaunchRecord{
		InstanceID:   "inst-headless-2",
		ThreadID:     "thread-1",
		WorkspaceKey: "/tmp/workspace/app",
		ThreadCWD:    "/tmp/workspace/app",
		RequestedAt:  now,
		ExpiresAt:    now.Add(30 * time.Second),
		Status:       state.HeadlessLaunchStarting,
		Purpose:      state.HeadlessLaunchPurposeThreadRestore,
		AutoRestore:  true,
	}
	failEvents := svc.HandleHeadlessLaunchFailed("surface-1", "inst-headless-2", errors.New("boom"))
	if len(failEvents) == 0 || failEvents[0].Notice == nil || failEvents[0].Notice.Code != "headless_restore_start_failed" {
		t.Fatalf("expected failure notice on HandleHeadlessLaunchFailed, got %#v", failEvents)
	}
}

func TestPlannedDisconnectAndAutoRestoreStayQuiet(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 10, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeSurfaceResumeContract("surface-1", "app-1", "chat-1", "user-1", state.HeadlessCodexSurfaceBackendContract("default"), state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-old",
		DisplayName:   "headless",
		WorkspaceRoot: "/tmp/workspace/app",
		WorkspaceKey:  "/tmp/workspace/app",
		ShortName:     "headless",
		Backend:       agentproto.BackendCodex,
		Source:        "headless",
		Managed:       true,
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "任务", CWD: "/tmp/workspace/app", Loaded: true},
		},
	})
	svc.root.Surfaces["surface-1"].AttachedInstanceID = "inst-old"
	svc.root.Surfaces["surface-1"].ClaimedWorkspaceKey = "/tmp/workspace/app"
	svc.root.Surfaces["surface-1"].RouteMode = state.RouteModePinned
	svc.root.Surfaces["surface-1"].SelectedThreadID = "thread-1"

	disconnectEvents := svc.ApplyInstanceDisconnectedWithOptions("inst-old", InstanceDisconnectOptions{
		SuppressOfflineNotice: true,
	})
	for _, ev := range disconnectEvents {
		if ev.Notice != nil && ev.Notice.Code == "attached_instance_offline" {
			t.Fatalf("expected no offline notice on planned disconnect, got %#v", disconnectEvents)
		}
	}

	svc.root.Surfaces["surface-1"].PendingHeadless = &state.HeadlessLaunchRecord{
		InstanceID:   "inst-new",
		ThreadID:     "thread-1",
		WorkspaceKey: "/tmp/workspace/app",
		ThreadCWD:    "/tmp/workspace/app",
		RequestedAt:  now,
		ExpiresAt:    now.Add(30 * time.Second),
		Status:       state.HeadlessLaunchStarting,
		Purpose:      state.HeadlessLaunchPurposeThreadRestore,
		AutoRestore:  true,
	}
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-new",
		DisplayName:   "headless",
		WorkspaceRoot: "/tmp/workspace/app",
		WorkspaceKey:  "/tmp/workspace/app",
		ShortName:     "headless",
		Backend:       agentproto.BackendCodex,
		Source:        "headless",
		Managed:       true,
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})

	connectEvents := svc.ApplyInstanceConnected("inst-new")
	for _, ev := range connectEvents {
		if ev.Notice != nil {
			t.Fatalf("expected no takeover success notice on auto-restore connect, got %#v", connectEvents)
		}
	}
	snap := svc.SurfaceSnapshot("surface-1")
	if snap == nil || snap.Attachment.InstanceID != "inst-new" || snap.Attachment.SelectedThreadID != "thread-1" {
		t.Fatalf("expected surface attached to inst-new/thread-1, got %#v", snap)
	}
}
