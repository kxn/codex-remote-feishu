package team

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func setupStage1TestEnv(t *testing.T) (context.Context, *Store, *Coordinator, *fakeMultiBotFeishuGateway, Project, Role, Role, Role) {
	t.Helper()
	ctx := context.Background()
	stateDir := t.TempDir()
	store, err := OpenStore(filepath.Join(stateDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{OnSent: NewTeamOutboxSentHook(store)})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(stateDir), NewTokenRegistry(), nil, CoordinatorConfig{
		StateDir:         stateDir,
		StatusCardClient: gw,
	})

	leader, err := store.UpsertRole(ctx, Role{
		ID: "role_leader", Name: "负责人", IsLeader: true, Backend: "codex", GatewayID: "gw-lead", BotOpenID: "ou_bot_lead",
	})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := store.UpsertRole(ctx, Role{
		ID: "role_dev", Name: "开发", Backend: "codex", GatewayID: "gw-dev", BotOpenID: "ou_bot_dev",
	})
	if err != nil {
		t.Fatal(err)
	}
	qa, err := store.UpsertRole(ctx, Role{
		ID: "role_qa", Name: "测试", Backend: "codex", GatewayID: "gw-qa", BotOpenID: "ou_bot_qa",
	})
	if err != nil {
		t.Fatal(err)
	}
	proj, err := store.CreateProject(ctx, Project{
		Name: "阶段一测试", ChatID: "oc_stage1", LeaderRoleID: leader.ID, OwnerOpenID: "ou_human_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, rid := range []string{leader.ID, dev.ID, qa.ID} {
		if _, err := store.UpsertProjectMember(ctx, ProjectMember{
			ProjectID: proj.ID, RoleID: rid, Status: MemberActive,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, store, coord, gw, proj, leader, dev, qa
}

func doToolPOST(t *testing.T, h http.Handler, token, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStage1_TerminalParentTaskDoesNotSwallowClosureOrPoisonPendingCount(t *testing.T) {
	ctx, store, coord, _, proj, leader, dev, qa := setupStage1TestEnv(t)
	h := NewToolHandler(coord)

	// Task #1 failed.
	t1, _, err := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID: proj.ID, Title: "#1 失败父任务", Description: "old", OwnerRoleID: dev.ID, FromActor: "role:" + leader.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(ctx, t1.ID, TaskFailed, "failed"); err != nil {
		t.Fatal(err)
	}

	// Poison DB with legacy unclaimable pending inbox on failed t1 to simulate pre-fix state.
	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "legacy:dead:1", ProjectID: proj.ID, TaskID: t1.ID, TargetRoleID: leader.ID, FromActor: "system", Content: "stale",
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.CountPendingInboxForRole(ctx, proj.ID, leader.ID); got != 0 {
		t.Fatalf("CountPendingInboxForRole must ignore unclaimable terminal task inbox, got %d", got)
	}

	// Leader creates #2 with --parent "#1" -> must resolve ParentTaskID to t1.ID.
	leadRun, err := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: leader.ID})
	if err != nil {
		t.Fatal(err)
	}
	leadTok := coord.tokens.Issue(RunAuth{RunID: leadRun.ID, ProjectID: proj.ID, RoleID: leader.ID})
	rec := doToolPOST(t, h, leadTok, "/api/team/v1/task/create", map[string]any{
		"title":          "#2 整改任务",
		"description":    "fix",
		"to_role_id":     qa.ID,
		"parent_task_id": "#1",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("task create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var createResp struct {
		Task Task `json:"task"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &createResp)
	if createResp.Task.ParentTaskID != t1.ID {
		t.Fatalf("expected parent_task_id resolved to %s, got %q", t1.ID, createResp.Task.ParentTaskID)
	}
	if err := store.FinishRun(ctx, leadRun.ID, RunDone, "", "completed"); err != nil {
		t.Fatal(err)
	}

	// Clear existing inbox rows so ClaimNextInbox tests the completion wake cleanly.
	for {
		claimed, cErr := store.ClaimNextInbox(ctx, time.Now().UTC())
		if cErr != nil || claimed == nil {
			break
		}
		_ = store.MarkInboxDone(ctx, claimed.ID)
	}

	// Transition failed #1 to canceled (true terminal) before completing #2.
	if _, err := store.UpdateTaskStatus(ctx, t1.ID, TaskCanceled, "superseded by #2"); err != nil {
		t.Fatal(err)
	}

	// QA completes #2 while parent #1 is terminal (canceled) and t2's owner is QA != leader.
	qaRun, err := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: qa.ID, TaskID: createResp.Task.ID, SpecVersion: createResp.Task.SpecVersion})
	if err != nil {
		t.Fatal(err)
	}
	qaTok := coord.tokens.Issue(RunAuth{RunID: qaRun.ID, ProjectID: proj.ID, RoleID: qa.ID, TaskID: createResp.Task.ID, SpecVersion: createResp.Task.SpecVersion})
	updRec := doToolPOST(t, h, qaTok, "/api/team/v1/task/update", map[string]any{
		"task":           "#2",
		"status":         "done",
		"result_summary": "独立验收通过",
	})
	if updRec.Code != http.StatusOK {
		t.Fatalf("task update status=%d body=%s", updRec.Code, updRec.Body.String())
	}

	if got := store.CountPendingInboxForRole(ctx, proj.ID, leader.ID); got != 1 {
		t.Fatalf("expected 1 claimable closure wake for leader, got %d", got)
	}
	var closureInbox *InboxMessage
	for i := 0; i < 4; i++ {
		claimed, err := store.ClaimNextInbox(ctx, time.Now().UTC())
		if err != nil {
			t.Fatalf("ClaimNextInbox error: %v", err)
		}
		if claimed == nil {
			break
		}
		if claimed.TargetRoleID == leader.ID && strings.Contains(claimed.Content, "【项目终局收口提醒】") {
			closureInbox = claimed
			break
		}
		_ = store.MarkInboxDone(ctx, claimed.ID)
	}
	if closureInbox == nil || closureInbox.TaskID != "" {
		t.Fatalf("unexpected closure wake inbox: %+v", closureInbox)
	}
}

func TestStage1_ZombieDecisionCleanupClarificationAndMultiBotRouting(t *testing.T) {
	ctx, store, coord, _, proj, leader, dev, qa := setupStage1TestEnv(t)
	h := NewToolHandler(coord)
	ingress := NewGroupIngress(coord)

	// 1. Task #1 has a pending decision requested by dev.
	t1, _, err := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID: proj.ID, Title: "UI 规格", Description: "design", OwnerRoleID: dev.ID, FromActor: "role:" + leader.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	devRun, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: dev.ID, TaskID: t1.ID, SpecVersion: t1.SpecVersion})
	devTok := coord.tokens.Issue(RunAuth{RunID: devRun.ID, ProjectID: proj.ID, RoleID: dev.ID, TaskID: t1.ID, SpecVersion: t1.SpecVersion})
	decRec := doToolPOST(t, h, devTok, "/api/team/v1/decision/ask", map[string]any{
		"task_id":  t1.ID,
		"question": "是否批准规格？",
		"options":  []string{"批准", "修改"},
	})
	if decRec.Code != http.StatusOK {
		t.Fatalf("decision ask status=%d body=%s", decRec.Code, decRec.Body.String())
	}

	// Leader assigns t1 to QA (moves t1 out of waiting_human) -> old decision on t1 must be auto-canceled!
	leadRun, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: leader.ID})
	leadTok := coord.tokens.Issue(RunAuth{RunID: leadRun.ID, ProjectID: proj.ID, RoleID: leader.ID})
	assignRec := doToolPOST(t, h, leadTok, "/api/team/v1/task/assign", map[string]any{
		"task":       "#1",
		"to_role_id": qa.ID,
		"reason":     "请验收",
	})
	if assignRec.Code != http.StatusOK {
		t.Fatalf("assign status=%d body=%s", assignRec.Code, assignRec.Body.String())
	}
	pending, _ := store.ListPendingDecisions(ctx, proj.ID)
	if len(pending) != 0 {
		t.Fatalf("expected zero pending decisions after task assign moved out of waiting_human, got %+v", pending)
	}

	// 2. Project decision from Leader: bare clarification question in group must NOT close it!
	pDecRec := doToolPOST(t, h, leadTok, "/api/team/v1/decision/ask", map[string]any{
		"question": "是否按这套基准进入功能开发？",
		"options":  []string{"确认开发", "暂缓"},
	})
	if pDecRec.Code != http.StatusOK {
		t.Fatalf("project decision ask status=%d body=%s", pDecRec.Code, pDecRec.Body.String())
	}

	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   leader.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_human_1",
		MessageID:   "om_q1",
		Text:        "这版是设计做的还是开发做的，还是你做的？",
	})
	pendingAfterQ, _ := store.ListPendingDecisions(ctx, proj.ID)
	if len(pendingAfterQ) != 1 || pendingAfterQ[0].Status != DecisionPending {
		t.Fatalf("expected clarification question NOT to resolve pending decision, got %+v", pendingAfterQ)
	}

	// Explicit decision reply still resolves it.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   leader.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_human_1",
		MessageID:   "om_a1",
		Text:        "没问题，确认开发，推进吧",
	})
	pendingAfterA, _ := store.ListPendingDecisions(ctx, proj.ID)
	if len(pendingAfterA) != 0 {
		t.Fatalf("expected decision resolved by explicit confirmation, got %+v", pendingAfterA)
	}

	// 3. Multi-bot mention: dev has pending decDev, human posts "@Dev @QA 同意方案A，QA准备测"
	// QA gateway must NOT swallow the message as resolved; only Dev gateway resolves decDev!
	decDev := HumanDecision{
		ID: "dec_dev_multi", ProjectID: proj.ID, RequestedByRoleID: dev.ID, DecisionKind: "decision",
		Question: "选哪个？", OptionsJSON: `["方案A","方案B"]`,
	}
	if _, err := store.CreateDecision(ctx, decDev, OutboxItem{
		GatewayID: dev.GatewayID, ChatID: proj.ChatID, MsgKind: OutboxKindCard, PayloadJSON: `{"decisionId":"dec_dev_multi","question":"选哪个？"}`,
	}); err != nil {
		t.Fatal(err)
	}
	// Clear QA inbox first.
	for {
		m, _ := store.ClaimNextInbox(ctx, time.Now().UTC())
		if m == nil {
			break
		}
		_ = store.MarkInboxDone(ctx, m.ID)
	}
	// Simulate QA gateway receiving "@Dev @QA 同意方案A，请QA准备测" BEFORE Dev gateway.
	qaHandled := ingress.tryResolveDecisionReply(ctx, proj, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   qa.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_human_1",
		MessageID:   "om_multi_1",
		Text:        "@开发 @测试 同意方案A，请测试准备",
		Inbound: &control.ActionInboundMeta{
			MentionedOpenIDs: []string{dev.BotOpenID, qa.BotOpenID},
		},
	}, "同意方案A，请测试准备", "[]")
	if qaHandled {
		t.Fatal("QA gateway must NOT hijack Dev's pending decision when @Dev and @QA are both mentioned")
	}
	devHandled := ingress.tryResolveDecisionReply(ctx, proj, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   dev.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_human_1",
		MessageID:   "om_multi_1",
		Text:        "@开发 @测试 同意方案A，请测试准备",
		Inbound: &control.ActionInboundMeta{
			MentionedOpenIDs: []string{dev.BotOpenID, qa.BotOpenID},
		},
	}, "同意方案A，请测试准备", "[]")
	if !devHandled {
		t.Fatal("Dev gateway should resolve Dev's pending decision")
	}
}

func TestStage1_ArtifactReviewDoesNotLockStatusCardAndTailQueriesWork(t *testing.T) {
	ctx, store, coord, _, proj, leader, _, _ := setupStage1TestEnv(t)

	// artifact_review must NOT turn status card into 🟡 待你拍板.
	snap := ProjectStatusSnapshot{
		Project: proj,
		Roles:   map[string]Role{leader.ID: leader},
		Members: []ProjectMember{{ProjectID: proj.ID, RoleID: leader.ID, Status: MemberActive}},
		Decisions: []HumanDecision{{
			ID: "dec_art_1", DecisionKind: "artifact_review", Question: "交付物验收：包v1", RequestedByRoleID: leader.ID,
		}},
		GatewayID: leader.GatewayID,
	}
	op, _ := BuildProjectStatusCardOperation(snap, false)
	if strings.Contains(op.CardTitle, "待你拍板") {
		t.Fatalf("artifact_review should not force 待你拍板 header, got %q", op.CardTitle)
	}

	// >30 #group messages: Latest=true must inspect tail and NOT emit spurious final-summary nudge.
	tDone, _, _ := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID: proj.ID, Title: "最终任务", Description: "d", OwnerRoleID: leader.ID, FromActor: "role:" + leader.ID,
	})
	_, _ = store.UpdateTaskStatus(ctx, tDone.ID, TaskDone, "ok")
	for i := 1; i <= 35; i++ {
		senderType, senderID, senderName := "human", "ou_human_1", "human"
		body := fmt.Sprintf("msg %d", i)
		if i == 35 {
			senderType, senderID, senderName = "agent", leader.ID, leader.Name
			body = "✅ 最终总结"
		}
		if _, _, err := store.AppendMessage(ctx, TeamMessage{
			ProjectID: proj.ID, Target: "#group", SenderType: senderType, SenderID: senderID, SenderName: senderName, Kind: "chat", Body: body,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for {
		m, _ := store.ClaimNextInbox(ctx, time.Now().UTC())
		if m == nil {
			break
		}
		_ = store.MarkInboxDone(ctx, m.ID)
	}
	coord.maybeNudgeLeaderFinalSummary(ctx, AgentRun{ProjectID: proj.ID, RoleID: leader.ID}, time.Now().UTC())
	if m, _ := store.ClaimNextInbox(ctx, time.Now().UTC()); m != nil {
		t.Fatalf("expected no duplicate final-summary nudge when leader summary is at seq 35, got %+v", m)
	}

	// Guards: LocalToolCalls + ReadToolCalls must NOT suppress NeedAntiSilenceNudge; ConfirmHint triggers NeedConfirmCardNudge once.
	g := NewGuardTracker(DefaultGuardConfig())
	g.StartRun(RunTelemetry{
		RunID: "run_silent", ProjectID: proj.ID, RoleID: leader.ID, TriggerKind: "human", ReplyTarget: "#group", SourceMsgID: "m1",
	})
	g.RecordLocalToolCall("run_silent")
	g.RecordReadToolCall("run_silent")
	out := g.FinishRun("run_silent", RunDone, time.Now().UTC())
	if !out.NeedAntiSilenceNudge {
		t.Fatal("expected NeedAntiSilenceNudge even after local and read tool calls when outbound==0 && mutations==0")
	}

	g.StartRun(RunTelemetry{
		RunID: "run_confirm_missing", ProjectID: proj.ID, RoleID: leader.ID, TriggerKind: "human", ReplyTarget: "#group", SourceMsgID: "m2",
	})
	g.RecordToolActivity("run_confirm_missing", true, false)
	g.RecordConfirmationHint("run_confirm_missing")
	out2 := g.FinishRun("run_confirm_missing", RunDone, time.Now().UTC())
	if !out2.NeedConfirmCardNudge {
		t.Fatal("expected NeedConfirmCardNudge when confirmation hint emitted without decision ask")
	}
	if !looksLikeWaitingForHumanConfirmation("我整理了下面几个问题：\n## 需要你拍板的 3 件事\n1. A\n2. B") {
		t.Fatal("expected confirmation detector to match 需要你拍板的")
	}
	if looksLikeWaitingForHumanConfirmation("全部 4 项子任务已通过独立代码审查与实网/真机验收，现正式交付。如需微调请回复。") {
		t.Fatal("expected delivery report with soft cue not to trigger confirmCardHint")
	}
	if !looksLikeWaitingForHumanConfirmation("已完成初步压测，现正式交付前请确认是否直接上线？") {
		t.Fatal("expected trailing question mark with soft cue to still trigger confirmCardHint")
	}

	g.StartRun(RunTelemetry{
		RunID: "run_confirm_mutated", ProjectID: proj.ID, RoleID: leader.ID, TriggerKind: "human", ReplyTarget: "#group", SourceMsgID: "m3",
	})
	g.RecordToolActivity("run_confirm_mutated", true, true)
	g.RecordConfirmationHint("run_confirm_mutated")
	out3 := g.FinishRun("run_confirm_mutated", RunDone, time.Now().UTC())
	if out3.NeedConfirmCardNudge {
		t.Fatal("expected TaskMutations > 0 to suppress NeedConfirmCardNudge")
	}

	// Step 6 regression: task status/updated_at change must NOT wipe StallLastAt cooldown.
	stallTask, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Cooldown guard task", OwnerRoleID: leader.ID, FromActor: "user:ou_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	stallTask, err = store.UpdateTaskStatus(ctx, stallTask.ID, TaskRunning, "")
	if err != nil {
		t.Fatal(err)
	}
	stallCfg := DefaultGuardConfig()
	stallCfg.StallThreshold = 10 * time.Minute
	sg := NewGuardTracker(stallCfg)
	t0 := stallTask.UpdatedAt.Add(15 * time.Minute)
	if acts := sg.EvaluateStalledTask(ctx, store, t0); len(acts) != 1 {
		t.Fatalf("expected 1 stall wake at t0, got %+v", acts)
	}
	if _, err := store.UpdateTaskStatus(ctx, stallTask.ID, TaskReview, "ready for review"); err != nil {
		t.Fatal(err)
	}
	if acts := sg.EvaluateStalledTask(ctx, store, t0.Add(2*time.Minute)); len(acts) != 0 {
		t.Fatalf("expected StallLastAt cooldown to block duplicate wake 2m after stamp change, got %+v", acts)
	}
	// After updating task.UpdatedAt and waiting past StallThreshold, wake may fire again.
	stalledAgain := t0.Add(20 * time.Minute)
	if acts := sg.EvaluateStalledTask(ctx, store, stalledAgain); len(acts) != 1 {
		t.Fatalf("expected stall wake allowed after cooldown elapsed, got %+v", acts)
	}
}
