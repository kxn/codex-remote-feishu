package team

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type stage2CarrierMock struct {
	mu           sync.Mutex
	onInterrupt  func(instanceID, sessionID, turnID string)
	onLaunch     func(req CarrierLaunchRequest) (int, error)
	onSendPrompt func(instanceID, sessionID, cwd, prompt string) (string, error)
	stoppedIDs   []string
}

func (m *stage2CarrierMock) Launch(_ context.Context, req CarrierLaunchRequest) (int, error) {
	if m.onLaunch != nil {
		return m.onLaunch(req)
	}
	return 101, nil
}

func (m *stage2CarrierMock) SendPrompt(_ context.Context, instanceID, sessionID, cwd, prompt string) (string, error) {
	if m.onSendPrompt != nil {
		return m.onSendPrompt(instanceID, sessionID, cwd, prompt)
	}
	return "turn-stage2", nil
}

func (m *stage2CarrierMock) Interrupt(_ context.Context, instanceID, sessionID, turnID string) error {
	if m.onInterrupt != nil {
		m.onInterrupt(instanceID, sessionID, turnID)
	}
	return nil
}

func (m *stage2CarrierMock) Stop(_ context.Context, instanceID string, _ int, _ time.Duration) error {
	m.mu.Lock()
	m.stoppedIDs = append(m.stoppedIDs, instanceID)
	m.mu.Unlock()
	return nil
}

func (m *stage2CarrierMock) ReleaseWarmRole(string, string) {}
func (m *stage2CarrierMock) ReleaseAllWarm()                {}

func TestStage2_StopRunVsCompletionRaceAndCompareAndRemoveToken(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	store, err := OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	proj, _, eng := seedTestProject(t, store)
	carrier := &stage2CarrierMock{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), carrier, CoordinatorConfig{
		StateDir:    stateDir,
		StopTimeout: 2 * time.Second,
		RunTimeout:  time.Minute,
	})

	// Race stopRun (intent: RunCanceled, requeueInbox=true) against HandleCarrierTurnCompleted (RunDone).
	in1, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "stage2:race:1", ProjectID: proj.ID, TargetRoleID: eng.ID, FromActor: "user:u1", Content: "first turn",
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed1, err := store.ClaimNextInbox(ctx, time.Now().UTC())
	if err != nil || claimed1 == nil || claimed1.ID != in1.ID {
		t.Fatalf("ClaimNextInbox = (%+v, %v)", claimed1, err)
	}
	carrier.onInterrupt = func(instanceID, _, _ string) {
		var runID string
		runs, _ := store.ListActiveRuns(ctx, proj.ID)
		if len(runs) > 0 {
			runID = runs[0].ID
		}
		go func() {
			_ = coord.HandleCarrierTurnCompleted(ctx, runID, "th-raced", RunDone, "completed")
		}()
	}
	if err := coord.launchForInbox(ctx, *claimed1); err != nil {
		t.Fatalf("launchForInbox: %v", err)
	}
	runs, err := store.ListActiveRuns(ctx, proj.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected 1 active run, got %+v err=%v", runs, err)
	}

	coord.stopRun(ctx, runs[0], RunCanceled, "project_paused", true)

	gotRun, err := store.GetRun(ctx, runs[0].ID)
	if err != nil || gotRun.Status != RunCanceled || gotRun.ExitReason != "project_paused" {
		t.Fatalf("expected RunCanceled/project_paused preserved across race, got %+v err=%v", gotRun, err)
	}
	gotInbox, err := store.GetInboxMessage(ctx, in1.ID)
	if err != nil || gotInbox.Status != InboxPending {
		t.Fatalf("expected inbox requeued to pending across race, got %+v err=%v", gotInbox, err)
	}

	// Verify ClearTokenFileIfMatches does not delete a token file overwritten by a newer run.
	tokPath := WriteTaskTokenFile(filepath.Join(stateDir, "team-homes", eng.ID, "projects", proj.ID), "task-1", "tok-new")
	ClearTokenFileIfMatches(tokPath, "tok-old")
	if _, statErr := os.Stat(tokPath); statErr != nil {
		t.Fatalf("expected tok-new file to survive stale ClearTokenFileIfMatches: %v", statErr)
	}
	ClearTokenFileIfMatches(tokPath, "tok-new")
	if _, statErr := os.Stat(tokPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected matching ClearTokenFileIfMatches to remove token file, got %v", statErr)
	}
}

func TestStage2_CreateRunActiveProjectGuardUpgradeDeferralAndCoalescePersist(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	store, err := OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	proj, _, eng := seedTestProject(t, store)

	// 1. CoalesceClaimedInbox persists merged content & attachments_json to SQLite.
	m1, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "stage2:coal:1", ProjectID: proj.ID, TargetRoleID: eng.ID, FromActor: "user:u1", Content: "part 1",
		AttachmentsJSON: `[{"type":"file","localPath":"/tmp/a.txt"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "stage2:coal:2", ProjectID: proj.ID, TargetRoleID: eng.ID, FromActor: "user:u1", Content: "part 2",
		AttachmentsJSON: `[{"type":"image","path":"/tmp/b.png"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimNextInbox(ctx, time.Now().UTC())
	if err != nil || claimed == nil {
		t.Fatal(err)
	}
	n, err := CoalesceClaimedInbox(ctx, store, claimed, time.Now().UTC())
	if err != nil || n != 1 {
		t.Fatalf("CoalesceClaimedInbox = (%d, %v)", n, err)
	}
	if err := store.RequeueInbox(ctx, claimed.ID); err != nil {
		t.Fatal(err)
	}
	persisted, err := store.GetInboxMessage(ctx, m1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Content != "part 1\n\n---\n\npart 2" {
		t.Fatalf("expected coalesced content persisted in DB, got %q", persisted.Content)
	}
	var atts []map[string]any
	if err := json.Unmarshal([]byte(persisted.AttachmentsJSON), &atts); err != nil || len(atts) != 2 {
		t.Fatalf("expected 2 merged attachments persisted in DB, got %q err=%v", persisted.AttachmentsJSON, err)
	}

	// 2. CreateRun rejects paused project; launchForInbox requeues inbox instead of marking done.
	if err := store.UpdateProjectStatus(ctx, proj.ID, ProjectPaused); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := store.ClaimNextInbox(ctx, time.Now().UTC())
	// ClaimNextInbox itself requires ProjectActive, so simulate claim before pause:
	if reclaimed != nil {
		t.Fatalf("paused project should not claim: %+v", reclaimed)
	}
	_ = store.UpdateProjectStatus(ctx, proj.ID, ProjectActive)
	reclaimed, err = store.ClaimNextInbox(ctx, time.Now().UTC())
	if err != nil || reclaimed == nil {
		t.Fatal(err)
	}
	_ = store.UpdateProjectStatus(ctx, proj.ID, ProjectPaused)
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), &stage2CarrierMock{}, CoordinatorConfig{StateDir: stateDir})
	if err := coord.launchForInbox(ctx, *reclaimed); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict launching on paused project, got %v", err)
	}
	afterPaused, err := store.GetInboxMessage(ctx, reclaimed.ID)
	if err != nil || afterPaused.Status != InboxPending {
		t.Fatalf("expected CreateRun ErrConflict to requeue inbox pending, got %+v err=%v", afterPaused, err)
	}

	// 3. deferLaunchForUpgrade ends run as RunCanceled (not RunFailed) and requeues inbox without tripping breaker.
	_ = store.UpdateProjectStatus(ctx, proj.ID, ProjectActive)
	reclaimed2, err := store.ClaimNextInbox(ctx, time.Now().UTC())
	if err != nil || reclaimed2 == nil {
		t.Fatal(err)
	}
	upgradeCoord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), &stage2CarrierMock{
		onLaunch: func(CarrierLaunchRequest) (int, error) {
			return 0, ErrBackendUpgradeInProgress
		},
	}, CoordinatorConfig{StateDir: stateDir})
	if err := upgradeCoord.launchForInbox(ctx, *reclaimed2); !errors.Is(err, ErrBackendUpgradeInProgress) {
		t.Fatalf("expected ErrBackendUpgradeInProgress, got %v", err)
	}
	afterUpgrade, err := store.GetInboxMessage(ctx, reclaimed2.ID)
	if err != nil || afterUpgrade.Status != InboxPending {
		t.Fatalf("expected deferred upgrade inbox requeued to pending, got %+v err=%v", afterUpgrade, err)
	}
	if blocked, _ := upgradeCoord.CrashBreaker().IsBlocked(proj.ID, eng.ID); blocked {
		t.Fatal("upgrade deferral must not trip crash breaker")
	}
}

func TestStage2_ClaimFilterCrashBreakerCooldownAndTokenTTL(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, leader, eng := seedTestProject(t, store)

	// 1. Blocked role in head of inbox does not starve other roles during ClaimNextInboxFiltered.
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{DedupKey: "stage2:flt:1", ProjectID: proj.ID, TargetRoleID: eng.ID, FromActor: "user:u1", Content: "blocked-1"})
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{DedupKey: "stage2:flt:2", ProjectID: proj.ID, TargetRoleID: eng.ID, FromActor: "user:u1", Content: "blocked-2"})
	leadMsg, _, _ := store.EnqueueInbox(ctx, InboxMessage{DedupKey: "stage2:flt:3", ProjectID: proj.ID, TargetRoleID: leader.ID, FromActor: "user:u1", Content: "healthy-leader"})

	claimed, err := store.ClaimNextInboxFiltered(ctx, time.Now().UTC(), InboxClaimFilter{
		SkipRolePairs: [][2]string{{proj.ID, eng.ID}},
	})
	if err != nil || claimed == nil || claimed.ID != leadMsg.ID {
		t.Fatalf("expected leader inbox bypassing blocked eng, got (%+v, %v)", claimed, err)
	}

	// 2. WakeCrashLoopBreaker: non-fatal streak auto-recovers after Cooldown, fatal remains blocked.
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cb := NewWakeCrashLoopBreaker(CrashBreakerConfig{MaxStartFailures: 2, Cooldown: 5 * time.Minute})
	cb.RecordStartFailure(proj.ID, eng.ID, "temporary dial error", t0)
	tripped, _ := cb.RecordStartFailure(proj.ID, eng.ID, "temporary dial error", t0.Add(time.Second))
	if !tripped {
		t.Fatal("expected start fail streak to trip")
	}
	if blocked, _ := cb.IsBlockedAt(proj.ID, eng.ID, t0.Add(4*time.Minute)); !blocked {
		t.Fatal("expected non-fatal block still active before 5m cooldown")
	}
	if blocked, _ := cb.IsBlockedAt(proj.ID, eng.ID, t0.Add(5*time.Minute+time.Second)); blocked {
		t.Fatal("expected non-fatal block to auto-clear after 5m cooldown")
	}
	cb.RecordStartFailure(proj.ID, leader.ID, "prepare codex team profile: missing auth", t0)
	if blocked, _ := cb.IsBlockedAt(proj.ID, leader.ID, t0.Add(24*time.Hour)); !blocked {
		t.Fatal("expected fatal boot error to remain blocked past cooldown")
	}

	// 3. TokenRegistry prunes revoked tokens older than 10 minutes on Issue.
	now := t0
	reg := NewTokenRegistry()
	reg.now = func() time.Time { return now }
	oldTok := reg.Issue(RunAuth{RunID: "run-old", ProjectID: proj.ID, RoleID: eng.ID})
	reg.RevokeByRun("run-old", "done")
	now = now.Add(11 * time.Minute)
	newTok := reg.Issue(RunAuth{RunID: "run-new", ProjectID: proj.ID, RoleID: eng.ID})
	if _, ok := reg.Validate(oldTok); ok {
		t.Fatal("expected >10m revoked token pruned on Issue")
	}
	if _, ok := reg.Validate(newTok); !ok {
		t.Fatal("expected fresh token valid")
	}
}
