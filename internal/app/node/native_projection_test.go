package node

import (
	"context"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestNativeProjectionKeepsHelperFailureOutOfRoleRun(t *testing.T) {
	projection := newNativeRunProjection(team.RunDispatchRequest{RunID: "task-run", SessionID: "preserved"}, nil)
	helper := agentproto.NewSystemErrorEvent(agentproto.ErrorInfo{Code: "helper_failed", CommandID: "internal-helper"})
	helper.TrafficClass = agentproto.TrafficClassInternalHelper
	projection.observe(helper)
	if projection.finished {
		t.Fatal("unrelated helper failure terminated role run")
	}
	projection.observe(agentproto.NewSystemErrorEvent(agentproto.ErrorInfo{Code: "stdout_parse_failed", Message: "broken provider frame"}))
	if !projection.finished || !strings.HasPrefix(projection.result.Reason, "stdout_parse_failed:") {
		t.Fatalf("process failure not retained: %+v", projection.result)
	}
}

func TestNativeProjectionPreservesStructuredFailureAndCancel(t *testing.T) {
	projection := newNativeRunProjection(team.RunDispatchRequest{RunID: "task-run", SessionID: "preserved"}, nil)
	result, _ := projection.fail(agentproto.ErrorInfo{Code: "runtime_exit_before_turn_completed", Message: "missing terminal", Retryable: true})
	if !strings.HasPrefix(result.Reason, "runtime_exit_before_turn_completed:") || result.SessionID != "preserved" {
		t.Fatalf("lost recovery contract: %+v", result)
	}
	result, _ = projection.fail(context.Canceled)
	if result.Status != string(team.RunCanceled) {
		t.Fatalf("cancellation became business failure: %+v", result)
	}
}

func TestNativeProjectionGuardsTerminalWarningEmptyTurnAndSecrets(t *testing.T) {
	projection := newNativeRunProjection(team.RunDispatchRequest{RunID: "task-run"}, nil)
	// Empty TurnID must not become a wildcard matching unrelated events.
	projection.observe(agentproto.Event{Kind: agentproto.EventTurnStarted, CommandID: "task-run", TurnID: ""})
	projection.observe(agentproto.Event{Kind: agentproto.EventItemCompleted, ItemID: "other", ItemKind: "agentMessage", Preview: "leaked"})
	if projection.result.FinalText != "" {
		t.Fatalf("empty TurnID acted as wildcard: %q", projection.result.FinalText)
	}
	// Warning-level problems must not fail the run.
	projection.observe(agentproto.Event{
		Kind:      agentproto.EventSystemError,
		CommandID: "task-run",
		Problem:   &agentproto.ErrorInfo{Code: "minor_warn", Severity: agentproto.ErrorSeverityWarning, Message: "soft warning"},
	})
	if projection.finished {
		t.Fatal("warning problem terminated run")
	}
	// Completed turn is immutable against trailing events, and warning problem on TurnCompleted does not fail it.
	projection.observe(agentproto.Event{
		Kind:      agentproto.EventTurnCompleted,
		CommandID: "task-run",
		Status:    "completed",
		Problem:   &agentproto.ErrorInfo{Code: "minor_warn", Severity: agentproto.ErrorSeverityWarning, Message: "ok"},
	})
	if !projection.finished || projection.result.Status != string(team.RunDone) {
		t.Fatalf("expected completed run, got %+v", projection.result)
	}
	projection.observe(agentproto.Event{
		Kind:         agentproto.EventTurnCompleted,
		CommandID:    "task-run",
		Status:       "failed",
		ErrorMessage: "sk-1234567890abcdefghijklmnop",
	})
	if projection.result.Status != string(team.RunDone) {
		t.Fatalf("trailing event overwrote terminal status: %+v", projection.result)
	}
	// RedactSecrets applied to Problem/ErrorMessage failures.
	failProj := newNativeRunProjection(team.RunDispatchRequest{RunID: "fail-run"}, nil)
	failProj.observe(agentproto.Event{
		Kind:      agentproto.EventSystemError,
		CommandID: "fail-run",
		Problem:   &agentproto.ErrorInfo{Code: "auth_err", Severity: agentproto.ErrorSeverityError, Message: "bad token sk-1234567890abcdefghijklmnop"},
	})
	if strings.Contains(failProj.result.Reason, "sk-1234567890") {
		t.Fatalf("secret leaked in failure reason: %q", failProj.result.Reason)
	}
}
