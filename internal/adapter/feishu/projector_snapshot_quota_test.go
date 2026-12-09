package feishu

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
)

func floatPtr(v float64) *float64 { return &v }

func TestProjectSnapshotAccountQuotaFormattingAndOmission(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	projector := NewProjector()
	projector.now = func() time.Time { return now }

	renderSnapshot := func(snap control.Snapshot) string {
		t.Helper()
		ops := projector.ProjectEvent("chat-1", eventcontract.Event{
			Kind:             eventcontract.KindSnapshot,
			SurfaceSessionID: "surface-1",
			Snapshot:         &snap,
		})
		if len(ops) != 1 {
			t.Fatalf("expected 1 operation, got %d", len(ops))
		}
		raw, err := json.Marshal(ops[0].CardElements)
		if err != nil {
			t.Fatalf("marshal card elements: %v", err)
		}
		return string(raw)
	}

	t.Run("codex multi-bucket plus with countdown and credits", func(t *testing.T) {
		r5h := now.Add(2*time.Hour + 15*time.Minute)
		rWeekly := now.Add(4*24*time.Hour + 11*time.Hour)
		body := renderSnapshot(control.Snapshot{
			ProductMode: "normal",
			Backend:     agentproto.BackendCodex,
			AccountQuota: &agentproto.AccountQuotaSnapshot{
				Backend:      agentproto.BackendCodex,
				OfficialPlan: true,
				PlanType:     "plus",
				CreditsText:  "额外余额 12.50",
				Groups: []agentproto.AccountQuotaGroup{
					{
						ID: "codex",
						Windows: []agentproto.AccountQuotaWindow{
							{ID: "primary", Label: "5h", RemainingPercent: floatPtr(69), ResetsAt: &r5h},
							{ID: "secondary", Label: "周", RemainingPercent: floatPtr(58), ResetsAt: &rWeekly},
						},
					},
					{
						ID:   "codex_bengalfox",
						Name: "GPT-5.3-Codex-Spark",
						Windows: []agentproto.AccountQuotaWindow{
							{ID: "primary", Label: "1h", RemainingPercent: floatPtr(85)},
						},
					},
				},
			},
		})
		for _, want := range []string{
			"套餐余量（Plus）：",
			"5h 剩 69%（2h15m后重置）",
			"周 剩 58%（4天11h后重置）",
			"GPT-5.3-Codex-Spark 1h 剩 85%",
			"额外余额 12.50",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("expected %q in rendered snapshot, got %s", want, body)
			}
		}
	})

	t.Run("antigravity grouped without plan name or epoch-zero resets", func(t *testing.T) {
		r5h := now.Add(4*time.Hour + 16*time.Minute)
		epochZero := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
		body := renderSnapshot(control.Snapshot{
			ProductMode: "normal",
			Backend:     agentproto.BackendAntigravity,
			AccountQuota: &agentproto.AccountQuotaSnapshot{
				Backend:      agentproto.BackendAntigravity,
				OfficialPlan: true,
				Groups: []agentproto.AccountQuotaGroup{
					{
						ID:   "gemini",
						Name: "Gemini",
						Windows: []agentproto.AccountQuotaWindow{
							{ID: "5h", Label: "5h", RemainingPercent: floatPtr(97.2), ResetsAt: &r5h},
						},
					},
					{
						ID:   "claude_gpt",
						Name: "Claude/GPT",
						Windows: []agentproto.AccountQuotaWindow{
							{ID: "5h", Label: "5h", RemainingPercent: floatPtr(100), ResetsAt: &epochZero},
						},
					},
				},
			},
		})
		if !strings.Contains(body, "套餐余量：Gemini 5h 剩 97%（4h16m后重置）；Claude/GPT 5h 剩 100%") {
			t.Fatalf("unexpected antigravity quota formatting: %s", body)
		}
	})

	t.Run("claude rejected and expired pruning", func(t *testing.T) {
		expired := now.Add(-1 * time.Minute)
		future := now.Add(45 * time.Minute)
		body := renderSnapshot(control.Snapshot{
			ProductMode: "normal",
			Backend:     agentproto.BackendClaude,
			AccountQuota: &agentproto.AccountQuotaSnapshot{
				Backend:      agentproto.BackendClaude,
				OfficialPlan: true,
				PlanType:     "max",
				Groups: []agentproto.AccountQuotaGroup{{
					ID: "default",
					Windows: []agentproto.AccountQuotaWindow{
						{ID: "five_hour", Label: "5h", RemainingPercent: floatPtr(90), ResetsAt: &expired},
						{ID: "seven_day", Label: "周", Status: "rejected", ResetsAt: &future},
					},
				}},
			},
		})
		if strings.Contains(body, "5h 剩") {
			t.Fatalf("expected expired window pruned, got %s", body)
		}
		if !strings.Contains(body, "套餐余量（Max）：周 已达上限（45m后重置）") {
			t.Fatalf("expected claude rejected weekly quota, got %s", body)
		}
	})

	t.Run("omitted cleanly when nil, non-official, or all expired", func(t *testing.T) {
		expired := now.Add(-1 * time.Second)
		cases := []*agentproto.AccountQuotaSnapshot{
			nil,
			{Backend: agentproto.BackendCodex, OfficialPlan: false, PlanType: "plus"},
			{
				Backend:      agentproto.BackendCodex,
				OfficialPlan: true,
				Groups: []agentproto.AccountQuotaGroup{{
					ID: "codex",
					Windows: []agentproto.AccountQuotaWindow{
						{ID: "primary", Label: "5h", RemainingPercent: floatPtr(50), ResetsAt: &expired},
					},
				}},
			},
		}
		for _, quota := range cases {
			body := renderSnapshot(control.Snapshot{
				ProductMode:  "normal",
				Backend:      agentproto.BackendCodex,
				AccountQuota: quota,
			})
			if strings.Contains(body, "套餐余量") || strings.Contains(body, "不支持") {
				t.Fatalf("expected quota row completely omitted, got %s", body)
			}
		}
	})
}
