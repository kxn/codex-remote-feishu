package team

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func TestWorkerEscalationResolveAndLeaderSyncLifecycle(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	lead, _ := store.UpsertRole(ctx, Role{
		ID: "lead", Name: "负责人", Archetype: "pa-coordinator", IsLeader: true, Backend: "codex", GatewayID: "gw-lead",
	})
	eng, _ := store.UpsertRole(ctx, Role{
		ID: "eng", Name: "开发", Archetype: "operator", PlanBeforeEdit: true, Backend: "codex", GatewayID: "gw-eng",
	})
	qa, _ := store.UpsertRole(ctx, Role{
		ID: "qa", Name: "测试", Archetype: "verify-gate", ReviewerIsolation: true, Backend: "codex", GatewayID: "gw-qa",
	})
	proj, _ := store.CreateProject(ctx, Project{
		Name: "EscProj", ChatID: "oc_esc_1", LeaderRoleID: lead.ID, OwnerOpenID: "ou_owner_1",
	})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: qa.ID, Status: MemberActive})

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		PollInterval: 10 * time.Millisecond,
		OnSent:       NewTeamOutboxSentHook(store),
	})
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "实现网关隔离", OwnerRoleID: eng.ID, FromActor: "role:" + lead.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	engRun, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})
	engTok := coord.tokens.Issue(RunAuth{RunID: engRun.ID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})
	leadRun, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: lead.ID})
	leadTok := coord.tokens.Issue(RunAuth{RunID: leadRun.ID, ProjectID: proj.ID, RoleID: lead.ID})

	// 1. Worker decision/ask must escalate to Leader (pending_leader) with ZERO Feishu cards sent.
	escCode, escResp := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", engTok, map[string]any{
		"task_id":  task.ID,
		"question": "改代码前微计划：仅修改 gateway/vod.go，是否允许？",
		"options":  []string{"批准", "补充"},
	})
	if escCode != http.StatusOK || escResp["escalated"] != true {
		t.Fatalf("worker decision/ask = %d %+v", escCode, escResp)
	}
	escID := escResp["decision"].(map[string]any)["id"].(string)

	// Duplicate escalation on same task must dedupe to existing pending_leader decision.
	dupCode, dupResp := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", engTok, map[string]any{
		"task_id":  task.ID,
		"question": "重复问题",
	})
	if dupCode != http.StatusOK || dupResp["deduped"] != true || dupResp["decision"].(map[string]any)["id"].(string) != escID {
		t.Fatalf("expected deduped escalation %s, got %d %+v", escID, dupCode, dupResp)
	}

	// Non-leader cannot pass --from.
	forbidFromCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", engTok, map[string]any{
		"from_decision_id": escID,
		"question":         "越级发人卡",
	})
	if forbidFromCode != http.StatusForbidden {
		t.Fatalf("non-leader --from status = %d, want 403", forbidFromCode)
	}

	// No human decision card should be queued in outbox or ListPendingDecisions (only task anchor sync may run).
	time.Sleep(50 * time.Millisecond)
	for _, op := range gw.snapshotOps() {
		if len(op.CardElements) > 0 || !strings.HasPrefix(op.CardTitle, "任务 #") {
			t.Fatalf("expected 0 human decision Feishu ops for worker escalation, got %+v", op)
		}
	}
	var queuedDecCards int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM outbox WHERE payload_json LIKE '%decisionId%'`).Scan(&queuedDecCards); err != nil {
		t.Fatal(err)
	}
	if queuedDecCards != 0 {
		t.Fatalf("expected 0 decision cards in outbox, got %d", queuedDecCards)
	}
	if humanPending, _ := store.ListPendingDecisions(ctx, proj.ID); len(humanPending) != 0 {
		t.Fatalf("expected 0 human pending decisions, got %+v", humanPending)
	}
	if leaderPending, _ := store.ListPendingLeaderDecisions(ctx, proj.ID); len(leaderPending) != 1 || leaderPending[0].ID != escID {
		t.Fatalf("expected 1 leader pending decision %s, got %+v", escID, leaderPending)
	}
	waitingTask, _ := store.GetTask(ctx, task.ID)
	if waitingTask.Status != TaskWaitingHuman || waitingTask.BlockedReason != "waiting_leader_decision" {
		t.Fatalf("expected task waiting_leader_decision, got %+v", waitingTask)
	}

	// Non-leader cannot resolve escalation.
	forbidResCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/decision/resolve", engTok, map[string]any{
		"decision_id": escID,
		"decision":    "自己批准自己",
	})
	if forbidResCode != http.StatusForbidden {
		t.Fatalf("non-leader decision/resolve status = %d, want 403", forbidResCode)
	}

	// 2. Leader resolves internally via CLI (`decision resolve`) -> task unlocked, eng woken, zero Feishu cards.
	resolveOut := runTeamCLITest(t, srv.URL, leadTok, "decision", "resolve", "--id", escID, "--decision", "批准微计划，注意补单测")
	if !strings.Contains(resolveOut, `"ok":true`) {
		t.Fatalf("decision resolve CLI failed: %s", resolveOut)
	}
	resolvedEsc, _ := store.GetDecision(ctx, escID)
	if resolvedEsc.Status != DecisionDecided || resolvedEsc.Decision != "批准微计划，注意补单测" {
		t.Fatalf("unexpected resolved escalation: %+v", resolvedEsc)
	}
	unlockedTask, _ := store.GetTask(ctx, task.ID)
	if unlockedTask.Status != TaskPending || unlockedTask.BlockedReason != "" {
		t.Fatalf("expected task unlocked to pending without blocked_reason, got %+v", unlockedTask)
	}
	if store.CountPendingInboxForRole(ctx, proj.ID, eng.ID) == 0 {
		t.Fatalf("expected worker inbox notified after leader resolution")
	}

	// 3. Re-escalating an already-decided escalation via --from must fail cleanly (anti-recursion).
	badFromCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", leadTok, map[string]any{
		"from_decision_id": escID,
		"question":         "再升级已结单上报",
	})
	if badFromCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on already-decided --from, got %d", badFromCode)
	}

	// 4. Non-leader non-reviewer cannot assign task directly to QA; assigning back to Leader & QA->Eng stay allowed.
	forbidAssignCode, forbidAssignBody := postToolJSON(t, srv.URL+"/api/team/v1/task/assign", engTok, map[string]any{
		"task":       "#1",
		"to_role_id": qa.ID,
		"reason":     "绕过负责人直接拉测试",
	})
	if forbidAssignCode != http.StatusForbidden || forbidAssignBody["error"] != "forbidden" {
		t.Fatalf("expected 403 forbidden on eng->qa assign, got %d %+v", forbidAssignCode, forbidAssignBody)
	}

	okLeadAssign, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/assign", engTok, map[string]any{
		"task":       "#1",
		"to_role_id": lead.ID,
		"reason":     "交回负责人",
	})
	if okLeadAssign != http.StatusOK {
		t.Fatalf("expected eng->lead assign allowed, got %d", okLeadAssign)
	}

	// Leader assigns to QA, QA rejects back to Eng -> allowed.
	_, _ = postToolJSON(t, srv.URL+"/api/team/v1/task/assign", leadTok, map[string]any{
		"task": "#1", "to_role_id": qa.ID, "reason": "请独立验收",
	})
	qaRun, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: qa.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})
	qaTok := coord.tokens.Issue(RunAuth{RunID: qaRun.ID, ProjectID: proj.ID, RoleID: qa.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})
	qaRejectCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/assign", qaTok, map[string]any{
		"task": "#1", "to_role_id": eng.ID, "reason": "P0 阻断：补测",
	})
	if qaRejectCode != http.StatusOK {
		t.Fatalf("expected reviewer qa->eng rejection assign allowed, got %d", qaRejectCode)
	}

	// 5. Worker escalates again, Leader upgrades via CLI `--from` -> Human clicks -> Leader synced + #group ledger updated.
	engRun2, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})
	engTok2 := coord.tokens.Issue(RunAuth{RunID: engRun2.ID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})
	esc2Code, esc2Resp := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", engTok2, map[string]any{
		"task_id":  task.ID,
		"question": "是否允许修改宿主机网桥？",
	})
	if esc2Code != http.StatusOK {
		t.Fatalf("worker second escalation failed: %d %+v", esc2Code, esc2Resp)
	}
	esc2ID := esc2Resp["decision"].(map[string]any)["id"].(string)
	humanCardOut := runTeamCLITest(t, srv.URL, leadTok, "decision", "ask", "--from", esc2ID, "--question", "是否允许开发在测试前调整网桥？", "--option", "允许", "--option", "禁止")
	if !strings.Contains(humanCardOut, `"ok":true`) {
		t.Fatalf("leader decision ask --from failed: %s", humanCardOut)
	}
	var humanDecID string
	waitForCondition(t, 2*time.Second, "human escalated decision card sent", func() bool {
		decs, _ := store.ListPendingDecisions(ctx, proj.ID)
		if len(decs) != 1 || strings.TrimSpace(decs[0].CardMsgID) == "" {
			return false
		}
		humanDecID = decs[0].ID
		return decs[0].ParentDecisionID == esc2ID && decs[0].EscalationHop == 2
	})
	// Attempting to chain another --from onto hop=2 must fail.
	chainCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", leadTok, map[string]any{
		"from_decision_id": humanDecID,
		"question":         "禁止套娃",
	})
	if chainCode != http.StatusBadRequest {
		t.Fatalf("expected 400 preventing >2 escalation hops, got %d", chainCode)
	}

	// Human resolves decision -> verify #group ledger message + Leader sync if asked by non-leader.
	humanDec, err := coord.ResolveDecision(ctx, humanDecID, "禁止", "ou_owner_1")
	if err != nil || humanDec.Status != DecisionDecided {
		t.Fatalf("ResolveDecision failed: %+v err=%v", humanDec, err)
	}
	esc2After, _ := store.GetDecision(ctx, esc2ID)
	if esc2After.Status != DecisionDecided || esc2After.Decision != "禁止" {
		t.Fatalf("expected esc2 cascade-closed with 禁止, got %+v", esc2After)
	}
	msgs, _ := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group"})
	foundLedger := false
	for _, m := range msgs {
		if strings.Contains(m.Body, "[人类决策已拍板]") && strings.Contains(m.Body, "禁止") {
			foundLedger = true
			break
		}
	}
	if !foundLedger {
		t.Fatalf("expected [人类决策已拍板] ledger entry in #group, got %+v", msgs)
	}
	_ = feishu.OperationSendCard
	_ = control.ActionTeamDecision
}

func TestPlanBeforeEditPersistenceAndStandingPromptBudget(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	lead, _ := store.UpsertRole(ctx, Role{
		ID: "lead", Name: "负责人", Archetype: "pa-coordinator", IsLeader: true, Backend: "antigravity", GatewayID: "gw-lead",
	})
	eng, _ := store.UpsertRole(ctx, Role{
		ID: "eng", Name: "开发", Archetype: "operator", PlanBeforeEdit: true, Backend: "codex", GatewayID: "gw-eng",
	})
	gotEng, err := store.GetRole(ctx, eng.ID)
	if err != nil || !gotEng.PlanBeforeEdit {
		t.Fatalf("expected PlanBeforeEdit=true persisted, got %+v err=%v", gotEng, err)
	}

	proj := Project{ID: "p1", Name: "PromptBudget", ChatID: "oc_1", LeaderRoleID: lead.ID}
	roster := []RosterMemberInfo{{Role: lead, MemberStatus: MemberActive}, {Role: gotEng, MemberStatus: MemberActive}}

	leadPrompt := BuildStandingPrompt(proj, lead, roster, "/tmp/lead")
	engPrompt := BuildStandingPrompt(proj, gotEng, roster, "/tmp/eng")

	if !strings.Contains(leadPrompt, "Important Decisions") || !strings.Contains(leadPrompt, "需先报方案") || !strings.Contains(leadPrompt, "合流后全链路交付门禁") {
		t.Fatalf("expected refined coordinator prompt sections, got:\n%s", leadPrompt)
	}
	if !strings.Contains(engPrompt, "改代码前先报方案: `true`") {
		t.Fatalf("expected PlanBeforeEdit instruction in worker prompt, got:\n%s", engPrompt)
	}
	if len(leadPrompt) >= 20000 || len(engPrompt) >= 20000 {
		t.Fatalf("standing prompt too large for rule-file budget: lead=%d eng=%d", len(leadPrompt), len(engPrompt))
	}
}
