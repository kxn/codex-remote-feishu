package agentproto

import (
	"testing"
	"time"
)

func TestAccountQuotaNormalizeConversionsClampingAndDrops(t *testing.T) {
	epochZero := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	future := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	used := 120.0
	rem := -5.0

	got := NormalizeAccountQuotaSnapshot(&AccountQuotaSnapshot{
		Backend:      "agy",
		OfficialPlan: true,
		PlanType:     "unknown",
		Source:       AccountQuotaSourceActive,
		ObservedAt:   future,
		Groups: []AccountQuotaGroup{
			{
				ID:   "gemini",
				Name: "Gemini",
				Windows: []AccountQuotaWindow{
					{
						ID:          "five_hour",
						Label:       "5h",
						UsedPercent: &used,
						ResetsAt:    &epochZero,
					},
					{
						ID:               "weekly",
						Label:            "周",
						RemainingPercent: &rem,
						ResetsAt:         &future,
					},
					{
						ID:     "allowed_only",
						Label:  "5h",
						Status: "allowed",
					},
					{
						ID:     "rejected_only",
						Label:  "周",
						Status: "rejected",
					},
				},
			},
			{
				ID:   "empty_group",
				Name: "Empty",
				Windows: []AccountQuotaWindow{
					{ID: "allowed_only", Status: "allowed"},
				},
			},
		},
	})
	if got == nil {
		t.Fatal("expected normalized snapshot")
	}
	if got.Backend != BackendAntigravity {
		t.Fatalf("Backend = %q, want %q", got.Backend, BackendAntigravity)
	}
	if got.PlanType != "" {
		t.Fatalf("PlanType = %q, want empty for unknown", got.PlanType)
	}
	if len(got.Groups) != 1 {
		t.Fatalf("len(Groups) = %d, want 1", len(got.Groups))
	}
	wins := got.Groups[0].Windows
	if len(wins) != 3 {
		t.Fatalf("len(Windows) = %d, want 3 (allowed-only should be dropped)", len(wins))
	}
	if *wins[0].UsedPercent != 100 || *wins[0].RemainingPercent != 0 {
		t.Fatalf("window 0 clamped = used %v rem %v", *wins[0].UsedPercent, *wins[0].RemainingPercent)
	}
	if wins[0].ResetsAt != nil {
		t.Fatalf("expected epoch-zero reset time to be stripped, got %v", *wins[0].ResetsAt)
	}
	if *wins[1].RemainingPercent != 0 || *wins[1].UsedPercent != 100 || wins[1].ResetsAt == nil {
		t.Fatalf("window 1 mismatch: %#v", wins[1])
	}
	if wins[2].ID != "rejected_only" || wins[2].Status != "rejected" {
		t.Fatalf("expected rejected window kept, got %#v", wins[2])
	}
	if nonOfficial := NormalizeAccountQuotaSnapshot(&AccountQuotaSnapshot{
		Backend:      BackendCodex,
		OfficialPlan: false,
		CreditsText:  "ignored",
	}); nonOfficial != nil {
		t.Fatalf("expected nil for non-official snapshot, got %#v", nonOfficial)
	}
}

func TestAccountQuotaMergeSparseAndPruneExpired(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)
	resetSoon := t0.Add(1 * time.Minute)
	resetLater := t0.Add(24 * time.Hour)

	base := &AccountQuotaSnapshot{
		Backend:      BackendClaude,
		OfficialPlan: true,
		AuthMode:     "claude.ai",
		PlanType:     "max",
		Source:       AccountQuotaSourcePassive,
		ObservedAt:   t0,
		Groups: []AccountQuotaGroup{{
			ID: "default",
			Windows: []AccountQuotaWindow{
				{ID: "five_hour", Label: "5h", WindowDurationMins: 300, RemainingPercent: floatPtr(70), ResetsAt: &resetSoon},
				{ID: "seven_day", Label: "周", WindowDurationMins: 10080, RemainingPercent: floatPtr(80), ResetsAt: &resetLater},
			},
		}},
	}
	patch := &AccountQuotaSnapshot{
		Backend:      BackendClaude,
		OfficialPlan: true,
		Source:       AccountQuotaSourcePassive,
		ObservedAt:   t1,
		Groups: []AccountQuotaGroup{{
			ID: "default",
			Windows: []AccountQuotaWindow{
				{ID: "five_hour", Label: "5h", WindowDurationMins: 300, RemainingPercent: floatPtr(62), ResetsAt: &resetSoon},
			},
		}},
	}

	merged := MergeAccountQuotaSnapshot(base, patch)
	if merged == nil || merged.PlanType != "max" || merged.AuthMode != "claude.ai" {
		t.Fatalf("unexpected merged metadata: %#v", merged)
	}
	if !merged.ObservedAt.Equal(t1) {
		t.Fatalf("ObservedAt = %v, want %v", merged.ObservedAt, t1)
	}
	if len(merged.Groups) != 1 || len(merged.Groups[0].Windows) != 2 {
		t.Fatalf("expected both windows preserved on sparse merge, got %#v", merged.Groups)
	}
	if *merged.Groups[0].Windows[0].RemainingPercent != 62 || *merged.Groups[0].Windows[1].RemainingPercent != 80 {
		t.Fatalf("unexpected window values after merge: %#v", merged.Groups[0].Windows)
	}

	// Verify deep clone independence.
	cloned := CloneAccountQuotaSnapshot(merged)
	*cloned.Groups[0].Windows[0].RemainingPercent = 1
	if *merged.Groups[0].Windows[0].RemainingPercent != 62 {
		t.Fatal("CloneAccountQuotaSnapshot did not deep-copy window percentages")
	}

	// Prune at resetSoon (not strictly after => expired).
	pruned := PruneExpiredAccountQuotaWindows(merged, resetSoon)
	if pruned == nil || len(pruned.Groups) != 1 || len(pruned.Groups[0].Windows) != 1 {
		t.Fatalf("expected only seven_day left after pruning expired five_hour, got %#v", pruned)
	}
	if pruned.Groups[0].Windows[0].ID != "seven_day" {
		t.Fatalf("unexpected remaining window: %#v", pruned.Groups[0].Windows[0])
	}

	// Prune when all windows are expired.
	if empty := PruneExpiredAccountQuotaWindows(pruned, resetLater); empty != nil {
		t.Fatalf("expected nil when all windows expired, got %#v", empty)
	}
}
