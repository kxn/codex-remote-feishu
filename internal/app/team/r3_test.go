package team

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func TestMemoryHomeStartupInjectionAndPromptCacheRule(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)

	stateDir := t.TempDir()
	homeDir, err := EnsureProjectRoleHome(stateDir, proj.ID, eng.ID)
	if err != nil {
		t.Fatalf("EnsureProjectRoleHome: %v", err)
	}
	var lines []string
	for i := 1; i <= 230; i++ {
		lines = append(lines, fmt.Sprintf("- 约定第 %d 条：保持幂等性", i))
	}
	if err := os.WriteFile(filepath.Join(homeDir, "MEMORY.md"), []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, "notes", "sql.md"), []byte("# SQL tips\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wsMgr := NewWorkspaceManager(stateDir)
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, wsMgr, NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: stateDir,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()
	coord.SetToolBaseURL(srv.URL)

	if _, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID:   proj.ID,
		Title:       "Implement cache",
		Description: "Respect prompt cache stability",
		OwnerRoleID: eng.ID,
	}); err != nil {
		t.Fatal(err)
	}

	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce fresh = (%d, %v)", n, err)
	}

	rt.mu.Lock()
	first := rt.launches[0]
	rt.mu.Unlock()

	if !first.IsFreshSession || first.TokenFilePath == "" {
		t.Fatalf("expected fresh launch with token file path, got %+v", first)
	}
	if !strings.Contains(first.Prompt, "<memory-index") {
		t.Fatalf("expected <memory-index> on fresh turn, got: %s", first.Prompt)
	}
	if !strings.Contains(first.Prompt, "[memory-index truncated:") || !strings.Contains(first.Prompt, "shown_lines=200") {
		t.Fatalf("expected memory index clamp notice in prompt: %s", first.Prompt)
	}
	if !strings.Contains(first.Prompt, "sql.md") || !strings.Contains(first.Prompt, "<wake-briefing") {
		t.Fatalf("expected notes list and <wake-briefing> on fresh turn, got: %s", first.Prompt)
	}

	// Verify TEAMCTL_TOKEN_FILE overrides a stale TEAMCTL_TOKEN env value.
	cliEnv := []string{
		"TEAMCTL_TOKEN=stale-revoked-token",
		"TEAMCTL_TOKEN_FILE=" + first.TokenFilePath,
		"TEAMCTL_URL=" + srv.URL,
	}
	var outBuf, errBuf bytes.Buffer
	if err := RunCLIWithIO(ctx, []string{"task", "list"}, cliEnv, strings.NewReader(""), &outBuf, &errBuf); err != nil {
		t.Fatalf("teamctl using TEAMCTL_TOKEN_FILE failed: %v stderr=%s", err, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "Implement cache") {
		t.Fatalf("expected task list output from token file auth, got %q", outBuf.String())
	}

	// Verify TEAMCTL_AUTH_FILE works when TOKEN* env vars are stripped (DSH subprocess sandbox).
	outBuf.Reset()
	errBuf.Reset()
	if err := RunCLIWithIO(ctx, []string{"task", "list"}, []string{
		"TEAMCTL_AUTH_FILE=" + first.TokenFilePath,
		"TEAMCTL_URL=" + srv.URL,
	}, strings.NewReader(""), &outBuf, &errBuf); err != nil {
		t.Fatalf("teamctl using TEAMCTL_AUTH_FILE failed: %v stderr=%s", err, errBuf.String())
	}

	// Finish turn 1 -> session becomes non-fresh -> turn 2 must NOT re-inject <memory-index>.
	if err := coord.HandleCarrierTurnCompleted(ctx, first.RunID, "sess-cache-1", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first.TokenFilePath); !os.IsNotExist(err) {
		t.Fatalf("expected token file removed on completion, stat err=%v", err)
	}
	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "followup:cache",
		ProjectID:    proj.ID,
		TargetRoleID: eng.ID,
		Content:      "请继续优化边界情况",
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce resumed = (%d, %v)", n, err)
	}
	rt.mu.Lock()
	second := rt.launches[1]
	rt.mu.Unlock()
	if second.IsFreshSession {
		t.Fatalf("expected resumed session on turn 2, got %+v", second)
	}
	if strings.Contains(second.Prompt, "<memory-index") {
		t.Fatalf("resumed turn must NOT re-inject <memory-index> (Prompt Cache rule), got: %s", second.Prompt)
	}
}

func TestRecipesSearchAndGet(t *testing.T) {
	all := SearchManualRecipes("")
	if len(all) < 15 {
		t.Fatalf("expected at least 15 built-in recipes, got %d", len(all))
	}
	hits := SearchManualRecipes("工作间")
	if len(hits) == 0 {
		t.Fatal("expected workroom search hits")
	}
	recipe, ok := GetManualRecipe(hits[0].Slug)
	if !ok || strings.TrimSpace(recipe.Body) == "" {
		t.Fatalf("GetManualRecipe(%q) failed: %+v ok=%v", hits[0].Slug, recipe, ok)
	}

	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, wsMgr, NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	_, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Manual check", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, dErr := coord.DispatchOnce(ctx); dErr != nil || n != 1 {
		t.Fatalf("DispatchOnce = (%d, %v)", n, dErr)
	}
	rt.mu.Lock()
	tok := rt.launches[0].ToolToken
	rt.mu.Unlock()
	cliEnv := []string{
		"TEAMCTL_URL=" + srv.URL,
		"TEAMCTL_TOKEN=" + tok,
	}

	var out, errOut bytes.Buffer
	if err := RunCLIWithIO(ctx, []string{"manual", "search", "review"}, cliEnv, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("manual search CLI: %v stderr=%s", err, errOut.String())
	}
	var searchResp struct {
		OK      bool           `json:"ok"`
		Recipes []ManualRecipe `json:"recipes"`
	}
	if err := json.Unmarshal(out.Bytes(), &searchResp); err != nil || !searchResp.OK || len(searchResp.Recipes) == 0 {
		t.Fatalf("unexpected manual search output: %q err=%v", out.String(), err)
	}

	out.Reset()
	errOut.Reset()
	if err := RunCLIWithIO(ctx, []string{"manual", "get", searchResp.Recipes[0].Slug}, cliEnv, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("manual get CLI: %v stderr=%s", err, errOut.String())
	}
	if !strings.Contains(out.String(), searchResp.Recipes[0].Title) {
		t.Fatalf("expected recipe title in manual get output, got %q", out.String())
	}
}

type warmAwareFakeRuntime struct {
	fakeCarrierRuntime
	warmMu        sync.Mutex
	releasedRoles []string
	releasedAll   int
}

func (f *warmAwareFakeRuntime) ReleaseWarmRole(projectID, roleID string) {
	f.warmMu.Lock()
	f.releasedRoles = append(f.releasedRoles, projectID+"::"+roleID)
	f.warmMu.Unlock()
}

func (f *warmAwareFakeRuntime) ReleaseAllWarm() {
	f.warmMu.Lock()
	f.releasedAll++
	f.warmMu.Unlock()
}

func TestWakeSessionRecycleAndCoalescedInbox(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)
	stateDir := t.TempDir()
	_, _ = EnsureProjectRoleHome(stateDir, proj.ID, eng.ID)

	rt := &warmAwareFakeRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: stateDir,
		RecyclePolicy: SessionRecyclePolicy{
			MaxTurns: 2,
		},
	})

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Build queue", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Turn 1 (fresh) -> completes with progress -> SessionTurnCount=1, NativeSessionID="sess-r3-1"
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("Turn 1 DispatchOnce = (%d, %v)", n, err)
	}
	coord.RecordRunActivity(rt.launches[0].RunID, true, true)
	coord.RecordContextUtilization(proj.ID, eng.ID, 60)
	if err := coord.HandleCarrierTurnCompleted(ctx, rt.launches[0].RunID, "sess-r3-1", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}

	// Turn 2 (resumed) -> burst 2 inbox messages -> should coalesce into 1 launch!
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "burst:1", ProjectID: proj.ID, TaskID: task.ID, TargetRoleID: eng.ID, Content: "消息A",
	})
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "burst:2", ProjectID: proj.ID, TaskID: task.ID, TargetRoleID: eng.ID, Content: "消息B",
	})
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("Turn 2 DispatchOnce = (%d, %v)", n, err)
	}
	rt.mu.Lock()
	turn2 := rt.launches[1]
	rt.mu.Unlock()
	if !strings.Contains(turn2.Prompt, "消息A") || !strings.Contains(turn2.Prompt, "消息B") {
		t.Fatalf("expected coalesced messages in Turn 2 prompt, got: %s", turn2.Prompt)
	}
	coord.RecordRunActivity(turn2.RunID, true, true)
	if err := coord.HandleCarrierTurnCompleted(ctx, turn2.RunID, "sess-r3-1", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}

	// Turn 3 -> SessionTurnCount == 2 >= MaxTurns -> must recycle session & release warm carrier!
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "burst:3", ProjectID: proj.ID, TaskID: task.ID, TargetRoleID: eng.ID, Content: "消息C",
	})
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("Turn 3 DispatchOnce = (%d, %v)", n, err)
	}
	rt.mu.Lock()
	turn3 := rt.launches[2]
	rt.mu.Unlock()
	if !turn3.IsFreshSession || turn3.SessionID != "" || turn3.RecycleReason != "turn_threshold:2" {
		t.Fatalf("expected recycled fresh turn 3, got %+v", turn3)
	}
	if !strings.Contains(turn3.Prompt, "<memory-index") || !strings.Contains(turn3.Prompt, "recycle:turn_threshold:2") {
		t.Fatalf("expected re-injected memory-index & recycle briefing, got: %s", turn3.Prompt)
	}
	rt.warmMu.Lock()
	rel := append([]string(nil), rt.releasedRoles...)
	rt.warmMu.Unlock()
	if len(rel) != 1 || rel[0] != proj.ID+"::"+eng.ID {
		t.Fatalf("expected ReleaseWarmRole called on recycle, got %v", rel)
	}
	if coord.Guards().ContextUtilization(proj.ID, eng.ID) != 0 {
		t.Fatalf("expected context utilization reset after recycle")
	}
}

func TestWakeLoopGuardBackoffParkAndAntiSilence(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	lead, err := store.UpsertRole(ctx, Role{
		ID: "leader", Name: "Lead", IsLeader: true, Backend: "codex", GatewayID: "gw-lead", BotOpenID: "ou_lead",
	})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := store.UpsertRole(ctx, Role{
		ID: "eng", Name: "Eng", Backend: "codex", GatewayID: "gw-eng", BotOpenID: "ou_eng",
	})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := store.CreateProject(ctx, Project{
		Name:         "GuardProj",
		ChatID:       "oc_guard_chat",
		LeaderRoleID: lead.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive}); err != nil {
		t.Fatal(err)
	}

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{PollInterval: 10 * time.Millisecond})
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: t.TempDir(),
		Now:      func() time.Time { return now },
		Guards: GuardConfig{
			WakeLoopBackoff:  60 * time.Second,
			MaxNoProgressRun: 3,
		},
	})
	outCtx, cancelOutbox := context.WithCancel(ctx)
	defer cancelOutbox()
	go func() { _ = outbox.Run(outCtx) }()

	// 1) Human wakes eng; eng finishes RunDone with 0 tool calls -> anti-silence nudge queued + streak=1.
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "human:1", ProjectID: proj.ID, TargetRoleID: eng.ID, FromActor: "user:ou_u1", SourceMsgID: "om_h1", Content: "进展怎么样？",
	})
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("run 1 DispatchOnce = (%d, %v)", n, err)
	}
	if err := coord.HandleCarrierTurnCompleted(ctx, rt.launches[0].RunID, "s1", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}

	// Anti-silence nudge should now dispatch as run 2; simulate human-triggered silent turn #2
	// WITH assistant stream text -> streak=2 triggers 60s backoff, and human turn #2 with fallback relay!
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("nudge DispatchOnce = (%d, %v)", n, err)
	}
	if !strings.Contains(rt.launches[1].Prompt, "teamctl msg send") {
		t.Fatalf("expected anti-silence nudge prompt, got %s", rt.launches[1].Prompt)
	}
	coord.RecordRunActivity(rt.launches[1].RunID, true, false)
	_ = coord.HandleCarrierTurnCompleted(ctx, rt.launches[1].RunID, "s1", RunDone, "completed")

	// Test two more silent human turns on same msg to exercise fallback relay & backoff!
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "human:2", ProjectID: proj.ID, TargetRoleID: eng.ID, FromActor: "user:ou_u1", SourceMsgID: "om_h2", Content: "第二个问题",
	})
	_, _ = coord.DispatchOnce(ctx)
	_ = coord.HandleCarrierTurnCompleted(ctx, rt.launches[2].RunID, "s1", RunDone, "completed") // streak=1 + nudge

	_, _ = coord.DispatchOnce(ctx) // nudge run 3 (note trigger isn't human unless sourceMsg repeats, test direct silent turn 2 below)
	coord.RecordAssistantText(rt.launches[3].RunID, "直接输出在助手流里的答复")
	_ = coord.HandleCarrierTurnCompleted(ctx, rt.launches[3].RunID, "s1", RunDone, "completed") // streak=2 -> backoff!

	// Enqueue repeated msgKey "om_h2" for eng (currently backed off) and "om_h4" for lead:
	// lead MUST still dispatch, and a fresh msgKey "om_fresh_msg" for eng is NOT blocked by "om_h2"!
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "blocked:eng", ProjectID: proj.ID, TargetRoleID: eng.ID, FromActor: "user:ou_u1", SourceMsgID: "om_h2", Content: "再试一次",
	})
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "peer:lead", ProjectID: proj.ID, TargetRoleID: lead.ID, FromActor: "user:ou_u1", SourceMsgID: "om_h4", Content: "Leader 同步",
	})
	n, err := coord.DispatchOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("expected only lead dispatched while eng om_h2 backed off, got (%d, %v)", n, err)
	}
	rt.mu.Lock()
	lastLaunch := rt.launches[len(rt.launches)-1]
	rt.mu.Unlock()
	if lastLaunch.RoleID != lead.ID {
		t.Fatalf("expected lead to dispatch while eng backed off, got %s", lastLaunch.RoleID)
	}

	// Advance clock 61s -> backoff expires -> eng dispatches om_h2 -> 3rd no-progress run parks om_h2!
	now = now.Add(61 * time.Second)
	n, err = coord.DispatchOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("expected eng dispatch after backoff expiry, got (%d, %v)", n, err)
	}
	coord.RecordAssistantText(rt.launches[len(rt.launches)-1].RunID, "仍在沉默结束的流文本")
	_ = coord.HandleCarrierTurnCompleted(ctx, rt.launches[len(rt.launches)-1].RunID, "s1", RunDone, "completed")
	if allowed, reason := coord.Guards().IsMessageDispatchAllowed(proj.ID, eng.ID, "om_h2", now); allowed || !strings.HasPrefix(reason, "parked:") {
		t.Fatalf("expected eng om_h2 parked after 3rd no-progress run, got allowed=%v reason=%q", allowed, reason)
	}
	// A DIFFERENT msgKey for eng MUST remain dispatchable (per-msgKey guard does not starve unrelated work).
	if allowed, reason := coord.Guards().IsMessageDispatchAllowed(proj.ID, eng.ID, "om_unrelated", now); !allowed {
		t.Fatalf("expected unrelated msgKey unblocked on eng, got allowed=%v reason=%q", allowed, reason)
	}

	// Verify /resume clears project parks.
	ingress := NewGroupIngress(coord)
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_u1",
		MessageID:   "om_resume_guard",
		Text:        "/resume",
	})
	if allowed, _ := coord.Guards().IsDispatchAllowed(proj.ID, eng.ID, now); !allowed {
		t.Fatalf("expected /resume to clear role park")
	}

	// Drain any pending anti-silence nudge for eng before starting isolated relay check.
	if nDrain, _ := coord.DispatchOnce(ctx); nDrain > 0 {
		lastRun := rt.launches[len(rt.launches)-1].RunID
		coord.RecordRunActivity(lastRun, true, false)
		_ = coord.HandleCarrierTurnCompleted(ctx, lastRun, "s1", RunDone, "completed")
	}

	// Verify anti-silence nudge Turn 2 failing silently relays LastAssistantText onto Feishu.
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "human:relay1", ProjectID: proj.ID, TargetRoleID: eng.ID, FromActor: "user:ou_u1", SourceMsgID: "om_relay", Content: "再问",
	})
	_, _ = coord.DispatchOnce(ctx)
	_ = coord.HandleCarrierTurnCompleted(ctx, rt.launches[len(rt.launches)-1].RunID, "s1", RunDone, "completed")
	// Anti-silence nudge is automatically queued by HandleCarrierTurnCompleted.
	_, _ = coord.DispatchOnce(ctx)
	coord.RecordAssistantText(rt.launches[len(rt.launches)-1].RunID, "降级转发给群里的文本")
	_ = coord.HandleCarrierTurnCompleted(ctx, rt.launches[len(rt.launches)-1].RunID, "s1", RunDone, "completed")

	waitForCondition(t, 2*time.Second, "fallback relay posted to Feishu", func() bool {
		for _, op := range gw.snapshotOps() {
			if strings.Contains(op.Text, "降级转发给群里的文本") {
				return true
			}
		}
		return false
	})
}

func TestStalledWithWorkMaxRestarts(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Long running migration", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(ctx, task.ID, TaskRunning, ""); err != nil {
		t.Fatal(err)
	}

	tracker := NewGuardTracker(GuardConfig{
		StallThreshold:   50 * time.Millisecond,
		MaxStallRestarts: 2,
	})
	future := time.Now().UTC().Add(5 * time.Second)

	act1 := tracker.EvaluateStalledTask(ctx, store, future)
	act2 := tracker.EvaluateStalledTask(ctx, store, future.Add(time.Second))
	act3 := tracker.EvaluateStalledTask(ctx, store, future.Add(2*time.Second))
	act4 := tracker.EvaluateStalledTask(ctx, store, future.Add(3*time.Second))

	if len(act1) != 1 || act1[0].EscalateMax {
		t.Fatalf("expected restart #1 with EscalateMax=false, got %+v", act1)
	}
	if len(act2) != 1 || act2[0].EscalateMax {
		t.Fatalf("expected restart #2 with EscalateMax=false, got %+v", act2)
	}
	if len(act3) != 1 || !act3[0].EscalateMax {
		t.Fatalf("expected escalation #3 with EscalateMax=true, got %+v", act3)
	}
	if len(act4) != 0 {
		t.Fatalf("expected 0 actions after max restarts escalation, got %+v", act4)
	}
}
