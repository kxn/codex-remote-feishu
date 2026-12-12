package team

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type fakeMediaFeishuGateway struct {
	*fakeMultiBotFeishuGateway
	images []feishu.IMImageSendRequest
}

func (f *fakeMediaFeishuGateway) SendIMImage(_ context.Context, req feishu.IMImageSendRequest) (feishu.IMImageSendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	f.images = append(f.images, req)
	return feishu.IMImageSendResult{
		GatewayID:        req.GatewayID,
		SurfaceSessionID: req.SurfaceSessionID,
		MessageID:        "om_img_" + string(rune('0'+f.seq)),
	}, nil
}

func (f *fakeMediaFeishuGateway) snapshotImages() []feishu.IMImageSendRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]feishu.IMImageSendRequest(nil), f.images...)
}

func runTeamCLITest(t *testing.T, srvURL, tok string, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	env := []string{
		"TEAMCTL_URL=" + srvURL,
		"TEAMCTL_TOKEN=" + tok,
	}
	if err := RunCLI(context.Background(), args, env, &stdout, &stderr); err != nil {
		t.Fatalf("RunCLI(%v) failed: %v stderr=%s stdout=%s", args, err, stderr.String(), stdout.String())
	}
	return stdout.String()
}

func TestStandingPromptHashStabilityIgnoresBusyChurn(t *testing.T) {
	proj := Project{ID: "proj-1", Name: "StableProj", ChatID: "oc_stable_1"}
	eng := Role{ID: "eng", Name: "Eng", Backend: "codex", Responsibilities: "Build backend"}
	lead := Role{ID: "lead", Name: "Lead", IsLeader: true, Backend: "codex"}

	idleRoster := []RosterMemberInfo{
		{Role: lead, MemberStatus: MemberActive, ActiveBusy: false},
		{Role: eng, MemberStatus: MemberActive, ActiveBusy: false},
	}
	busyRoster := []RosterMemberInfo{
		{Role: lead, MemberStatus: MemberActive, ActiveBusy: true},
		{Role: eng, MemberStatus: MemberActive, ActiveBusy: true},
	}

	dIdle := BuildStandingPromptDigest(proj, eng, idleRoster, nil, "/tmp/home-eng", "")
	dBusy := BuildStandingPromptDigest(proj, eng, busyRoster, nil, "/tmp/home-eng", "")
	if dIdle.FullPrompt != dBusy.FullPrompt || dIdle.FullHash != dBusy.FullHash {
		t.Fatalf("stable standing prompt/hash changed across busy flip:\nidleHash=%s busyHash=%s", dIdle.FullHash, dBusy.FullHash)
	}
	if !strings.Contains(dIdle.FullPrompt, "[--image <path>] [--file <path>]") {
		t.Fatalf("expected Section 4 to document --image and --file flags, got:\n%s", dIdle.FullPrompt)
	}
}

func TestShortTaskRefSupportedAcrossCommandsAndTools(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		PollInterval: 10 * time.Millisecond,
		OnSent:       NewTeamOutboxSentHook(store),
	})
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:     t.TempDir(),
		StopTimeout:  10 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "ShortRef Task", Description: "v1", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	tok := rt.launches[0].ToolToken

	// CLI calls with #1 shorthand across artifact publish, decision ask, commit request.
	runTeamCLITest(t, srv.URL, tok, "artifact", "publish", "--task", "#1", "--kind", "report", "--title", "Perf Report", "--summary", "all green")
	arts, err := store.ListArtifacts(ctx, proj.ID, task.ID)
	if err != nil || len(arts) != 1 || arts[0].TaskID != task.ID {
		t.Fatalf("artifact publish --task #1 failed to bind task ID: arts=%+v err=%v", arts, err)
	}

	leadRun, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: lead.ID})
	leadTok := coord.tokens.Issue(RunAuth{RunID: leadRun.ID, ProjectID: proj.ID, RoleID: lead.ID})
	decOut := runTeamCLITest(t, srv.URL, leadTok, "decision", "ask", "--task", "#1", "--question", "Ship now?", "--option", "Yes", "--option", "No")
	if !strings.Contains(decOut, `"ok":true`) {
		t.Fatalf("decision ask --task #1 failed: %s", decOut)
	}
	commitOut := runTeamCLITest(t, srv.URL, leadTok, "commit", "request", "--task", "#1", "--question", "Push tag?", "--preview", "git push origin v1")
	if !strings.Contains(commitOut, `"ok":true`) {
		t.Fatalf("commit request --task #1 failed: %s", commitOut)
	}
	decisions, err := store.ListPendingDecisions(ctx, proj.ID)
	if err != nil || len(decisions) != 2 {
		t.Fatalf("expected 2 pending decisions bound to #1, got len=%d err=%v", len(decisions), err)
	}
	for _, d := range decisions {
		if d.TaskID != task.ID {
			t.Fatalf("expected decision %s linked to task %s, got %q", d.ID, task.ID, d.TaskID)
		}
	}

	// Feishu ingress /update #1 and /stop #1.
	ingress := NewGroupIngress(coord)
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_human",
		MessageID:   "om_upd_1",
		Text:        "/update #1 补充支持边界超时测试",
	})
	updated, err := store.GetTask(ctx, task.ID)
	if err != nil || updated.SpecVersion != 2 || !strings.Contains(updated.Description, "边界超时测试") {
		t.Fatalf("/update #1 did not update task spec: task=%+v err=%v", updated, err)
	}

	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_human",
		MessageID:   "om_stop_1",
		Text:        "/stop #1",
	})
	canceled, err := store.GetTask(ctx, task.ID)
	if err != nil || canceled.Status != TaskCanceled {
		t.Fatalf("/stop #1 did not cancel task: task=%+v err=%v", canceled, err)
	}
}

func TestInboxCheckMentionsViewFilter(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)

	_, _, err := store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "human", SenderID: "ou_u1", Body: "普通群广播没有点名",
	})
	if err != nil {
		t.Fatal(err)
	}
	mMention, _, err := store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "agent", SenderID: lead.ID, SenderName: lead.Name, Body: "请 @eng 检查回归日志",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group:topic1", SenderType: "human", SenderID: "ou_u2", Body: "无关子话题讨论",
	})
	if err != nil {
		t.Fatal(err)
	}

	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	run, err := store.CreateRun(ctx, AgentRun{ID: "run-ic-1", ProjectID: proj.ID, RoleID: eng.ID, CarrierInstanceID: "inst-ic", Status: RunRunning})
	if err != nil {
		t.Fatal(err)
	}
	tok := coord.Tokens().Issue(RunAuth{RunID: run.ID, ProjectID: proj.ID, RoleID: eng.ID})

	allRaw := runTeamCLITest(t, srv.URL, tok, "inbox", "check", "--view", "all")
	var allResp struct {
		OK     bool                  `json:"ok"`
		View   string                `json:"view"`
		Unread []UnreadTargetSummary `json:"unread"`
	}
	if err := json.Unmarshal([]byte(allRaw), &allResp); err != nil || !allResp.OK || len(allResp.Unread) != 2 {
		t.Fatalf("unexpected --view all output: raw=%s err=%v", allRaw, err)
	}

	mentionsRaw := runTeamCLITest(t, srv.URL, tok, "inbox", "check", "--view", "mentions")
	var mResp struct {
		OK     bool                  `json:"ok"`
		View   string                `json:"view"`
		Unread []UnreadTargetSummary `json:"unread"`
	}
	if err := json.Unmarshal([]byte(mentionsRaw), &mResp); err != nil {
		t.Fatal(err)
	}
	if mResp.View != "mentions" || len(mResp.Unread) != 1 || mResp.Unread[0].Target != "#group" || mResp.Unread[0].UnreadCount != 1 || mResp.Unread[0].LatestShortID != mMention.ShortID {
		t.Fatalf("unexpected --view mentions output: %+v raw=%s", mResp, mentionsRaw)
	}

	var stdout, stderr bytes.Buffer
	if err := RunCLI(ctx, []string{"inbox", "check", "--view", "bogus"}, []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + tok}, &stdout, &stderr); err == nil {
		t.Fatalf("expected error for invalid --view bogus")
	}
}

func TestInboundRichTextPostScreenshotsAndQuotedContext(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, _ := seedTestProject(t, store)
	lead.BotOpenID = "ou_bot_lead"
	if _, err := store.UpsertRole(ctx, lead); err != nil {
		t.Fatal(err)
	}

	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{})
	ingress := NewGroupIngress(coord)

	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_u1",
		MessageID:   "om_post_rich_1",
		Text:        "@Tech Lead 请看富文本截图与报错",
		Inputs: []agentproto.Input{
			{Type: agentproto.InputLocalImage, Path: "/tmp/shot1.png", MIMEType: "image/png"},
			{Type: agentproto.InputRemoteImage, URL: "https://img.example/2.png", MIMEType: "image/jpeg"},
			{Type: agentproto.InputText, Text: "引用原文: connection timeout after 5s"},
		},
		Files: []control.ActionFileAttachment{
			{LocalPath: "/tmp/trace.log", FileName: "trace.log"},
		},
		Inbound: &control.ActionInboundMeta{
			MentionedOpenIDs: []string{"ou_bot_lead"},
		},
	})

	msgs, err := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Limit: 10})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("expected 1 saved TeamMessage, got len=%d err=%v", len(msgs), err)
	}
	if !strings.Contains(msgs[0].Body, "[引用上下文]") || !strings.Contains(msgs[0].Body, "connection timeout after 5s") {
		t.Fatalf("expected quoted context in message body, got %q", msgs[0].Body)
	}
	for _, want := range []string{"/tmp/shot1.png", "https://img.example/2.png", "/tmp/trace.log"} {
		if !strings.Contains(msgs[0].AttachmentsJSON, want) {
			t.Fatalf("expected %q in TeamMessage.AttachmentsJSON, got %s", want, msgs[0].AttachmentsJSON)
		}
	}
	inboxItem, err := store.ClaimNextInbox(ctx, time.Now().UTC())
	if err != nil || inboxItem == nil {
		t.Fatalf("expected queued inbox item for leader, got item=%v err=%v", inboxItem, err)
	}
	if !strings.Contains(inboxItem.AttachmentsJSON, "/tmp/shot1.png") || !strings.Contains(inboxItem.AttachmentsJSON, "/tmp/trace.log") {
		t.Fatalf("expected attachments copied to InboxMessage, got %s", inboxItem.AttachmentsJSON)
	}
}

func TestPausedProjectNoticeAndResumeDelivery(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, _ := seedTestProject(t, store)

	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		PollInterval: 10 * time.Millisecond,
	})
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:     t.TempDir(),
		StopTimeout:  10 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
	})
	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	ingress := NewGroupIngress(coord)
	ingress.HandleGroupAction(ctx, control.Action{
		Kind: control.ActionTextMessage, GatewayID: lead.GatewayID, ChatID: proj.ChatID,
		ActorUserID: "ou_human", MessageID: "om_pause_1", Text: "/pause",
	})

	ingress.HandleGroupAction(ctx, control.Action{
		Kind: control.ActionTextMessage, GatewayID: lead.GatewayID, ChatID: proj.ChatID,
		ActorUserID: "ou_human", MessageID: "om_msg_paused", Text: "暂停期间发一条消息，看是否提示并暂存",
	})
	waitForCondition(t, 2*time.Second, "paused notice delivered", func() bool {
		for _, op := range gw.snapshotOps() {
			if strings.Contains(op.Text, "已暂停") && strings.Contains(op.Text, "/resume") {
				return true
			}
		}
		return false
	})

	dispatched, err := coord.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dispatched != 0 || len(rt.launches) != 0 {
		t.Fatalf("paused project must not launch carriers, got dispatched=%d launches=%d", dispatched, len(rt.launches))
	}

	ingress.HandleGroupAction(ctx, control.Action{
		Kind: control.ActionTextMessage, GatewayID: lead.GatewayID, ChatID: proj.ChatID,
		ActorUserID: "ou_human", MessageID: "om_resume_1", Text: "/resume",
	})
	dispatched, err = coord.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dispatched != 1 || len(rt.launches) != 1 {
		t.Fatalf("expected queued paused message dispatched after /resume, got dispatched=%d launches=%d", dispatched, len(rt.launches))
	}
}

func TestDeliveryCardSingleAcceptButtonAndReplyFeedback(t *testing.T) {
	op := BuildArtifactCardOperation(ArtifactCardSpec{
		GatewayID:  "gw-eng",
		ChatID:     "oc_card_r6",
		ArtifactID: "art-1",
		DecisionID: "dec-1",
		TaskID:     "task-1",
		RoleID:     "eng",
		Title:      "API Spec",
		Kind:       "doc",
		Version:    1,
		Summary:    "Initial spec",
	})
	rawElem, _ := json.Marshal(op.CardElements)
	if !strings.Contains(string(rawElem), "验收通过") {
		t.Fatalf("expected accept button on delivery card, got %s", string(rawElem))
	}
	if strings.Contains(string(rawElem), "提修改意见") {
		t.Fatalf("must not render premature '提修改意见' callback button: %s", string(rawElem))
	}
	if !strings.Contains(op.CardBody, "直接回复本卡片") {
		t.Fatalf("expected reply-to-card guidance text, got %q", op.CardBody)
	}

	// Full reply-to-card flow resolves pending artifact_review decision with user's exact feedback.
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		PollInterval: 10 * time.Millisecond,
		OnSent:       NewTeamOutboxSentHook(store),
	})
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{StateDir: t.TempDir()})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()
	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	task, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "Spec", OwnerRoleID: eng.ID})
	_, _ = coord.DispatchOnce(ctx)
	tok := rt.launches[0].ToolToken
	out := runTeamCLITest(t, srv.URL, tok, "artifact", "publish", "--task", "#1", "--kind", "report", "--title", "Spec", "--summary", "v1", "--notify")
	var pubResp struct {
		OutboxID   string `json:"outboxId"`
		DecisionID string `json:"decisionId"`
	}
	if err := json.Unmarshal([]byte(out), &pubResp); err != nil || pubResp.OutboxID == "" || pubResp.DecisionID != "" {
		t.Fatalf("expected notification outbox without auto decisionId, got: %s", out)
	}
	if pending, _ := store.ListPendingDecisions(ctx, proj.ID); len(pending) != 0 {
		t.Fatalf("expected zero pending decisions from artifact publish, got %+v", pending)
	}

	// Explicit decision ask --kind artifact_review (issued by Leader) still supports reply-to-card feedback resolution.
	leadRun, _ := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: lead.ID})
	leadTok := coord.tokens.Issue(RunAuth{RunID: leadRun.ID, ProjectID: proj.ID, RoleID: lead.ID})
	decOut := runTeamCLITest(t, srv.URL, leadTok, "decision", "ask", "--kind", "artifact_review", "--question", "交付物验收：Spec (v1)")
	var decResp struct {
		Decision struct {
			ID string `json:"id"`
		} `json:"decision"`
	}
	if err := json.Unmarshal([]byte(decOut), &decResp); err != nil || decResp.Decision.ID == "" {
		t.Fatalf("unexpected explicit decision ask response: %s", decOut)
	}
	waitForCondition(t, 2*time.Second, "decision card_msg_id stored", func() bool {
		dec, err := store.GetDecision(ctx, decResp.Decision.ID)
		return err == nil && dec.CardMsgID != ""
	})
	dec, _ := store.GetDecision(ctx, decResp.Decision.ID)

	NewGroupIngress(coord).HandleGroupAction(ctx, control.Action{
		Kind:            control.ActionTextMessage,
		GatewayID:       lead.GatewayID,
		ChatID:          proj.ChatID,
		ActorUserID:     "ou_reviewer",
		MessageID:       "om_feedback_1",
		Text:            "把超时阈值改成 10 秒并补单测",
		TargetMessageID: dec.CardMsgID,
	})
	resolved, err := store.GetDecision(ctx, decResp.Decision.ID)
	if err != nil || resolved.Status != DecisionDecided || resolved.Decision != "把超时阈值改成 10 秒并补单测" {
		t.Fatalf("expected reply-to-card to resolve decision with feedback, got %+v err=%v (task=%s)", resolved, err, task.ID)
	}
}

func TestValidateWorkspacePathRejectsEmptyGitRepo(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	if _, stderr, err := runGit(ctx, repo, "init"); err != nil {
		t.Fatalf("git init failed: %v stderr=%s", err, stderr)
	}
	if err := ValidateWorkspacePath(ctx, repo); err == nil || !strings.Contains(err.Error(), "HEAD") {
		t.Fatalf("expected empty git repo error mentioning HEAD, got %v", err)
	}

	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runGit(ctx, repo, "config", "user.email", "test@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runGit(ctx, repo, "config", "user.name", "Test"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runGit(ctx, repo, "add", "README.md"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runGit(ctx, repo, "commit", "-m", "initial commit"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkspacePath(ctx, repo); err != nil {
		t.Fatalf("expected non-empty git repo to pass ValidateWorkspacePath, got %v", err)
	}
}

func TestPendingWorkroomAnchorCardsCoalesce(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{})

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Anchor Task v1", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	task.WorkroomCardMsgID = ""
	enqueueTaskAnchorSync(ctx, coord, lead.GatewayID, proj, task)

	task.Title = "Anchor Task v2"
	task.Status = TaskReview
	task.ResultSummary = "ready for check"
	enqueueTaskAnchorSync(ctx, coord, lead.GatewayID, proj, task)

	var count int
	var payloadJSON string
	err = store.DB().QueryRowContext(ctx, `
		SELECT count(*), COALESCE(MAX(payload_json), '')
		FROM outbox
		WHERE chat_id = ? AND msg_kind = ? AND status = ?
	`, proj.ChatID, string(OutboxKindCard), string(OutboxPending)).Scan(&count, &payloadJSON)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected coalesced single pending anchor card, got %d", count)
	}
	if !strings.Contains(payloadJSON, "Anchor Task v2") || !strings.Contains(payloadJSON, "ready for check") {
		t.Fatalf("expected pending anchor card payload updated to latest task state, got %s", payloadJSON)
	}
}

func TestTeamNativeMediaSendImageFileAndDM(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)

	gw := &fakeMediaFeishuGateway{fakeMultiBotFeishuGateway: &fakeMultiBotFeishuGateway{}}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		PollInterval: 10 * time.Millisecond,
		OnSent:       NewTeamOutboxSentHook(store),
	})
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:     t.TempDir(),
		StopTimeout:  10 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	outCtx, cancelOut := context.WithCancel(ctx)
	defer cancelOut()
	go func() { _ = outbox.Run(outCtx) }()

	run, err := store.CreateRun(ctx, AgentRun{ID: "run-media-1", ProjectID: proj.ID, RoleID: lead.ID, CarrierInstanceID: "inst-m", Status: RunRunning})
	if err != nil {
		t.Fatal(err)
	}
	tok := coord.Tokens().Issue(RunAuth{RunID: run.ID, ProjectID: proj.ID, RoleID: lead.ID})

	mediaDir := t.TempDir()
	imgPath := filepath.Join(mediaDir, "shot.png")
	filePath := filepath.Join(mediaDir, "report.txt")
	emptyPath := filepath.Join(mediaDir, "empty.png")
	if err := os.WriteFile(imgPath, []byte("pngdata"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filePath, []byte("report-body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(mediaDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	// 1. Combined relative --image + absolute --file + --text to #group
	runTeamCLITest(t, srv.URL, tok, "msg", "send", "--to", "#group", "--image", "./shot.png", "--file", filePath, "--text", "请查收截图与报告")
	waitForCondition(t, 2*time.Second, "image and file delivered", func() bool {
		return len(gw.snapshotImages()) == 1 && len(gw.snapshotOps()) >= 1 && len(gw.snapshotFiles()) == 1
	})
	imgs := gw.snapshotImages()
	if imgs[0].Path != imgPath || imgs[0].ChatID != proj.ChatID || imgs[0].GatewayID != lead.GatewayID {
		t.Fatalf("unexpected IMImageSendRequest: %+v", imgs[0])
	}
	files := gw.snapshotFiles()
	if len(files) != 1 || files[0].Path != filePath || files[0].ChatID != proj.ChatID {
		t.Fatalf("unexpected IMFileSendRequest: %+v", files)
	}

	// 2. Image-only send without --text updates TeamMessage.FeishuMsgID and stores default body.
	rawImgOnly := runTeamCLITest(t, srv.URL, tok, "msg", "send", "--to", "#group", "--image", "./shot.png")
	var imgResp struct {
		Message TeamMessage `json:"message"`
	}
	if err := json.Unmarshal([]byte(rawImgOnly), &imgResp); err != nil {
		t.Fatal(err)
	}
	if imgResp.Message.Body != "[图片] shot.png" || !strings.Contains(imgResp.Message.AttachmentsJSON, imgPath) {
		t.Fatalf("unexpected image-only saved TeamMessage: %+v", imgResp.Message)
	}
	waitForCondition(t, 2*time.Second, "second image delivered and TeamMessage updated", func() bool {
		m, mErr := store.GetMessageByRef(ctx, proj.ID, imgResp.Message.ShortID)
		return mErr == nil && strings.HasPrefix(m.FeishuMsgID, "om_img_")
	})

	// 3. Direct role dm:<role> with --file attaches AttachmentsJSON to peer InboxMessage.
	dmOut := runTeamCLITest(t, srv.URL, tok, "msg", "send", "--to", "dm:eng", "--file", filePath)
	var dmResp struct {
		InboxID string `json:"inboxId"`
	}
	if err := json.Unmarshal([]byte(dmOut), &dmResp); err != nil || dmResp.InboxID == "" {
		t.Fatalf("expected inboxId in dm:eng response, got %s err=%v", dmOut, err)
	}
	dmMsg, err := store.GetInboxMessage(ctx, dmResp.InboxID)
	if err != nil {
		t.Fatalf("GetInboxMessage(%s): %v", dmResp.InboxID, err)
	}
	if !strings.Contains(dmMsg.AttachmentsJSON, filePath) {
		t.Fatalf("expected file attachment on peer inbox message, got %s", dmMsg.AttachmentsJSON)
	}
	prompt, err := BuildRunPromptWithOptions(ctx, store, proj, eng, nil, dmMsg, RunPromptOptions{})
	if err != nil || !strings.Contains(prompt, "### 随附图片/文件") || !strings.Contains(prompt, filePath) {
		t.Fatalf("expected BuildRunPromptWithOptions to render DM file attachment, err=%v prompt=%s", err, prompt)
	}

	// 4. Reject empty or nonexistent media file.
	var stdout, stderr bytes.Buffer
	env := []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + tok}
	if err := RunCLI(ctx, []string{"msg", "send", "--to", "#group", "--image", emptyPath}, env, &stdout, &stderr); err == nil {
		t.Fatalf("expected error sending 0-byte image")
	}
	if err := RunCLI(ctx, []string{"msg", "send", "--to", "#group", "--file", filepath.Join(mediaDir, "missing.txt")}, env, &stdout, &stderr); err == nil {
		t.Fatalf("expected error sending missing file")
	}
}
