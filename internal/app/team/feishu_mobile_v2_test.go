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

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
)

type orderRecordingGateway struct {
	*fakeMultiBotFeishuGateway
	ordMu  sync.Mutex
	events []string
	images []feishu.IMImageSendRequest
}

func newOrderRecordingGateway() *orderRecordingGateway {
	return &orderRecordingGateway{fakeMultiBotFeishuGateway: &fakeMultiBotFeishuGateway{}}
}

func (g *orderRecordingGateway) Apply(ctx context.Context, operations []feishu.Operation) error {
	err := g.fakeMultiBotFeishuGateway.Apply(ctx, operations)
	if err != nil {
		return err
	}
	g.ordMu.Lock()
	defer g.ordMu.Unlock()
	for _, op := range operations {
		switch op.Kind {
		case feishu.OperationSendCard:
			g.events = append(g.events, "card:"+op.CardTitle)
		case feishu.OperationSendText:
			g.events = append(g.events, "text:"+op.Text)
		}
	}
	return nil
}

func (g *orderRecordingGateway) SendIMFile(ctx context.Context, req feishu.IMFileSendRequest) (feishu.IMFileSendResult, error) {
	res, err := g.fakeMultiBotFeishuGateway.SendIMFile(ctx, req)
	if err == nil {
		g.ordMu.Lock()
		g.events = append(g.events, "file:"+filepath.Base(req.Path))
		g.ordMu.Unlock()
	}
	return res, err
}

func (g *orderRecordingGateway) SendIMImage(_ context.Context, req feishu.IMImageSendRequest) (feishu.IMImageSendResult, error) {
	g.mu.Lock()
	g.seq++
	id := fmt.Sprintf("om_img_%d", g.seq)
	g.mu.Unlock()
	g.ordMu.Lock()
	g.images = append(g.images, req)
	g.events = append(g.events, "image:"+filepath.Base(req.Path))
	g.ordMu.Unlock()
	return feishu.IMImageSendResult{
		GatewayID:        req.GatewayID,
		SurfaceSessionID: req.SurfaceSessionID,
		MessageID:        id,
	}, nil
}

func (g *orderRecordingGateway) snapshotEvents() []string {
	g.ordMu.Lock()
	defer g.ordMu.Unlock()
	return append([]string(nil), g.events...)
}

func (g *orderRecordingGateway) snapshotImages() []feishu.IMImageSendRequest {
	g.ordMu.Lock()
	defer g.ordMu.Unlock()
	return append([]feishu.IMImageSendRequest(nil), g.images...)
}

type fakeDocURLResolverClient struct {
	*fakeDocClient
	resolvedURL string
}

func (f *fakeDocURLResolverClient) ResolveDocumentURL(context.Context, feishu.ProjectDocumentID) (string, error) {
	return f.resolvedURL, nil
}

func TestWorkroomMediaThreadsIntoWorkroomAndPatchUsesAuthorGateway(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)
	qa, err := store.UpsertRole(ctx, Role{
		ID: "qa", Name: "QA", Archetype: "verify-gate", ReviewerIsolation: true, Backend: "codex", GatewayID: "gw-qa",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: qa.ID, Status: MemberActive})

	gw := newOrderRecordingGateway()
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		OnSent: NewTeamOutboxSentHook(store),
	})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	t.Cleanup(coord.CloseStatusCard)
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	// Leader delegates task #1 -> initial anchor card emitted by gw-lead.
	leadRun, _ := store.CreateRun(ctx, AgentRun{ID: "run-lead-w", ProjectID: proj.ID, RoleID: lead.ID, CarrierInstanceID: "inst-l", Status: RunRunning})
	leadTok := coord.Tokens().Issue(RunAuth{RunID: leadRun.ID, ProjectID: proj.ID, RoleID: lead.ID})
	runTeamCLITest(t, srv.URL, leadTok, "delegate", "--to", eng.ID, "--title", "实现键盘 PoC", "--desc", "验证线程附件与状态同步")

	for {
		n, err := outbox.DrainOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	task1, err := store.GetTaskByRef(ctx, proj.ID, "#1")
	if err != nil || task1.WorkroomCardMsgID == "" {
		t.Fatalf("expected persisted WorkroomCardMsgID, got %+v err=%v", task1, err)
	}

	// Dev sends text + image + file into #group:#1 workroom AND updates task to review.
	engRun, _ := store.CreateRun(ctx, AgentRun{ID: "run-eng-w", ProjectID: proj.ID, RoleID: eng.ID, TaskID: task1.ID, SpecVersion: task1.SpecVersion, CarrierInstanceID: "inst-e", Status: RunRunning})
	engTok := coord.Tokens().Issue(RunAuth{RunID: engRun.ID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: task1.ID, SpecVersion: task1.SpecVersion})
	tmpDir := t.TempDir()
	imgPath := filepath.Join(tmpDir, "candidate.png")
	filePath := filepath.Join(tmpDir, "poc.tar.gz")
	_ = os.WriteFile(imgPath, []byte("pngdata"), 0o644)
	_ = os.WriteFile(filePath, []byte("targzdata"), 0o644)

	runTeamCLITest(t, srv.URL, engTok, "msg", "read", "--target", "#group:#1")
	runTeamCLITest(t, srv.URL, engTok, "msg", "send", "--to", "#group:#1", "--text", "过程中测试截图和包", "--image", imgPath, "--file", filePath)
	runTeamCLITest(t, srv.URL, engTok, "task", "update", "--id", "#1", "--status", "review", "--summary", "请验收")

	// QA marks task done.
	runTeamCLITest(t, srv.URL, leadTok, "msg", "read", "--target", "#group:#1")
	runTeamCLITest(t, srv.URL, leadTok, "task", "assign", "--task", "#1", "--to", qa.ID, "--reason", "独立验收")
	task1, _ = store.GetTask(ctx, task1.ID)
	qaRun, _ := store.CreateRun(ctx, AgentRun{ID: "run-qa-w", ProjectID: proj.ID, RoleID: qa.ID, TaskID: task1.ID, SpecVersion: task1.SpecVersion, CarrierInstanceID: "inst-q", Status: RunRunning})
	qaTok := coord.Tokens().Issue(RunAuth{RunID: qaRun.ID, ProjectID: proj.ID, RoleID: qa.ID, TaskID: task1.ID, SpecVersion: task1.SpecVersion})
	runTeamCLITest(t, srv.URL, qaTok, "task", "update", "--id", "#1", "--status", "done", "--summary", "验收通过")

	for {
		n, err := outbox.DrainOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}

	imgs := gw.snapshotImages()
	files := gw.snapshotFiles()
	if len(imgs) != 1 || !imgs[0].ReplyInThread || imgs[0].ReplyToMessageID != task1.WorkroomCardMsgID {
		t.Fatalf("expected workroom image in thread %q, got %+v", task1.WorkroomCardMsgID, imgs)
	}
	if len(files) != 1 || !files[0].ReplyInThread || files[0].ReplyToMessageID != task1.WorkroomCardMsgID {
		t.Fatalf("expected workroom file in thread %q, got %+v", task1.WorkroomCardMsgID, files)
	}

	// Every PATCH (OperationUpdateCard) on the anchor card must use gw-lead, never gw-eng or gw-qa!
	updateCount := 0
	for _, op := range gw.snapshotOps() {
		if op.Kind == feishu.OperationUpdateCard && op.MessageID == task1.WorkroomCardMsgID {
			updateCount++
			if op.GatewayID != lead.GatewayID {
				t.Fatalf("expected task anchor PATCH from original author gateway %q, got %q", lead.GatewayID, op.GatewayID)
			}
		}
	}
	if updateCount < 2 {
		t.Fatalf("expected at least 2 task anchor card PATCH operations, got %d", updateCount)
	}
}

func TestSummaryCardOrderingAndRoleTieredGuardrails(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)
	_ = store.UpdateProjectOwnerOpenID(ctx, proj.ID, "ou_boss_mobile")

	gw := newOrderRecordingGateway()
	surface := &fakeProjectSurfaceClient{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir:      t.TempDir(),
		SurfaceClient: surface,
	})
	t.Cleanup(coord.CloseStatusCard)
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	task, _, err := store.CreateTask(ctx, CreateTaskRequest{ProjectID: proj.ID, Title: "输入法 PoC", OwnerRoleID: eng.ID})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.UpdateTaskWorkroomCardMsgID(ctx, task.ID, "om_task_anchor_1")

	// 1. Non-leader --mention-owner must suppress @human, and artifact --notify routes to workroom & skips Doc Tab.
	engRun, _ := store.CreateRun(ctx, AgentRun{ID: "run-eng-g", ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: task.SpecVersion, CarrierInstanceID: "inst-e", Status: RunRunning})
	engTok := coord.Tokens().Issue(RunAuth{RunID: engRun.ID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})

	respText := runTeamCLITest(t, srv.URL, engTok, "msg", "send", "--to", "#group", "--text", "开发中间进度", "--mention-owner")
	if !strings.Contains(respText, `"mentionSuppressed":true`) {
		t.Fatalf("expected mentionSuppressed:true for non-leader, got %s", respText)
	}

	artOut := runTeamCLITest(t, srv.URL, engTok, "artifact", "publish", "--task", "#1", "--kind", "doc", "--title", "开发过程文档", "--summary", "草稿", "--url-ref", "https://feishu.cn/docx/dev1", "--notify")
	if strings.Contains(artOut, `"tabPinned"`) {
		t.Fatalf("non-leader doc publish must not touch group chat tab, got %s", artOut)
	}

	// 2. Empty text with --card returns 400.
	code, errResp := postToolJSON(t, srv.URL+"/api/team/v1/msg/send", engTok, map[string]any{
		"to":    "#group",
		"card":  true,
		"title": "✅ 缺正文",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 when --card has empty text, got %d %v", code, errResp)
	}

	// 3. Leader final summary --card + --image via stdin reads stdin AND places verified image BEFORE bottom summary card.
	leadRun, _ := store.CreateRun(ctx, AgentRun{ID: "run-lead-g", ProjectID: proj.ID, RoleID: lead.ID, CarrierInstanceID: "inst-l", Status: RunRunning})
	leadTok := coord.Tokens().Issue(RunAuth{RunID: leadRun.ID, ProjectID: proj.ID, RoleID: lead.ID})
	coord.ledger.RecordSeenForScope(proj.ID, lead.ID, "", "#group", 10)
	finalImg := filepath.Join(t.TempDir(), "verified-candidate.png")
	_ = os.WriteFile(finalImg, []byte("verified-png"), 0o644)

	var cliOut, cliErr bytes.Buffer
	env := []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + leadTok}
	err = RunCLIWithIO(ctx, []string{
		"msg", "send", "--to", "#group",
		"--card", "--title", "✅ PoC 验证完成", "--subtitle", "CLI/GUI 全部通过", "--theme", "success",
		"--mention-owner", "--image", finalImg,
	}, env, strings.NewReader("**核心结论**\n- 已验证候选词上屏\n- 无遗留 P1"), &cliOut, &cliErr)
	if err != nil {
		t.Fatalf("leader card send failed: %v stderr=%s stdout=%s", err, cliErr.String(), cliOut.String())
	}

	for {
		n, err := outbox.DrainOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}

	// Verify non-leader outputs suppressed AttentionUserID and routed artifact card into #group:#1 thread.
	ops := gw.snapshotOps()
	for _, op := range ops {
		if op.Kind == feishu.OperationSendText && strings.Contains(op.Text, "开发中间进度") && op.AttentionUserID != "" {
			t.Fatalf("expected non-leader AttentionUserID cleared, got %q", op.AttentionUserID)
		}
		if op.Kind == feishu.OperationSendCard && strings.Contains(op.CardTitle, "开发过程文档") {
			if op.AttentionUserID != "" {
				t.Fatalf("expected non-leader artifact card AttentionUserID cleared, got %q", op.AttentionUserID)
			}
			if !op.ReplyInThread || op.ReplyToMessageID != "om_task_anchor_1" {
				t.Fatalf("expected non-leader artifact card routed into workroom thread om_task_anchor_1, got replyInThread=%t to=%q", op.ReplyInThread, op.ReplyToMessageID)
			}
		}
	}

	// Verify Option A bottom-anchored order: image precedes card, and card sits at very bottom with success theme + @owner.
	events := gw.snapshotEvents()
	imgIdx, cardIdx := -1, -1
	for i, ev := range events {
		if ev == "image:verified-candidate.png" {
			imgIdx = i
		}
		if ev == "card:✅ PoC 验证完成" {
			cardIdx = i
		}
	}
	if imgIdx < 0 || cardIdx < 0 || imgIdx >= cardIdx || cardIdx != len(events)-1 {
		t.Fatalf("expected image immediately before bottom-most summary card, got events=%v", events)
	}
	lastOp := ops[len(ops)-1]
	if lastOp.Kind != feishu.OperationSendCard || lastOp.CardThemeKey != "success" ||
		lastOp.CardTitle != "✅ PoC 验证完成" || lastOp.CardSubtitle != "CLI/GUI 全部通过" ||
		lastOp.AttentionUserID != "ou_boss_mobile" || !strings.Contains(lastOp.CardBody, "已验证候选词上屏") {
		t.Fatalf("unexpected final summary card operation: %+v", lastOp)
	}
}

func TestFinalClosureAutoWakeAndTimeoutRecovery(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	t.Cleanup(coord.CloseStatusCard)
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	// 1. Completing the last open task appends 【项目终局收口提醒】 to Leader's inbox.
	task, _, _ := store.CreateTask(ctx, CreateTaskRequest{ProjectID: proj.ID, Title: "最终验收", OwnerRoleID: eng.ID})
	engRun, _ := store.CreateRun(ctx, AgentRun{ID: "run-eng-fin", ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: task.SpecVersion, CarrierInstanceID: "inst-e", Status: RunRunning})
	engTok := coord.Tokens().Issue(RunAuth{RunID: engRun.ID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})
	runTeamCLITest(t, srv.URL, engTok, "task", "update", "--id", "#1", "--status", "done", "--summary", "all pass")

	leadInbox := listTestPendingInboxForRole(t, store, proj.ID, lead.ID)
	if len(leadInbox) == 0 || !strings.Contains(leadInbox[0].Content, "项目终局收口提醒") {
		t.Fatalf("expected final closure reminder on last TaskDone, got %+v", leadInbox)
	}
	_ = store.MarkInboxDone(ctx, leadInbox[0].ID)

	// 2. If Leader exits a turn without posting a summary after latestTaskUpdatedAt, maybeNudgeLeaderFinalSummary wakes Leader once.
	leadRun, _ := store.CreateRun(ctx, AgentRun{ID: "run-lead-fin", ProjectID: proj.ID, RoleID: lead.ID, CarrierInstanceID: "inst-l", Status: RunRunning})
	coord.maybeNudgeLeaderFinalSummary(ctx, leadRun, leadRun.StartedAt)
	coord.maybeNudgeLeaderFinalSummary(ctx, leadRun, leadRun.StartedAt) // idempotent dedup
	nudges := listTestPendingInboxForRole(t, store, proj.ID, lead.ID)
	if len(nudges) != 1 || !strings.Contains(nudges[0].Content, "终局总结卡片收口提醒") {
		t.Fatalf("expected exactly 1 deduped final summary nudge, got %+v", nudges)
	}
	_ = store.MarkInboxDone(ctx, nudges[0].ID)

	// 3. Leader timeout recovery queues recovery inbox + non-mention notice; eng timeout alerts Leader.
	_ = store.UpdateProjectOwnerOpenID(ctx, proj.ID, "ou_owner_timeout")
	coord.handleRunTimeoutRecovery(ctx, AgentRun{ID: "run-to-lead", ProjectID: proj.ID, RoleID: lead.ID})
	coord.handleRunTimeoutRecovery(ctx, AgentRun{ID: "run-to-eng", ProjectID: proj.ID, RoleID: eng.ID, TaskID: task.ID})

	timeoutMsgs := listTestPendingInboxForRole(t, store, proj.ID, lead.ID)
	if len(timeoutMsgs) != 2 {
		t.Fatalf("expected 2 timeout recovery/alert inbox items for leader, got %+v", timeoutMsgs)
	}
	for {
		n, err := outbox.DrainOnce(ctx)
		if err != nil || n == 0 {
			break
		}
	}
	ops := gw.snapshotOps()
	if len(ops) == 0 || ops[0].AttentionUserID != "" {
		t.Fatalf("expected non-mention timeout notice, got %+v", ops)
	}
}

func TestPublishDocBackfillsExternalURLAndV2StandingPrompt(t *testing.T) {
	ctx := context.Background()
	dResolved := newFeishuDocDelivererClient(func(string) (projectDocumentClient, error) {
		return &fakeDocURLResolverClient{
			fakeDocClient: &fakeDocClient{},
			resolvedURL:   "https://mytenant.feishu.cn/docx/doc_new",
		}, nil
	})
	res1, err := dResolved.PublishDoc(ctx, DocPublishRequest{GatewayID: "gw-lead", Title: "Plan", Content: "Body"})
	if err != nil || res1.ExternalURL != "https://mytenant.feishu.cn/docx/doc_new" {
		t.Fatalf("expected resolved tenant URL, got %+v err=%v", res1, err)
	}

	dFallback := newFeishuDocDelivererClient(func(string) (projectDocumentClient, error) {
		return &fakeDocClient{}, nil
	})
	res2, err := dFallback.PublishDoc(ctx, DocPublishRequest{GatewayID: "gw-lead", Title: "Plan", Content: "Body"})
	if err != nil || res2.ExternalURL != "https://feishu.cn/docx/doc_new" {
		t.Fatalf("expected fallback feishu.cn/docx URL, got %+v err=%v", res2, err)
	}

	proj := Project{ID: "p1", Name: "Mobile", ChatID: "oc_1", LeaderRoleID: "lead"}
	lead := Role{ID: "lead", Name: "负责人", Archetype: "pa-coordinator", IsLeader: true, Backend: "codex"}
	eng := Role{ID: "eng", Name: "开发", Archetype: "operator", Backend: "codex"}
	prompt := BuildStandingPrompt(proj, lead, []RosterMemberInfo{{Role: lead}, {Role: eng}}, "/tmp/lead")
	for _, want := range []string{"过程全进话题", "派活即交棒", "--card", "--theme success"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected updated SOP fragment %q in standing prompt:\n%s", want, prompt)
		}
	}
}

func listTestPendingInboxForRole(t *testing.T, store *Store, projectID, roleID string) []InboxMessage {
	t.Helper()
	rows, err := store.DB().Query(`
		SELECT id, project_id, task_id, target_role_id, from_actor, content
		FROM inbox_messages
		WHERE project_id = ? AND target_role_id = ? AND status = 'pending'
		ORDER BY rowid ASC
	`, projectID, roleID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []InboxMessage
	for rows.Next() {
		var m InboxMessage
		if err := rows.Scan(&m.ID, &m.ProjectID, &m.TaskID, &m.TargetRoleID, &m.FromActor, &m.Content); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
