package backendquota

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type stubProvider struct {
	backend agentproto.Backend
	mode    RefreshMode
	keyFn   func(Target, ProbeContext) string
	fetchFn func(context.Context, Target, ProbeContext) (*agentproto.AccountQuotaSnapshot, error)
}

func (s *stubProvider) Backend() agentproto.Backend { return s.backend }
func (s *stubProvider) RefreshMode() RefreshMode    { return s.mode }
func (s *stubProvider) CacheKey(t Target, p ProbeContext) string {
	if s.keyFn != nil {
		return s.keyFn(t, p)
	}
	return string(s.backend) + ":default"
}
func (s *stubProvider) Fetch(ctx context.Context, t Target, p ProbeContext) (*agentproto.AccountQuotaSnapshot, error) {
	return s.fetchFn(ctx, t, p)
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for condition")
}

func ptrFloat(v float64) *float64 { return &v }

func TestManagerTTLCachingFailureBackoffAndPassiveSuppression(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	var calls atomic.Int32
	var shouldFail atomic.Bool
	resetAt := now.Add(2 * time.Hour)

	mgr := NewManager(
		WithClock(getNow),
		WithTTL(5*time.Minute),
		WithFailureBackoff(60*time.Second),
		WithProviders(&stubProvider{
			backend: agentproto.BackendCodex,
			mode:    RefreshModeActiveAndPassive,
			keyFn: func(target Target, pctx ProbeContext) string {
				if pctx.CodexProfileKind == state.CodexProfileKindAPI {
					return ""
				}
				return "codex:" + state.NormalizeCodexProfileID(target.ProfileID)
			},
			fetchFn: func(ctx context.Context, target Target, pctx ProbeContext) (*agentproto.AccountQuotaSnapshot, error) {
				calls.Add(1)
				if shouldFail.Load() {
					return nil, errors.New("boom")
				}
				return &agentproto.AccountQuotaSnapshot{
					Backend:      agentproto.BackendCodex,
					OfficialPlan: true,
					PlanType:     "plus",
					Source:       agentproto.AccountQuotaSourceActive,
					ObservedAt:   getNow(),
					Groups: []agentproto.AccountQuotaGroup{{
						ID: "codex",
						Windows: []agentproto.AccountQuotaWindow{{
							ID:               "primary",
							Label:            "5h",
							RemainingPercent: ptrFloat(75),
							ResetsAt:         &resetAt,
						}},
					}},
				}, nil
			},
		}),
	)

	target := Target{Backend: agentproto.BackendCodex, ProfileID: state.NativeCodexProfileID}
	pctx := ProbeContext{CodexProfileKind: state.CodexProfileKindNative}

	// 1. Cold read is non-blocking (returns nil immediately) and schedules 1 background fetch.
	if snap := mgr.GetOrScheduleRefresh(context.Background(), target, pctx); snap != nil {
		t.Fatalf("expected nil on cold read, got %#v", snap)
	}
	waitUntil(t, func() bool {
		return !mgr.HasInFlight(agentproto.BackendCodex) && calls.Load() == 1
	})

	// 2. Subsequent reads within 5-minute TTL return cached snapshot without new fetches.
	advance(4 * time.Minute)
	snap := mgr.GetOrScheduleRefresh(context.Background(), target, pctx)
	if snap == nil || *snap.Groups[0].Windows[0].RemainingPercent != 75 {
		t.Fatalf("expected cached 75%% quota, got %#v", snap)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected calls=1 within TTL, got %d", calls.Load())
	}

	// 3. Passive update merges sparse window and resets TTL freshness for another 5 minutes.
	mgr.ObservePassive(target, pctx, &agentproto.AccountQuotaSnapshot{
		Backend:      agentproto.BackendCodex,
		OfficialPlan: true,
		Source:       agentproto.AccountQuotaSourcePassive,
		ObservedAt:   getNow(),
		Groups: []agentproto.AccountQuotaGroup{{
			ID: "codex",
			Windows: []agentproto.AccountQuotaWindow{{
				ID:               "primary",
				Label:            "5h",
				RemainingPercent: ptrFloat(60),
				ResetsAt:         &resetAt,
			}},
		}},
	})
	advance(4 * time.Minute) // 8m total since active fetch, only 4m since passive update
	snap = mgr.GetOrScheduleRefresh(context.Background(), target, pctx)
	if snap == nil || *snap.Groups[0].Windows[0].RemainingPercent != 60 {
		t.Fatalf("expected passive updated 60%% quota, got %#v", snap)
	}
	if calls.Load() != 1 {
		t.Fatalf("passive update should suppress active poll for TTL; calls=%d", calls.Load())
	}

	// 4. After TTL expires and active fetch fails, stale snapshot stays preserved and backoff prevents rapid retry.
	advance(2 * time.Minute) // 6m since passive update
	shouldFail.Store(true)
	snap = mgr.GetOrScheduleRefresh(context.Background(), target, pctx)
	if snap == nil || *snap.Groups[0].Windows[0].RemainingPercent != 60 {
		t.Fatalf("expected stale snapshot served while refreshing, got %#v", snap)
	}
	waitUntil(t, func() bool {
		return !mgr.HasInFlight(agentproto.BackendCodex) && calls.Load() == 2
	})
	// Retry within 60s failure backoff should be suppressed.
	advance(30 * time.Second)
	_ = mgr.GetOrScheduleRefresh(context.Background(), target, pctx)
	time.Sleep(20 * time.Millisecond)
	if calls.Load() != 2 {
		t.Fatalf("expected failure backoff to suppress immediate retry, got calls=%d", calls.Load())
	}

	// 5. After backoff expires, probe succeeds and updates cache.
	advance(35 * time.Second)
	shouldFail.Store(false)
	_ = mgr.GetOrScheduleRefresh(context.Background(), target, pctx)
	waitUntil(t, func() bool {
		return !mgr.HasInFlight(agentproto.BackendCodex) && calls.Load() == 3
	})
	snap = mgr.GetOrScheduleRefresh(context.Background(), target, pctx)
	if snap == nil || *snap.Groups[0].Windows[0].RemainingPercent != 75 {
		t.Fatalf("expected refreshed 75%% quota, got %#v", snap)
	}

	// 6. API profile returns empty CacheKey => omitted and never fetches.
	if apiSnap := mgr.GetOrScheduleRefresh(context.Background(), Target{Backend: agentproto.BackendCodex, ProfileID: "api-1"}, ProbeContext{CodexProfileKind: state.CodexProfileKindAPI}); apiSnap != nil {
		t.Fatalf("expected nil for API profile, got %#v", apiSnap)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected no fetch for API profile, got calls=%d", calls.Load())
	}
}

func TestManagerPassiveOnlyClaudeAndUnsupportedBackends(t *testing.T) {
	mgr := NewDefaultManager()
	now := time.Now().UTC()
	future := now.Add(3 * time.Hour)

	// Unsupported backend returns nil and never goes in-flight.
	if got := mgr.GetOrScheduleRefresh(context.Background(), Target{Backend: agentproto.BackendOpenCode}, ProbeContext{}); got != nil {
		t.Fatalf("expected nil for opencode, got %#v", got)
	}
	if mgr.HasInFlight(agentproto.BackendOpenCode) {
		t.Fatal("unsupported backend should never have in-flight probes")
	}

	// Claude passive-only: cold returns nil and does NOT start active probe.
	target := Target{Backend: agentproto.BackendClaude, ProfileID: "default"}
	if got := mgr.GetOrScheduleRefresh(context.Background(), target, ProbeContext{ClaudeOfficialEligible: true}); got != nil {
		t.Fatalf("expected nil for cold claude, got %#v", got)
	}
	if mgr.HasInFlight(agentproto.BackendClaude) {
		t.Fatal("passive-only backend should never have in-flight probes")
	}

	// Passive event populates Claude official cache.
	mgr.ObservePassive(target, ProbeContext{ClaudeOfficialEligible: true}, &agentproto.AccountQuotaSnapshot{
		Backend:      agentproto.BackendClaude,
		OfficialPlan: true,
		PlanType:     "max",
		Source:       agentproto.AccountQuotaSourcePassive,
		ObservedAt:   now,
		Groups: []agentproto.AccountQuotaGroup{{
			ID: "default",
			Windows: []agentproto.AccountQuotaWindow{{
				ID:               "five_hour",
				Label:            "5h",
				RemainingPercent: ptrFloat(82),
				ResetsAt:         &future,
			}},
		}},
	})
	got := mgr.GetOrScheduleRefresh(context.Background(), target, ProbeContext{ClaudeOfficialEligible: true})
	if got == nil || got.PlanType != "max" || *got.Groups[0].Windows[0].RemainingPercent != 82 {
		t.Fatalf("expected cached claude passive quota, got %#v", got)
	}

	// Non-official Claude profile hides cached official quota.
	if hidden := mgr.GetOrScheduleRefresh(context.Background(), Target{Backend: agentproto.BackendClaude, ProfileID: "custom"}, ProbeContext{ClaudeOfficialEligible: false}); hidden != nil {
		t.Fatalf("expected nil for non-official claude profile, got %#v", hidden)
	}
}
