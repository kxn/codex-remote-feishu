package team

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type stage3ReactionGateRecorder struct {
	mu      sync.Mutex
	started chan struct{}
	release chan struct{}
	ops     []feishu.Operation
}

func (r *stage3ReactionGateRecorder) Apply(_ context.Context, operations []feishu.Operation) error {
	for _, op := range operations {
		if op.Kind == feishu.OperationAddReaction && r.started != nil {
			select {
			case <-r.started:
			default:
				close(r.started)
			}
			if r.release != nil {
				<-r.release
			}
		}
		r.mu.Lock()
		r.ops = append(r.ops, op)
		r.mu.Unlock()
	}
	return nil
}

func TestStage3_OwnershipCleanupTerminalGuardAtomicArbitrationAndTaskLock(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, leader, eng := seedTestProject(t, store)
	qa, err := store.UpsertRole(ctx, Role{
		ID: "qa", Name: "验收", Backend: "codex", GatewayID: "gw-qa", ReviewerIsolation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: qa.ID, Status: MemberActive})

	task, firstInbox, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "实现支付", Description: "d1", OwnerRoleID: eng.ID, FromActor: "role:" + leader.ID,
	})
	if err != nil || firstInbox.ID == "" {
		t.Fatalf("DelegateTask = (%+v, %+v, %v)", task, firstInbox, err)
	}
	_ = store.UpdateTaskSession(ctx, task.ID, "sess-eng-1")

	// Start active run on eng for this task -> ClaimNextInboxFiltered must block concurrent role run on same task_id.
	runEng, err := store.CreateRun(ctx, AgentRun{
		ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: task.SpecVersion, Status: RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "stage3:concurrent-task", ProjectID: proj.ID, TaskID: task.ID, TargetRoleID: qa.ID, FromActor: "user:u1", Content: "qa check",
	})
	if claimed, cErr := store.ClaimNextInboxFiltered(ctx, time.Now().UTC(), InboxClaimFilter{}); cErr != nil || claimed != nil {
		t.Fatalf("expected concurrent task run blocked while eng run active, got (%+v, %v)", claimed, cErr)
	}
	_ = store.FinishRun(ctx, runEng.ID, RunDone, "sess-eng-1", "done")

	// Re-assign task to qa -> must clear native_session_id and cancel eng's pending inbox row.
	reassigned, assignInbox, err := store.AssignTaskWithOptions(ctx, proj.ID, "#1", qa.ID, "请验收", eng.ID, AssignTaskOptions{})
	if err != nil || assignInbox == nil {
		t.Fatalf("AssignTaskWithOptions = (%+v, %+v, %v)", reassigned, assignInbox, err)
	}
	if reassigned.NativeSessionID != "" {
		t.Fatalf("expected NativeSessionID cleared on owner transfer, got %q", reassigned.NativeSessionID)
	}
	oldEngMsg, err := store.GetInboxMessage(ctx, firstInbox.ID)
	if err != nil || oldEngMsg.Status != InboxCanceled {
		t.Fatalf("expected prev owner pending inbox canceled on reassign, got %+v err=%v", oldEngMsg, err)
	}

	// Drain qa inbox before arbitration test.
	_ = store.MarkInboxDone(ctx, assignInbox.ID)

	// Atomic arbitration inside AssignTaskWithOptions tx when RejectCount reaches threshold.
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), nil, CoordinatorConfig{StateDir: t.TempDir()})
	callerQA := callerContext{Project: proj, Role: qa}
	for i := 0; i < defaultRejectionArbitrationThreshold; i++ {
		req := taskAssignPayload{Task: "#1", ToRoleID: eng.ID, Reason: "仍有缺陷"}
		if i < defaultRejectionArbitrationThreshold-1 {
			_, _, esc, aErr := executeTaskAssignWithArbitration(ctx, coord, callerQA, Task{ID: task.ID, Status: TaskReview, RejectCount: 999}, req)
			if aErr != nil || esc {
				t.Fatalf("round %d unexpected esc=%v err=%v (must trust tx RejectCount, not stale caller arg)", i+1, esc, aErr)
			}
			// Simulate eng bouncing back to qa for next round.
			_, _, _ = store.AssignTask(ctx, proj.ID, "#1", qa.ID, "已修", eng.ID)
		} else {
			upd, _, esc, aErr := executeTaskAssignWithArbitration(ctx, coord, callerQA, Task{ID: task.ID, Status: TaskReview, RejectCount: 0}, req)
			if aErr != nil || !esc || upd.OwnerRoleID != leader.ID {
				t.Fatalf("expected tx-atomic escalation to leader=%s on round %d, got owner=%s esc=%v err=%v", leader.ID, i+1, upd.OwnerRoleID, esc, aErr)
			}
		}
	}

	// UpdateTaskStatus must reject transitioning out of a terminal status.
	if _, err := store.UpdateTaskStatus(ctx, task.ID, TaskDone, "ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(ctx, task.ID, TaskPending, "reopen"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict reopening terminal task via UpdateTaskStatus, got %v", err)
	}

	// UpdateTaskSpec on unassigned task must succeed without inserting TargetRoleID="" inbox error.
	tUnassigned, _, err := store.CreateTask(ctx, CreateTaskRequest{ProjectID: proj.ID, Title: "Unassigned", Description: "init"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.UpdateTaskSpec(ctx, UpdateTaskSpecRequest{TaskID: tUnassigned.ID, Description: "updated desc", FromActor: "user:u1"}); err != nil {
		t.Fatalf("UpdateTaskSpec on unassigned task failed: %v", err)
	}
}

func TestStage3_WorkspaceNonDestructiveBranchRepoSwitchAndSanitizeHash(t *testing.T) {
	if a, b := sanitizePathToken("前端开发", "role"), sanitizePathToken("后端开发", "role"); a == b || !strings.Contains(a, "-") {
		t.Fatalf("expected distinct hashed tokens for distinct non-ASCII inputs, got %q vs %q", a, b)
	}
	if got := sanitizePathToken("role_dev-1", "role"); got != "role_dev-1" {
		t.Fatalf("expected pure ASCII token unchanged, got %q", got)
	}

	ctx := context.Background()
	tmp := t.TempDir()
	repo1 := filepath.Join(tmp, "repo1")
	repo2 := filepath.Join(tmp, "repo2")
	for _, dir := range []string{repo1, repo2} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, stderr, err := runGit(ctx, dir, "init"); err != nil {
			t.Fatalf("git init %s: %v (%s)", dir, err, stderr)
		}
		_, _, _ = runGit(ctx, dir, "config", "user.email", "test@example.com")
		_, _, _ = runGit(ctx, dir, "config", "user.name", "Tester")
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(dir+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, _ = runGit(ctx, dir, "add", "README.md")
		if _, stderr, err := runGit(ctx, dir, "commit", "-m", "init"); err != nil {
			t.Fatalf("git commit %s: %v (%s)", dir, err, stderr)
		}
	}

	stateDir := filepath.Join(tmp, "state")
	wm := NewWorkspaceManager(stateDir)
	proj := Project{ID: "proj-git", WorkspaceRoot: repo1}
	task := Task{ID: "task-git", TaskNumber: 1, GitBranch: "team/proj-git/task-1"}

	// First create worktree and commit a unique commit on task branch, then remove worktree dir (simulating recycle/recreate).
	wt1, _, err := wm.EnsureTaskWorkspace(ctx, proj, task)
	if err != nil {
		t.Fatalf("EnsureTaskWorkspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt1, "feature.txt"), []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, _ = runGit(ctx, wt1, "add", "feature.txt")
	if _, stderr, err := runGit(ctx, wt1, "commit", "-m", "keep commit"); err != nil {
		t.Fatalf("commit on task branch: %v (%s)", err, stderr)
	}
	_, _, _ = runGit(ctx, repo1, "worktree", "remove", "--force", wt1)

	// Recreating worktree MUST attach existing branch without resetting to HEAD.
	wt2, _, err := wm.EnsureTaskWorkspace(ctx, proj, task)
	if err != nil {
		t.Fatalf("re-EnsureTaskWorkspace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt2, "feature.txt")); err != nil {
		t.Fatalf("expected existing branch commit preserved on reattach, stat feature.txt err=%v", err)
	}

	// Switching repo root invalidates worktree attached to old repo and UpdateProjectWorkspace clears tasks.worktree_path.
	proj.WorkspaceRoot = repo2
	task.WorktreePath = wt2
	wt3, _, err := wm.EnsureTaskWorkspace(ctx, proj, task)
	if err != nil {
		t.Fatalf("EnsureTaskWorkspace after repo switch: %v", err)
	}
	if !sameGitRepo(ctx, wt3, repo2) {
		t.Fatalf("expected worktree rebuilt against repo2, got commonDir mismatch")
	}

	store := openTestStore(t)
	dbProj, _, eng := seedTestProject(t, store)
	_ = eng
	dbTask, _, err := store.CreateTask(ctx, CreateTaskRequest{ProjectID: dbProj.ID, Title: "WT"})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.UpdateTaskWorkspace(ctx, dbTask.ID, "/tmp/old-wt", "b1")
	if _, err := store.UpdateProjectWorkspace(ctx, dbProj.ID, repo2, ""); err != nil {
		t.Fatal(err)
	}
	refreshed, err := store.GetTask(ctx, dbTask.ID)
	if err != nil || refreshed.WorktreePath != "" {
		t.Fatalf("expected UpdateProjectWorkspace to clear tasks.worktree_path, got %q err=%v", refreshed.WorktreePath, err)
	}
}

func TestStage3_OutboxSingleClaimLinksStaleSkipAndStatusRollover(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, leader, _ := seedTestProject(t, store)
	now := time.Now().UTC()

	// 1. Reclaim sending outbox older than 2 minutes.
	staleOut, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: leader.GatewayID, ChatID: proj.ChatID, MsgKind: OutboxKindText, PayloadJSON: `{"text":"stale"}`, NextRetryAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.DB().Exec(`UPDATE outbox SET status = 'sending', updated_at = ? WHERE id = ?`, formatTime(now.Add(-3*time.Minute)), staleOut.ID)
	reclaimed, err := store.ClaimDueOutbox(ctx, now, 1)
	if err != nil || len(reclaimed) != 1 || reclaimed[0].ID != staleOut.ID {
		t.Fatalf("expected >2m sending outbox reclaimed, got (%+v, %v)", reclaimed, err)
	}

	// 2. Atomic MarkOutboxSent links + DrainOnce claims 1 item per iteration (cancel after 1st leaves 2nd pending).
	task, _, err := store.CreateTask(ctx, CreateTaskRequest{ProjectID: proj.ID, Title: "CardLink", OwnerRoleID: leader.ID})
	if err != nil {
		t.Fatal(err)
	}
	msg, _, err := store.AppendMessage(ctx, TeamMessage{ProjectID: proj.ID, Target: "#group", SenderType: "agent", SenderID: leader.ID, Kind: "chat", Body: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	dec, err := store.CreateDecision(ctx, HumanDecision{
		ID: "dec_atomic", ProjectID: proj.ID, TaskID: task.ID, RequestedByRoleID: leader.ID, DecisionKind: "decision", Question: "Q?",
	}, OutboxItem{
		GatewayID: leader.GatewayID, ChatID: proj.ChatID, MsgKind: OutboxKindCard,
		PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{DecisionID: "dec_atomic", WorkroomTaskID: task.ID, TeamMsgID: msg.ID, Question: "Q?"}),
		NextRetryAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = dec
	secondItem, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: leader.GatewayID, ChatID: proj.ChatID, MsgKind: OutboxKindText, PayloadJSON: `{"text":"second"}`, NextRetryAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.MarkOutboxSent(ctx, staleOut.ID, "om_cleanup", now)

	drainCtx, cancelDrain := context.WithCancel(ctx)
	var sentIDs []string
	worker := NewOutboxWorker(store, OutboxSenderFunc(func(_ context.Context, it OutboxItem) (string, bool, error) {
		sentIDs = append(sentIDs, it.ID)
		cancelDrain()
		return "om_ext_1", false, nil
	}), OutboxConfig{BatchSize: 16})
	if _, err := worker.DrainOnce(drainCtx); err != nil {
		t.Fatalf("DrainOnce: %v", err)
	}
	if len(sentIDs) != 1 {
		t.Fatalf("expected exactly 1 item claimed/sent before cancel, got %v", sentIDs)
	}
	rem, err := store.GetOutboxItem(ctx, secondItem.ID)
	if err != nil || rem.Status != OutboxPending {
		t.Fatalf("expected 2nd item untouched as OutboxPending, got %+v err=%v", rem, err)
	}
	gotDec, _ := store.GetDecision(ctx, "dec_atomic")
	gotTask, _ := store.GetTask(ctx, task.ID)
	gotMsg, _ := store.GetMessageByRef(ctx, proj.ID, msg.ShortID)
	if gotDec.CardMsgID != "om_ext_1" || gotTask.WorkroomCardMsgID != "om_ext_1" || gotMsg.FeishuMsgID != "om_ext_1" {
		t.Fatalf("expected atomic MarkOutboxSent links, got dec=%q task=%q msg=%q", gotDec.CardMsgID, gotTask.WorkroomCardMsgID, gotMsg.FeishuMsgID)
	}

	// 3. FeishuOutboxSender skips sending resolved/canceled initial decision card.
	_, _ = store.ResolveDecision(ctx, "dec_atomic", "confirmed", "ou_human_1")
	gw := &fakeMultiBotFeishuGateway{}
	sender := &FeishuOutboxSender{client: gw, store: store}
	extID, retryable, sErr := sender.Send(ctx, OutboxItem{
		ID: "ob_stale_dec", GatewayID: leader.GatewayID, ChatID: proj.ChatID, MsgKind: OutboxKindCard,
		PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{DecisionID: "dec_atomic", Question: "Q?"}),
	})
	if sErr != nil || retryable || extID != "" || len(gw.snapshotOps()) != 0 {
		t.Fatalf("expected stale non-pending decision card skipped without gateway send, got ext=%q retry=%v err=%v ops=%d", extID, retryable, sErr, len(gw.snapshotOps()))
	}

	// 4. Stale status card click replaces old card instead of mutating state; 230001 triggers rollover.
	_ = store.UpdateProjectStatusCard(ctx, proj.ID, "om_status_latest", now)
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), nil, CoordinatorConfig{StateDir: t.TempDir()})
	ingress := NewGroupIngress(coord)
	res := ingress.handleStatusControlAction(ctx, control.Action{
		GatewayID: leader.GatewayID,
		ChatID:    proj.ChatID,
		MessageID: "om_status_old",
		TeamStatusControl: &control.ActionTeamStatusControlRequest{
			ProjectID: proj.ID, Operation: "pause",
		},
	})
	if res == nil || res.ReplaceCurrentCard == nil || !strings.Contains(res.ReplaceCurrentCard.CardTitle, "已过期") {
		t.Fatalf("expected stale status card replaced with expired notice, got %+v", res)
	}
	stillActive, _ := store.GetProject(ctx, proj.ID)
	if stillActive.Status != ProjectActive {
		t.Fatalf("stale status card click must not pause project, got %s", stillActive.Status)
	}
	if !isCardPatchExpiredOrMissing(&feishu.APIError{Code: 230001, Msg: "different app"}) {
		t.Fatal("expected 230001 recognized by isCardPatchExpiredOrMissing")
	}
}

func TestStage3_AddressingDedupFreshnessTypingAndStandingRefresh(t *testing.T) {
	ctx, store, coord, gw, proj, leader, dev, _ := setupStage1TestEnv(t)

	// 1. #group:<shortId> resolves to TargetThread instead of being hijacked by strings.HasPrefix("#").
	rootMsg, _, err := store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "human", SenderID: "ou_h1", Kind: "chat", Body: "topic", FeishuMsgID: "om_topic_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := ResolveTargetRef(ctx, store, proj.ID, "#group:"+rootMsg.ShortID, "", nil)
	if err != nil || ref.Kind != TargetThread || ref.ThreadRootMsgID != "om_topic_1" {
		t.Fatalf("expected TargetThread for #group:<shortId>, got (%+v, %v)", ref, err)
	}

	// 2. Multi-bot control command dedup sends only 1 reply for same (chatID, MessageID).
	ingress := NewGroupIngress(coord)
	ctrl := control.Action{Kind: control.ActionTextMessage, GatewayID: leader.GatewayID, ChatID: proj.ChatID, ActorUserID: "ou_human_1", MessageID: "om_pause_1"}
	ingress.handleControlCommand(ctx, ctrl, "pause", "")
	ctrl.GatewayID = dev.GatewayID
	ingress.handleControlCommand(ctx, ctrl, "pause", "")
	if _, err := coord.Outbox().DrainOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(gw.snapshotOps()); got != 1 {
		t.Fatalf("expected multi-bot /pause deduped to 1 Feishu reply, got %d", got)
	}
	_ = coord.ResumeProject(ctx, proj.ID)

	// 3. UpsertRole preserves non-empty bot_open_id when re-upserted with empty bot identity.
	if _, err := store.UpsertRole(ctx, Role{ID: dev.ID, Name: dev.Name, Backend: "codex", GatewayID: dev.GatewayID}); err != nil {
		t.Fatal(err)
	}
	reloadedDev, _ := store.GetRole(ctx, dev.ID)
	if reloadedDev.BotOpenID != dev.BotOpenID {
		t.Fatalf("expected empty UpsertRole to preserve BotOpenID %q, got %q", dev.BotOpenID, reloadedDev.BotOpenID)
	}

	// 4. ReviewerIsolation advances cursor on checkWriteHold + ListUnreadSummaries excludes own system msg + self-DM rejected + draft kind mismatch + --around no cursor advance.
	qa, _ := store.UpsertRole(ctx, Role{ID: "qa_iso", Name: "QA", Backend: "codex", GatewayID: "gw-qa", ReviewerIsolation: true})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: qa.ID, Status: MemberActive})
	_ = store.AdvanceReadCursor(ctx, proj.ID, qa.ID, "#group", rootMsg.Seq, rootMsg.ShortID)
	_, _, _ = store.AppendMessage(ctx, TeamMessage{ProjectID: proj.ID, Target: "#group", SenderType: "system", SenderID: qa.ID, Kind: "system", Body: "own sys notice"})
	if unread, _ := store.ListUnreadSummaries(ctx, proj.ID, qa.ID); len(unread) != 0 {
		t.Fatalf("expected own system msg excluded from ListUnreadSummaries, got %+v", unread)
	}

	// Add 105 messages to #group and ensure fresh session sees Latest tail + ReviewerIsolation advances cursor on hold.
	var firstMsgID string
	for i := 0; i < 105; i++ {
		m, _, _ := store.AppendMessage(ctx, TeamMessage{ProjectID: proj.ID, Target: "#group", SenderType: "agent", SenderID: dev.ID, Kind: "chat", Body: "msg"})
		if i == 0 {
			firstMsgID = m.ShortID
		}
	}
	coord.Ledger().ResetSession(proj.ID, qa.ID)
	h := NewToolHandler(coord)
	qaRun, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: qa.ID})
	qaTok := coord.Tokens().Issue(RunAuth{RunID: qaRun.ID, ProjectID: proj.ID, RoleID: qa.ID})

	// Hold occurs on 1st write; ReviewerIsolation should still advance Seen/ReadCursor so 2nd write is not stuck in infinite 409 loop!
	recHold := doToolPOST(t, h, qaTok, "/api/team/v1/msg/send", map[string]any{"to": "#group", "text": "hello"})
	if recHold.Code != http.StatusConflict {
		t.Fatalf("expected initial hold 409, got %d body=%s", recHold.Code, recHold.Body.String())
	}
	var holdBody struct {
		DraftID string `json:"draftId"`
	}
	_ = json.Unmarshal(recHold.Body.Bytes(), &holdBody)

	// Cross-kind draft use must fail cleanly with 400 draft_kind_mismatch.
	recMismatch := doToolPOST(t, h, qaTok, "/api/team/v1/task/create", map[string]any{"title": "T", "description": "D", "send_draft": holdBody.DraftID})
	if recMismatch.Code != http.StatusBadRequest || !strings.Contains(recMismatch.Body.String(), "draft_kind_mismatch") {
		t.Fatalf("expected 400 draft_kind_mismatch, got %d body=%s", recMismatch.Code, recMismatch.Body.String())
	}

	// Second send without draft should now succeed because ReviewerIsolation cursor advanced to tail!
	recOK := doToolPOST(t, h, qaTok, "/api/team/v1/msg/send", map[string]any{"to": "#group", "text": "after cursor advance"})
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected ReviewerIsolation cursor advanced past >100 backlog, got %d body=%s", recOK.Code, recOK.Body.String())
	}

	// Self-DM rejected.
	recSelf := doToolPOST(t, h, qaTok, "/api/team/v1/msg/send", map[string]any{"to": "dm:" + qa.ID, "text": "self"})
	if recSelf.Code != http.StatusBadRequest {
		t.Fatalf("expected self-DM rejected 400, got %d body=%s", recSelf.Code, recSelf.Body.String())
	}

	// msg read --around must NOT regress or advance read cursor backwards/forwards.
	beforeCur, _ := store.GetReadCursor(ctx, proj.ID, qa.ID, "#group")
	reqAround, _ := http.NewRequest(http.MethodGet, "/api/team/v1/msg/read?target=%23group&around="+firstMsgID+"&limit=2", nil)
	reqAround.Header.Set("Authorization", "Bearer "+qaTok)
	recAround := httptest.NewRecorder()
	h.ServeHTTP(recAround, reqAround)
	if recAround.Code != http.StatusOK {
		t.Fatalf("msg read --around failed: %d", recAround.Code)
	}
	afterCur, _ := store.GetReadCursor(ctx, proj.ID, qa.ID, "#group")
	if afterCur.LastReadSeq != beforeCur.LastReadSeq {
		t.Fatalf("--around must not mutate read cursor: before=%d after=%d", beforeCur.LastReadSeq, afterCur.LastReadSeq)
	}
	if !classifyToolHeldWritePath("/api/team/v1/task/reply") {
		t.Fatal("expected /api/team/v1/task/reply in classifyToolHeldWritePath")
	}

	// 5. MarkTyping vs ClearTyping race cleans up active reaction after Apply unblocks.
	rec := &stage3ReactionGateRecorder{started: make(chan struct{}), release: make(chan struct{})}
	sit := NewSendIntentTracker(rec)
	doneMark := make(chan struct{})
	go func() {
		defer close(doneMark)
		sit.MarkTyping(ctx, "run-t1", leader.GatewayID, proj.ChatID, "om_user_1")
	}()
	<-rec.started
	sit.ClearTyping(ctx, "run-t1")
	close(rec.release)
	<-doneMark
	rec.mu.Lock()
	opsLen := len(rec.ops)
	var lastOpKind feishu.OperationKind
	if opsLen > 0 {
		lastOpKind = rec.ops[opsLen-1].Kind
	}
	rec.mu.Unlock()
	if opsLen != 2 || lastOpKind != feishu.OperationRemoveReaction {
		t.Fatalf("expected AddReaction + RemoveReaction on MarkTyping/ClearTyping race, got %d ops (last=%s)", opsLen, lastOpKind)
	}

	// A failed dispatch must not commit the new digest before the next retry.
	th := t.TempDir()
	before := StandingPromptDigest{FullHash: "h1", CoreHash: "core", RosterHash: "old"}
	after := StandingPromptDigest{FullHash: "h2", CoreHash: "core", RosterHash: "new", RosterSection: "new roster"}
	CommitStandingPromptDigest(th, "s1", before, time.Now().UTC())
	for attempt := range 2 {
		if delta, changed := ComputeStandingRefreshDelta(th, "s1", after); !changed || delta != after.RosterSection {
			t.Fatalf("attempt %d: expected uncommitted roster change, got delta=%q changed=%v", attempt, delta, changed)
		}
	}
	CommitStandingPromptDigest(th, "s1", after, time.Now().UTC())
	if _, changed := ComputeStandingRefreshDelta(th, "s1", after); changed {
		t.Fatal("committed digest still needs refresh")
	}
}
