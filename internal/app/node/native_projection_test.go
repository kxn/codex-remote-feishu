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
