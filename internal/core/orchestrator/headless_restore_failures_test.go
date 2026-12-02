package orchestrator

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestHeadlessRestoreLaunchFailureTaxonomyCoversAllBackends(t *testing.T) {
	cases := []struct {
		launchCode    string
		wantCode      string
		wantTerminal  bool
		wantNotice    bool
		wantSpecific  int
		wantRepairRef agentproto.Backend
	}{
		{
			launchCode:    "codex_profile_prepare_failed",
			wantCode:      "headless_restore_profile_unavailable",
			wantTerminal:  true,
			wantNotice:    true,
			wantSpecific:  3,
			wantRepairRef: agentproto.BackendCodex,
		},
		{
			launchCode:    "profile_catalog_degraded",
			wantCode:      "headless_restore_profile_unavailable",
			wantTerminal:  true,
			wantNotice:    true,
			wantSpecific:  3,
			wantRepairRef: agentproto.BackendCodex,
		},
		{
			launchCode:    "profile_selection_conflict",
			wantCode:      "headless_restore_profile_unavailable",
			wantTerminal:  true,
			wantNotice:    true,
			wantSpecific:  3,
			wantRepairRef: agentproto.BackendCodex,
		},
		{
			launchCode:    "claude_profile_prepare_failed",
			wantCode:      "headless_restore_claude_profile_unavailable",
			wantTerminal:  true,
			wantNotice:    true,
			wantSpecific:  3,
			wantRepairRef: agentproto.BackendClaude,
		},
		{
			launchCode:    "opencode_profile_prepare_failed",
			wantCode:      "headless_restore_opencode_profile_unavailable",
			wantTerminal:  true,
			wantNotice:    true,
			wantSpecific:  3,
			wantRepairRef: agentproto.BackendOpenCode,
		},
		{
			launchCode:    "antigravity_profile_not_found",
			wantCode:      "headless_restore_antigravity_profile_unavailable",
			wantTerminal:  true,
			wantNotice:    true,
			wantSpecific:  3,
			wantRepairRef: agentproto.BackendAntigravity,
		},
		{
			launchCode:   agentproto.ErrCodeAntigravityBinaryNotFound,
			wantCode:     "headless_restore_runtime_unavailable",
			wantTerminal: true,
			wantNotice:   true,
			wantSpecific: 2,
		},
		{
			launchCode:   agentproto.ErrCodeOpenCodeBinaryNotFound,
			wantCode:     "headless_restore_runtime_unavailable",
			wantTerminal: true,
			wantNotice:   true,
			wantSpecific: 2,
		},
		{
			launchCode:   "headless_backend_unsupported",
			wantCode:     "headless_restore_runtime_unavailable",
			wantTerminal: true,
			wantNotice:   true,
			wantSpecific: 2,
		},
	}

	for _, tc := range cases {
		gotCode := HeadlessRestoreLaunchFailureCode(agentproto.ErrorInfo{Code: tc.launchCode})
		if gotCode != tc.wantCode {
			t.Fatalf("HeadlessRestoreLaunchFailureCode(%q) = %q, want %q", tc.launchCode, gotCode, tc.wantCode)
		}
		if got := IsTerminalSurfaceResumeFailure(gotCode); got != tc.wantTerminal {
			t.Fatalf("IsTerminalSurfaceResumeFailure(%q) = %v, want %v", gotCode, got, tc.wantTerminal)
		}
		if got := IsHeadlessRestoreFailureNoticeCode(gotCode); got != tc.wantNotice {
			t.Fatalf("IsHeadlessRestoreFailureNoticeCode(%q) = %v, want %v", gotCode, got, tc.wantNotice)
		}
		if got := SurfaceResumeFailureSpecificity(gotCode); got != tc.wantSpecific {
			t.Fatalf("SurfaceResumeFailureSpecificity(%q) = %d, want %d", gotCode, got, tc.wantSpecific)
		}
		gotBackend, gotRepair := isAutoRestoreProfileFailureCode(gotCode)
		if (tc.wantRepairRef != "") != gotRepair || gotBackend != tc.wantRepairRef {
			t.Fatalf("isAutoRestoreProfileFailureCode(%q) = (%q, %v), want (%q, %v)", gotCode, gotBackend, gotRepair, tc.wantRepairRef, tc.wantRepairRef != "")
		}
		if notice := NoticeForHeadlessRestoreFailure(gotCode); notice == nil || notice.Code != gotCode {
			t.Fatalf("NoticeForHeadlessRestoreFailure(%q) = %#v", gotCode, notice)
		}
	}

	if IsTerminalSurfaceResumeFailure("thread_not_found") || IsTerminalSurfaceResumeFailure("headless_restore_thread_not_found") {
		t.Fatal("missing thread codes must remain retryable")
	}
	if !IsTerminalSurfaceResumeFailure("surface_resume_target_not_found") || !IsTerminalSurfaceResumeFailure("workspace_not_found") {
		t.Fatal("terminal target/workspace codes must stay terminal")
	}
	if SurfaceResumeFailureSpecificity("headless_restore_start_timeout") != 1 || !IsHeadlessRestoreFailureNoticeCode("headless_restore_start_timeout") {
		t.Fatal("headless_restore_start_timeout metadata mismatch")
	}
	for _, interactiveCode := range []string{
		"workspace_busy",
		"thread_busy",
		"thread_not_found",
		"thread_cwd_missing",
		"profile_catalog_degraded",
		"profile_selection_conflict",
	} {
		if IsHeadlessRestoreFailureNoticeCode(interactiveCode) {
			t.Fatalf("IsHeadlessRestoreFailureNoticeCode(%q) = true, want false for non-restore notice code", interactiveCode)
		}
	}
	for _, restoreCode := range []string{
		"headless_restore_workspace_busy",
		"headless_restore_thread_busy",
		"headless_restore_thread_not_found",
		"headless_restore_thread_cwd_missing",
		"headless_restore_opencode_profile_unavailable",
		"profile_secret_missing",
	} {
		if !IsHeadlessRestoreFailureNoticeCode(restoreCode) {
			t.Fatalf("IsHeadlessRestoreFailureNoticeCode(%q) = false, want true", restoreCode)
		}
	}
}

func TestBuildAutoRestoreRepairEventsSupportsOpenCodeProfileFailure(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	contract := state.HeadlessOpenCodeSurfaceBackendContract("missing-profile")
	svc.MaterializeSurfaceResumeContract("feishu:bot-oc:user:ou_1", "bot-oc", "ou_1", "ou_1", contract, state.SurfaceVerbosityNormal, state.PlanModeSettingOff)
	materializeTestOpenCodeProfiles(svc)

	events := svc.BuildAutoRestoreRepairEvents("feishu:bot-oc:user:ou_1", "headless_restore_opencode_profile_unavailable")
	if len(events) == 0 {
		t.Fatal("expected repair events for OpenCode auto-restore profile failure")
	}
	var page *control.FeishuPageView
	for _, ev := range events {
		if ev.PageView != nil {
			page = ev.PageView
			break
		}
	}
	if page == nil || page.PageID != "opencode_profile" || page.CatalogBackend != "opencode" || page.Title != "恢复失败" || !page.Interactive {
		t.Fatalf("unexpected repair page view: %#v", events)
	}
}
