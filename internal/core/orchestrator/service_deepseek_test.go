package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func attachDeepSeekTestInstance(t *testing.T, svc *Service, workspaceRoot, profileID, accessMode string) (*state.SurfaceConsoleRecord, *state.InstanceRecord) {
	t.Helper()
	profileID = state.NormalizeDesiredDeepSeekProfileID(profileID)
	svc.MaterializeSurfaceResumeWithDeepSeekProfile("surface-1", "app-1", "chat-1", "user-1", state.ProductModeNormal, agentproto.BackendDeepSeek, profileID, "", "")
	surface := svc.root.Surfaces["surface-1"]
	if accessMode != "" {
		surface.PromptOverride = state.ModelConfigRecord{AccessMode: accessMode}
	}
	inst := &state.InstanceRecord{
		InstanceID:                "inst-dsh-1",
		DisplayName:               "dsh",
		WorkspaceRoot:             workspaceRoot,
		WorkspaceKey:              workspaceRoot,
		ShortName:                 "dsh",
		Backend:                   agentproto.BackendDeepSeek,
		DeepSeekProfileID:         profileID,
		DeepSeekRuntimeAccessMode: accessMode,
		Source:                    "headless",
		Managed:                   true,
		Online:                    true,
		Capabilities:              agentproto.DefaultCapabilitiesForBackend(agentproto.BackendDeepSeek),
		CapabilitiesDeclared:      true,
		ObservedFocusedThreadID:   "thread-1",
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			Entries: []agentproto.ModelCatalogEntry{
				{
					ID:          `["deepseek-official","deepseek-v4"]`,
					Model:       `["deepseek-official","deepseek-v4"]`,
					DisplayName: "DeepSeek V4",
					SupportedReasoningEfforts: []agentproto.ReasoningEffortOption{
						{ReasoningEffort: "off"},
						{ReasoningEffort: "low"},
						{ReasoningEffort: "medium"},
						{ReasoningEffort: "high"},
					},
					DefaultReasoningEffort: "medium",
				},
			},
		},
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
		InstanceID:       "inst-dsh-1",
	})
	return svc.root.Surfaces["surface-1"], inst
}

func TestDeepSeekModeSwitchAndAlias(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionStatus, SurfaceSessionID: "surface-1", ChatID: "chat-1", ActorUserID: "user-1"})

	events := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		SurfaceSessionID: "surface-1",
		Text:             "/mode dsh",
	})
	surface := svc.root.Surfaces["surface-1"]
	if surface.ProductMode != state.ProductModeNormal || surface.Backend != agentproto.BackendDeepSeek {
		t.Fatalf("surface contract after /mode dsh = %s/%s", surface.ProductMode, surface.Backend)
	}
	if len(events) == 0 || events[0].Notice == nil || !strings.Contains(events[0].Notice.Text, "deepseek") {
		t.Fatalf("expected deepseek switch notice, got %#v", events)
	}
}

func TestDeepSeekProfileSwitchGroupRestrictionAndDrift(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeDeepSeekAvailability(state.DeepSeekAvailability{
		Checked:        true,
		BinaryResolved: true,
		BinaryPath:     "/usr/local/bin/dsh",
		NodeVersion:    "v24.22.2",
		NodeSupported:  true,
	})
	svc.MaterializeDeepSeekProfiles([]state.DeepSeekProfileSummary{
		{ID: "default", Name: "本机默认", BuiltIn: true, Available: true},
		{ID: "ark", Name: "Volcano Ark", Available: true},
		{ID: "broken", Name: "Broken Profile", Available: false, StatusCode: "profile_secret_missing"},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionModeCommand, SurfaceSessionID: "dm-1", GatewayID: "gw-1", ChatID: "ou_1", ActorUserID: "ou_1", Text: "/mode deepseek"})

	// Bare /deepseekprofile shows card
	pageEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionDeepSeekProfileCommand,
		SurfaceSessionID: "dm-1",
		GatewayID:        "gw-1",
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/deepseekprofile",
	})
	if len(pageEvents) != 1 || pageEvents[0].PageView == nil || pageEvents[0].PageView.CommandID != control.FeishuCommandDeepSeekProfile {
		t.Fatalf("expected DeepSeek profile page view, got %#v", pageEvents)
	}

	// Switching to ark succeeds in DM
	switchEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionDeepSeekProfileCommand,
		SurfaceSessionID: "dm-1",
		GatewayID:        "gw-1",
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/deepseekprofile ark",
	})
	if !eventsContainNotice(switchEvents, "deepseek_profile_switched", "") {
		t.Fatalf("expected deepseek_profile_switched, got %#v", switchEvents)
	}
	if svc.SurfaceDeepSeekProfileID("dm-1") != "ark" {
		t.Fatalf("SurfaceDeepSeekProfileID = %q, want ark", svc.SurfaceDeepSeekProfileID("dm-1"))
	}

	// Group chat is blocked by BotCapabilitySettings policy
	groupEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionDeepSeekProfileCommand,
		SurfaceSessionID: "feishu:gw-1:chat:oc_1",
		GatewayID:        "gw-1",
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
		Text:             "/deepseekprofile default",
	})
	if !eventsContainNotice(groupEvents, "bot_capability_private_required", "") {
		t.Fatalf("expected group profile switch rejected (bot_capability_private_required), got %#v", groupEvents)
	}

	// Drift check catches bad Node version
	svc.MaterializeDeepSeekAvailability(state.DeepSeekAvailability{
		Checked:        true,
		BinaryResolved: true,
		BinaryPath:     "/usr/local/bin/dsh",
		NodeVersion:    "v20.11.0",
		NodeSupported:  false,
		ErrorMessage:   "Node v20.11.0 < 24.9.0",
	})
	issue, ok := svc.validateSurfaceProfileForBackend(svc.root.Surfaces["dm-1"], agentproto.BackendDeepSeek)
	if ok || !strings.Contains(issue.Reason, "24.9.0") {
		t.Fatalf("expected Node version drift issue, ok=%v issue=%+v", ok, issue)
	}
}

func TestDeepSeekAccessModelReasoningReviewAndUnsupported(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 10, 0, 0, time.UTC)
	repoRoot := initReviewSessionRepo(t)
	svc := newServiceForTest(&now)
	surface, inst := attachDeepSeekTestInstance(t, svc, repoRoot, "ark", agentproto.AccessModeConfirm)
	writeReviewSessionRepoFile(t, repoRoot, "README.md", "deepseek review change\n")

	// /model bare name + /reasoning off validation against tuple catalog
	modelEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModelCommand,
		SurfaceSessionID: surface.SurfaceSessionID,
		Text:             "/model deepseek-v4",
	})
	if !eventsContainNotice(modelEvents, "surface_override_updated", "") {
		t.Fatalf("expected model override updated, got %#v", modelEvents)
	}
	reasonEvents := svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionReasoningCommand,
		SurfaceSessionID: surface.SurfaceSessionID,
		Text:             "/reasoning off",
	})
	if !eventsContainNotice(reasonEvents, "surface_override_updated", "") {
		t.Fatalf("expected reasoning off accepted, got %#v", reasonEvents)
	}
	if !modelReasoningSupportedEffortForTest(svc, inst, "deepseek-v4", "off") {
		t.Fatal("expected tuple catalog entry to match bare model name deepseek-v4")
	}

	// Detour fork rejected, turn steer returns deepseek_steer_not_supported while attached
	if _, msg := svc.resolveDetourDirective(surface, inst, "[什么？] explain"); !strings.Contains(msg, "DeepSeek Harness ACP") {
		t.Fatalf("expected DeepSeek detour fork rejection, got %q", msg)
	}
	steerEvents := svc.turnSteerUnsupportedNotice(surface, inst)
	if !eventsContainNotice(steerEvents, "deepseek_steer_not_supported", "") {
		t.Fatalf("expected deepseek_steer_not_supported, got %#v", steerEvents)
	}

	// /review under confirm/full restarts into read-only ("plan") sandbox before dispatching ephemeral review prompt.
	startEvents := svc.startReview(surface, reviewStartState{
		Ready:           true,
		ParentThreadID:  "thread-1",
		ThreadCWD:       repoRoot,
		SourceMessageID: "msg-rev-dsh",
		TargetLabel:     "未提交变更",
		Target:          agentproto.ReviewTarget{Kind: agentproto.ReviewTargetKindUncommittedChanges},
	})
	var reviewStartCmd *control.DaemonCommand
	for _, ev := range startEvents {
		if ev.DaemonCommand != nil && ev.DaemonCommand.Kind == control.DaemonCommandStartHeadless {
			reviewStartCmd = ev.DaemonCommand
		}
	}
	if reviewStartCmd == nil || reviewStartCmd.DeepSeekRuntimeAccessMode != "plan" {
		t.Fatalf("expected /review under confirm to restart DeepSeek into read-only plan mode, got %#v", startEvents)
	}
	// On an instance already running in plan mode, /review dispatches ephemeral CommandPromptSend directly.
	svcRev := newServiceForTest(&now)
	surfaceRev, _ := attachDeepSeekTestInstance(t, svcRev, repoRoot, "ark", "plan")
	directEvents := svcRev.startReview(surfaceRev, reviewStartState{
		Ready:           true,
		ParentThreadID:  "thread-1",
		ThreadCWD:       repoRoot,
		SourceMessageID: "msg-rev-dsh-2",
		TargetLabel:     "未提交变更",
		Target:          agentproto.ReviewTarget{Kind: agentproto.ReviewTargetKindUncommittedChanges},
	})
	var sawPrompt bool
	for _, ev := range directEvents {
		if ev.Command != nil && ev.Command.Kind == agentproto.CommandPromptSend &&
			ev.Command.Target.Purpose == agentproto.PromptPurposeReview &&
			ev.Command.Target.ExecutionMode == agentproto.PromptExecutionModeStartEphemeral &&
			ev.Command.Overrides.AccessMode == "plan" {
			sawPrompt = true
		}
	}
	if !sawPrompt {
		t.Fatalf("expected ephemeral read-only (plan) review prompt, got %#v", directEvents)
	}
	closeEvents := svc.reviewSessionCloseEvents(surface, &state.ReviewSessionRecord{
		ExecutorKind:   state.ReviewExecutorDeepSeekACPNew,
		ReviewThreadID: "dsh-rev-1",
		ThreadCWD:      repoRoot,
	})
	if len(closeEvents) != 1 || closeEvents[0].Command == nil || closeEvents[0].Command.Kind != agentproto.CommandSessionClose {
		t.Fatalf("expected CommandSessionClose for ReviewExecutorDeepSeekACPNew, got %#v", closeEvents)
	}

	// Clear review state cleanly using a separate service/surface for /access full restart test
	svc2 := newServiceForTest(&now)
	surface2, _ := attachDeepSeekTestInstance(t, svc2, repoRoot, "ark", agentproto.AccessModeConfirm)
	accessEvents := svc2.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAccessCommand,
		SurfaceSessionID: surface2.SurfaceSessionID,
		Text:             "/access full",
	})
	var sawRestartStart bool
	for _, ev := range accessEvents {
		if ev.DaemonCommand != nil && ev.DaemonCommand.Kind == control.DaemonCommandStartHeadless && ev.DaemonCommand.DeepSeekRuntimeAccessMode == agentproto.AccessModeFullAccess {
			sawRestartStart = true
		}
	}
	if !sawRestartStart || surface2.PromptOverride.AccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("expected /access full to restart with full_access, got %#v", accessEvents)
	}
}

func modelReasoningSupportedEffortForTest(svc *Service, inst *state.InstanceRecord, model, effort string) bool {
	res := svc.checkModelReasoningSupport(inst, agentproto.BackendDeepSeek, model, effort)
	return res.Support == modelReasoningSupported
}

func TestDeepSeekAuditPreflightProfileOverrideClearAndRestoreSpec(t *testing.T) {
	now := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeDeepSeekAvailability(state.DeepSeekAvailability{
		Checked:        true,
		BinaryResolved: true,
		BinaryPath:     "/usr/local/bin/dsh",
		NodeVersion:    "",
		NodeSupported:  false,
		ErrorMessage:   "未找到 Node.js 可执行文件",
	})
	svc.MaterializeDeepSeekProfiles([]state.DeepSeekProfileSummary{
		{ID: "default", Name: "本机默认", BuiltIn: true, Available: false, StatusCode: "deepseek_native_unconfigured"},
		{ID: "ark", Name: "Volcano Ark", Available: true},
	})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionModeCommand, SurfaceSessionID: "dm-1", GatewayID: "gw-1", ChatID: "ou_1", ActorUserID: "ou_1", Text: "/mode deepseek"})

	issue, ok := svc.validateSurfaceProfileForBackend(svc.root.Surfaces["dm-1"], agentproto.BackendDeepSeek)
	if ok || issue.CommandID != control.FeishuCommandMode || issue.SlashCommand != "/mode" {
		t.Fatalf("expected missing Node preflight failure to offer /mode repair, got ok=%v issue=%+v", ok, issue)
	}

	// Switching /deepseekprofile clears stale BotCapabilitySettings.PromptOverride.Model and ReasoningEffort.
	svc2 := newServiceForTest(&now)
	svc2.MaterializeDeepSeekAvailability(state.DeepSeekAvailability{Checked: true, BinaryResolved: true, NodeVersion: "v24.22.2", NodeSupported: true})
	svc2.MaterializeDeepSeekProfiles([]state.DeepSeekProfileSummary{
		{ID: "default", Name: "本机默认", BuiltIn: true, Available: true},
		{ID: "ark", Name: "Volcano Ark", Available: true},
	})
	dmSurfaceID := "feishu:gw-ds:user:ou_ds"
	svc2.MaterializeSurfaceResumeWithDeepSeekProfile(dmSurfaceID, "gw-ds", "ou_ds", "ou_ds", state.ProductModeNormal, agentproto.BackendDeepSeek, "default", "", "")
	svc2.ApplySurfaceAction(control.Action{Kind: control.ActionModelCommand, SurfaceSessionID: dmSurfaceID, GatewayID: "gw-ds", ChatID: "ou_ds", ActorUserID: "ou_ds", Text: "/model deepseek-v4-flash"})
	svc2.ApplySurfaceAction(control.Action{Kind: control.ActionReasoningCommand, SurfaceSessionID: dmSurfaceID, GatewayID: "gw-ds", ChatID: "ou_ds", ActorUserID: "ou_ds", Text: "/reasoning high"})
	svc2.ApplySurfaceAction(control.Action{Kind: control.ActionDeepSeekProfileCommand, SurfaceSessionID: dmSurfaceID, GatewayID: "gw-ds", ChatID: "ou_ds", ActorUserID: "ou_ds", Text: "/deepseekprofile ark"})
	updated := svc2.root.Surfaces[dmSurfaceID]
	if updated.PromptOverride.Model != "" || updated.PromptOverride.ReasoningEffort != "" {
		t.Fatalf("expected /deepseekprofile switch to clear model/effort override, got %#v", updated.PromptOverride)
	}
	if rec, status := state.LookupSurfaceBotCapabilitySettings(svc2.root, updated); status != state.BotCapabilitySettingsLookupValid || rec.PromptOverride.Model != "" || rec.PromptOverride.ReasoningEffort != "" {
		t.Fatalf("expected bot capability PromptOverride cleared too, got status=%v rec=%#v", status, rec)
	}

	if code := headlessRestoreLaunchCodeMapping["deepseek_profile_prepare_failed"]; code != "headless_restore_deepseek_profile_unavailable" {
		t.Fatalf("expected deepseek_profile_prepare_failed mapped to headless_restore_deepseek_profile_unavailable, got %q", code)
	}
	if reason := deepSeekProfileUnavailableReasonText(state.DeepSeekProfileSummary{StatusCode: "profile_definition_incomplete"}); !strings.Contains(reason, "配置不完整") {
		t.Fatalf("expected localized reason for profile_definition_incomplete, got %q", reason)
	}
}
