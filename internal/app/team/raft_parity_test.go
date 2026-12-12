package team

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type fakeSteerRuntime struct {
	fakeCarrierRuntime
	steerSupported bool
	muSteer        sync.Mutex
	steered        []string
}

func (f *fakeSteerRuntime) SteerActiveTurn(_ context.Context, run AgentRun, prompt string) (bool, error) {
	if !f.steerSupported {
		return false, nil
	}
	f.muSteer.Lock()
	f.steered = append(f.steered, run.ProjectID+"::"+run.RoleID+"::"+prompt)
	f.muSteer.Unlock()
	return true, nil
}

func TestR5WakeLoopGuardPerMsgKeyAndLocalProgress(t *testing.T) {
	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	tracker := NewGuardTracker(GuardConfig{
		WakeLoopBackoff:  100 * time.Millisecond,
		MaxNoProgressRun: 3,
	})

	// Local tool activity alone prevents no-progress penalty.
	tracker.StartRun(RunTelemetry{RunID: "r1", ProjectID: "p1", RoleID: "eng", MsgKey: "inbox:m1"})
	tracker.RecordLocalToolCall("r1")
	out := tracker.FinishRun("r1", RunDone, now)
	if out.NoProgressStreak != 0 || !out.BackoffUntil.IsZero() || out.ParkedNow {
		t.Fatalf("expected local tool call to count as progress, got %+v", out)
	}

	// Zero-progress on m1 twice enters backoff for m1, while m2 remains unblocked!
	tracker.StartRun(RunTelemetry{RunID: "r2", ProjectID: "p1", RoleID: "eng", MsgKey: "inbox:m1"})
	tracker.FinishRun("r2", RunDone, now)
	tracker.StartRun(RunTelemetry{RunID: "r3", ProjectID: "p1", RoleID: "eng", MsgKey: "inbox:m1"})
	out2 := tracker.FinishRun("r3", RunDone, now)
	if out2.BackoffUntil.IsZero() || out2.ParkedNow {
		t.Fatalf("expected backoff on 2nd no-progress m1 run, got %+v", out2)
	}
	if okM1, _ := tracker.IsMessageDispatchAllowed("p1", "eng", "inbox:m1", now.Add(10*time.Millisecond)); okM1 {
		t.Fatalf("expected m1 blocked during backoff window")
	}
	if okM2, _ := tracker.IsMessageDispatchAllowed("p1", "eng", "inbox:m2", now.Add(10*time.Millisecond)); !okM2 {
		t.Fatalf("expected distinct msgKey m2 to remain dispatchable while m1 backs off")
	}

	// Verify HTTP read path and 409 held write count as read progress in coordinator.
	store := openTestStore(t)
	ctx := context.Background()
	_, _, eng := seedTestProject(t, store)
	proj, _ := store.ListProjects(ctx)
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		Guards: GuardConfig{WakeLoopBackoff: 5 * time.Second, MaxNoProgressRun: 3},
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	run, err := store.CreateRun(ctx, AgentRun{
		ID: "run-read-progress", ProjectID: proj[0].ID, RoleID: eng.ID, CarrierInstanceID: "inst-1", Status: RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	tok := coord.Tokens().Issue(RunAuth{RunID: run.ID, ProjectID: proj[0].ID, RoleID: eng.ID})
	coord.Guards().StartRun(RunTelemetry{RunID: run.ID, ProjectID: proj[0].ID, RoleID: eng.ID, MsgKey: "inbox:mread"})

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/team/v1/inbox/check", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on inbox/check, got %d", resp.StatusCode)
	}
	// Trigger a 409 held write by posting unseen message before msg send.
	_, _, _ = store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj[0].ID, Target: "#group", SenderType: "human", SenderID: "u1", Kind: "chat", Body: "new context",
	})
	code409, _ := postToolJSON(t, srv.URL+"/api/team/v1/msg/send", tok, map[string]any{"to": "#group", "text": "hello"})
	if code409 != http.StatusConflict {
		t.Fatalf("expected 409 held draft, got %d", code409)
	}
	res := coord.Guards().FinishRun(run.ID, RunDone, now)
	if res.NoProgressStreak != 0 || res.ParkedNow {
		t.Fatalf("expected HTTP read + 409 held to prevent zero-progress penalty, got %+v", res)
	}
}

func TestR5PromptAttachmentsAndStandingCliReference(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)

	prompt, err := BuildRunPromptWithOptions(ctx, store, proj, eng, nil, InboxMessage{
		ID:              "in-att-1",
		ProjectID:       proj.ID,
		TargetRoleID:    eng.ID,
		FromActor:       "user:u1",
		Content:         "请查看截图与方案文档",
		AttachmentsJSON: `[{"type":"image","mimeType":"image/png","name":"err.png","path":"/tmp/err.png"},{"type":"file","fileName":"spec.pdf","localPath":"/tmp/spec.pdf"}]`,
	}, RunPromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"### 随附图片/文件", "image", "image/png", "err.png", "/tmp/err.png", "file", "spec.pdf", "/tmp/spec.pdf"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected prompt attachment snippet %q, got:\n%s", want, prompt)
		}
	}
}

func TestR5BornReadSelfSystemLinesAndCompactionBaseline(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, leader, eng := seedTestProject(t, store)
	ledger := NewVisibleDeliveryLedger(nil)

	m1, _, err := store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "agent", SenderID: eng.ID, SenderName: eng.Name, Kind: "chat", Body: "unseen-first",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Self-authored system line emitted when leader creates/assigns later:
	_, _, err = store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "system", SenderID: leader.ID, SenderName: leader.Name, Kind: "system", Body: "leader self system line",
	})
	if err != nil {
		t.Fatal(err)
	}
	m3, _, err := store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "agent", SenderID: eng.ID, SenderName: eng.Name, Kind: "chat", Body: "unseen-third",
	})
	if err != nil {
		t.Fatal(err)
	}

	unseen, _, err := listUnseenForRoleInScope(ctx, store, ledger, proj.ID, leader.ID, "", "#group", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(unseen) != 2 || unseen[0].ID != m1.ID || unseen[1].ID != m3.ID {
		t.Fatalf("expected unseen [m1, m3] skipping self system line without jumping past m1, got %+v", unseen)
	}

	// Check that resetting taskA's session never wipes taskB's seen seqs or freshness scope.
	ledger.RecordSeenForScope(proj.ID, "eng-concurrent", "task-a", "#group:#1", 10)
	ledger.RecordSeenForScope(proj.ID, "eng-concurrent", "task-b", "#group:#2", 20)
	ledger.ResetSessionForScope(proj.ID, "eng-concurrent", "task-a")
	if gotA := ledger.GetSeenForScope(proj.ID, "eng-concurrent", "task-a", "#group:#1"); gotA != 0 {
		t.Fatalf("expected task-a reset to clear task-a seen, got %d", gotA)
	}
	if gotB := ledger.GetSeenForScope(proj.ID, "eng-concurrent", "task-b", "#group:#2"); gotB != 20 {
		t.Fatalf("resetting task-a must NOT wipe sibling task-b seen, got %d", gotB)
	}
	if ledger.IsSessionFreshForScope(proj.ID, "eng-concurrent", "task-b") {
		t.Fatalf("resetting task-a must NOT mark sibling task-b fresh")
	}

	// Mark read up to m3, verify empty, then ResetSession (post-compaction) restores visibility even though DB cursor = m3.Seq!
	ledger.RecordSeenForScope(proj.ID, leader.ID, "", "#group", m3.Seq)
	_ = store.AdvanceReadCursor(ctx, proj.ID, leader.ID, "#group", m3.Seq, m3.ShortID)
	afterSeen, _, _ := listUnseenForRoleInScope(ctx, store, ledger, proj.ID, leader.ID, "", "#group", false, 0)
	if len(afterSeen) != 0 {
		t.Fatalf("expected 0 unseen before compaction reset, got %d", len(afterSeen))
	}

	ledger.ResetSession(proj.ID, leader.ID)
	afterCompact, _, _ := listUnseenForRoleInScope(ctx, store, ledger, proj.ID, leader.ID, "", "#group", false, 0)
	if len(afterCompact) != 2 {
		t.Fatalf("expected compacted session to re-surface 2 non-self messages despite DB cursor=%d, got %d", m3.Seq, len(afterCompact))
	}
}

func TestR5LiveStallEvaluationAndCoordinatorRecovery(t *testing.T) {
	cfg := DefaultLiveStallConfig()
	if v := EvaluateLiveStalledRun(LiveStallFacts{
		Backend: agentproto.BackendCodex, TurnInProgress: true, PendingInboxCount: 0, StaleFor: 30 * time.Minute,
	}, cfg); v.Broken {
		t.Fatalf("empty inbox must never trip stalledWithWork: %+v", v)
	}
	if v := EvaluateLiveStalledRun(LiveStallFacts{
		Backend: agentproto.BackendCodex, TurnInProgress: true, PendingInboxCount: 1, OutstandingTools: 1, StaleFor: 30 * time.Minute,
	}, cfg); v.Broken {
		t.Fatalf("outstanding tool must prevent stalledWithWork: %+v", v)
	}
	if v := EvaluateLiveStalledRun(LiveStallFacts{
		Backend: agentproto.BackendOpenCode, TurnInProgress: true, PendingInboxCount: 1, StaleFor: 25 * time.Minute,
	}, cfg); v.Broken {
		t.Fatalf("OpenCode uses 60m non-stdin threshold, 25m must not trip: %+v", v)
	}
	if v := EvaluateLiveStalledRun(LiveStallFacts{
		Backend: agentproto.BackendCodex, TurnInProgress: true, PendingInboxCount: 1, StaleFor: 16 * time.Minute,
	}, cfg); !v.Broken {
		t.Fatalf("Codex 16m past 15m with empty openTools & pending inbox must trip: %+v", v)
	}

	// Integration: Coordinator restarts max 2 times, 3rd escalates once to Leader + group notice.
	store := openTestStore(t)
	ctx := context.Background()
	proj, leader, eng := seedTestProject(t, store)
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{PollInterval: 10 * time.Millisecond})
	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	var muNow sync.Mutex
	now := time.Date(2026, 11, 26, 11, 0, 0, 0, time.UTC)
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		Now: func() time.Time {
			muNow.Lock()
			defer muNow.Unlock()
			return now
		},
		StopTimeout: 50 * time.Millisecond,
		LiveStall:   LiveStallConfig{StdinStallTimeout: 30 * time.Millisecond, NonStdinStallTimeout: 80 * time.Millisecond, MaxRestarts: 2},
		Guards:      GuardConfig{StallThreshold: time.Hour},
	})

	for round := 1; round <= 3; round++ {
		runID := fmt.Sprintf("live-stall-%d", round)
		inbox1, _, _ := store.EnqueueInbox(ctx, InboxMessage{DedupKey: fmt.Sprintf("ls:active:%d", round), ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "working"})
		inbox2, _, _ := store.EnqueueInbox(ctx, InboxMessage{DedupKey: fmt.Sprintf("ls:pend:%d", round), ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "waiting"})
		_ = inbox2
		_, _ = store.CreateRun(ctx, AgentRun{ID: runID, ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "inst-ls-" + runID, Status: RunRunning})
		coord.mu.Lock()
		coord.activeRuns[runID] = &activeRunHandle{
			run:         AgentRun{ID: runID, ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "inst-ls-" + runID, Status: RunRunning, NativeTurnID: "turn-1"},
			backend:     agentproto.BackendCodex,
			inboxID:     inbox1.ID,
			startedAt:   now,
			lastEventAt: now,
			openTools:   map[string]struct{}{},
			doneCh:      make(chan struct{}),
		}
		coord.mu.Unlock()
		muNow.Lock()
		now = now.Add(50 * time.Millisecond)
		muNow.Unlock()
		coord.checkStalledWork(ctx)
		if round <= 2 {
			waitForCondition(t, time.Second, "live stall stopRun completed", func() bool {
				return coord.getActiveRun(runID) == nil
			})
			// Consume/clear pending inbox so next round can seed cleanly
			_, _ = store.ClaimNextInbox(ctx, now)
			_ = store.MarkInboxDone(ctx, inbox2.ID)
		} else {
			waitForCondition(t, time.Second, "live stall escalation notice sent", func() bool {
				for _, op := range gw.snapshotOps() {
					if strings.Contains(op.Text, "连续自动重启已达上限") {
						return true
					}
				}
				return false
			})
			_ = leader
		}
	}
}

func TestRecordRunPhasePreventsRemoteLiveStall(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)

	var muNow sync.Mutex
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		Now: func() time.Time {
			muNow.Lock()
			defer muNow.Unlock()
			return now
		},
		StopTimeout: 50 * time.Millisecond,
		LiveStall:   LiveStallConfig{StdinStallTimeout: 40 * time.Millisecond, NonStdinStallTimeout: 80 * time.Millisecond, MaxRestarts: 2},
		Guards:      GuardConfig{StallThreshold: time.Hour},
	})

	runID := "remote-live-phase-1"
	inbox1, _, _ := store.EnqueueInbox(ctx, InboxMessage{DedupKey: "rphase:1", ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "working"})
	inbox2, _, _ := store.EnqueueInbox(ctx, InboxMessage{DedupKey: "rphase:2", ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "pending"})
	_ = inbox2
	_, _ = store.CreateRun(ctx, AgentRun{ID: runID, ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "inst-remote-1", Status: RunRunning})
	coord.mu.Lock()
	coord.activeRuns[runID] = &activeRunHandle{
		run:       AgentRun{ID: runID, ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "inst-remote-1", Status: RunRunning},
		backend:   agentproto.BackendCodex,
		inboxID:   inbox1.ID,
		startedAt: now,
		openTools: map[string]struct{}{},
		doneCh:    make(chan struct{}),
	}
	coord.mu.Unlock()

	muNow.Lock()
	now = now.Add(30 * time.Millisecond)
	muNow.Unlock()
	coord.RecordRunPhase(runID, "执行工具中…")

	muNow.Lock()
	now = now.Add(25 * time.Millisecond) // 55ms since start > 40ms threshold, but only 25ms since last phase
	muNow.Unlock()
	coord.checkLiveStalledRuns(ctx, now)
	if coord.getActiveRun(runID) == nil {
		t.Fatalf("expected active remote run with recent RecordRunPhase not to be stopped as stalled_with_work")
	}
}

func TestR5RFC070ColdCacheRecycleAndStandingPromptRefresh(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	policy := DefaultSessionRecyclePolicy()
	member := ProjectMember{
		ProjectID:        "p1",
		RoleID:           "eng",
		NativeSessionID:  "sess-warm-1",
		SessionTurnCount: 40,
		SessionStartedAt: now.Add(-2 * time.Hour),
		LastActiveAt:     now.Add(-5 * time.Minute),
	}
	if ok, reason := ShouldRecycleSessionWithUsage(member, 180_000, 90, now, policy); ok {
		t.Fatalf("hot session (5m gap) must NOT recycle even with 40 turns / 90%% ctx, got ok=%v reason=%q", ok, reason)
	}
	member.LastActiveAt = now.Add(-65 * time.Minute)
	if ok, _ := ShouldRecycleSessionWithUsage(member, 70_000, 35, now, policy); ok {
		t.Fatalf("70k tokens (<128k RFC070 threshold) should NOT recycle even after 65m gap")
	}
	if ok, reason := ShouldRecycleSessionWithUsage(member, 130_000, 65, now, policy); !ok || !strings.HasPrefix(reason, "cold_cache_tokens:") {
		t.Fatalf("expected RFC070 cold_cache_tokens recycle for 65m gap & 130k tokens, got ok=%v reason=%q", ok, reason)
	}

	// Task-isolated concurrent sessions also honor RFC 070 cold-cache recycle and scoped ledger/token cleanup.
	storeIso := openTestStore(t)
	ctxIso := context.Background()
	projIso, _, engIso := seedTestProject(t, storeIso)
	if _, err := storeIso.UpsertRole(ctxIso, Role{ID: engIso.ID, Name: engIso.Name, Backend: "codex", MaxConcurrency: 2}); err != nil {
		t.Fatal(err)
	}
	tIso, _, err := storeIso.DelegateTask(ctxIso, DelegateTaskRequest{
		ProjectID: projIso.ID, Title: "ColdIsoTask", OwnerRoleID: engIso.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := storeIso.UpdateTaskSession(ctxIso, tIso.ID, "sess-iso-cold"); err != nil {
		t.Fatal(err)
	}
	staleNow := now
	coordIso := NewCoordinator(storeIso, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
		Now:      func() time.Time { return staleNow },
	})
	// Force task updated_at to look >65m idle while recording 140k task-scoped context tokens.
	if _, err := storeIso.db.ExecContext(ctxIso, `UPDATE tasks SET updated_at = ? WHERE id = ?`, formatTime(now.Add(-70*time.Minute)), tIso.ID); err != nil {
		t.Fatal(err)
	}
	coordIso.RecordContextUsageForScope(projIso.ID, engIso.ID, tIso.ID, 140_000, 70)
	tIsoRefreshed, err := storeIso.GetTask(ctxIso, tIso.ID)
	if err != nil {
		t.Fatal(err)
	}
	engIsoLatest, err := storeIso.GetRole(ctxIso, engIso.ID)
	if err != nil {
		t.Fatal(err)
	}
	memIso, err := storeIso.GetProjectMember(ctxIso, projIso.ID, engIso.ID)
	if err != nil {
		t.Fatal(err)
	}
	execIso, err := coordIso.prepareRunExecutionContext(ctxIso, projIso, engIsoLatest, memIso, &tIsoRefreshed, now)
	if err != nil {
		t.Fatal(err)
	}
	if !execIso.taskIsolated || !execIso.isFreshSession || execIso.sessionID != "" || !strings.HasPrefix(execIso.recycleReason, "cold_cache_tokens:") {
		t.Fatalf("expected taskIsolated cold-cache recycle, got %+v", execIso)
	}
	if gotTok := coordIso.Guards().ContextTokensForScope(projIso.ID, engIso.ID, tIso.ID); gotTok != 0 {
		t.Fatalf("expected recycled task context tokens reset to 0, got %d", gotTok)
	}

	// StandingPromptLedger ignores ActiveBusy flips, refreshes when roster changes on resumed session.
	store := openTestStore(t)
	ctx := context.Background()
	proj, leader, eng := seedTestProject(t, store)
	stateDir := t.TempDir()
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: stateDir,
	})

	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{DedupKey: "sp:1", ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "turn 1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	run1 := rt.launches[0].RunID
	if strings.Contains(rt.launches[0].Prompt, "<standing-instructions-update>") {
		t.Fatalf("fresh turn 1 must NOT inject <standing-instructions-update>")
	}
	if err := coord.HandleCarrierTurnCompleted(ctx, run1, "sess-refresh-1", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}

	// Flip only ActiveBusy -> hash stays identical, turn 2 has NO refresh tag.
	homeDir := ProjectRoleHomeDir(stateDir, proj.ID, eng.ID)
	rosterA := []RosterMemberInfo{{Role: leader, MemberStatus: MemberActive, ActiveBusy: false}, {Role: eng, MemberStatus: MemberActive, ActiveBusy: false}}
	rosterBusy := []RosterMemberInfo{{Role: leader, MemberStatus: MemberActive, ActiveBusy: true}, {Role: eng, MemberStatus: MemberActive, ActiveBusy: true}}
	h1 := BuildStandingPromptDigest(proj, eng, rosterA, nil, homeDir, "").FullHash
	h2 := BuildStandingPromptDigest(proj, eng, rosterBusy, nil, homeDir, "").FullHash
	if h1 != h2 {
		t.Fatalf("expected BuildStandingPromptDigest to ignore ActiveBusy churn")
	}

	// Add QA role to project roster -> standing prompt hash changes on resumed turn 2!
	qa, _ := store.UpsertRole(ctx, Role{ID: "qa", Name: "QA", Backend: "claude", Responsibilities: "Verify fixes"})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: qa.ID, Status: MemberActive})
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{DedupKey: "sp:2", ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "turn 2"})
	if _, err := coord.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rt.launches[1].Prompt, "<standing-instructions-update>") || !strings.Contains(rt.launches[1].Prompt, "QA") {
		t.Fatalf("expected resumed turn 2 after roster change to inject <standing-instructions-update> with QA, got:\n%s", rt.launches[1].Prompt)
	}
}

func TestR5BusySteerIngress(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "Lead", IsLeader: true, Backend: "codex", GatewayID: "gw-lead", BotOpenID: "ou_lead"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "Eng", Backend: "codex", GatewayID: "gw-eng", BotOpenID: "ou_eng"})
	proj, _ := store.CreateProject(ctx, Project{Name: "SteerProj", ChatID: "oc_steer_1", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{PollInterval: 10 * time.Millisecond})
	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	rt := &fakeSteerRuntime{steerSupported: true}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	ingress := NewGroupIngress(coord)

	run, err := store.CreateRun(ctx, AgentRun{ID: "run-active-eng", ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "inst-eng", Status: RunRunning})
	if err != nil {
		t.Fatal(err)
	}

	coord.activeRuns[run.ID] = &activeRunHandle{run: run, backend: agentproto.BackendCodex}
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-eng",
		ChatID:      proj.ChatID,
		ActorUserID: "ou_u1",
		MessageID:   "om_steer_1",
		Text:        "@Eng 补充条件：校验 CSRF token",
		Inbound:     &control.ActionInboundMeta{MentionedOpenIDs: []string{"ou_eng"}},
	})

	rt.muSteer.Lock()
	steeredCount := len(rt.steered)
	rt.muSteer.Unlock()
	if steeredCount != 1 {
		t.Fatalf("expected 1 SteerActiveTurn call, got %d", steeredCount)
	}
	if n := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); n != 0 {
		t.Fatalf("expected 0 duplicate pending inbox messages when steered directly, got %d", n)
	}
	waitForCondition(t, time.Second, "steer ack sent", func() bool {
		for _, op := range gw.snapshotOps() {
			if strings.Contains(op.Text, "已实时将你的补充信息并入 Eng 的当前执行轮次") {
				return true
			}
		}
		return false
	})

	// Non-steer backend fallback queues into inbox as before.
	rt.steerSupported = false
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-eng",
		ChatID:      proj.ChatID,
		ActorUserID: "ou_u1",
		MessageID:   "om_steer_fallback",
		Text:        "@Eng 第二条排队消息",
		Inbound:     &control.ActionInboundMeta{MentionedOpenIDs: []string{"ou_eng"}},
	})
	if n := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); n != 1 {
		t.Fatalf("expected fallback inbox message when steer returns false, got %d", n)
	}
}

func TestR5RemindersPersistenceAndCoordinatorFire(t *testing.T) {
	stateDir := t.TempDir()
	muNow := sync.Mutex{}
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		muNow.Lock()
		defer muNow.Unlock()
		return now
	}

	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: stateDir,
		Now:      clock,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	run, _ := store.CreateRun(ctx, AgentRun{ID: "run-rem-1", ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "inst-r", Status: RunRunning})
	tok := coord.Tokens().Issue(RunAuth{RunID: run.ID, ProjectID: proj.ID, RoleID: eng.ID})
	env := []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + tok}

	var out bytes.Buffer
	if err := RunCLIWithIO(ctx, []string{"reminder", "schedule", "--in", "5m", "--repeat", "10m", "--target", "#group", "--message", "巡检 CI 状态"}, env, nil, &out, &out); err != nil {
		t.Fatalf("reminder schedule CLI failed: %v out=%s", err, out.String())
	}
	rems := coord.Reminders().List(proj.ID, eng.ID, true)
	if len(rems) != 1 {
		t.Fatalf("expected 1 persisted reminder, got %d", len(rems))
	}
	remID := rems[0].ID

	// Verify reload from team-reminders.json
	reloaded := NewReminderStore(stateDir, clock)
	reloadedList := reloaded.List(proj.ID, eng.ID, false)
	if len(reloadedList) != 1 || reloadedList[0].Message != "巡检 CI 状态" {
		t.Fatalf("expected reminder persisted in team-reminders.json, got %+v", reloadedList)
	}

	// Snooze & update via CLI
	if err := RunCLIWithIO(ctx, []string{"reminder", "snooze", "--id", remID, "--in", "2m"}, env, nil, &out, &out); err != nil {
		t.Fatalf("reminder snooze failed: %v", err)
	}
	if err := RunCLIWithIO(ctx, []string{"reminder", "update", "--id", remID, "--message", "巡检 CI 与发布单"}, env, nil, &out, &out); err != nil {
		t.Fatalf("reminder update failed: %v", err)
	}

	// Advance clock past fire time (5m + 2m = 7m) -> checkDueReminders fires into inbox and reschedules repeat!
	muNow.Lock()
	now = now.Add(8 * time.Minute)
	muNow.Unlock()
	coord.checkDueReminders(ctx)
	if n := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); n != 1 {
		t.Fatalf("expected 1 reminder inbox item triggered, got %d", n)
	}
	afterList := coord.Reminders().List(proj.ID, eng.ID, false)
	if len(afterList) != 1 || afterList[0].FireSeq != 1 || afterList[0].Status != ReminderActive {
		t.Fatalf("expected repeating reminder to increment FireSeq=1 and remain active, got %+v", afterList)
	}
	logs := coord.Reminders().GetLog(proj.ID, remID, 20)
	if len(logs) < 4 {
		t.Fatalf("expected scheduled/snoozed/updated/fired reminder logs, got %d", len(logs))
	}

	if err := RunCLIWithIO(ctx, []string{"reminder", "cancel", "--id", remID}, env, nil, &out, &out); err != nil {
		t.Fatalf("reminder cancel failed: %v", err)
	}
	if active := coord.Reminders().List(proj.ID, eng.ID, false); len(active) != 0 {
		t.Fatalf("expected 0 active reminders after cancel, got %+v", active)
	}

	// Verify terminal task cancels bound reminders and skips due ones cleanly.
	taskBound, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Bounded Task", Description: "d", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	taskRef := fmt.Sprintf("#group:#%d", taskBound.TaskNumber)
	r1, err := coord.Reminders().Schedule(ReminderScheduleRequest{
		ProjectID: proj.ID, RoleID: eng.ID, Target: taskRef, Message: "check task by target", In: 2 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := coord.Reminders().Schedule(ReminderScheduleRequest{
		ProjectID: proj.ID, RoleID: eng.ID, Target: "#group", TaskID: taskBound.ID, Message: "check task by TaskID", In: 2 * time.Minute, RepeatEvery: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	taskTok := coord.Tokens().Issue(RunAuth{RunID: run.ID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: taskBound.ID, SpecVersion: taskBound.SpecVersion})
	if err := RunCLIWithIO(ctx, []string{"task", "update", "--id", taskBound.ID, "--status", "done", "--summary", "done"}, []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + taskTok}, nil, &out, &out); err != nil {
		t.Fatalf("task update done failed: %v out=%s", err, out.String())
	}
	if active := coord.Reminders().List(proj.ID, eng.ID, false); len(active) != 0 {
		t.Fatalf("expected all bound reminders canceled on task done, got %+v (r1=%s r2=%s)", active, r1.ID, r2.ID)
	}

	// Schedule another reminder targeting the already-done task and advance clock: checkDueReminders must cancel & skip without enqueuing inbox.
	beforeDueCheck := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID)
	r3, err := coord.Reminders().Schedule(ReminderScheduleRequest{
		ProjectID: proj.ID, RoleID: eng.ID, Target: taskRef, Message: "should never fire", In: time.Minute, RepeatEvery: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	muNow.Lock()
	now = now.Add(2 * time.Minute)
	muNow.Unlock()
	coord.checkDueReminders(ctx)
	if afterInbox := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); afterInbox != beforeDueCheck {
		t.Fatalf("expected terminal-task reminder NOT to enqueue inbox, got before=%d after=%d", beforeDueCheck, afterInbox)
	}
	if active := coord.Reminders().List(proj.ID, eng.ID, false); len(active) != 0 {
		t.Fatalf("expected due terminal-task reminder %s to be canceled, got %+v", r3.ID, active)
	}
}

func TestR5MsgReactHTTPAndCLI(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)
	gw := &fakeMultiBotFeishuGateway{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		ReactionClient: gw,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	saved, _, err := store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "human", SenderID: "u1", Kind: "chat", Body: "收到请点赞", FeishuMsgID: "om_react_target_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	run, _ := store.CreateRun(ctx, AgentRun{ID: "run-react-1", ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "inst-rc", Status: RunRunning})
	tok := coord.Tokens().Issue(RunAuth{RunID: run.ID, ProjectID: proj.ID, RoleID: eng.ID})
	env := []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + tok}

	var out bytes.Buffer
	if err := RunCLIWithIO(ctx, []string{"msg", "react", "--msg", saved.ShortID, "--emoji", "eyes"}, env, nil, &out, &out); err != nil {
		t.Fatalf("msg react add failed: %v", err)
	}
	if err := RunCLIWithIO(ctx, []string{"msg", "react", "--msg", saved.ID, "--emoji", "thumbsup", "--remove"}, env, nil, &out, &out); err != nil {
		t.Fatalf("msg react remove failed: %v", err)
	}
	ops := gw.snapshotOps()
	if len(ops) != 2 ||
		ops[0].Kind != feishu.OperationAddReaction || ops[0].EmojiType != "LOOKS" || ops[0].MessageID != "om_react_target_1" ||
		ops[1].Kind != feishu.OperationRemoveReaction || ops[1].EmojiType != "THUMBSUP" || ops[1].MessageID != "om_react_target_1" {
		t.Fatalf("unexpected Feishu reaction ops: %+v", ops)
	}
}

func TestR5IdleMemoryCleanerAndFactualIndexFooter(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)
	stateDir := t.TempDir()
	homeDir, err := EnsureProjectRoleHome(stateDir, proj.ID, eng.ID)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for i := 1; i <= 215; i++ {
		lines = append(lines, fmt.Sprintf("- 经验条目 %d", i))
	}
	if err := os.WriteFile(filepath.Join(homeDir, "MEMORY.md"), []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	idx := ReadStartupMemoryIndex(homeDir)
	if !strings.Contains(idx, "[memory-index truncated: total_lines=215") || !strings.Contains(idx, "shown_lines=150") {
		t.Fatalf("expected factual memory-index footer, got:\n%s", idx)
	}
	if strings.Contains(idx, "请将长细节") {
		t.Fatalf("memory-index footer must stay purely factual without instructions, got:\n%s", idx)
	}

	now := time.Date(2026, 11, 26, 13, 0, 0, 0, time.UTC)
	muNow := sync.Mutex{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: stateDir,
		Now: func() time.Time {
			muNow.Lock()
			defer muNow.Unlock()
			return now
		},
		Cleaner: MemoryCleanerConfig{
			IdleThreshold: 10 * time.Minute,
			CheckInterval: 20 * time.Millisecond,
			Cooldown:      2 * time.Hour,
		},
	})

	// Before any LastActiveAt -> do nothing.
	coord.checkIdleMemoryCleanup(ctx, now)
	if n := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); n != 0 {
		t.Fatalf("must not schedule cleaner when LastActiveAt is zero, got %d", n)
	}

	// Set LastActiveAt only 3m ago -> still below IdleThreshold 10m.
	_ = store.RecordMemberSessionTurn(ctx, proj.ID, eng.ID, "s1", now.Add(-3*time.Minute))
	muNow.Lock()
	now = now.Add(30 * time.Millisecond)
	muNow.Unlock()
	coord.checkIdleMemoryCleanup(ctx, now)
	if n := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); n != 0 {
		t.Fatalf("must not schedule cleaner before IdleThreshold elapsed, got %d", n)
	}

	// Advance +12m so idle >= 10m -> schedules exactly one system:cleaner wake!
	muNow.Lock()
	now = now.Add(12 * time.Minute)
	muNow.Unlock()
	coord.checkIdleMemoryCleanup(ctx, now)
	if n := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); n != 1 {
		t.Fatalf("expected 1 system:cleaner wake once idle past threshold, got %d", n)
	}
	// Immediate rescan within Cooldown does not duplicate.
	msg, _ := store.ClaimNextInbox(ctx, now)
	_ = store.MarkInboxDone(ctx, msg.ID)
	muNow.Lock()
	now = now.Add(30 * time.Millisecond)
	muNow.Unlock()
	coord.checkIdleMemoryCleanup(ctx, now)
	if n := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); n != 0 {
		t.Fatalf("expected cooldown to suppress repeat cleaner wake, got %d", n)
	}
}

func TestR5WakeCrashLoopBreaker(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{PollInterval: 10 * time.Millisecond})
	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	now := time.Date(2026, 11, 26, 14, 0, 0, 0, time.UTC)
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:     t.TempDir(),
		Now:          func() time.Time { return now },
		CrashBreaker: CrashBreakerConfig{EarlyFailWindow: 60 * time.Second, MaxEarlyFailures: 3, MaxStartFailures: 5},
	})

	// Fatal boot error trips immediately.
	if tripped, _ := coord.CrashBreaker().RecordStartFailure(proj.ID, eng.ID, "prepare codex team profile: missing auth", now); !tripped {
		t.Fatalf("expected immediate trip on fatal boot error")
	}
	if blocked, _ := coord.CrashBreaker().IsBlocked(proj.ID, eng.ID); !blocked {
		t.Fatalf("expected eng blocked after fatal boot error")
	}
	coord.ClearRolePark(proj.ID, eng.ID)
	if blocked, _ := coord.CrashBreaker().IsBlocked(proj.ID, eng.ID); blocked {
		t.Fatalf("expected ClearRolePark to reset crash breaker")
	}

	// 3 early <60s RunFailed exits trip breaker and block next DispatchOnce.
	for i := 1; i <= 3; i++ {
		_, _, _ = store.EnqueueInbox(ctx, InboxMessage{DedupKey: fmt.Sprintf("cb:%d", i), ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "run"})
		if _, err := coord.DispatchOnce(ctx); err != nil {
			t.Fatal(err)
		}
		runID := rt.launches[len(rt.launches)-1].RunID
		now = now.Add(5 * time.Second)
		if err := coord.HandleCarrierTurnCompleted(ctx, runID, "", RunFailed, "exit status 1"); err != nil {
			t.Fatal(err)
		}
	}
	if blocked, reason := coord.CrashBreaker().IsBlocked(proj.ID, eng.ID); !blocked || !strings.Contains(reason, "early_crash_streak:3") {
		t.Fatalf("expected breaker tripped after 3 early exits, got blocked=%v reason=%q", blocked, reason)
	}
	waitForCondition(t, time.Second, "crash breaker notice delivered", func() bool {
		for _, op := range gw.snapshotOps() {
			if strings.Contains(op.Text, "已触发熔断") {
				return true
			}
		}
		return false
	})

	launchesBeforeBlocked := len(rt.launches)
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{DedupKey: "cb:blocked", ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "should wait"})
	_, _ = coord.DispatchOnce(ctx)
	for _, req := range rt.launches[launchesBeforeBlocked:] {
		if req.RoleID == eng.ID {
			t.Fatalf("expected blocked role eng not to be dispatched while crash breaker active: %+v", req)
		}
	}
	if pending := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); pending != 1 {
		t.Fatalf("expected eng inbox to remain pending while blocked, got %d", pending)
	}
	// Reset via /resume / ClearProjectParks unblocks immediately.
	coord.ClearProjectParks(ctx, proj.ID)
	n, _ := coord.DispatchOnce(ctx)
	if n != 1 {
		t.Fatalf("expected dispatch to resume after ClearProjectParks, got %d", n)
	}
}

func TestR5TaskExtrasUnassignDeleteHistoryConvertReceipt(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, leader, eng := seedTestProject(t, store)
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{PollInterval: 10 * time.Millisecond})
	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	srcMsg, _, err := store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "human", SenderID: "u1", Kind: "chat", Body: "需要修复回调验签失败\n请查日志", FeishuMsgID: "om_src_conv_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	run, _ := store.CreateRun(ctx, AgentRun{ID: "run-lead-extras", ProjectID: proj.ID, RoleID: leader.ID, CarrierInstanceID: "inst-le", Status: RunRunning})
	tokLead := coord.Tokens().Issue(RunAuth{RunID: run.ID, ProjectID: proj.ID, RoleID: leader.ID})
	envLead := []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + tokLead}

	var out bytes.Buffer
	if err := RunCLIWithIO(ctx, []string{"task", "convert", "--msg", srcMsg.ShortID, "--assignee", eng.ID}, envLead, nil, &out, &out); err != nil {
		t.Fatalf("task convert failed: %v out=%s", err, out.String())
	}
	if !strings.Contains(out.String(), "需要修复回调验签失败") {
		t.Fatalf("unexpected task convert output: %s", out.String())
	}

	out.Reset()
	if err := RunCLIWithIO(ctx, []string{"task", "unassign", "--task", "#1"}, envLead, nil, &out, &out); err != nil {
		t.Fatalf("task unassign failed: %v out=%s", err, out.String())
	}
	t1, _ := store.GetTaskByRef(ctx, proj.ID, "#1")
	if t1.OwnerRoleID != "" || t1.Status != TaskPending {
		t.Fatalf("expected task #1 unowned and pending after unassign, got %+v", t1)
	}

	out.Reset()
	if err := RunCLIWithIO(ctx, []string{"task", "receipt", "--task", "#1", "--surface", "POST /callback", "--proof", "HTTP 200 (0 errors)", "--proven", "sig verified", "--not-proven", "soak test"}, envLead, nil, &out, &out); err != nil {
		t.Fatalf("task receipt failed: %v out=%s", err, out.String())
	}
	arts, _ := store.ListArtifacts(ctx, proj.ID, t1.ID)
	if len(arts) != 1 || arts[0].Kind != ArtifactReport {
		t.Fatalf("expected 1 report artifact from receipt, got %+v", arts)
	}
	wrMsgs, _ := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group:#1"})
	foundReceipt := false
	for _, m := range wrMsgs {
		if strings.Contains(m.Body, "验收面 (Surface)") && strings.Contains(m.Body, "HTTP 200") {
			foundReceipt = true
		}
	}
	if !foundReceipt {
		t.Fatalf("expected Proof-of-Work receipt in #group:#1, got %+v", wrMsgs)
	}

	out.Reset()
	if err := RunCLIWithIO(ctx, []string{"task", "history", "--task", "#1"}, envLead, nil, &out, &out); err != nil {
		t.Fatalf("task history failed: %v out=%s", err, out.String())
	}
	if !strings.Contains(out.String(), "POST /callback") {
		t.Fatalf("expected receipt in task history, got %s", out.String())
	}

	// Refuse delete with 409 when an active run exists for task #1.
	activeTaskRun, _ := store.CreateRun(ctx, AgentRun{ID: "run-t1-busy", ProjectID: proj.ID, RoleID: eng.ID, TaskID: t1.ID, CarrierInstanceID: "inst-t1", Status: RunRunning})
	codeConflict, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/delete", tokLead, map[string]any{"task": "#1", "reason": "cancel test"})
	if codeConflict != http.StatusConflict {
		t.Fatalf("expected 409 conflict deleting task with active run, got %d", codeConflict)
	}
	_ = store.FinishRun(ctx, activeTaskRun.ID, RunDone, "", "finished")

	out.Reset()
	if err := RunCLIWithIO(ctx, []string{"task", "delete", "--task", "#1", "--reason", "不再需要"}, envLead, nil, &out, &out); err != nil {
		t.Fatalf("task delete after run finished failed: %v out=%s", err, out.String())
	}
	t1After, _ := store.GetTask(ctx, t1.ID)
	if t1After.Status != TaskCanceled || t1After.ResultSummary != "不再需要" {
		t.Fatalf("expected TaskCanceled after delete, got %+v", t1After)
	}
}

func TestR5ExpandedRecipesAndTwelveTablesInvariant(t *testing.T) {
	all := SearchManualRecipes("")
	if len(all) < 25 {
		t.Fatalf("expected >= 25 built-in recipes, got %d", len(all))
	}
	for _, slug := range []string{
		"index",
		"archetype/patrol",
		"pattern/gate-chain",
		"pattern/shard-and-merge",
		"decision/stake-strictness",
		"technique/proof-of-work-receipts",
		"technique/reminder-cron",
	} {
		r, ok := GetManualRecipe(slug)
		if !ok || strings.TrimSpace(r.Body) == "" {
			t.Fatalf("expected recipe %q to be available", slug)
		}
	}
	containsSlug := func(hits []ManualRecipe, target string) bool {
		for _, h := range hits {
			if h.Slug == target {
				return true
			}
		}
		return false
	}
	if hits := SearchManualRecipes("receipt"); !containsSlug(hits, "technique/proof-of-work-receipts") {
		t.Fatalf("expected receipt recipe search hit, got %+v", hits)
	}
	if hits := SearchManualRecipes("cron"); !containsSlug(hits, "technique/reminder-cron") {
		t.Fatalf("expected cron recipe search hit, got %+v", hits)
	}
}
