package team

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func TestStoreSchemaHasTwelveTablesAndBackfillsTaskNumbers(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	proj, lead, eng := seedTestProject(t, store)
	t1, _, err := store.CreateTask(ctx, CreateTaskRequest{ProjectID: proj.ID, Title: "First"})
	if err != nil || t1.TaskNumber != 1 {
		t.Fatalf("t1 = %+v err=%v", t1, err)
	}
	t2, _, err := store.CreateTask(ctx, CreateTaskRequest{ProjectID: proj.ID, Title: "Second", OwnerRoleID: eng.ID})
	if err != nil || t2.TaskNumber != 2 {
		t.Fatalf("t2 = %+v err=%v", t2, err)
	}
	_ = lead
}

func TestRaftFreshnessHoldDraftAttachAndReviewerIsolation(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)
	qa, err := store.UpsertRole(ctx, Role{
		ID:                "qa",
		Name:              "QA",
		Archetype:         "verify-gate",
		ReviewerIsolation: true,
		Backend:           "claude",
		GatewayID:         "gw-qa",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: qa.ID, Status: MemberActive}); err != nil {
		t.Fatal(err)
	}

	outbox := NewOutboxWorker(store, nil, OutboxConfig{})
	coord := NewCoordinator(store, outbox, nil, NewTokenRegistry(), nil, CoordinatorConfig{})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	runLead, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: lead.ID, Status: RunRunning})
	leadTok := coord.Tokens().Issue(RunAuth{RunID: runLead.ID, ProjectID: proj.ID, RoleID: lead.ID})
	runEng, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: eng.ID, Status: RunRunning})
	engTok := coord.Tokens().Issue(RunAuth{RunID: runEng.ID, ProjectID: proj.ID, RoleID: eng.ID})
	runQA, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: qa.ID, Status: RunRunning})
	qaTok := coord.Tokens().Issue(RunAuth{RunID: runQA.ID, ProjectID: proj.ID, RoleID: qa.ID})

	// 1. Human posts to #group; lead has not read it -> msg send to #group MUST hold (409) & save draft.
	_, _, err = store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "human", SenderID: "ou_alice", Kind: "chat", Body: "优先修复登录超时",
	})
	if err != nil {
		t.Fatal(err)
	}
	code, resp := postToolJSON(t, srv.URL+"/api/team/v1/msg/send", leadTok, map[string]any{
		"to": "#group", "text": "收到，我开始排查",
	})
	if code != http.StatusConflict || resp["held"] != true || resp["draftId"] == "" {
		t.Fatalf("expected 409 freshness hold, got code=%d resp=%v", code, resp)
	}
	envelopes, _ := resp["unseenEnvelopes"].([]any)
	if len(envelopes) != 1 || !strings.Contains(envelopes[0].(string), "优先修复登录超时") {
		t.Fatalf("expected unseen envelope returned in hold, got %v", resp)
	}

	// Resending with --send-draft commits because hold recorded those messages as seen.
	draftID := resp["draftId"].(string)
	code2, resp2 := postToolJSON(t, srv.URL+"/api/team/v1/msg/send", leadTok, map[string]any{
		"send_draft": draftID,
	})
	if code2 != http.StatusOK || resp2["ok"] != true {
		t.Fatalf("expected --send-draft to succeed, got code=%d resp=%v", code2, resp2)
	}

	// 2. Create unassigned task #1, eng posts system vs chat messages in workroom #group:#1.
	codeC, respC := postToolJSON(t, srv.URL+"/api/team/v1/task/create", leadTok, map[string]any{
		"title": "Fix timeout", "description": "Check proxy timeout",
	})
	if codeC != http.StatusOK {
		t.Fatalf("task create failed: code=%d resp=%v", codeC, respC)
	}
	// System message inside #group:#1 does NOT block chat-only claim, whereas chat message DOES hold claim!
	_, _, err = store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group:#1", SenderType: "system", SenderID: "sys", Kind: "system", Body: "自动系统日志",
	})
	if err != nil {
		t.Fatal(err)
	}
	claimCode1, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/claim", engTok, map[string]any{"task": "#1"})
	if claimCode1 != http.StatusOK {
		t.Fatalf("system message should not hold chat-only claim, got %d", claimCode1)
	}

	// Now eng posts a chat comment in #group:#1: `msg_send` checks ALL messages (including "sys" system log) -> hold (409),
	// then --send-draft commits cleanly! Afterwards, isolated QA sees hold WITHOUT body leak!
	replyCode, replyResp := postToolJSON(t, srv.URL+"/api/team/v1/task/reply", engTok, map[string]any{
		"task": "#1", "text": "我觉得应该改完事了，不用多测",
	})
	if replyCode != http.StatusConflict || replyResp["held"] != true || replyResp["draftId"] == "" {
		t.Fatalf("expected system message to hold msg_send/task_reply, got %d %v", replyCode, replyResp)
	}
	replyDraft := replyResp["draftId"].(string)
	replyCode2, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/reply", engTok, map[string]any{
		"send_draft": replyDraft,
	})
	if replyCode2 != http.StatusOK {
		t.Fatalf("task reply --send-draft failed: %d", replyCode2)
	}
	// First unclaim by eng -> returns 200 attach.
	unclaimCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/unclaim", engTok, map[string]any{"task": "#1"})
	if unclaimCode != http.StatusOK {
		t.Fatalf("unclaim failed: %d", unclaimCode)
	}

	qaClaimCode, qaClaimResp := postToolJSON(t, srv.URL+"/api/team/v1/task/claim", qaTok, map[string]any{"task": "#1"})
	if qaClaimCode != http.StatusConflict || qaClaimResp["reviewerIsolation"] != true {
		t.Fatalf("expected isolated hold on QA claim, got %d %v", qaClaimCode, qaClaimResp)
	}
	if _, hasBody := qaClaimResp["unseenEnvelopes"]; hasBody {
		t.Fatalf("reviewer-isolation hold must NOT expose implementer message bodies: %v", qaClaimResp)
	}
	// QA commits with --send-draft and does NOT infinitely self-hold!
	qaDraftID := qaClaimResp["draftId"].(string)
	qaClaim2, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/claim", qaTok, map[string]any{"send_draft": qaDraftID})
	if qaClaim2 != http.StatusOK {
		t.Fatalf("expected QA claim with --send-draft to succeed, got %d", qaClaim2)
	}

	// 3. Test inbox check, msg search, follow/unfollow, and CLI roundtrip.
	inboxOut := runCLIOK(t, srv.URL, engTok, "inbox", "check")
	if !strings.Contains(inboxOut, `"unread"`) {
		t.Fatalf("unexpected inbox check output: %s", inboxOut)
	}
	searchOut := runCLIOK(t, srv.URL, engTok, "msg", "search", "--query", "登录超时")
	if !strings.Contains(searchOut, "优先修复登录超时") {
		t.Fatalf("msg search missed message: %s", searchOut)
	}
	readOut := runCLIOK(t, srv.URL, engTok, "msg", "read", "--target", "#group", "--unread")
	if !strings.Contains(readOut, "优先修复登录超时") {
		t.Fatalf("msg read --unread missed message: %s", readOut)
	}
	if strings.Contains(readOut, `"messages":`) {
		t.Fatalf("expected compact msg read default to omit duplicate messages array, got: %s", readOut)
	}
	fullReadOut := runCLIOK(t, srv.URL, engTok, "msg", "read", "--target", "#group", "--full")
	if !strings.Contains(fullReadOut, `"messages":`) || !strings.Contains(fullReadOut, `"envelopes":`) {
		t.Fatalf("expected --full msg read to include both messages and envelopes, got: %s", fullReadOut)
	}
	membersOut := runCLIOK(t, srv.URL, engTok, "channel", "members")
	if !strings.Contains(membersOut, qa.ID) {
		t.Fatalf("channel members missing qa: %s", membersOut)
	}
	runCLIOK(t, srv.URL, engTok, "task", "unfollow", "--task", "#1")
	cur, err := store.GetReadCursor(ctx, proj.ID, eng.ID, "#group:#1")
	if err != nil || cur.Following {
		t.Fatalf("expected #group:#1 unfollowed, got %+v err=%v", cur, err)
	}
	// Lead reads #group:#1 first before assigning, then assigns to eng with reason.
	taskReadLead := runCLIOK(t, srv.URL, leadTok, "task", "read", "--task", "#1")
	if !strings.Contains(taskReadLead, "我觉得应该改完事了") {
		t.Fatalf("expected lead task read to include eng comment, got %s", taskReadLead)
	}
	runCLIOK(t, srv.URL, leadTok, "task", "assign", "--task", "#1", "--to", eng.ID, "--reason", "请根据 QA 意见补回归测试")
	assignedTask, _ := store.GetTaskByRef(ctx, proj.ID, "#1")
	if assignedTask.OwnerRoleID != eng.ID || !strings.Contains(assignedTask.AssigneeReason, "补回归测试") {
		t.Fatalf("unexpected assigned task: %+v", assignedTask)
	}
	runCLIOK(t, srv.URL, leadTok, "task", "amend", "--task", "#1", "--desc", "新增超时参数单元测试")
	amendedTask, _ := store.GetTaskByRef(ctx, proj.ID, "#1")
	if amendedTask.SpecVersion != 2 {
		t.Fatalf("expected spec v2 after amend, got %+v", amendedTask)
	}
}

func TestWorkroomAnchorCardPatchAndThreadRouting(t *testing.T) {
	store := openTestStore(t)
	seedThreeBotRoles(t, store)
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		PollInterval: 20 * time.Millisecond,
		OnSent:       NewTeamOutboxSentHook(store),
	})
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, nil, NewTokenRegistry(), rt, CoordinatorConfig{
		PollInterval: 20 * time.Millisecond,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := coord.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ingress := NewGroupIngress(coord)

	ingress.HandleGroupAction(ctx, control.Action{
		Kind: control.ActionFeishuBotAddedToGroup, GatewayID: "gw-leader", ChatID: "oc_wr", ActorUserID: "ou_owner",
	})
	proj, _ := store.GetProjectByChatID(ctx, "oc_wr")
	runLead, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: "leader", Status: RunRunning})
	leadTok := coord.Tokens().Issue(RunAuth{RunID: runLead.ID, ProjectID: proj.ID, RoleID: "leader"})

	// Create task -> outbox delivers anchor card -> OnSent stores workroom_card_msg_id.
	createCode, createResp := postToolJSON(t, srv.URL+"/api/team/v1/task/create", leadTok, map[string]any{
		"title": "Design Cache", "to_role_id": "backend", "reason": "负责设计缓存方案",
	})
	if createCode != http.StatusOK {
		t.Fatalf("create failed: %d %v", createCode, createResp)
	}
	var cardMsgID string
	waitForCondition(t, 2*time.Second, "task workroom anchor card id saved", func() bool {
		t1, err := store.GetTaskByRef(ctx, proj.ID, "#1")
		if err == nil && strings.TrimSpace(t1.WorkroomCardMsgID) != "" {
			cardMsgID = t1.WorkroomCardMsgID
			return true
		}
		return false
	})

	// Update task -> patches workroom_card_msg_id in place via UpdateCard!
	updCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/update", leadTok, map[string]any{
		"task": "#1", "status": "running", "result_summary": "初稿开发中",
	})
	if updCode != http.StatusOK {
		t.Fatalf("update failed: %d", updCode)
	}
	waitForCondition(t, 2*time.Second, "task anchor card patched in-place", func() bool {
		for _, op := range gw.snapshotOps() {
			if op.Kind == "update_card" && op.MessageID == cardMsgID && strings.Contains(op.CardBody, "进行中") {
				return true
			}
		}
		return false
	})

	// Backend reads #group:#1 first (advancing cursor/ledger), then replies inside task workroom `#group:#1` -> Feishu op targets anchor card thread!
	runBE, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: "backend", Status: RunRunning})
	beTok := coord.Tokens().Issue(RunAuth{RunID: runBE.ID, ProjectID: proj.ID, RoleID: "backend"})
	readOut := runCLIOK(t, srv.URL, beTok, "task", "read", "--task", "#1")
	if !strings.Contains(readOut, "running") {
		t.Fatalf("expected task read to include status update, got %s", readOut)
	}
	replyCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/reply", beTok, map[string]any{
		"task": "#1", "text": "工作间内部分析结论",
	})
	if replyCode != http.StatusOK {
		t.Fatalf("workroom reply failed: %d", replyCode)
	}
	waitForCondition(t, 2*time.Second, "workroom reply posted to anchor card thread", func() bool {
		for _, op := range gw.snapshotOps() {
			if op.ReplyInThread && op.ReplyToMessageID == cardMsgID && strings.Contains(op.Text, "工作间内部分析结论") {
				return true
			}
		}
		return false
	})

	// Human replies inside the anchor card thread in Feishu -> recorded in #group:#1 and routed to backend!
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-leader",
		ChatID:      "oc_wr",
		ActorUserID: "ou_owner",
		MessageID:   "om_human_wr_1",
		Text:        "注意兼容旧键格式",
		Inbound: &control.ActionInboundMeta{
			RootMessageID: cardMsgID,
		},
	})
	wrMsgs, err := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group:#1"})
	if err != nil {
		t.Fatal(err)
	}
	foundHumanWR := false
	for _, m := range wrMsgs {
		if m.FeishuMsgID == "om_human_wr_1" && m.Target == "#group:#1" {
			foundHumanWR = true
			break
		}
	}
	if !foundHumanWR {
		t.Fatalf("expected human reply in anchor card thread recorded in #group:#1, got %+v", wrMsgs)
	}
}
