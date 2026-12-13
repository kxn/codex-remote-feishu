package orchestrator

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestTransitionSurfaceRouteCoreMaintainsClaimsAcrossStates(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "修复登录流程", CWD: "/data/dl/droid", Loaded: true},
		},
	})
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	inst := svc.root.Instances["inst-1"]

	if !svc.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID: "inst-1",
		WorkspaceKey:       "/data/dl/droid",
		RouteMode:          state.RouteModePinned,
		SelectedThreadID:   "thread-1",
		ThreadClaimPolicy:  surfaceRouteThreadClaimVisible,
	}) {
		t.Fatal("expected pinned route transition to succeed")
	}
	if surface.AttachedInstanceID != "inst-1" || surface.SelectedThreadID != "thread-1" || surface.RouteMode != state.RouteModePinned {
		t.Fatalf("unexpected pinned route state: %#v", surface)
	}
	if claim := svc.workspaceClaims["/data/dl/droid"]; claim == nil || claim.SurfaceSessionID != "surface-1" {
		t.Fatalf("expected workspace claim for surface-1, got %#v", claim)
	}
	if claim := svc.instanceClaims["inst-1"]; claim == nil || claim.SurfaceSessionID != "surface-1" {
		t.Fatalf("expected instance claim for surface-1, got %#v", claim)
	}
	if claim := svc.threadClaims["thread-1"]; claim == nil || claim.SurfaceSessionID != "surface-1" {
		t.Fatalf("expected thread claim for surface-1, got %#v", claim)
	}

	if !svc.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID:   "inst-1",
		RouteMode:            state.RouteModeNewThreadReady,
		PreparedThreadCWD:    "/data/dl/droid",
		PreparedFromThreadID: "thread-1",
	}) {
		t.Fatal("expected new-thread-ready transition to succeed")
	}
	if surface.RouteMode != state.RouteModeNewThreadReady || surface.SelectedThreadID != "" || surface.PreparedThreadCWD != "/data/dl/droid" || surface.PreparedFromThreadID != "thread-1" {
		t.Fatalf("unexpected new-thread-ready state: %#v", surface)
	}
	if claim := svc.threadClaims["thread-1"]; claim != nil {
		t.Fatalf("expected thread claim to be released, got %#v", claim)
	}
	if claim := svc.instanceClaims["inst-1"]; claim == nil || claim.SurfaceSessionID != "surface-1" {
		t.Fatalf("expected instance claim to remain, got %#v", claim)
	}
	if claim := svc.workspaceClaims["/data/dl/droid"]; claim == nil || claim.SurfaceSessionID != "surface-1" {
		t.Fatalf("expected workspace claim to remain, got %#v", claim)
	}

	if !svc.transitionSurfaceRouteCore(surface, nil, surfaceRouteCoreState{WorkspaceKey: "/data/dl/droid"}) {
		t.Fatal("expected detached transition with workspace memory to succeed")
	}
	if surface.AttachedInstanceID != "" || surface.SelectedThreadID != "" || surface.RouteMode != state.RouteModeUnbound {
		t.Fatalf("unexpected detached route state: %#v", surface)
	}
	if surface.PreparedThreadCWD != "" || surface.PreparedFromThreadID != "" {
		t.Fatalf("expected prepared-new-thread state to be cleared, got %#v", surface)
	}
	if surface.ClaimedWorkspaceKey != "/data/dl/droid" {
		t.Fatalf("expected detached workspace memory, got %q", surface.ClaimedWorkspaceKey)
	}
	if claim := svc.workspaceClaims["/data/dl/droid"]; claim != nil {
		t.Fatalf("expected active workspace claim to be released on detach, got %#v", claim)
	}
	if claim := svc.instanceClaims["inst-1"]; claim != nil {
		t.Fatalf("expected active instance claim to be released on detach, got %#v", claim)
	}
}

func TestSurfaceCurrentWorkspaceKeyUsesPendingThreadCWDWhenWorkspaceConflicts(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 1, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	surface.ProductMode = state.ProductModeNormal
	surface.ClaimedWorkspaceKey = "/data/dl/repo"
	surface.PendingHeadless = &state.HeadlessLaunchRecord{
		WorkspaceKey:     "/data/dl/repo",
		ThreadCWD:        "/data/dl/other",
		PrepareNewThread: true,
	}

	want := state.ResolveHeadlessResumeWorkspaceKey("/data/dl/repo", "/data/dl/other")
	if got := svc.surfaceCurrentWorkspaceKey(surface); got != want {
		t.Fatalf("surfaceCurrentWorkspaceKey() = %q, want resolved pending workspace %q", got, want)
	}
	if surface.ClaimedWorkspaceKey != want {
		t.Fatalf("expected surface claim to persist resolved pending workspace %q, got %q", want, surface.ClaimedWorkspaceKey)
	}
}

func TestFinishWorkspaceRouteRestartPendingRouteUsesResolvedThreadCWDWhenClaimConflicts(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 1, 30, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	surface.ProductMode = state.ProductModeNormal
	surface.ClaimedWorkspaceKey = "/data/dl/repo"
	pending := &state.HeadlessLaunchRecord{
		WorkspaceKey:     "/data/dl/repo",
		ThreadCWD:        "/data/dl/other",
		PrepareNewThread: true,
		Purpose:          state.HeadlessLaunchPurposeWorkspaceRouteRestart,
	}

	svc.finishWorkspaceRouteRestartPendingRoute(surface, pending)

	want := state.ResolveHeadlessResumeWorkspaceKey("/data/dl/repo", "/data/dl/other")
	if surface.ClaimedWorkspaceKey != want {
		t.Fatalf("expected workspace-route restart to preserve resolved pending workspace %q, got %#v", want, surface)
	}
}

func TestFinishPromptDispatchRestartPendingRouteUsesPendingWorkspaceRootWhenSurfaceClaimConflicts(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 1, 35, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	surface.ProductMode = state.ProductModeNormal
	surface.ClaimedWorkspaceKey = "/data/dl/old"
	pending := &state.HeadlessLaunchRecord{
		WorkspaceKey: "/data/dl/repo",
		ThreadCWD:    "/data/dl/repo/pkg",
		Purpose:      state.HeadlessLaunchPurposePromptDispatchRestart,
	}

	svc.finishPromptDispatchRestartPendingRoute(surface, pending)

	want := state.ResolveHeadlessResumeWorkspaceKey("/data/dl/repo", "/data/dl/repo/pkg")
	if surface.ClaimedWorkspaceKey != want {
		t.Fatalf("expected prompt restart recovery to use pending workspace root %q, got %#v", want, surface)
	}
}

func TestFinishWorkspaceRouteRestartPendingRouteUsesPendingWorkspaceRootWhenSurfaceClaimConflicts(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 1, 40, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	surface.ProductMode = state.ProductModeNormal
	surface.ClaimedWorkspaceKey = "/data/dl/old"
	pending := &state.HeadlessLaunchRecord{
		WorkspaceKey:     "/data/dl/repo",
		ThreadCWD:        "/data/dl/repo/pkg",
		PrepareNewThread: true,
		Purpose:          state.HeadlessLaunchPurposeWorkspaceRouteRestart,
	}

	svc.finishWorkspaceRouteRestartPendingRoute(surface, pending)

	want := state.ResolveHeadlessResumeWorkspaceKey("/data/dl/repo", "/data/dl/repo/pkg")
	if surface.ClaimedWorkspaceKey != want {
		t.Fatalf("expected workspace-route restart recovery to use pending workspace root %q, got %#v", want, surface)
	}
}

func TestAttachHeadlessWorkspaceRouteRestartUsesResolvedPendingWorkspace(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 1, 45, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	surface.ProductMode = state.ProductModeNormal
	surface.ClaimedWorkspaceKey = "/data/dl/repo"
	pending := &state.HeadlessLaunchRecord{
		InstanceID:       "inst-restarted",
		WorkspaceKey:     "/data/dl/repo",
		ThreadCWD:        "/data/dl/other",
		PrepareNewThread: true,
		Purpose:          state.HeadlessLaunchPurposeWorkspaceRouteRestart,
	}
	surface.PendingHeadless = pending
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    pending.InstanceID,
		DisplayName:   "repo",
		WorkspaceRoot: "/data/dl/repo",
		WorkspaceKey:  "/data/dl/repo",
		Source:        "headless",
		Managed:       true,
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})

	events := svc.ApplyInstanceConnected(pending.InstanceID)

	want := state.ResolveHeadlessResumeWorkspaceKey("/data/dl/repo", "/data/dl/other")
	if surface.PendingHeadless != nil ||
		surface.AttachedInstanceID != pending.InstanceID ||
		surface.RouteMode != state.RouteModeNewThreadReady ||
		surface.PreparedThreadCWD != want ||
		surface.ClaimedWorkspaceKey != want {
		t.Fatalf("expected workspace-route restart attach to use resolved pending workspace %q, surface=%#v events=%#v", want, surface, events)
	}
	if inst := svc.root.Instances[pending.InstanceID]; inst.WorkspaceKey != want || inst.WorkspaceRoot != want {
		t.Fatalf("expected managed instance to retarget resolved workspace %q, got %#v", want, inst)
	}
}

func TestAttachHeadlessPromptDispatchRestartUsesPendingWorkspaceRootWhenInstanceConflicts(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 1, 50, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	surface.ProductMode = state.ProductModeNormal
	surface.ClaimedWorkspaceKey = "/data/dl/old"
	pending := &state.HeadlessLaunchRecord{
		InstanceID:       "inst-restarted",
		WorkspaceKey:     "/data/dl/repo",
		ThreadCWD:        "/data/dl/repo/pkg",
		PrepareNewThread: true,
		Purpose:          state.HeadlessLaunchPurposePromptDispatchRestart,
	}
	surface.PendingHeadless = pending
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    pending.InstanceID,
		DisplayName:   "old",
		WorkspaceRoot: "/data/dl/old",
		WorkspaceKey:  "/data/dl/old",
		Source:        "headless",
		Managed:       true,
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})

	events := svc.ApplyInstanceConnected(pending.InstanceID)

	want := state.ResolveHeadlessResumeWorkspaceKey("/data/dl/repo", "/data/dl/repo/pkg")
	if surface.PendingHeadless != nil ||
		surface.AttachedInstanceID != pending.InstanceID ||
		surface.RouteMode != state.RouteModeNewThreadReady ||
		surface.PreparedThreadCWD != "/data/dl/repo/pkg" ||
		surface.ClaimedWorkspaceKey != want {
		t.Fatalf("expected prompt restart attach to use pending workspace root %q, surface=%#v events=%#v", want, surface, events)
	}
	if inst := svc.root.Instances[pending.InstanceID]; inst.WorkspaceKey != want || inst.WorkspaceRoot != want {
		t.Fatalf("expected managed instance to retarget pending workspace root %q, got %#v", want, inst)
	}
}

func TestTransitionSurfaceRouteCoreOwnsPreparedAt(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 2, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	inst := svc.root.Instances["inst-1"]

	if !svc.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID:   "inst-1",
		WorkspaceKey:         "/data/dl/droid",
		RouteMode:            state.RouteModeNewThreadReady,
		PreparedThreadCWD:    "/data/dl/droid",
		PreparedFromThreadID: "thread-1",
	}) {
		t.Fatal("expected new-thread-ready route transition to succeed")
	}

	if !surface.PreparedAt.Equal(now) {
		t.Fatalf("expected route core to stamp prepared route at %s, got %s", now, surface.PreparedAt)
	}
}

func TestDetachedExecutionReattachCleanupClearsPreparedRouteThroughRouteCore(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 3, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	surface.ProductMode = state.ProductModeNormal
	surface.ClaimedWorkspaceKey = "/data/dl/droid"
	surface.RouteMode = state.RouteModeNewThreadReady
	surface.PreparedThreadCWD = "/data/dl/droid"
	surface.PreparedFromThreadID = "thread-1"
	surface.PreparedAt = now.Add(-time.Minute)

	svc.prepareSurfaceForExecutionReattachWithOverlayCleanup(surface, surfaceOverlayRouteCleanupOptions{})

	if surface.RouteMode != state.RouteModeUnbound || surface.PreparedThreadCWD != "" || surface.PreparedFromThreadID != "" || !surface.PreparedAt.IsZero() {
		t.Fatalf("expected detached cleanup to leave a valid unbound route, got %#v", surface)
	}
	if surface.ClaimedWorkspaceKey != "/data/dl/droid" {
		t.Fatalf("expected detached cleanup to preserve workspace memory, got %q", surface.ClaimedWorkspaceKey)
	}
}

func TestRouteCorePreparedRouteCleanupPreservesAttachedUnboundClaims(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 4, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "droid",
		WorkspaceRoot: "/data/dl/droid",
		WorkspaceKey:  "/data/dl/droid",
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	inst := svc.root.Instances["inst-1"]
	if !svc.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID:   "inst-1",
		WorkspaceKey:         "/data/dl/droid",
		RouteMode:            state.RouteModeNewThreadReady,
		PreparedThreadCWD:    "/data/dl/droid",
		PreparedFromThreadID: "thread-1",
	}) {
		t.Fatal("expected new-thread-ready route transition to succeed")
	}

	if !svc.clearPreparedNewThreadRouteCore(surface) {
		t.Fatal("expected route core prepared-route cleanup to succeed")
	}

	if surface.AttachedInstanceID != "inst-1" || surface.RouteMode != state.RouteModeUnbound || surface.SelectedThreadID != "" {
		t.Fatalf("expected attached-unbound route after cleanup, got %#v", surface)
	}
	if surface.PreparedThreadCWD != "" || surface.PreparedFromThreadID != "" || !surface.PreparedAt.IsZero() {
		t.Fatalf("expected prepared route carriers to be cleared, got %#v", surface)
	}
	if claim := svc.instanceClaims["inst-1"]; claim == nil || claim.SurfaceSessionID != "surface-1" {
		t.Fatalf("expected instance claim to remain with attached cleanup, got %#v", claim)
	}
	if claim := svc.workspaceClaims["/data/dl/droid"]; claim == nil || claim.SurfaceSessionID != "surface-1" {
		t.Fatalf("expected workspace claim to remain with attached cleanup, got %#v", claim)
	}
}

func TestTransitionSurfaceRouteCoreRejectsConflictingAttachWithoutMutation(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "droid-1",
		WorkspaceRoot: "/data/dl/droid-1",
		WorkspaceKey:  "/data/dl/droid-1",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "A", CWD: "/data/dl/droid-1", Loaded: true},
		},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-2",
		DisplayName:   "droid-2",
		WorkspaceRoot: "/data/dl/droid-2",
		WorkspaceKey:  "/data/dl/droid-2",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-2": {ThreadID: "thread-2", Name: "B", CWD: "/data/dl/droid-2", Loaded: true},
		},
	})
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	svc.MaterializeSurface("surface-2", "app-1", "chat-2", "user-2")
	first := svc.root.Surfaces["surface-1"]
	second := svc.root.Surfaces["surface-2"]

	if !svc.transitionSurfaceRouteCore(first, svc.root.Instances["inst-1"], surfaceRouteCoreState{
		AttachedInstanceID: "inst-1",
		WorkspaceKey:       "/data/dl/droid-1",
		RouteMode:          state.RouteModePinned,
		SelectedThreadID:   "thread-1",
		ThreadClaimPolicy:  surfaceRouteThreadClaimVisible,
	}) {
		t.Fatal("expected first surface attach to succeed")
	}
	if !svc.transitionSurfaceRouteCore(second, svc.root.Instances["inst-2"], surfaceRouteCoreState{
		AttachedInstanceID: "inst-2",
		WorkspaceKey:       "/data/dl/droid-2",
		RouteMode:          state.RouteModePinned,
		SelectedThreadID:   "thread-2",
		ThreadClaimPolicy:  surfaceRouteThreadClaimVisible,
	}) {
		t.Fatal("expected second surface attach to succeed")
	}

	if svc.transitionSurfaceRouteCore(second, svc.root.Instances["inst-1"], surfaceRouteCoreState{
		AttachedInstanceID: "inst-1",
		WorkspaceKey:       "/data/dl/droid-1",
		RouteMode:          state.RouteModeUnbound,
	}) {
		t.Fatal("expected conflicting attach to fail")
	}

	if second.AttachedInstanceID != "inst-2" || second.SelectedThreadID != "thread-2" || second.RouteMode != state.RouteModePinned {
		t.Fatalf("surface-2 mutated on failed attach: %#v", second)
	}
	if claim := svc.workspaceClaims["/data/dl/droid-2"]; claim == nil || claim.SurfaceSessionID != "surface-2" {
		t.Fatalf("expected workspace-2 claim to stay on surface-2, got %#v", claim)
	}
	if claim := svc.instanceClaims["inst-2"]; claim == nil || claim.SurfaceSessionID != "surface-2" {
		t.Fatalf("expected instance-2 claim to stay on surface-2, got %#v", claim)
	}
	if claim := svc.threadClaims["thread-2"]; claim == nil || claim.SurfaceSessionID != "surface-2" {
		t.Fatalf("expected thread-2 claim to stay on surface-2, got %#v", claim)
	}
}

func TestTransitionSurfaceRouteCoreAllowsSameRoomWorkspaceOwnerButKeepsInstanceExclusive(t *testing.T) {
	now := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "shared-a",
		WorkspaceRoot: "/data/dl/shared",
		WorkspaceKey:  "/data/dl/shared",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "A", CWD: "/data/dl/shared", Loaded: true},
		},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-2",
		DisplayName:   "shared-b",
		WorkspaceRoot: "/data/dl/shared",
		WorkspaceKey:  "/data/dl/shared",
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-2": {ThreadID: "thread-2", Name: "B", CWD: "/data/dl/shared", Loaded: true},
		},
	})
	svc.MaterializeSurface("feishu:app-1:chat:oc_room", "app-1", "oc_room", "user-1")
	svc.MaterializeSurface("feishu:app-2:chat:oc_room", "app-2", "oc_room", "user-2")
	first := svc.root.Surfaces["feishu:app-1:chat:oc_room"]
	second := svc.root.Surfaces["feishu:app-2:chat:oc_room"]

	if !svc.transitionSurfaceRouteCore(first, svc.root.Instances["inst-1"], surfaceRouteCoreState{
		AttachedInstanceID: "inst-1",
		WorkspaceKey:       "/data/dl/shared",
		RouteMode:          state.RouteModePinned,
		SelectedThreadID:   "thread-1",
		ThreadClaimPolicy:  surfaceRouteThreadClaimVisible,
	}) {
		t.Fatal("expected first room surface attach to succeed")
	}
	if !svc.transitionSurfaceRouteCore(second, svc.root.Instances["inst-2"], surfaceRouteCoreState{
		AttachedInstanceID: "inst-2",
		WorkspaceKey:       "/data/dl/shared",
		RouteMode:          state.RouteModePinned,
		SelectedThreadID:   "thread-2",
		ThreadClaimPolicy:  surfaceRouteThreadClaimVisible,
	}) {
		t.Fatal("expected second same-room surface to share workspace claim with a different instance/thread")
	}
	if claim := svc.workspaceClaims["/data/dl/shared"]; claim == nil || claim.OwnerScope != workspaceClaimOwnerRoom || claim.OwnerID != "feishu:chat:oc_room" {
		t.Fatalf("expected room workspace claim, got %#v", claim)
	}

	if svc.transitionSurfaceRouteCore(second, svc.root.Instances["inst-1"], surfaceRouteCoreState{
		AttachedInstanceID: "inst-1",
		WorkspaceKey:       "/data/dl/shared",
		RouteMode:          state.RouteModePinned,
		SelectedThreadID:   "thread-1",
		ThreadClaimPolicy:  surfaceRouteThreadClaimVisible,
	}) {
		t.Fatal("expected same-room attach to claimed instance/thread to remain rejected")
	}
}

func TestTransitionSurfaceRouteCoreRejectsHeadlessThreadOutsideAttachedWorkspace(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 5, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-1",
		DisplayName:   "repo-a",
		WorkspaceRoot: "/data/dl/repo-a",
		WorkspaceKey:  "/data/dl/repo-a",
		Backend:       "claude",
		Source:        "headless",
		Managed:       true,
		Online:        true,
		Threads: map[string]*state.ThreadRecord{
			"thread-a": {ThreadID: "thread-a", Name: "A", CWD: "/data/dl/repo-a", Loaded: true},
			"thread-b": {ThreadID: "thread-b", Name: "B", CWD: "/data/dl/repo-b", Loaded: true},
		},
	})
	svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
	surface := svc.root.Surfaces["surface-1"]
	surface.ProductMode = state.ProductModeNormal
	inst := svc.root.Instances["inst-1"]

	if svc.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
		AttachedInstanceID: "inst-1",
		WorkspaceKey:       "/data/dl/repo-b",
		RouteMode:          state.RouteModePinned,
		SelectedThreadID:   "thread-b",
		ThreadClaimPolicy:  surfaceRouteThreadClaimKnown,
	}) {
		t.Fatal("expected headless route transition to reject thread outside attached workspace")
	}
	if surface.AttachedInstanceID != "" || surface.SelectedThreadID != "" || surface.ClaimedWorkspaceKey != "" {
		t.Fatalf("expected failed transition to leave surface untouched, got %#v", surface)
	}
}

func TestExecutionReattachPreservesSessionAccessModeAndClearsModelReasoning(t *testing.T) {
	now := time.Date(2026, 12, 13, 14, 20, 0, 0, time.UTC)
	cases := []struct {
		name       string
		backend    agentproto.Backend
		accessMode string
		attached   bool
	}{
		{
			name:       "codex_attached_confirm",
			backend:    agentproto.BackendCodex,
			accessMode: agentproto.AccessModeConfirm,
			attached:   true,
		},
		{
			name:       "codex_detached_full_access",
			backend:    agentproto.BackendCodex,
			accessMode: agentproto.AccessModeFullAccess,
			attached:   false,
		},
		{
			name:       "codex_live_attached_full_access",
			backend:    agentproto.BackendCodexLive,
			accessMode: agentproto.AccessModeFullAccess,
			attached:   true,
		},
		{
			name:       "codex_live_detached_confirm",
			backend:    agentproto.BackendCodexLive,
			accessMode: agentproto.AccessModeConfirm,
			attached:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newServiceForTest(&now)
			svc.MaterializeSurface("surface-1", "app-1", "chat-1", "user-1")
			surface := svc.root.Surfaces["surface-1"]
			surface.ProductMode = state.ProductModeNormal
			surface.Backend = tc.backend
			surface.ClaimedWorkspaceKey = "/data/dl/droid"
			if tc.attached {
				svc.UpsertInstance(&state.InstanceRecord{
					InstanceID:    "inst-1",
					DisplayName:   "droid",
					WorkspaceRoot: "/data/dl/droid",
					WorkspaceKey:  "/data/dl/droid",
					Backend:       tc.backend,
					Source:        "headless",
					Managed:       true,
					Online:        true,
					Threads: map[string]*state.ThreadRecord{
						"thread-1": {ThreadID: "thread-1", Name: "T1", CWD: "/data/dl/droid", Loaded: true},
					},
				})
				if !svc.transitionSurfaceRouteCore(surface, svc.root.Instances["inst-1"], surfaceRouteCoreState{
					AttachedInstanceID: "inst-1",
					WorkspaceKey:       "/data/dl/droid",
					RouteMode:          state.RouteModePinned,
					SelectedThreadID:   "thread-1",
					ThreadClaimPolicy:  surfaceRouteThreadClaimVisible,
				}) {
					t.Fatal("expected initial attach to succeed")
				}
			}
			surface.PromptOverride = state.ModelConfigRecord{
				Model:           "gpt-5.4",
				ReasoningEffort: "high",
				AccessMode:      tc.accessMode,
			}

			svc.prepareSurfaceForExecutionReattachWithOverlayCleanup(surface, surfaceOverlayRouteCleanupOptions{})

			if surface.PromptOverride.AccessMode != tc.accessMode {
				t.Fatalf("expected AccessMode %q to be preserved across reattach, got %q", tc.accessMode, surface.PromptOverride.AccessMode)
			}
			if surface.PromptOverride.Model != "" || surface.PromptOverride.ReasoningEffort != "" {
				t.Fatalf("expected Model/ReasoningEffort to be cleared across reattach, got %#v", surface.PromptOverride)
			}
		})
	}
}

func TestCodexLiveReattachThenNewThreadPreservesAccessMode(t *testing.T) {
	svc := newCodexLiveTestService(t)
	ws := "/tmp/live-repo"
	sid := "feishu:gw1:user:u1"

	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		ActorUserID:      "u1",
		Text:             "/mode live",
	})
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAccessCommand,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		ActorUserID:      "u1",
		Text:             "/access full",
	})

	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-live-1",
		Online:        true,
		Managed:       true,
		Source:        "headless",
		Backend:       agentproto.BackendCodexLive,
		WorkspaceRoot: ws,
		WorkspaceKey:  ws,
		Threads: map[string]*state.ThreadRecord{
			"thr-old": {
				ThreadID:     "thr-old",
				Name:         "Old Thread",
				WorkspaceKey: ws,
				CWD:          ws,
				Loaded:       true,
			},
		},
	})

	surface := svc.root.Surfaces[sid]
	if surface == nil || surface.PromptOverride.AccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("expected initial AccessMode=full_access, got %#v", surface)
	}

	// Reattach to existing thread via attachSurfaceToKnownThread, then switch to /new, then send text.
	_ = svc.attachSurfaceToKnownThread(surface, svc.root.Instances["inst-live-1"], &mergedThreadView{
		Inst:     svc.root.Instances["inst-live-1"],
		Thread:   svc.root.Instances["inst-live-1"].Threads["thr-old"],
		ThreadID: "thr-old",
		Backend:  agentproto.BackendCodexLive,
	}, attachSurfaceToKnownThreadDefault)
	if surface.PromptOverride.AccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("expected AccessMode=full_access after reattach, got %q", surface.PromptOverride.AccessMode)
	}

	_ = svc.prepareNewThread(surface)
	if surface.RouteMode != state.RouteModeNewThreadReady {
		t.Fatalf("expected RouteModeNewThreadReady after /new, got %s", surface.RouteMode)
	}
	if surface.PromptOverride.AccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("expected AccessMode=full_access after /new, got %q", surface.PromptOverride.AccessMode)
	}

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: sid,
		GatewayID:        "gw1",
		ChatID:           "oc_gw1",
		ActorUserID:      "u1",
		MessageID:        "msg-new-1",
		Text:             "run without asking",
	})
	var dispatchedCommand *agentproto.Command
	for _, ev := range events {
		if ev.Kind == eventcontract.KindAgentCommand && ev.Command != nil && ev.Command.Kind == agentproto.CommandPromptSend {
			dispatchedCommand = ev.Command
			break
		}
	}
	if dispatchedCommand == nil {
		t.Fatalf("expected CommandPromptSend to be emitted for new thread prompt, events=%#v", events)
	}
	if dispatchedCommand.Overrides.AccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("expected dispatched prompt AccessMode=full_access, got %q", dispatchedCommand.Overrides.AccessMode)
	}
	if len(surface.QueueItems) == 0 {
		t.Fatal("expected queued item record")
	}
	for _, item := range surface.QueueItems {
		if item.FrozenOverride.AccessMode != agentproto.AccessModeFullAccess {
			t.Fatalf("expected queued item FrozenOverride.AccessMode=full_access, got %q", item.FrozenOverride.AccessMode)
		}
	}
}
