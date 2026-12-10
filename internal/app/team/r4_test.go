package team

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
)

func TestArtifactDeliveryCardAndReviewCallback(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "Lead", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "Eng", Backend: "codex", GatewayID: "gw-eng"})
	proj, _ := store.CreateProject(ctx, Project{Name: "CardProj", ChatID: "oc_card_1", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})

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
		ProjectID: proj.ID, Title: "OAuth2 Spec", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	tok := rt.launches[0].ToolToken
	rt.mu.Unlock()

	code, resp := postToolJSON(t, srv.URL+"/api/team/v1/artifact/publish", tok, map[string]any{
		"task_id":      task.ID,
		"kind":         "doc",
		"title":        "OAuth2 接入方案",
		"summary":      "已完成签名与回调时序设计",
		"doc_token":    "dox_123",
		"external_url": "https://example.feishu.cn/docx/dox_123",
		"notify":       true,
	})
	if code != http.StatusOK {
		t.Fatalf("artifact publish status=%d resp=%v", code, resp)
	}
	if decisionID, _ := resp["decisionId"].(string); decisionID != "" {
		t.Fatalf("artifact publish --notify must NOT auto-create artifact_review HumanDecision, got %q", decisionID)
	}

	// Task must stay running and zero pending HumanDecision should be created.
	curTask, err := store.GetTask(ctx, task.ID)
	if err != nil || curTask.Status != TaskRunning {
		t.Fatalf("artifact card must not block task, got status=%s err=%v", curTask.Status, err)
	}
	if pending, _ := store.ListPendingDecisions(ctx, proj.ID); len(pending) != 0 {
		t.Fatalf("expected zero pending decisions after artifact publish, got %+v", pending)
	}

	waitForCondition(t, 2*time.Second, "read-only artifact notification card delivered", func() bool {
		for _, op := range gw.snapshotOps() {
			if op.Kind == feishu.OperationSendCard &&
				strings.Contains(op.CardTitle, "OAuth2 接入方案") &&
				strings.Contains(op.CardTitle, "(v1)") &&
				strings.Contains(op.CardBody, "https://example.feishu.cn/docx/dox_123") &&
				len(op.CardElements) == 0 {
				return true
			}
		}
		return false
	})

	// Explicit decision ask --kind artifact_review (issued by Leader) still supports card button callbacks for backwards compatibility.
	leadRun, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: lead.ID})
	leadTok := coord.tokens.Issue(RunAuth{RunID: leadRun.ID, ProjectID: proj.ID, RoleID: lead.ID})
	expCode, expResp := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", leadTok, map[string]any{
		"kind":     "artifact_review",
		"question": "交付物验收：OAuth2 接入方案 (v1)",
	})
	if expCode != http.StatusOK {
		t.Fatalf("explicit artifact_review decision ask failed: %d %+v", expCode, expResp)
	}
	expDec := expResp["decision"].(map[string]any)
	decisionID, _ := expDec["id"].(string)
	ingress := NewGroupIngress(coord)
	res := ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTeamDecision,
		GatewayID:   "gw-lead",
		ChatID:      proj.ChatID,
		ActorUserID: "ou_human",
		TeamDecision: &control.ActionTeamDecisionResponse{
			DecisionID: decisionID,
			OptionID:   "验收通过",
		},
	})
	if res == nil || res.ReplaceCurrentCard == nil || !strings.Contains(res.ReplaceCurrentCard.CardBody, "验收通过") {
		t.Fatalf("expected card replacement on review callback, got %+v", res)
	}
	dec, err := store.GetDecision(ctx, decisionID)
	if err != nil || dec.Status != DecisionDecided || dec.Decision != "验收通过" {
		t.Fatalf("unexpected resolved artifact review: %+v err=%v", dec, err)
	}
}

func TestTasksDashboardSlashCommand(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "统筹官", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "工程师", Backend: "codex", GatewayID: "gw-eng"})
	proj, _ := store.CreateProject(ctx, Project{Name: "DashProj", ChatID: "oc_dash_1", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})

	t1, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "开发登录接口", OwnerRoleID: eng.ID})
	_, _ = store.UpdateTaskStatus(ctx, t1.ID, TaskRunning, "")
	t2, _, _ := store.CreateTask(ctx, CreateTaskRequest{ProjectID: proj.ID, Title: "性能压测", OwnerRoleID: lead.ID})
	_, _ = store.UpdateTaskStatus(ctx, t2.ID, TaskDone, "p99=18ms")

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{PollInterval: 10 * time.Millisecond})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	ingress := NewGroupIngress(coord)
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-lead",
		ChatID:      proj.ChatID,
		ActorUserID: "ou_human",
		MessageID:   "om_tasks_cmd",
		Text:        "/tasks",
	})

	waitForCondition(t, 2*time.Second, "/tasks dashboard card delivered", func() bool {
		for _, op := range gw.snapshotOps() {
			if op.Kind == feishu.OperationSendCard &&
				strings.Contains(op.CardTitle, "项目任务看板") &&
				strings.Contains(op.CardBody, "开发登录接口") &&
				strings.Contains(op.CardBody, "性能压测") {
				return true
			}
		}
		return false
	})
}

type fakeDocClient struct {
	blocks     []*larkdocx.Block
	listErr    error
	updateReqs []feishu.ProjectUpdateDocumentBlocksRequest
	appendReqs []feishu.ProjectAppendDocumentBlocksRequest
}

func (f *fakeDocClient) CreateWikiNode(context.Context, feishu.ProjectCreateWikiNodeRequest) (feishu.ProjectWikiNode, error) {
	return feishu.ProjectWikiNode{}, nil
}

func (f *fakeDocClient) CreateDocument(context.Context, feishu.ProjectCreateDocumentRequest) (feishu.ProjectDocumentMetadata, error) {
	return feishu.ProjectDocumentMetadata{DocumentID: "doc_new"}, nil
}

func (f *fakeDocClient) ListDocumentBlocksPage(_ context.Context, _ feishu.ProjectDocumentBlocksRequest) (feishu.ProjectDocumentBlocksPage, error) {
	if f.listErr != nil {
		return feishu.ProjectDocumentBlocksPage{}, f.listErr
	}
	return feishu.ProjectDocumentBlocksPage{Blocks: f.blocks, HasMore: false}, nil
}

func (f *fakeDocClient) UpdateDocumentBlocks(_ context.Context, req feishu.ProjectUpdateDocumentBlocksRequest) (feishu.ProjectDocumentBlocksMutation, error) {
	f.updateReqs = append(f.updateReqs, req)
	rev := 2
	return feishu.ProjectDocumentBlocksMutation{DocumentID: req.DocumentID, RevisionID: &rev}, nil
}

func (f *fakeDocClient) AppendDocumentBlocks(_ context.Context, req feishu.ProjectAppendDocumentBlocksRequest) (feishu.ProjectDocumentBlocksMutation, error) {
	f.appendReqs = append(f.appendReqs, req)
	rev := 3
	return feishu.ProjectDocumentBlocksMutation{DocumentID: req.DocumentID, RevisionID: &rev}, nil
}

func TestInPlaceFeishuDocBlockUpdateAndFallback(t *testing.T) {
	ctx := context.Background()
	pageType := 1
	textType := 2
	rootID := "dox_existing"
	blk1 := "blk_1"
	blk2 := "blk_2"

	// Case 1: 2 existing text blocks + 3 new paragraphs -> updates 2 in place & appends 1 extra.
	fc := &fakeDocClient{
		blocks: []*larkdocx.Block{
			{BlockId: &rootID, BlockType: &pageType},
			{BlockId: &blk1, BlockType: &textType},
			{BlockId: &blk2, BlockType: &textType},
		},
	}
	deliverer := newFeishuDocDelivererClient(func(string) (projectDocumentClient, error) { return fc, nil })
	res, err := deliverer.PublishDoc(ctx, DocPublishRequest{
		GatewayID:        "gw-1",
		ExistingDocToken: "dox_existing",
		Title:            "Spec",
		Content:          "第一段\n\n第二段\n\n第三段",
	})
	if err != nil || res.DocToken != "dox_existing" {
		t.Fatalf("PublishDoc = (%+v, %v)", res, err)
	}
	if len(fc.updateReqs) != 1 || len(fc.updateReqs[0].Requests) != 2 {
		t.Fatalf("expected 1 in-place batch update of 2 blocks, got %+v", fc.updateReqs)
	}
	if len(fc.appendReqs) != 1 || len(fc.appendReqs[0].Blocks) != 1 {
		t.Fatalf("expected 1 append of the 3rd extra paragraph, got %+v", fc.appendReqs)
	}

	// Case 2: 2 existing text blocks + 1 shorter paragraph -> clears trailing block to empty string.
	fc.updateReqs = nil
	fc.appendReqs = nil
	_, err = deliverer.PublishDoc(ctx, DocPublishRequest{
		GatewayID:        "gw-1",
		ExistingDocToken: "dox_existing",
		Title:            "Spec",
		Content:          "精简版唯一段落",
	})
	if err != nil {
		t.Fatalf("PublishDoc shorter: %v", err)
	}
	if len(fc.updateReqs) != 1 || len(fc.updateReqs[0].Requests) != 2 {
		t.Fatalf("expected 2 block updates (1 set + 1 cleared), got %+v", fc.updateReqs)
	}
	if gotCleared := *fc.updateReqs[0].Requests[1].UpdateTextElements.Elements[0].TextRun.Content; gotCleared != "" {
		t.Fatalf("expected surplus block cleared, got %q", gotCleared)
	}
	if len(fc.appendReqs) != 0 {
		t.Fatalf("expected 0 appends when doc shrunk, got %+v", fc.appendReqs)
	}

	// Case 3: List error falls back to AppendDocumentBlocks with version separator.
	fc.updateReqs = nil
	fc.appendReqs = nil
	fc.listErr = errors.New("permission denied")
	_, err = deliverer.PublishDoc(ctx, DocPublishRequest{
		GatewayID:        "gw-1",
		ExistingDocToken: "dox_existing",
		Title:            "Spec",
		Content:          "回退内容",
	})
	if err != nil {
		t.Fatalf("PublishDoc fallback: %v", err)
	}
	if len(fc.appendReqs) != 1 || len(fc.appendReqs[0].Blocks) != 2 {
		t.Fatalf("expected fallback append with separator + content, got %+v", fc.appendReqs)
	}
}

func TestFeishuDocDeliveryBatchesOverFiftyBlocks(t *testing.T) {
	ctx := context.Background()
	paras := make([]string, 125)
	for i := range paras {
		paras[i] = fmt.Sprintf("段落 %d 内容", i+1)
	}
	longContent := strings.Join(paras, "\n\n")

	fc := &fakeDocClient{}
	deliverer := newFeishuDocDelivererClient(func(string) (projectDocumentClient, error) { return fc, nil })
	res, err := deliverer.PublishDoc(ctx, DocPublishRequest{
		GatewayID: "gw-1",
		Title:     "LargeDoc",
		Content:   longContent,
	})
	if err != nil || res.DocToken == "" {
		t.Fatalf("PublishDoc large doc failed: res=%+v err=%v", res, err)
	}
	if len(fc.appendReqs) != 3 {
		t.Fatalf("expected 3 batched AppendDocumentBlocks calls for 125 paragraphs, got %d", len(fc.appendReqs))
	}
	if len(fc.appendReqs[0].Blocks) != 50 || len(fc.appendReqs[1].Blocks) != 50 || len(fc.appendReqs[2].Blocks) != 25 {
		t.Fatalf("unexpected batch sizes: %d, %d, %d", len(fc.appendReqs[0].Blocks), len(fc.appendReqs[1].Blocks), len(fc.appendReqs[2].Blocks))
	}

	textType := 2
	fc2 := &fakeDocClient{}
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("blk_%d", i)
		fc2.blocks = append(fc2.blocks, &larkdocx.Block{BlockId: &id, BlockType: &textType})
	}
	deliverer2 := newFeishuDocDelivererClient(func(string) (projectDocumentClient, error) { return fc2, nil })
	if _, err := deliverer2.PublishDoc(ctx, DocPublishRequest{
		GatewayID:        "gw-1",
		ExistingDocToken: "dox_big",
		Title:            "LargeDoc",
		Content:          strings.Join(paras[:120], "\n\n"),
	}); err != nil {
		t.Fatalf("PublishDoc existing large doc failed: %v", err)
	}
	if len(fc2.updateReqs) != 2 || len(fc2.updateReqs[0].Requests) != 50 || len(fc2.updateReqs[1].Requests) != 10 {
		t.Fatalf("expected 2 batched UpdateDocumentBlocks (50, 10), got %d calls", len(fc2.updateReqs))
	}
	if len(fc2.appendReqs) != 2 || len(fc2.appendReqs[0].Blocks) != 50 || len(fc2.appendReqs[1].Blocks) != 10 {
		t.Fatalf("expected 2 batched AppendDocumentBlocks (50, 10), got %d calls", len(fc2.appendReqs))
	}
}

func TestSendIntentTypingReactionLifecycle(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "Lead", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	proj, _ := store.CreateProject(ctx, Project{Name: "ReactProj", ChatID: "oc_react_1", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})

	gw := &fakeMultiBotFeishuGateway{}
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:       t.TempDir(),
		ReactionClient: gw,
	})

	_, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "react:1",
		ProjectID:    proj.ID,
		TargetRoleID: lead.ID,
		FromActor:    "user:ou_u1",
		SourceMsgID:  "om_user_intent_1",
		Content:      "帮忙查下线上报错",
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce = (%d, %v)", n, err)
	}
	rt.mu.Lock()
	runID := rt.launches[0].RunID
	rt.mu.Unlock()

	if target, ok := DetectSendIntentCommand(`teamctl task reply --to "#group:#2" --text hi`); !ok || target != "#group:#2" {
		t.Fatalf("DetectSendIntentCommand = (%q, %v)", target, ok)
	}

	// Repeated send intent commands must add reaction only once per run.
	coord.NotifySendIntent(ctx, runID, `teamctl msg send --to #group --text "hello"`)
	coord.NotifySendIntent(ctx, runID, `teamctl msg send --to #group --text "hello2"`)

	ops := gw.snapshotOps()
	addCount := 0
	for _, op := range ops {
		if op.Kind == feishu.OperationAddReaction && op.MessageID == "om_user_intent_1" && op.EmojiType == "OneSecond" {
			addCount++
		}
	}
	if addCount != 1 {
		t.Fatalf("expected exactly 1 AddReaction op, got %d (%+v)", addCount, ops)
	}

	coord.RecordRunActivity(runID, true, false)
	if err := coord.HandleCarrierTurnCompleted(ctx, runID, "sess-r4-1", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}
	opsAfter := gw.snapshotOps()
	removeCount := 0
	for _, op := range opsAfter {
		if op.Kind == feishu.OperationRemoveReaction && op.MessageID == "om_user_intent_1" && op.EmojiType == "OneSecond" {
			removeCount++
		}
	}
	if removeCount != 1 {
		t.Fatalf("expected 1 RemoveReaction on turn completion, got %d", removeCount)
	}
}

type fakeSideAskExecutor struct {
	gotReqs []SideAskRequest
	reply   string
}

func (f *fakeSideAskExecutor) RunReadOnlySideAsk(_ context.Context, req SideAskRequest) (string, error) {
	f.gotReqs = append(f.gotReqs, req)
	return f.reply, nil
}

func TestSideAskBusySnapshot(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "Lead", IsLeader: true, Backend: "claude", GatewayID: "gw-lead", BotOpenID: "ou_lead"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "Eng", Backend: "codex", GatewayID: "gw-eng", BotOpenID: "ou_eng"})
	proj, _ := store.CreateProject(ctx, Project{Name: "AskProj", ChatID: "oc_ask_1", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive, NativeSessionID: "claude-sess-main"})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{PollInterval: 10 * time.Millisecond})
	sideExec := &fakeSideAskExecutor{reply: "当前正在按 OAuth2 RFC6749 实现 token refresh 端点。"}
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:        t.TempDir(),
		SideAskExecutor: sideExec,
	})
	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	task, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "Token 刷新", OwnerRoleID: eng.ID})
	_, _ = coord.DispatchOnce(ctx)
	_, _, _ = store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group:#1", SenderType: "agent", SenderID: eng.ID, SenderName: eng.Name, Body: "已写好 refresh unit tests", TaskID: task.ID,
	})

	ingress := NewGroupIngress(coord)

	// 1. /ask eng (Tier-1 zero-LLM snapshot without stopping active eng run)
	ingress.HandleGroupAction(ctx, control.Action{
		Kind: control.ActionTextMessage, GatewayID: "gw-lead", ChatID: proj.ChatID, ActorUserID: "ou_u1", MessageID: "om_ask_1", Text: "/ask eng 到哪一步了？",
	})
	waitForCondition(t, 2*time.Second, "Tier-1 /ask snapshot delivered", func() bool {
		for _, op := range gw.snapshotOps() {
			if strings.Contains(op.Text, "正在执行中") && strings.Contains(op.Text, "Token 刷新") && strings.Contains(op.Text, "已写好 refresh unit tests") {
				return true
			}
		}
		return false
	})

	// 2. /ask leader (Tier-2 Claude read-only fork)
	ingress.HandleGroupAction(ctx, control.Action{
		Kind: control.ActionTextMessage, GatewayID: "gw-lead", ChatID: proj.ChatID, ActorUserID: "ou_u1", MessageID: "om_ask_2", Text: "/ask leader 他们在用什么标准实现？",
	})
	waitForCondition(t, 2*time.Second, "Tier-2 /ask fork answer delivered", func() bool {
		for _, op := range gw.snapshotOps() {
			if strings.Contains(op.Text, "只读快速回答") && strings.Contains(op.Text, "RFC6749") {
				return true
			}
		}
		return false
	})
	if len(sideExec.gotReqs) != 1 || sideExec.gotReqs[0].SessionID != "claude-sess-main" {
		t.Fatalf("expected Tier-2 side ask request against claude-sess-main, got %+v", sideExec.gotReqs)
	}

	// 3. Busy @mention still enqueues message AND emits immediate busy ack!
	ingress.HandleGroupAction(ctx, control.Action{
		Kind: control.ActionTextMessage, GatewayID: "gw-eng", ChatID: proj.ChatID, ActorUserID: "ou_u1", MessageID: "om_busy_mention", Text: "@Eng 记得加上过期时间检查",
		Inbound: &control.ActionInboundMeta{MentionedOpenIDs: []string{"ou_eng"}},
	})
	waitForCondition(t, 2*time.Second, "busy @mention ack delivered", func() bool {
		for _, op := range gw.snapshotOps() {
			if strings.Contains(op.Text, "正在执行当前任务，你的消息已入队") {
				return true
			}
		}
		return false
	})
}

func TestExternalCommitCardZeroSendGate(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	lead, _ := store.UpsertRole(ctx, Role{ID: "leader", Name: "Lead", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "Eng", Backend: "codex", GatewayID: "gw-eng"})
	proj, _ := store.CreateProject(ctx, Project{Name: "CommitProj", ChatID: "oc_commit_1", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})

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

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "Send release mail", OwnerRoleID: eng.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	leadRun, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: lead.ID})
	leadTok := coord.tokens.Issue(RunAuth{RunID: leadRun.ID, ProjectID: proj.ID, RoleID: lead.ID})
	_ = rt.launches[0].ToolToken

	var outBuf, errBuf bytes.Buffer
	cliEnv := []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + leadTok}
	if err := RunCLIWithIO(ctx, []string{
		"commit", "request",
		"--task", task.ID,
		"--question", "确认对外发送发布通告邮件？",
		"--preview", "To: users@example.com\nSubject: Release v2.0",
	}, cliEnv, strings.NewReader(""), &outBuf, &errBuf); err != nil {
		t.Fatalf("commit request CLI failed: %v stderr=%s", err, errBuf.String())
	}

	// Task must enter TaskWaitingHuman and send=0 preview card must appear.
	waitingTask, err := store.GetTask(ctx, task.ID)
	if err != nil || waitingTask.Status != TaskWaitingHuman {
		t.Fatalf("expected TaskWaitingHuman before commit approval, got %+v err=%v", waitingTask, err)
	}

	var decID string
	waitForCondition(t, 2*time.Second, "external commit card delivered", func() bool {
		for _, op := range gw.snapshotOps() {
			if op.Kind == feishu.OperationSendCard &&
				op.CardThemeKey == "warn" &&
				strings.Contains(op.CardBody, "Release v2.0") &&
				strings.Contains(op.CardBody, "sent=0") {
				if len(op.CardElements) > 0 {
					if acts, ok := op.CardElements[0]["actions"].([]map[string]any); ok && len(acts) >= 1 {
						if behaviors, ok := acts[0]["behaviors"].([]map[string]any); ok && len(behaviors) > 0 {
							if val, ok := behaviors[0]["value"].(map[string]any); ok {
								decID, _ = val[frontstagecontract.CardActionPayloadKeyDecisionID].(string)
							}
						}
					}
				}
				return true
			}
		}
		return false
	})
	if decID == "" {
		decs, _ := store.ListPendingDecisions(ctx, proj.ID)
		if len(decs) > 0 {
			decID = decs[0].ID
		}
	}
	if decID == "" {
		t.Fatal("expected persisted decisionId on external_commit card")
	}
	res := NewGroupIngress(coord).HandleGroupAction(ctx, control.Action{
		Kind: control.ActionTeamDecision, GatewayID: "gw-eng", ChatID: proj.ChatID, ActorUserID: "ou_human",
		TeamDecision: &control.ActionTeamDecisionResponse{DecisionID: decID, OptionID: "确认执行"},
	})
	if res == nil || res.ReplaceCurrentCard == nil {
		t.Fatalf("expected resolved commit card replacement, got %+v", res)
	}
	resumedTask, err := store.GetTask(ctx, task.ID)
	if err != nil || resumedTask.Status != TaskPending {
		t.Fatalf("expected task returned to TaskPending after approval, got %+v err=%v", resumedTask, err)
	}
}
