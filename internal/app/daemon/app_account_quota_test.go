package daemon

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/app/backendquota"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type quotaTestProvider struct {
	backend agentproto.Backend
	mode    backendquota.RefreshMode
	keyFn   func(backendquota.Target, backendquota.ProbeContext) string
	fetchFn func(context.Context, backendquota.Target, backendquota.ProbeContext) (*agentproto.AccountQuotaSnapshot, error)
}

func (p *quotaTestProvider) Backend() agentproto.Backend           { return p.backend }
func (p *quotaTestProvider) RefreshMode() backendquota.RefreshMode { return p.mode }
func (p *quotaTestProvider) CacheKey(t backendquota.Target, pctx backendquota.ProbeContext) string {
	if p.keyFn != nil {
		return p.keyFn(t, pctx)
	}
	return string(p.backend)
}
func (p *quotaTestProvider) Fetch(ctx context.Context, t backendquota.Target, pctx backendquota.ProbeContext) (*agentproto.AccountQuotaSnapshot, error) {
	if p.fetchFn != nil {
		return p.fetchFn(ctx, t, pctx)
	}
	return nil, nil
}

func quotaFloatPtr(v float64) *float64 { return &v }

func cardOpsText(t *testing.T, op feishu.Operation) string {
	t.Helper()
	raw, err := json.Marshal(op.CardElements)
	if err != nil {
		t.Fatalf("marshal card elements: %v", err)
	}
	return string(raw)
}

func TestDaemonStatusShowsOfficialCodexAndClaudePassiveQuotaAndInlineMenuReplace(t *testing.T) {
	gateway := newLifecycleGateway()
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       42,
		StartedAt: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC),
	})
	app.updateLocalNodeCapabilitiesCache(team.NodeCapabilitySummary{
		NodeID:   team.LocalNodeID,
		Online:   true,
		Backends: []string{"codex", "claude", "opencode", "antigravity", "deepseek"},
	})
	ctx := context.Background()
	now := time.Now().UTC()
	resetAt := now.Add(2 * time.Hour)

	// Connect a headless Codex native instance.
	app.onHello(ctx, agentproto.Hello{
		Protocol: agentproto.WireProtocol,
		Instance: agentproto.InstanceHello{
			InstanceID:     "inst-codex",
			WorkspaceRoot:  "/tmp/ws-codex",
			DisplayName:    "Codex Native",
			Backend:        agentproto.BackendCodex,
			CodexProfileID: state.NativeCodexProfileID,
			Source:         string(state.InstanceSourceHeadless),
			Managed:        true,
		},
	})

	// Materialize a surface attached to Codex native via plain-text /status first (cold -> omitted).
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionAttachInstance,
		GatewayID:        "app-1",
		SurfaceSessionID: "feishu:app-1:user:ou_1",
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
		InstanceID:       "inst-codex",
	})
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: "feishu:app-1:user:ou_1",
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
	})
	sent := gateway.snapshotOperations()
	if len(sent) == 0 {
		t.Fatal("expected sent status card")
	}
	if text := cardOpsText(t, sent[len(sent)-1]); strings.Contains(text, "套餐余量") {
		t.Fatalf("expected cold /status to omit 套餐余量, got %s", text)
	}

	// Passive Codex quota update populates the cache.
	app.onEvents(ctx, "inst-codex", []agentproto.Event{{
		Kind: agentproto.EventCapabilityStateUpdated,
		CapabilityState: &agentproto.CapabilityStateUpdate{
			Method: "account/rateLimits/updated",
			AccountQuota: &agentproto.AccountQuotaSnapshot{
				Backend:      agentproto.BackendCodex,
				OfficialPlan: true,
				PlanType:     "plus",
				Source:       agentproto.AccountQuotaSourcePassive,
				ObservedAt:   now,
				Groups: []agentproto.AccountQuotaGroup{{
					ID: "codex",
					Windows: []agentproto.AccountQuotaWindow{{
						ID:               "primary",
						Label:            "5h",
						RemainingPercent: quotaFloatPtr(72),
						ResetsAt:         &resetAt,
					}},
				}},
			},
		},
	}})

	// 1. Plain-text /status path (deliverUIEventWithContextMode).
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: "feishu:app-1:user:ou_1",
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
	})
	sent = gateway.snapshotOperations()
	lastText := cardOpsText(t, sent[len(sent)-1])
	if !strings.Contains(lastText, "套餐余量（Plus）：5h 剩 72%") {
		t.Fatalf("expected codex quota in plain /status card, got %s", lastText)
	}

	// 2. Stamped menu button /status path (inline card replacement).
	menuRes := handleGatewayActionForTest(ctx, app, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: "feishu:app-1:user:ou_1",
		ChatID:           "oc_1",
		ActorUserID:      "ou_1",
		MessageID:        "om_menu_1",
		Inbound: &control.ActionInboundMeta{
			CardDaemonLifecycleID: app.daemonLifecycleID,
		},
	})
	if menuRes == nil || menuRes.ReplaceCurrentCard == nil {
		t.Fatalf("expected inline card replacement for stamped /status, got %#v", menuRes)
	}
	if repText := cardOpsText(t, *menuRes.ReplaceCurrentCard); !strings.Contains(repText, "套餐余量（Plus）：5h 剩 72%") {
		t.Fatalf("expected codex quota in inline replacement card, got %s", repText)
	}

	// 3. Claude official (default) shows passive quota, while custom non-inherit profile omits it.
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := config.DefaultAppConfig()
	cfg.Claude.Profiles = []config.ClaudeProfileConfig{{
		ID:        "custom-proxy",
		Name:      "Proxy",
		AuthMode:  config.ClaudeAuthModeAuthToken,
		BaseURL:   "https://proxy.example.com",
		AuthToken: "secret",
	}}
	if err := config.WriteAppConfig(cfgPath, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	app.ConfigureAdmin(AdminRuntimeOptions{ConfigPath: cfgPath})
	app.mu.Lock()
	app.headlessRuntime.ConfigPath = cfgPath
	app.mu.Unlock()
	app.syncClaudeProfilesCatalogLocked(cfg)

	app.onHello(ctx, agentproto.Hello{
		Protocol: agentproto.WireProtocol,
		Instance: agentproto.InstanceHello{
			InstanceID:      "inst-claude",
			WorkspaceRoot:   "/tmp/ws-claude",
			DisplayName:     "Claude Official",
			Backend:         agentproto.BackendClaude,
			ClaudeProfileID: state.DefaultClaudeProfileID,
			Source:          string(state.InstanceSourceHeadless),
			Managed:         true,
		},
	})
	app.onEvents(ctx, "inst-claude", []agentproto.Event{{
		Kind: agentproto.EventCapabilityStateUpdated,
		CapabilityState: &agentproto.CapabilityStateUpdate{
			Method: "rate_limit_event",
			AccountQuota: &agentproto.AccountQuotaSnapshot{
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
						RemainingPercent: quotaFloatPtr(88),
						ResetsAt:         &resetAt,
					}},
				}},
			},
		},
	}})

	claudeSurface := "feishu:app-1:user:ou_claude"
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: claudeSurface,
		ChatID:           "oc_claude",
		ActorUserID:      "ou_claude",
		Text:             "/mode claude",
	})
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: claudeSurface,
		ChatID:           "oc_claude",
		ActorUserID:      "ou_claude",
	})
	sent = gateway.snapshotOperations()
	claudeText := cardOpsText(t, sent[len(sent)-1])
	if !strings.Contains(claudeText, "套餐余量（Max）：5h 剩 88%") {
		t.Fatalf("expected claude official quota in /status, got %s", claudeText)
	}

	// Switch to non-official custom Claude profile => quota omitted.
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionClaudeProfileCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: claudeSurface,
		ChatID:           "oc_claude",
		ActorUserID:      "ou_claude",
		Text:             "/claudeprofile custom-proxy",
	})
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: claudeSurface,
		ChatID:           "oc_claude",
		ActorUserID:      "ou_claude",
	})
	sent = gateway.snapshotOperations()
	customClaudeText := cardOpsText(t, sent[len(sent)-1])
	if strings.Contains(customClaudeText, "套餐余量") || strings.Contains(customClaudeText, "不支持") {
		t.Fatalf("expected non-official claude profile /status to omit quota, got %s", customClaudeText)
	}
}

func TestDaemonStatusActiveQuota5MinuteTTLFetchAndUnsupportedOmission(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	gateway := newLifecycleGateway()
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{
		PID:       43,
		StartedAt: now,
	})
	app.updateLocalNodeCapabilitiesCache(team.NodeCapabilitySummary{
		NodeID:   team.LocalNodeID,
		Online:   true,
		Backends: []string{"codex", "claude", "opencode", "antigravity", "deepseek"},
	})
	ctx := context.Background()

	var clockMu sync.Mutex
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var agyCalls atomic.Int32
	var codexCalls atomic.Int32
	mgr := backendquota.NewManager(
		backendquota.WithClock(getNow),
		backendquota.WithTTL(5*time.Minute),
		backendquota.WithProviders(
			&quotaTestProvider{
				backend: agentproto.BackendAntigravity,
				mode:    backendquota.RefreshModeActiveOnly,
				keyFn:   func(backendquota.Target, backendquota.ProbeContext) string { return "antigravity" },
				fetchFn: func(context.Context, backendquota.Target, backendquota.ProbeContext) (*agentproto.AccountQuotaSnapshot, error) {
					n := agyCalls.Add(1)
					resetAt := getNow().Add(4 * time.Hour)
					rem := 90.0 - float64(n*5)
					return &agentproto.AccountQuotaSnapshot{
						Backend:      agentproto.BackendAntigravity,
						OfficialPlan: true,
						Source:       agentproto.AccountQuotaSourceActive,
						ObservedAt:   getNow(),
						Groups: []agentproto.AccountQuotaGroup{{
							ID:   "gemini",
							Name: "Gemini",
							Windows: []agentproto.AccountQuotaWindow{{
								ID:               "5h",
								Label:            "5h",
								RemainingPercent: &rem,
								ResetsAt:         &resetAt,
							}},
						}},
					}, nil
				},
			},
			&quotaTestProvider{
				backend: agentproto.BackendCodex,
				mode:    backendquota.RefreshModeActiveAndPassive,
				keyFn: func(t backendquota.Target, p backendquota.ProbeContext) string {
					if p.CodexProfileKind == state.CodexProfileKindAPI {
						return ""
					}
					return "codex:" + state.NormalizeCodexProfileID(t.ProfileID)
				},
				fetchFn: func(context.Context, backendquota.Target, backendquota.ProbeContext) (*agentproto.AccountQuotaSnapshot, error) {
					codexCalls.Add(1)
					return nil, nil
				},
			},
		),
	)
	app.SetAccountQuotaManager(mgr)

	agySurface := "feishu:app-1:user:ou_agy"
	lastOpForChat := func(ops []feishu.Operation, chatID string) feishu.Operation {
		t.Helper()
		for i := len(ops) - 1; i >= 0; i-- {
			if ops[i].ChatID == chatID {
				return ops[i]
			}
		}
		t.Fatalf("no gateway operation found for chatID %q (total ops=%d)", chatID, len(ops))
		return feishu.Operation{}
	}
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: agySurface,
		ChatID:           "oc_agy",
		ActorUserID:      "ou_agy",
		Text:             "/mode antigravity",
	})

	// 1. First /status returns immediately without blocking and triggers 1 background probe.
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: agySurface,
		ChatID:           "oc_agy",
		ActorUserID:      "ou_agy",
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.HasInFlight(agentproto.BackendAntigravity) && agyCalls.Load() == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if agyCalls.Load() != 1 {
		t.Fatalf("expected 1 background fetch after cold /status, got %d", agyCalls.Load())
	}

	// 2. Second /status within 5m shows cached quota without triggering a new fetch.
	advance(3 * time.Minute)
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: agySurface,
		ChatID:           "oc_agy",
		ActorUserID:      "ou_agy",
	})
	sent := gateway.snapshotOperations()
	if gotText := cardOpsText(t, lastOpForChat(sent, "oc_agy")); !strings.Contains(gotText, "套餐余量：Gemini 5h 剩 85%") {
		t.Fatalf("expected cached antigravity quota 85%%, got %s", gotText)
	}
	time.Sleep(20 * time.Millisecond)
	if agyCalls.Load() != 1 {
		t.Fatalf("expected no extra fetch within 5m TTL, got %d", agyCalls.Load())
	}

	// 3. After >5m, /status triggers a background refresh.
	advance(3 * time.Minute)
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: agySurface,
		ChatID:           "oc_agy",
		ActorUserID:      "ou_agy",
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.HasInFlight(agentproto.BackendAntigravity) && agyCalls.Load() == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if agyCalls.Load() != 2 {
		t.Fatalf("expected refresh fetch after 5m TTL, got %d", agyCalls.Load())
	}

	// 4. Unsupported backend (opencode) omits quota cleanly and never schedules probes.
	ocSurface := "feishu:app-1:user:ou_oc"
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: ocSurface,
		ChatID:           "oc_oc",
		ActorUserID:      "ou_oc",
		Text:             "/mode opencode",
	})
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: ocSurface,
		ChatID:           "oc_oc",
		ActorUserID:      "ou_oc",
	})
	sent = gateway.snapshotOperations()
	if ocText := cardOpsText(t, lastOpForChat(sent, "oc_oc")); strings.Contains(ocText, "套餐余量") || strings.Contains(ocText, "不支持") {
		t.Fatalf("expected opencode /status to omit quota, got %s", ocText)
	}

	// 5. Codex API profile never triggers Codex quota Fetch.
	codexAPISurface := "feishu:app-1:user:ou_api"
	app.service.MaterializeCodexProfiles([]state.CodexProfileSummary{{
		ID:        "api-custom",
		Kind:      state.CodexProfileKindAPI,
		Name:      "Custom API",
		Available: true,
	}})
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionCodexProfileCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: codexAPISurface,
		ChatID:           "oc_api",
		ActorUserID:      "ou_api",
		Text:             "/codexprofile api-custom",
	})
	app.HandleAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "app-1",
		SurfaceSessionID: codexAPISurface,
		ChatID:           "oc_api",
		ActorUserID:      "ou_api",
	})
	time.Sleep(20 * time.Millisecond)
	if codexCalls.Load() != 0 {
		t.Fatalf("expected Codex API profile never to trigger quota probe, got %d", codexCalls.Load())
	}
	sent = gateway.snapshotOperations()
	if apiText := cardOpsText(t, lastOpForChat(sent, "oc_api")); strings.Contains(apiText, "套餐余量") || strings.Contains(apiText, "不支持") {
		t.Fatalf("expected Codex API profile /status to omit quota, got %s", apiText)
	}
}
