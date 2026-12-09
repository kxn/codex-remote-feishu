package codex

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestParseRateLimitsQuotaSnapshotFullMultiBucketAndCredits(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	payload := map[string]any{
		"rateLimits": map[string]any{
			"limitId":  "codex",
			"planType": "plus",
			"primary": map[string]any{
				"usedPercent":        31,
				"windowDurationMins": 300,
				"resetsAt":           1796817600,
			},
			"secondary": map[string]any{
				"usedPercent":        42,
				"windowDurationMins": 10080,
				"resetsAt":           1797400000,
			},
			"credits": map[string]any{
				"hasCredits": true,
				"unlimited":  false,
				"balance":    "12.50",
			},
		},
		"rateLimitsByLimitId": map[string]any{
			"codex": map[string]any{
				"limitId": "codex",
				"primary": map[string]any{
					"usedPercent":        31,
					"windowDurationMins": 300,
				},
			},
			"codex_bengalfox": map[string]any{
				"limitId":   "codex_bengalfox",
				"limitName": "GPT-5.3-Codex-Spark",
				"primary": map[string]any{
					"usedPercent":        15,
					"windowDurationMins": 60,
				},
			},
		},
	}

	got := ParseRateLimitsQuotaSnapshot(payload, &agentproto.AccountState{AuthMode: "chatgpt"}, agentproto.AccountQuotaSourceActive, now)
	if got == nil {
		t.Fatal("expected parsed quota snapshot")
	}
	if !got.OfficialPlan || got.PlanType != "plus" || got.Source != agentproto.AccountQuotaSourceActive {
		t.Fatalf("unexpected quota metadata: %#v", got)
	}
	if got.CreditsText != "额外余额 12.50" {
		t.Fatalf("CreditsText = %q, want 额外余额 12.50", got.CreditsText)
	}
	if len(got.Groups) != 2 {
		t.Fatalf("len(Groups) = %d, want 2: %#v", len(got.Groups), got.Groups)
	}
	main := got.Groups[0]
	if main.ID != "codex" || main.Name != "" || len(main.Windows) != 2 {
		t.Fatalf("unexpected main group: %#v", main)
	}
	if *main.Windows[0].RemainingPercent != 69 || main.Windows[0].Label != "5h" {
		t.Fatalf("unexpected primary window: %#v", main.Windows[0])
	}
	if *main.Windows[1].RemainingPercent != 58 || main.Windows[1].Label != "周" {
		t.Fatalf("unexpected secondary window: %#v", main.Windows[1])
	}
	spark := got.Groups[1]
	if spark.ID != "codex_bengalfox" || spark.Name != "GPT-5.3-Codex-Spark" || len(spark.Windows) != 1 {
		t.Fatalf("unexpected extra group: %#v", spark)
	}
	if *spark.Windows[0].RemainingPercent != 85 || spark.Windows[0].Label != "1h" {
		t.Fatalf("unexpected spark window: %#v", spark.Windows[0])
	}
}

func TestParseRateLimitsQuotaSnapshotSuppressesNonChatGPT(t *testing.T) {
	payload := map[string]any{
		"rateLimits": map[string]any{
			"primary": map[string]any{"usedPercent": 10, "windowDurationMins": 300},
		},
	}
	if got := ParseRateLimitsQuotaSnapshot(payload, &agentproto.AccountState{AuthMode: "apiKey"}, agentproto.AccountQuotaSourcePassive, time.Now().UTC()); got != nil {
		t.Fatalf("expected nil for apiKey account, got %#v", got)
	}
}
