package claude

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestParseClaudeRateLimitEventFormats(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)

	t.Run("rate_limit_info top-level and unifiedWindows", func(t *testing.T) {
		msg := map[string]any{
			"type": "rate_limit_event",
			"rate_limit_info": map[string]any{
				"status":        "allowed",
				"resetsAt":      1796817600,
				"rateLimitType": "five_hour",
				"utilization":   0.45,
				"unifiedWindows": map[string]any{
					"seven_day": map[string]any{
						"utilization": 0.20,
						"resetsAt":    1797400000,
					},
				},
			},
		}
		got := ParseClaudeRateLimitEvent(msg, "max", now)
		if got == nil {
			t.Fatal("expected parsed claude quota")
		}
		if got.Backend != agentproto.BackendClaude || !got.OfficialPlan || got.PlanType != "max" || got.Source != agentproto.AccountQuotaSourcePassive {
			t.Fatalf("unexpected metadata: %#v", got)
		}
		if len(got.Groups) != 1 || len(got.Groups[0].Windows) != 2 {
			t.Fatalf("unexpected groups: %#v", got.Groups)
		}
		w0 := got.Groups[0].Windows[0]
		w1 := got.Groups[0].Windows[1]
		if w0.ID != "five_hour" || w0.Label != "5h" || *w0.RemainingPercent != 55 {
			t.Fatalf("unexpected five_hour window: %#v", w0)
		}
		if w1.ID != "seven_day" || w1.Label != "周" || *w1.RemainingPercent != 80 {
			t.Fatalf("unexpected seven_day window: %#v", w1)
		}
	})

	t.Run("rate_limits map with used_percentage", func(t *testing.T) {
		msg := map[string]any{
			"type": "rate_limit_event",
			"rate_limits": map[string]any{
				"five_hour": map[string]any{"used_percentage": 23.5, "resets_at": 1796817600},
				"seven_day": map[string]any{"used_percentage": 41.0, "resets_at": 1797400000},
			},
		}
		got := ParseClaudeRateLimitEvent(msg, "pro", now)
		if got == nil || len(got.Groups) != 1 || len(got.Groups[0].Windows) != 2 {
			t.Fatalf("unexpected rate_limits result: %#v", got)
		}
		if *got.Groups[0].Windows[0].RemainingPercent != 76.5 || *got.Groups[0].Windows[1].RemainingPercent != 59 {
			t.Fatalf("unexpected remaining percentages: %#v", got.Groups[0].Windows)
		}
	})

	t.Run("drops allowed without utilization and keeps rejected", func(t *testing.T) {
		allowedOnly := map[string]any{
			"type": "rate_limit_event",
			"rate_limit_info": map[string]any{
				"status":        "allowed",
				"rateLimitType": "five_hour",
			},
		}
		if got := ParseClaudeRateLimitEvent(allowedOnly, "", now); got != nil {
			t.Fatalf("expected nil for allowed without utilization, got %#v", got)
		}

		rejected := map[string]any{
			"type": "rate_limit_event",
			"rate_limit_info": map[string]any{
				"status":        "rejected",
				"rateLimitType": "five_hour",
				"resetsAt":      1796817600,
			},
		}
		got := ParseClaudeRateLimitEvent(rejected, "pro", now)
		if got == nil || len(got.Groups) != 1 || len(got.Groups[0].Windows) != 1 || got.Groups[0].Windows[0].Status != "rejected" {
			t.Fatalf("expected rejected window kept, got %#v", got)
		}
	})
}

func TestObserveServerRateLimitEventSuppressionAndAccountMetadata(t *testing.T) {
	tr := NewTranslator("inst-claude")

	// Capture initialize control_response with official subscription.
	if _, err := tr.ObserveServer([]byte(`{"type":"control_response","response":{"subtype":"success","request_id":"init-1","response":{"account":{"subscriptionType":"max","apiProvider":"firstParty","tokenSource":"claude.ai"}}}}`)); err != nil {
		t.Fatalf("observe control_response failed: %v", err)
	}
	res, err := tr.ObserveServer([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","rateLimitType":"five_hour","utilization":0.75,"resetsAt":1796817600}}`))
	if err != nil {
		t.Fatalf("observe rate_limit_event failed: %v", err)
	}
	if len(res.Events) != 1 || res.Events[0].Kind != agentproto.EventCapabilityStateUpdated || res.Events[0].CapabilityState == nil || res.Events[0].CapabilityState.AccountQuota == nil {
		t.Fatalf("expected AccountQuota capability event, got %#v", res.Events)
	}
	quota := res.Events[0].CapabilityState.AccountQuota
	if quota.PlanType != "max" || *quota.Groups[0].Windows[0].RemainingPercent != 25 {
		t.Fatalf("unexpected emitted quota: %#v", quota)
	}

	// Non-firstParty or ANTHROPIC_API_KEY suppresses quota events.
	trAPI := NewTranslator("inst-claude-api")
	if _, err := trAPI.ObserveServer([]byte(`{"type":"control_response","response":{"subtype":"success","request_id":"init-1","response":{"account":{"apiProvider":"bedrock","tokenSource":"ANTHROPIC_API_KEY"}}}}`)); err != nil {
		t.Fatalf("observe non-firstParty control_response failed: %v", err)
	}
	resAPI, err := trAPI.ObserveServer([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","rateLimitType":"five_hour","utilization":0.75}}`))
	if err != nil {
		t.Fatalf("observe api rate_limit_event failed: %v", err)
	}
	if len(resAPI.Events) != 0 {
		t.Fatalf("expected suppressed quota events for non-firstParty, got %#v", resAPI.Events)
	}

	// PrepareForChildLaunch resets captured account metadata.
	tr.PrepareForChildLaunch("")
	if tr.lastSubscriptionType != "" || tr.lastAccountAPIProvider != "" || tr.lastAccountTokenSource != "" {
		t.Fatal("expected PrepareForChildLaunch to clear cached account metadata")
	}
}
