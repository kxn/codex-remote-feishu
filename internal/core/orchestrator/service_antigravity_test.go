package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func attachAntigravityTestInstance(t *testing.T, svc *Service, workspaceRoot, accessMode string) (*state.SurfaceConsoleRecord, *state.InstanceRecord) {
	t.Helper()
	svc.MaterializeSurfaceResumeContract("surface-1", "app-1", "chat-1", "user-1", state.HeadlessAntigravitySurfaceBackendContract(), "", "")
	surface := svc.root.Surfaces["surface-1"]
	if accessMode != "" {
		surface.PromptOverride = state.ModelConfigRecord{AccessMode: accessMode}
	}
	inst := &state.InstanceRecord{
		InstanceID:                   "inst-agy-1",
		DisplayName:                  "agy",
		WorkspaceRoot:                workspaceRoot,
		WorkspaceKey:                 workspaceRoot,
		ShortName:                    "agy",
		Backend:                      agentproto.BackendAntigravity,
		AntigravityRuntimeAccessMode: accessMode,
		Source:                       "headless",
		Managed:                      true,
		Online:                       true,
		Capabilities:                 agentproto.DefaultCapabilitiesForBackend(agentproto.BackendAntigravity),
		CapabilitiesDeclared:         true,
		ObservedFocusedThreadID:      "thread-1",
		Threads: map[string]*state.ThreadRecord{
			"thread-1": {ThreadID: "thread-1", Name: "主会话", CWD: workspaceRoot},
		},
	}
	svc.UpsertInstance(inst)
	svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		SurfaceSessionID: "surface-1",
		ChatID:           "chat-1",
		ActorUserID:      "user-1",
		InstanceID:       "inst-agy-1",
	})
	return svc.root.Surfaces["surface-1"], inst
}

func TestAntigravityModeSwitchAndAgyAlias(t *testing.T) {
	now := time.Date(2026, 11, 27, 7, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionStatus, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1"})

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-1",
		Text:             "/mode agy",
	})
	surface := svc.root.Surfaces["surface-1"]
	if surface.ProductMode != state.ProductModeNormal || surface.Backend != agentproto.BackendAntigravity {
		t.Fatalf("surface contract after /mode agy = %s/%s", surface.ProductMode, surface.Backend)
	}
	if len(events) == 0 || events[0].Notice == nil || !strings.Contains(events[0].Notice.Text, "antigravity") {
		t.Fatalf("expected antigravity switch notice, got %#v", events)
	}
}

func TestAntigravityAccessDynamicWithoutRestartAndFullTriggersRestart(t *testing.T) {
	now := time.Date(2026, 11, 27, 7, 1, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	workspaceRoot := t.TempDir()
	surface, _ := attachAntigravityTestInstance(t, svc, workspaceRoot, agentproto.AccessModeConfirm)

	for _, cmd := range []struct {
		text     string
		wantMode string
	}{
		{text: "/access accept-edits", wantMode: agentproto.AccessModeAcceptEdits},
		{text: "/access auto", wantMode: agentproto.AccessModeAuto},
	} {
		events := svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionAccessCommand,
			SurfaceSessionID: "surface-1",
			Text:             cmd.text,
		})
		for _, ev := range events {
			if ev.Kind == eventcontract.KindDaemonCommand {
				t.Fatalf("%s must not restart headless worker, got daemon command %#v", cmd.text, ev.DaemonCommand)
			}
		}
		if surface.AttachedInstanceID != "inst-agy-1" {
			t.Fatalf("%s detached instance unexpectedly: %q", cmd.text, surface.AttachedInstanceID)
		}
		if surface.PromptOverride.AccessMode != cmd.wantMode {
			t.Fatalf("access override = %q, want %q", surface.PromptOverride.AccessMode, cmd.wantMode)
		}
	}

	fullEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAccessCommand,
		SurfaceSessionID: "surface-1",
		Text:             "/access full",
	})
	var sawKill, sawStartFull bool
	for _, ev := range fullEvents {
		if ev.DaemonCommand == nil {
			continue
		}
		if ev.DaemonCommand.Kind == control.DaemonCommandKillHeadless {
			sawKill = true
		}
		if ev.DaemonCommand.Kind == control.DaemonCommandStartHeadless && ev.DaemonCommand.AntigravityRuntimeAccessMode == agentproto.AccessModeFullAccess {
			sawStartFull = true
		}
	}
	if !sawKill || !sawStartFull {
		t.Fatalf("expected /access full to restart with full_access, got %#v", fullEvents)
	}
}

func TestCodexAndClaudeRejectAccessAuto(t *testing.T) {
	now := time.Date(2026, 11, 27, 7, 2, 0, 0, time.UTC)
	for _, backend := range []agentproto.Backend{agentproto.BackendCodex, agentproto.BackendClaude} {
		svc := newServiceForTest(&now)
		svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionModeCommand,
			SurfaceSessionID: "surface-1",
			ChatID:           "chat-1",
			ActorUserID:      "user-1",
			Text:             "/mode " + string(backend),
		})
		events := svc.ApplySurfaceAction(control.Action{
			Kind:             control.ActionAccessCommand,
			SurfaceSessionID: "surface-1",
			Text:             "/access auto",
		})
		if len(events) == 0 || events[0].PageView == nil {
			t.Fatalf("expected inline error PageView for %s /access auto, got %#v", backend, events)
		}
		if svc.root.Surfaces["surface-1"].PromptOverride.AccessMode != "" {
			t.Fatalf("%s accepted /access auto into override: %#v", backend, svc.root.Surfaces["surface-1"].PromptOverride)
		}
	}
}

func TestAntigravityDetourBlocksForkAndAllowsBlank(t *testing.T) {
	now := time.Date(2026, 11, 27, 7, 3, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	workspaceRoot := t.TempDir()
	surface, inst := attachAntigravityTestInstance(t, svc, workspaceRoot, agentproto.AccessModeAuto)

	forkDir, forkErr := svc.resolveDetourDirective(surface, inst, "[什么？] 解释一下刚才的改动")
	if forkErr == "" || !strings.Contains(forkErr, "session/fork") || !strings.Contains(forkErr, "[耸肩摊手]") {
		t.Fatalf("expected fork rejection notice for antigravity, got dir=%#v err=%q", forkDir, forkErr)
	}

	blankDir, blankErr := svc.resolveDetourDirective(surface, inst, "[耸肩摊手] 独立核对下版本")
	if blankErr != "" || !blankDir.Triggered || blankDir.ExecutionMode != agentproto.PromptExecutionModeStartEphemeral {
		t.Fatalf("expected start_ephemeral blank detour, got dir=%#v err=%q", blankDir, blankErr)
	}
}

func TestAntigravityReviewLifecycleEmitsStartEphemeralAndSessionClose(t *testing.T) {
	svc, _, repoRoot := newReviewSessionService(t)
	surface := svc.root.Surfaces["surface-1"]
	surface.Backend = agentproto.BackendAntigravity
	inst := svc.root.Instances["inst-1"]
	inst.Backend = agentproto.BackendAntigravity
	inst.Capabilities = agentproto.DefaultCapabilitiesForBackend(agentproto.BackendAntigravity)
	inst.CapabilitiesDeclared = true
	writeReviewSessionRepoFile(t, repoRoot, "README.md", "modified content\n")

	startEvents := svc.startReview(surface, reviewStartState{
		Ready:           true,
		ParentThreadID:  "thread-main",
		ThreadCWD:       repoRoot,
		SourceMessageID: "msg-review-agy",
		TargetLabel:     "未提交变更",
		Target:          agentproto.ReviewTarget{Kind: agentproto.ReviewTargetKindUncommittedChanges},
	})
	if len(startEvents) == 0 {
		t.Fatal("expected Antigravity review start events")
	}
	item := surface.QueueItems[surface.ActiveQueueItemID]
	if item == nil {
		t.Fatal("expected active review queue item")
	}
	plan := queuedItemPromptDispatchPlan(item)
	if plan.ExecutionMode != agentproto.PromptExecutionModeStartEphemeral ||
		plan.SourceThreadID != "" ||
		plan.Purpose != agentproto.PromptPurposeReview {
		t.Fatalf("unexpected Antigravity review dispatch plan: %#v", plan)
	}
	if surface.ReviewSession == nil || surface.ReviewSession.ExecutorKind != state.ReviewExecutorAntigravityACPNew {
		t.Fatalf("unexpected review session: %#v", surface.ReviewSession)
	}

	// Simulate review thread bound & review turn completed, then exit -> must emit session/close.
	surface.ReviewSession.ReviewThreadID = "agy-review-sess-1"
	surface.ReviewSession.LastReviewText = "未发现严重问题"
	surface.ReviewSession.Phase = state.ReviewSessionPhaseReady
	surface.ReviewSession.ActiveTurnID = ""
	discardEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionReviewDiscard,
		SurfaceSessionID: "surface-1",
	})
	var sawClose bool
	for _, ev := range discardEvents {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandSessionClose && ev.Command.Target.ThreadID == "agy-review-sess-1" {
			sawClose = true
		}
	}
	if !sawClose {
		t.Fatalf("expected CommandSessionClose on discarding Antigravity review session, got %#v", discardEvents)
	}
}

func TestAntigravityReplyAutoSteerAndAvailabilityDrift(t *testing.T) {
	now := time.Date(2026, 4, 14, 13, 0, 0, 0, time.UTC)
	svc := newReplyAutoSteerServiceFixture(&now)
	surface := svc.root.Surfaces["surface-1"]
	surface.Backend = agentproto.BackendAntigravity
	inst := svc.root.Instances["inst-1"]
	inst.Backend = agentproto.BackendAntigravity
	inst.Capabilities = agentproto.DefaultCapabilitiesForBackend(agentproto.BackendAntigravity)
	inst.CapabilitiesDeclared = true
	startReplyAutoSteerTurn(svc)

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionTextMessage,
		SurfaceSessionID: "surface-1",
		MessageID:        "msg-reply-agy-1",
		TargetMessageID:  "msg-active",
		Text:             "顺便看下测试",
		Inputs:           []agentproto.Input{{Type: agentproto.InputText, Text: "顺便看下测试"}},
		SteerInputs:      []agentproto.Input{{Type: agentproto.InputText, Text: "顺便看下测试"}},
	})
	if len(events) != 2 || events[1].Command == nil || events[1].Command.Kind != agentproto.CommandTurnSteer {
		t.Fatalf("expected CommandTurnSteer on Antigravity reply auto-steer, got %#v", events)
	}

	driftSvc := newServiceForTest(&now)
	driftSvc.SetAntigravityAvailability(state.AntigravityAvailability{
		Checked:        true,
		BinaryResolved: false,
		ErrorMessage:   "antigravity (agy) executable not found",
	})
	driftSvc.ApplySurfaceAction(control.Action{Kind: control.ActionStatus, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1"})
	modeEvents := driftSvc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-1",
		Text:             "/mode antigravity",
	})
	if len(modeEvents) == 0 || modeEvents[0].PageView == nil {
		t.Fatalf("expected sealed drift PageView when agy binary unavailable, got %#v", modeEvents)
	}
}
