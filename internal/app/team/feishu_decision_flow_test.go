package team

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/gateway"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func TestDecisionCardCommentFormContextBudgetAndSupersededRender(t *testing.T) {
	longCtx := strings.Repeat("方案细节说明", 550) // 3300 runes (>2000, <3500)
	op := BuildDecisionCardOperation(DecisionCardSpec{
		GatewayID:    "gw-lead",
		ChatID:       "oc_chat_1",
		DecisionID:   "dec_form_1",
		DecisionKind: "decision",
		Context:      longCtx,
		Question:     "先做哪一项？",
		Options:      []string{"方案A", "方案B"},
	})
	if !strings.Contains(op.CardBody, longCtx) {
		t.Fatalf("expected 3300-rune context preserved without premature truncation (len=%d)", len([]rune(op.CardBody)))
	}
	if !feishu.OperationCardFitsMessageTransport(op) {
		t.Fatal("expected decision card with embedded form and 3300-rune context to fit message transport")
	}
	if len(op.CardElements) < 3 {
		t.Fatalf("expected button group + hr + form elements, got %d", len(op.CardElements))
	}
	if op.CardElements[0]["tag"] != "column_set" {
		t.Fatalf("expected CardElements[0] to remain preset button column_set, got %#v", op.CardElements[0])
	}
	presetCols, _ := op.CardElements[0]["columns"].([]map[string]any)
	if len(presetCols) != 2 {
		t.Fatalf("expected 2 preset option button columns in CardElements[0], got %#v", op.CardElements[0])
	}
	form := op.CardElements[2]
	if form["tag"] != "form" {
		t.Fatalf("expected CardElements[2] to be CardKit form, got %#v", form)
	}
	formElems, _ := form["elements"].([]map[string]any)
	if len(formElems) != 2 || formElems[0]["tag"] != "input" || formElems[0]["name"] != "comment" {
		t.Fatalf("expected input[name=comment] inside form, got %#v", formElems)
	}
	submitBtn := formElems[1]
	if submitBtn["tag"] != "button" || submitBtn["form_action_type"] != "submit" {
		t.Fatalf("expected form submit button, got %#v", submitBtn)
	}
	behaviors, _ := submitBtn["behaviors"].([]map[string]any)
	callbackVal, _ := behaviors[0]["value"].(map[string]any)

	// Verify gateway callback parser parses empty option_id + FormValue["comment"] cleanly.
	parsed, ok := gateway.ParseCardActionTriggerEvent(gateway.RoutingEnv{
		GatewayID: "gw-lead",
		SurfaceForCardAction: func(lookup gateway.CardActionSurfaceLookup) string {
			return lookup.PayloadSurfaceSessionID
		},
	}, &larkcallback.CardActionTriggerEvent{
		Event: &larkcallback.CardActionTriggerRequest{
			Operator: &larkcallback.Operator{OpenID: "ou_owner"},
			Context:  &larkcallback.Context{OpenChatID: "oc_chat_1", OpenMessageID: "om_dec_form_1"},
			Action: &larkcallback.CallBackAction{
				Value:     callbackVal,
				FormValue: map[string]any{"comment": "都不选，直接走官方引擎 + 本地录制"},
			},
		},
	})
	if !ok || parsed.Kind != control.ActionTeamDecision || parsed.TeamDecision == nil {
		t.Fatalf("expected ActionTeamDecision from form submit, got ok=%t action=%+v", ok, parsed)
	}
	if parsed.TeamDecision.OptionID != "" || parsed.TeamDecision.Comment != "都不选，直接走官方引擎 + 本地录制" {
		t.Fatalf("unexpected form submission TeamDecision: %+v", parsed.TeamDecision)
	}

	// Non-blocking artifact_review cards intentionally stay compact without a freeform form.
	reviewOp := BuildDecisionCardOperation(DecisionCardSpec{
		GatewayID:    "gw-lead",
		ChatID:       "oc_chat_1",
		DecisionID:   "dec_rev_1",
		DecisionKind: "artifact_review",
		Question:     "请验收设计稿",
	})
	rawRev, _ := json.Marshal(reviewOp.CardElements)
	if strings.Contains(string(rawRev), `"tag":"form"`) {
		t.Fatalf("artifact_review should not embed comment form: %s", string(rawRev))
	}

	// Verify external_commit card also carries the form, and superseded sealed card uses neutral info styling.
	commitOp := BuildDecisionCardOperation(DecisionCardSpec{
		GatewayID:    "gw-lead",
		ChatID:       "oc_chat_1",
		DecisionID:   "dec_commit_1",
		DecisionKind: "external_commit",
		Question:     "确认发布？",
		Preview:      "Release v2",
	})
	rawCommit, _ := json.Marshal(commitOp.CardElements)
	if !strings.Contains(string(rawCommit), `"tag":"form"`) {
		t.Fatalf("external_commit card missing comment form: %s", string(rawCommit))
	}

	supOp := BuildResolvedDecisionCardOperation(DecisionCardSpec{
		GatewayID:  "gw-lead",
		ChatID:     "oc_chat_1",
		MessageID:  "om_old_card",
		DecisionID: "dec_old",
		Question:   "旧问题？",
	}, "已被新的决策卡取代", "system:superseded", true)
	if supOp.CardTitle != "⚪ 已被新方案取代" || supOp.CardThemeKey != "info" || strings.Contains(supOp.CardBody, "确认人") {
		t.Fatalf("unexpected superseded card rendering: %+v", supOp)
	}
}

func TestPlainGroupTextResolvesPendingDecisionWithMultiBotDedupAndBoundaries(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)
	lead.BotOpenID = "ou_bot_lead"
	if _, err := store.UpsertRole(ctx, lead); err != nil {
		t.Fatal(err)
	}
	eng.BotOpenID = "ou_bot_eng"
	if _, err := store.UpsertRole(ctx, eng); err != nil {
		t.Fatal(err)
	}

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		OnSent: NewTeamOutboxSentHook(store),
	})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	t.Cleanup(coord.CloseStatusCard)
	ingress := NewGroupIngress(coord)

	// Guard: artifact_review alone must NOT be hijacked by plain group text.
	_, err := store.CreateDecision(ctx, HumanDecision{
		ID:                "dec_rev_only",
		ProjectID:         proj.ID,
		RequestedByRoleID: lead.ID,
		DecisionKind:      "artifact_review",
		Question:          "验收测试报告",
		CardMsgID:         "om_rev_card_1",
	}, OutboxItem{
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		MsgKind:     OutboxKindCard,
		PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{DecisionID: "dec_rev_only", DecisionKind: "artifact_review", Question: "验收测试报告"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	drainTestOutbox(t, ctx, outbox)

	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_owner",
		MessageID:   "om_plain_before_block",
		Text:        "顺便帮我查一下接口耗时",
	})
	revCheck, _ := store.GetDecision(ctx, "dec_rev_only")
	if revCheck.Status != DecisionPending {
		t.Fatalf("expected artifact_review not hijacked by plain text, got %+v", revCheck)
	}

	// Guard: explicit @eng must NOT hijack a Leader's pending blocking decision.
	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID:       proj.ID,
		Title:           "语音方案选择",
		OwnerRoleID:     lead.ID,
		ThreadRootMsgID: "om_thread_root_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTaskWorkroomCardMsgID(ctx, task.ID, "om_workroom_card_1"); err != nil {
		t.Fatal(err)
	}
	dec, err := store.CreateDecision(ctx, HumanDecision{
		ID:                "dec_block_1",
		ProjectID:         proj.ID,
		TaskID:            task.ID,
		RequestedByRoleID: lead.ID,
		DecisionKind:      "decision",
		Question:          "走哪条技术路线？",
	}, OutboxItem{
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		MsgKind:     OutboxKindCard,
		PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{DecisionID: "dec_block_1", TaskID: task.ID, Question: "走哪条技术路线？", RoleID: lead.ID}),
	})
	if err != nil {
		t.Fatal(err)
	}
	drainTestOutbox(t, ctx, outbox)
	dec, _ = store.GetDecision(ctx, dec.ID)
	if dec.CardMsgID == "" {
		t.Fatal("expected card_msg_id stored after outbox drain")
	}

	// Mentioning @eng goes to eng without resolving Leader's decision.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   eng.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_owner",
		MessageID:   "om_mention_eng",
		Text:        "@Engineer 先看下本地依赖",
		Inbound:     &control.ActionInboundMeta{MentionedOpenIDs: []string{eng.BotOpenID}},
	})
	stillPending, _ := store.GetDecision(ctx, dec.ID)
	if stillPending.Status != DecisionPending {
		t.Fatalf("expected @eng message not to resolve leader decision, got %+v", stillPending)
	}

	// Replying to a workroom card must NOT hijack the pending decision.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:            control.ActionTextMessage,
		GatewayID:       lead.GatewayID,
		ChatID:          proj.ChatID,
		ActorUserID:     "ou_owner",
		MessageID:       "om_workroom_reply",
		TargetMessageID: "om_workroom_card_1",
		Text:            "任务卡里补充一条背景",
	})
	stillPending, _ = store.GetDecision(ctx, dec.ID)
	if stillPending.Status != DecisionPending {
		t.Fatalf("expected workroom reply not to resolve unrelated decision, got %+v", stillPending)
	}

	// Now human posts plain bottom-of-group text concurrently across 2 gateways with same MessageID -> resolves ONCE!
	var wg sync.WaitGroup
	for _, gwID := range []string{lead.GatewayID, eng.GatewayID, lead.GatewayID} {
		wg.Add(1)
		go func(g string) {
			defer wg.Done()
			ingress.HandleGroupAction(ctx, control.Action{
				Kind:        control.ActionTextMessage,
				GatewayID:   g,
				ChatID:      proj.ChatID,
				ActorUserID: "ou_owner",
				MessageID:   "om_human_plain_decision",
				Text:        "都不选，只走官方引擎",
			})
		}(gwID)
	}
	wg.Wait()

	resolved, err := store.GetDecision(ctx, dec.ID)
	if err != nil || resolved.Status != DecisionDecided || resolved.Decision != "都不选，只走官方引擎" {
		t.Fatalf("expected plain text to resolve pending decision, got %+v err=%v", resolved, err)
	}
	resumedTask, _ := store.GetTask(ctx, task.ID)
	if resumedTask.Status != TaskPending {
		t.Fatalf("expected waiting_human task unlocked to pending, got %+v", resumedTask)
	}

	// Ensure inbox has exactly ONE decision_resolved message for Leader (and NO duplicate plain group message from 2nd/3rd bots).
	var decInboxCount, plainDupCount int
	rows, err := store.DB().Query(`SELECT dedup_key, content FROM inbox_messages WHERE project_id = ?`, proj.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var dedup, body string
		_ = rows.Scan(&dedup, &body)
		if strings.HasPrefix(dedup, "decision_resolved:") {
			decInboxCount++
		}
		if strings.Contains(body, "都不选，只走官方引擎") && !strings.HasPrefix(dedup, "decision_resolved:") {
			plainDupCount++
		}
	}
	if decInboxCount != 1 || plainDupCount != 0 {
		t.Fatalf("expected 1 decision_resolved inbox msg and 0 duplicate fallbacks, got dec=%d dup=%d", decInboxCount, plainDupCount)
	}

	// Group message history preserved the human's answer, and outbox received UpdateCard to seal old card.
	msgs, err := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group"})
	if err != nil {
		t.Fatal(err)
	}
	foundHistory := false
	for _, m := range msgs {
		if m.Body == "都不选，只走官方引擎" {
			foundHistory = true
			break
		}
	}
	if !foundHistory {
		t.Fatalf("expected human plain decision answer recorded in #group history, got %+v", msgs)
	}

	drainTestOutbox(t, ctx, outbox)
	patchedOld := false
	for _, op := range gw.snapshotOps() {
		if op.Kind == feishu.OperationUpdateCard && op.MessageID == dec.CardMsgID && op.CardTitle == "✅ 已确认" {
			patchedOld = true
			break
		}
	}
	if !patchedOld {
		t.Fatalf("expected UpdateCard op patching old decision card %s", dec.CardMsgID)
	}
}

func TestNewProjectDecisionSupersedesOldAndBlocksSameTurnGroupMsgSend(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		OnSent: NewTeamOutboxSentHook(store),
	})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	t.Cleanup(coord.CloseStatusCard)
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	// Seed a task-scoped decision & an artifact_review that must NOT be superseded by a project-level decision.
	t1, _, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "Subtask", OwnerRoleID: eng.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateDecision(ctx, HumanDecision{
		ID: "dec_task_keep", ProjectID: proj.ID, TaskID: t1.ID, RequestedByRoleID: eng.ID, DecisionKind: "decision", Question: "Task question?", CardMsgID: "om_task_dec",
	}, OutboxItem{GatewayID: eng.GatewayID, ChatID: proj.ChatID, MsgKind: OutboxKindText, PayloadJSON: `{"text":"x"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateDecision(ctx, HumanDecision{
		ID: "dec_art_keep", ProjectID: proj.ID, RequestedByRoleID: lead.ID, DecisionKind: "artifact_review", Question: "Review?", CardMsgID: "om_art_dec",
	}, OutboxItem{GatewayID: lead.GatewayID, ChatID: proj.ChatID, MsgKind: OutboxKindText, PayloadJSON: `{"text":"x"}`}); err != nil {
		t.Fatal(err)
	}
	drainTestOutbox(t, ctx, outbox)

	// Run 1: Leader asks first project-level decision, then tries same-turn #group send -> must fail 409!
	run1, _ := store.CreateRun(ctx, AgentRun{ID: "run-dec-1", ProjectID: proj.ID, RoleID: lead.ID, Status: RunRunning})
	tok1 := coord.Tokens().Issue(RunAuth{RunID: run1.ID, ProjectID: proj.ID, RoleID: lead.ID})

	code1, resp1 := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", tok1, map[string]any{
		"question": "第一版路线怎么选？",
		"options":  []string{"A", "B"},
	})
	if code1 != http.StatusOK || !strings.Contains(resp1["nextStep"].(string), "禁止继续调用") {
		t.Fatalf("unexpected decision 1 response code=%d resp=%+v", code1, resp1)
	}
	dec1ID := resp1["decision"].(map[string]any)["id"].(string)
	drainTestOutbox(t, ctx, outbox)
	dec1AfterSend, _ := store.GetDecision(ctx, dec1ID)
	if dec1AfterSend.CardMsgID == "" {
		t.Fatal("expected dec1 CardMsgID saved")
	}

	// Same-turn #group msg send must be hard-blocked with 409 decision_already_posted!
	dupCode, dupResp := postToolJSON(t, srv.URL+"/api/team/v1/msg/send", tok1, map[string]any{
		"to":   "#group",
		"text": "补充刚才那张卡片的重复说明",
	})
	if dupCode != http.StatusConflict || dupResp["error"] != "decision_already_posted" {
		t.Fatalf("expected 409 decision_already_posted on same-turn #group send, got %d %+v", dupCode, dupResp)
	}
	// Peer DM in the same run is still permitted.
	dmCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/msg/send", tok1, map[string]any{
		"to":   "role:" + eng.ID,
		"text": "等人类确认第一版",
	})
	if dmCode != http.StatusOK {
		t.Fatalf("expected peer DM allowed after decision ask, got %d", dmCode)
	}

	// Run 2: Leader asks a newer project-level decision -> dec1 auto-superseded & card patched without inbox wakeups.
	run2, _ := store.CreateRun(ctx, AgentRun{ID: "run-dec-2", ProjectID: proj.ID, RoleID: lead.ID, Status: RunRunning})
	tok2 := coord.Tokens().Issue(RunAuth{RunID: run2.ID, ProjectID: proj.ID, RoleID: lead.ID})
	code2, resp2 := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", tok2, map[string]any{
		"question": "改用第二版路线？",
		"options":  []string{"确认开工", "暂缓"},
	})
	if code2 != http.StatusOK {
		t.Fatalf("decision 2 failed: %d %+v", code2, resp2)
	}

	dec1Sup, _ := store.GetDecision(ctx, dec1ID)
	if dec1Sup.Status != DecisionDecided || dec1Sup.DecidedBy != "system:superseded" {
		t.Fatalf("expected dec1 superseded, got %+v", dec1Sup)
	}
	decTaskKeep, _ := store.GetDecision(ctx, "dec_task_keep")
	decArtKeep, _ := store.GetDecision(ctx, "dec_art_keep")
	if decTaskKeep.Status != DecisionPending || decArtKeep.Status != DecisionPending {
		t.Fatalf("task/artifact decisions must remain pending, got task=%s art=%s", decTaskKeep.Status, decArtKeep.Status)
	}
	var inboxCount int
	_ = store.DB().QueryRow(`SELECT COUNT(*) FROM inbox_messages WHERE project_id = ? AND dedup_key = ?`, proj.ID, "decision_resolved:"+dec1ID).Scan(&inboxCount)
	if inboxCount != 0 {
		t.Fatalf("superseded decision must not enqueue resolved inbox message, got %d", inboxCount)
	}
	drainTestOutbox(t, ctx, outbox)
	patchedSup := false
	for _, op := range gw.snapshotOps() {
		if op.Kind == feishu.OperationUpdateCard && op.MessageID == dec1AfterSend.CardMsgID && op.CardTitle == "⚪ 已被新方案取代" {
			patchedSup = true
			break
		}
	}
	if !patchedSup {
		t.Fatalf("expected old project decision card %s patched as superseded", dec1AfterSend.CardMsgID)
	}

	// Run 3: Leader sends plain-text confirmation-seeking wall without decision ask -> gets confirmCardHint & formatHint.
	run3, _ := store.CreateRun(ctx, AgentRun{ID: "run-dec-3", ProjectID: proj.ID, RoleID: lead.ID, Status: RunRunning})
	tok3 := coord.Tokens().Issue(RunAuth{RunID: run3.ID, ProjectID: proj.ID, RoleID: lead.ID})
	longBody := strings.Repeat("详细计划分点内容，", 35) + "下一步我只做 G0-G4 验证，你确认开工我就拆单。"
	hintCode, hintResp := postToolJSON(t, srv.URL+"/api/team/v1/msg/send", tok3, map[string]any{
		"to":   "#group",
		"text": longBody,
	})
	if hintCode != http.StatusOK {
		t.Fatalf("expected msg send 200, got %d %+v", hintCode, hintResp)
	}
	if hintResp["confirmCardHint"] == nil || hintResp["formatHint"] == nil {
		t.Fatalf("expected confirmCardHint and formatHint on leader plain confirmation text, got %+v", hintResp)
	}
}

func drainTestOutbox(t *testing.T, ctx context.Context, outbox *OutboxWorker) {
	t.Helper()
	for {
		n, err := outbox.DrainOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}
