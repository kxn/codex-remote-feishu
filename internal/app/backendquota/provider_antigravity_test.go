package backendquota

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestParseAntigravityUsageJSON(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	sample := []byte(`{
		"status": "SUCCESS",
		"command": {
			"name": "usage",
			"data": {
				"groups": [
					{
						"name": "Gemini Models",
						"buckets": [
							{
								"id": "gemini-weekly",
								"name": "Weekly Limit Remaining",
								"window": "weekly",
								"remaining_fraction": 0.71487,
								"reset_time": "2026-12-13T13:01:47Z"
							},
							{
								"id": "gemini-5h",
								"name": "Five Hour Limit Remaining",
								"window": "5h",
								"remaining_fraction": 0.97262,
								"reset_time": "2026-12-09T05:24:48Z"
							}
						]
					},
					{
						"name": "Claude and GPT models",
						"buckets": [
							{
								"id": "3p-weekly",
								"name": "Weekly Limit Remaining",
								"window": "weekly",
								"remaining_fraction": 1,
								"reset_time": "1970-01-01T00:00:00Z"
							},
							{
								"id": "3p-5h",
								"name": "Five Hour Limit Remaining",
								"window": "5h",
								"remaining_fraction": 1,
								"reset_time": "1970-01-01T00:00:00Z"
							}
						]
					}
				]
			}
		}
	}`)

	got, err := ParseAntigravityUsageJSON(sample, now)
	if err != nil {
		t.Fatalf("ParseAntigravityUsageJSON failed: %v", err)
	}
	if got == nil {
		t.Fatal("expected parsed Antigravity quota snapshot")
	}
	if got.Backend != agentproto.BackendAntigravity || !got.OfficialPlan || got.Source != agentproto.AccountQuotaSourceActive {
		t.Fatalf("unexpected metadata: %#v", got)
	}
	if len(got.Groups) != 2 {
		t.Fatalf("len(Groups) = %d, want 2", len(got.Groups))
	}
	gemini := got.Groups[0]
	if gemini.Name != "Gemini" || len(gemini.Windows) != 2 {
		t.Fatalf("unexpected gemini group: %#v", gemini)
	}
	// Windows must be ordered 5h before weekly.
	if gemini.Windows[0].ID != "5h" || gemini.Windows[0].Label != "5h" || gemini.Windows[0].ResetsAt == nil {
		t.Fatalf("expected 5h window first with valid reset time, got %#v", gemini.Windows[0])
	}
	if gemini.Windows[1].ID != "weekly" || gemini.Windows[1].Label != "周" || gemini.Windows[1].ResetsAt == nil {
		t.Fatalf("expected weekly window second, got %#v", gemini.Windows[1])
	}

	thirdParty := got.Groups[1]
	if thirdParty.Name != "Claude/GPT" || len(thirdParty.Windows) != 2 {
		t.Fatalf("unexpected third-party group: %#v", thirdParty)
	}
	if thirdParty.Windows[0].ResetsAt != nil || thirdParty.Windows[1].ResetsAt != nil {
		t.Fatalf("expected epoch-zero reset times stripped, got %#v", thirdParty.Windows)
	}
}

func TestParseAntigravityUsageJSONRejectsNonSuccessOrEmpty(t *testing.T) {
	now := time.Now().UTC()
	if got, err := ParseAntigravityUsageJSON([]byte(`{"status":"ERROR"}`), now); err != nil || got != nil {
		t.Fatalf("expected (nil, nil) for non-SUCCESS status, got (%#v, %v)", got, err)
	}
	if got, err := ParseAntigravityUsageJSON([]byte(`{"status":"SUCCESS","command":{"data":{"groups":[]}}}`), now); err != nil || got != nil {
		t.Fatalf("expected (nil, nil) for empty groups, got (%#v, %v)", got, err)
	}
}
