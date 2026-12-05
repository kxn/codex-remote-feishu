package team

import (
	"bytes"
	"context"
	"fmt"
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

type fakeProjectSurfaceClient struct {
	mu           sync.Mutex
	putTopCalls  []string
	createTabs   []feishu.ProjectChatTab
	updateTabs   []feishu.ProjectChatTab
	putTopErr    error
	createTabErr error
	updateTabErr error
	nextTabSeq   int
}

func (f *fakeProjectSurfaceClient) PutTopNotice(_ context.Context, gatewayID, chatID, messageID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putTopCalls = append(f.putTopCalls, fmt.Sprintf("%s:%s:%s", gatewayID, chatID, messageID))
	return f.putTopErr
}

func (f *fakeProjectSurfaceClient) CreateDocChatTab(_ context.Context, _, _, tabName, docURL string) (feishu.ProjectChatTab, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createTabErr != nil {
		return feishu.ProjectChatTab{}, f.createTabErr
	}
	f.nextTabSeq++
	tab := feishu.ProjectChatTab{
		TabID:   fmt.Sprintf("tab_%d", f.nextTabSeq),
		TabName: tabName,
		TabType: "doc",
		DocURL:  docURL,
	}
	f.createTabs = append(f.createTabs, tab)
	return tab, nil
}

func (f *fakeProjectSurfaceClient) UpdateDocChatTab(_ context.Context, _, _, tabID, tabName, docURL string) (feishu.ProjectChatTab, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updateTabErr != nil {
		return feishu.ProjectChatTab{}, f.updateTabErr
	}
	tab := feishu.ProjectChatTab{
		TabID:   tabID,
		TabName: tabName,
		TabType: "doc",
		DocURL:  docURL,
	}
	f.updateTabs = append(f.updateTabs, tab)
	return tab, nil
}

func (f *fakeProjectSurfaceClient) snapshotTopCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.putTopCalls...)
}

func TestPickupReactionImmediateLOOKSAndIndependentTyping(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, _ := seedTestProject(t, store)

	gw := &fakeMultiBotFeishuGateway{}
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:       t.TempDir(),
		ReactionClient: gw,
	})
	t.Cleanup(coord.CloseStatusCard)

	_, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "pickup:1",
		ProjectID:    proj.ID,
		TargetRoleID: lead.ID,
		FromActor:    "user:ou_u1",
		SourceMsgID:  "om_human_pickup_1",
		Content:      "帮忙看下这个需求",
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce = (%d, %v)", n, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	seenLooksAdd := false
	for time.Now().Before(deadline) {
		for _, op := range gw.snapshotOps() {
			if op.Kind == feishu.OperationAddReaction && op.MessageID == "om_human_pickup_1" && op.EmojiType == "LOOKS" {
				seenLooksAdd = true
				break
			}
		}
		if seenLooksAdd {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !seenLooksAdd {
		t.Fatalf("expected immediate LOOKS pickup reaction, got %+v", gw.snapshotOps())
	}

	rt.mu.Lock()
	runID := rt.launches[0].RunID
	rt.mu.Unlock()

	coord.NotifySendIntent(ctx, runID, `teamctl msg send --to #group --text "正在看"`)
	coord.RecordRunActivity(runID, true, false)
	if err := coord.HandleCarrierTurnCompleted(ctx, runID, "sess-p1", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}

	var looksAdd, looksRem, oneSecAdd, oneSecRem int
	for _, op := range gw.snapshotOps() {
		if op.MessageID != "om_human_pickup_1" {
			continue
		}
		switch {
		case op.Kind == feishu.OperationAddReaction && op.EmojiType == "LOOKS":
			looksAdd++
		case op.Kind == feishu.OperationRemoveReaction && op.EmojiType == "LOOKS":
			looksRem++
		case op.Kind == feishu.OperationAddReaction && op.EmojiType == "OneSecond":
			oneSecAdd++
		case op.Kind == feishu.OperationRemoveReaction && op.EmojiType == "OneSecond":
			oneSecRem++
		}
	}
	if looksAdd != 1 || looksRem != 1 || oneSecAdd != 1 || oneSecRem != 1 {
		t.Fatalf("unexpected reaction counts: looksAdd=%d looksRem=%d oneSecAdd=%d oneSecRem=%d", looksAdd, looksRem, oneSecAdd, oneSecRem)
	}
}

func TestDecisionAndDeliveryCardsContextReadableLabelsAndMobileMention(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, _ := seedTestProject(t, store)
	lead.BotOpenID = "ou_bot_lead"
	_, _ = store.UpsertRole(ctx, lead)

	gw := &fakeMultiBotFeishuGateway{}
	surface := &fakeProjectSurfaceClient{}
	sender := NewFeishuOutboxSender(gw)
	outbox := NewOutboxWorker(store, sender, OutboxConfig{})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir:         t.TempDir(),
		StatusCardClient: gw,
		SurfaceClient:    surface,
	})
	t.Cleanup(coord.CloseStatusCard)

	ingress := NewGroupIngress(coord)
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_mobile_owner",
		MessageID:   "om_owner_msg_1",
		Text:        "请帮我设计并实现缓存方案",
	})

	storedProj, err := store.GetProject(ctx, proj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if storedProj.OwnerOpenID != "ou_mobile_owner" {
		t.Fatalf("expected captured OwnerOpenID ou_mobile_owner, got %q", storedProj.OwnerOpenID)
	}

	task, _, err := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID: proj.ID, Title: "缓存选型与文档", OwnerRoleID: lead.ID, FromActor: "role:" + lead.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(NewToolHandler(coord))
	t.Cleanup(srv.Close)
	run, _ := store.CreateRun(ctx, AgentRun{
		ID: "run-card-1", ProjectID: proj.ID, RoleID: lead.ID, TaskID: task.ID, CarrierInstanceID: "inst-c1", Status: RunRunning,
	})
	tok := coord.Tokens().Issue(RunAuth{RunID: run.ID, ProjectID: proj.ID, RoleID: lead.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})
	env := []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + tok}

	ctxFile := filepath.Join(t.TempDir(), "decision-context.md")
	if err := os.WriteFile(ctxFile, []byte("- **方案A（Redis）**：适合多实例共享\n- **方案B（SQLite+内存）**：零外部依赖\n- **推荐**：方案B"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := RunCLIWithIO(ctx, []string{
		"decision", "ask",
		"--task", "#1",
		"--question", "采用哪种缓存策略？",
		"--context-file", ctxFile,
		"--option", "推荐：方案B",
		"--option", "方案A（Redis）",
	}, env, nil, &out, &out); err != nil {
		t.Fatalf("decision ask failed: %v (%s)", err, out.String())
	}

	// Simulate post-decision follow-up turn using a fresh run token (same-turn #group send after decision ask is intentionally blocked with 409).
	run2, _ := store.CreateRun(ctx, AgentRun{
		ID: "run-card-2", ProjectID: proj.ID, RoleID: lead.ID, TaskID: task.ID, CarrierInstanceID: "inst-c2", Status: RunRunning,
	})
	tok2 := coord.Tokens().Issue(RunAuth{RunID: run2.ID, ProjectID: proj.ID, RoleID: lead.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})
	env2 := []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + tok2}

	out.Reset()
	if err := RunCLIWithIO(ctx, []string{"msg", "read", "--target", "#group"}, env2, nil, &out, &out); err != nil {
		t.Fatalf("msg read failed: %v (%s)", err, out.String())
	}

	out.Reset()
	if err := RunCLIWithIO(ctx, []string{
		"msg", "send", "--to", "#group", "--text", "缓存设计已完成", "--mention-owner",
	}, env2, nil, &out, &out); err != nil {
		t.Fatalf("msg send --mention-owner failed: %v (%s)", err, out.String())
	}

	out.Reset()
	if err := RunCLIWithIO(ctx, []string{
		"artifact", "publish",
		"--task", "#1",
		"--kind", "doc",
		"--title", "缓存架构设计",
		"--summary", "含对比与选型结论",
		"--url-ref", "https://example.feishu.cn/docx/doc_v1",
		"--notify",
	}, env2, nil, &out, &out); err != nil {
		t.Fatalf("artifact publish v1 failed: %v (%s)", err, out.String())
	}
	if !strings.Contains(out.String(), `"tabPinned":true`) {
		t.Fatalf("expected tabPinned:true on v1 doc publish, got %s", out.String())
	}

	out.Reset()
	if err := RunCLIWithIO(ctx, []string{
		"artifact", "publish",
		"--task", "#1",
		"--kind", "doc",
		"--title", "缓存架构设计 v2",
		"--summary", "补充压测数据",
		"--url-ref", "https://example.feishu.cn/docx/doc_v2",
	}, env2, nil, &out, &out); err != nil {
		t.Fatalf("artifact publish v2 failed: %v (%s)", err, out.String())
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

	ops := gw.snapshotOps()
	var sawDecision, sawMentionText, sawArtifact bool
	for _, op := range ops {
		if op.Kind == feishu.OperationSendCard && op.CardTitle == "需要确认决策" {
			sawDecision = true
			if op.AttentionUserID != "ou_mobile_owner" {
				t.Fatalf("decision card AttentionUserID = %q, want ou_mobile_owner", op.AttentionUserID)
			}
			for _, want := range []string{"Tech Lead", "#1", "方案B（SQLite+内存）", "推荐"} {
				if !strings.Contains(op.CardBody, want) {
					t.Fatalf("decision card body missing %q:\n%s", want, op.CardBody)
				}
			}
		}
		if op.Kind == feishu.OperationSendText && strings.Contains(op.Text, "缓存设计已完成") {
			sawMentionText = true
			if op.AttentionUserID != "ou_mobile_owner" {
				t.Fatalf("mention text AttentionUserID = %q, want ou_mobile_owner", op.AttentionUserID)
			}
		}
		if op.Kind == feishu.OperationSendCard && strings.Contains(op.CardTitle, "交付物：缓存架构设计") {
			sawArtifact = true
			if op.AttentionUserID != "ou_mobile_owner" {
				t.Fatalf("artifact card AttentionUserID = %q, want ou_mobile_owner", op.AttentionUserID)
			}
			if !strings.Contains(op.CardSubtitle, "Tech Lead") || !strings.Contains(op.CardSubtitle, "#1") {
				t.Fatalf("artifact card subtitle missing readable labels: %q", op.CardSubtitle)
			}
		}
	}
	if !sawDecision || !sawMentionText || !sawArtifact {
		t.Fatalf("missing expected Feishu operations: decision=%t text=%t artifact=%t", sawDecision, sawMentionText, sawArtifact)
	}

	surface.mu.Lock()
	createCount, updateCount := len(surface.createTabs), len(surface.updateTabs)
	surface.mu.Unlock()
	if createCount != 1 || updateCount != 1 {
		t.Fatalf("expected 1 create tab + 1 update tab across v1/v2, got create=%d update=%d", createCount, updateCount)
	}

	afterTabProj, err := store.GetProject(ctx, proj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterTabProj.DocTabID != "tab_1" {
		t.Fatalf("expected persisted DocTabID tab_1, got %q", afterTabProj.DocTabID)
	}

	// Verify silent fallback when group owner restricts chat tabs (232033).
	surface.mu.Lock()
	surface.createTabErr = &feishu.APIError{API: "im.v1.chat.tab.create", Code: 232033, Msg: "only chat owner"}
	surface.mu.Unlock()
	projNoTab, _ := store.CreateProject(ctx, Project{ID: "proj-notab", Name: "NoTab", ChatID: "oc_notab", LeaderRoleID: lead.ID})
	if ok := coord.SyncProjectDocTab(ctx, projNoTab, lead.GatewayID, "设计稿", "https://example.feishu.cn/docx/x"); ok {
		t.Fatal("expected SyncProjectDocTab false on 232033")
	}
	if !coord.statusCard.isDocTabDisabled(projNoTab.ID) {
		t.Fatal("expected docTabDisabled latched on 232033")
	}
}

func TestGuardUrgentNoticeMentionsProjectOwner(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)
	if err := store.UpdateProjectOwnerOpenID(ctx, proj.ID, "ou_alert_owner"); err != nil {
		t.Fatal(err)
	}
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	t.Cleanup(coord.CloseStatusCard)

	coord.postCrashBreakerNotice(ctx, proj.ID, eng.ID, "rapid_exit")
	if _, err := outbox.DrainOnce(ctx); err != nil {
		t.Fatal(err)
	}
	ops := gw.snapshotOps()
	if len(ops) != 1 || ops[0].AttentionUserID != "ou_alert_owner" {
		t.Fatalf("expected crash breaker notice to mention ou_alert_owner (%s), got %+v", lead.ID, ops)
	}
}

func TestProjectStatusCardLifecycleThrottlingRolloverAndFallback(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)
	_, _, err := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID: proj.ID, Title: "实现状态卡", OwnerRoleID: eng.ID, FromActor: "role:" + lead.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	nowMu := sync.Mutex{}
	curTime := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}

	gw := &fakeMultiBotFeishuGateway{}
	surface := &fakeProjectSurfaceClient{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir:         t.TempDir(),
		Now:              nowFn,
		StatusCardClient: gw,
		SurfaceClient:    surface,
		StatusCard: StatusCardConfig{
			TransitionDelay:  20 * time.Millisecond,
			PhaseMinInterval: 100 * time.Millisecond,
			RolloverAge:      13 * 24 * time.Hour,
		},
	})
	t.Cleanup(coord.CloseStatusCard)

	// 1. Initial flush sends new card and pins top_notice.
	if err := coord.FlushStatusCardNow(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	ops := gw.snapshotOps()
	if len(ops) != 1 || ops[0].Kind != feishu.OperationSendCard || !ops[0].CardUpdateMulti {
		t.Fatalf("expected initial SendCard with CardUpdateMulti=true, got %+v", ops)
	}
	if !strings.HasPrefix(ops[0].CardTitle, "✅") {
		t.Fatalf("expected idle header prefix, got %q", ops[0].CardTitle)
	}
	if topCalls := surface.snapshotTopCalls(); len(topCalls) != 1 || !strings.HasSuffix(topCalls[0], "om_feishu_1") {
		t.Fatalf("expected PutTopNotice for om_feishu_1, got %+v", topCalls)
	}

	// 2. Advancing clock alone without state change must skip PATCH via contentHash dedup.
	nowMu.Lock()
	curTime = curTime.Add(5 * time.Second)
	nowMu.Unlock()
	if err := coord.FlushStatusCardNow(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	if len(gw.snapshotOps()) != 1 {
		t.Fatalf("expected hash dedup to skip PATCH when only clock advanced, got %d ops", len(gw.snapshotOps()))
	}

	// 3. Active run + RecordRunPhase shows busy header; Paused shows paused; Pending decision wins priority.
	coord.mu.Lock()
	coord.activeRuns["run-stat-1"] = &activeRunHandle{
		run:       AgentRun{ID: "run-stat-1", ProjectID: proj.ID, RoleID: eng.ID, Status: RunRunning},
		startedAt: curTime.Add(-15 * time.Second),
	}
	coord.mu.Unlock()
	coord.RecordRunPhase("run-stat-1", "改文件")
	if err := coord.FlushStatusCardNow(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	ops = gw.snapshotOps()
	last := ops[len(ops)-1]
	if last.Kind != feishu.OperationUpdateCard || last.MessageID != "om_feishu_1" {
		t.Fatalf("expected PATCH on existing status card om_feishu_1, got %+v", last)
	}
	if !strings.Contains(last.CardTitle, "🟢") || !strings.Contains(last.CardTitle, "Engineer(改文件/15s)") {
		t.Fatalf("expected busy title with phase and elapsed time, got %q", last.CardTitle)
	}

	_ = store.UpdateProjectStatus(ctx, proj.ID, ProjectPaused)
	if err := coord.FlushStatusCardNow(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	ops = gw.snapshotOps()
	if !strings.Contains(ops[len(ops)-1].CardTitle, "⏸ 团队已暂停") {
		t.Fatalf("expected paused priority header, got %q", ops[len(ops)-1].CardTitle)
	}

	_, err = store.CreateDecision(ctx, HumanDecision{
		ID: "dec-prio", ProjectID: proj.ID, RequestedByRoleID: lead.ID, DecisionKind: "decision", Question: "发布吗？",
	}, OutboxItem{GatewayID: lead.GatewayID, ChatID: proj.ChatID, MsgKind: OutboxKindCard, PayloadJSON: `{"decisionId":"dec-prio","question":"发布吗？"}`})
	if err != nil {
		t.Fatal(err)
	}
	if err := coord.FlushStatusCardNow(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	ops = gw.snapshotOps()
	if !strings.Contains(ops[len(ops)-1].CardTitle, "🟡 待你拍板 (1)") {
		t.Fatalf("expected pending decision top priority header, got %q", ops[len(ops)-1].CardTitle)
	}

	// 4. 13-day rollover creates a fresh card and re-pins PutTopNotice.
	nowMu.Lock()
	curTime = curTime.Add(13*24*time.Hour + time.Minute)
	nowMu.Unlock()
	if err := coord.FlushStatusCardNow(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	ops = gw.snapshotOps()
	rolled := ops[len(ops)-1]
	if rolled.Kind != feishu.OperationSendCard || rolled.MessageID == "om_feishu_1" {
		t.Fatalf("expected 13-day rollover SendCard, got %+v", rolled)
	}
	if len(surface.snapshotTopCalls()) != 2 {
		t.Fatalf("expected PutTopNotice re-called on rollover, got %+v", surface.snapshotTopCalls())
	}

	// 5. Expired PATCH (230072) + PutTopNotice owner restriction (232014) degrades silently.
	gw.mu.Lock()
	gw.faultFn = func(op feishu.Operation) error {
		if op.Kind == feishu.OperationUpdateCard {
			return &feishu.APIError{API: "im.v1.message.patch", Code: 230072, Msg: "card expired"}
		}
		return nil
	}
	gw.mu.Unlock()
	surface.mu.Lock()
	surface.putTopErr = &feishu.APIError{API: "im.v1.chat.top_notice.put", Code: 232014, Msg: "only group owner"}
	surface.mu.Unlock()

	_, _ = store.ResolveDecision(ctx, "dec-prio", "发布", "ou_owner")
	if err := coord.FlushStatusCardNow(ctx, proj.ID); err != nil {
		t.Fatalf("expected silent degradation on 232014 and rollover on 230072, got %v", err)
	}
	if !coord.statusCard.projects[proj.ID].topNoticeDisabled {
		t.Fatal("expected topNoticeDisabled latched silently on 232014")
	}

	// Clear fault; confirm async Notify(false) coalesces & triggers after interval.
	gw.mu.Lock()
	gw.faultFn = nil
	gw.mu.Unlock()
	beforeNotify := len(gw.snapshotOps())
	coord.mu.Lock()
	coord.activeRuns["run-stat-1"].startedAt = curTime.Add(-45 * time.Second)
	coord.mu.Unlock()
	coord.RecordRunPhase("run-stat-1", "跑命令")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(gw.snapshotOps()) > beforeNotify {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(gw.snapshotOps()) <= beforeNotify {
		t.Fatal("expected async phase notification to flush status card update")
	}
}

func TestGroupStatusControlButtonsSyncReplaceAndPause(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, _ := seedTestProject(t, store)

	gw := &fakeMultiBotFeishuGateway{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir:         t.TempDir(),
		StatusCardClient: gw,
	})
	t.Cleanup(coord.CloseStatusCard)
	ingress := NewGroupIngress(coord)

	pauseRes := ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTeamStatusControl,
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_mobile_boss",
		MessageID:   "om_card_pin",
		TeamStatusControl: &control.ActionTeamStatusControlRequest{
			ProjectID: proj.ID,
			Operation: "pause",
		},
	})
	if pauseRes == nil || pauseRes.ReplaceCurrentCard == nil {
		t.Fatal("expected ReplaceCurrentCard on pause button")
	}
	if pauseRes.ReplaceCurrentCard.Kind != feishu.OperationSendCard || !pauseRes.ReplaceCurrentCard.CardUpdateMulti {
		t.Fatalf("expected SendCard + CardUpdateMulti for inline callback replace, got %+v", pauseRes.ReplaceCurrentCard)
	}
	if !strings.Contains(pauseRes.ReplaceCurrentCard.CardTitle, "⏸ 团队已暂停") {
		t.Fatalf("expected paused replacement title, got %q", pauseRes.ReplaceCurrentCard.CardTitle)
	}
	pAfterPause, _ := store.GetProject(ctx, proj.ID)
	if pAfterPause.Status != ProjectPaused || pAfterPause.OwnerOpenID != "ou_mobile_boss" {
		t.Fatalf("expected project paused & owner recorded, got status=%s owner=%q", pAfterPause.Status, pAfterPause.OwnerOpenID)
	}

	resumeRes := ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTeamStatusControl,
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_mobile_boss",
		MessageID:   "om_card_pin",
		TeamStatusControl: &control.ActionTeamStatusControlRequest{
			ProjectID: proj.ID,
			Operation: "resume",
		},
	})
	if resumeRes == nil || resumeRes.ReplaceCurrentCard == nil || !strings.HasPrefix(resumeRes.ReplaceCurrentCard.CardTitle, "✅") {
		t.Fatalf("expected active replacement card on resume, got %+v", resumeRes)
	}

	refreshRes := ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTeamStatusControl,
		GatewayID:   lead.GatewayID,
		ChatID:      proj.ChatID,
		ActorUserID: "ou_mobile_boss",
		MessageID:   "om_card_pin",
		TeamStatusControl: &control.ActionTeamStatusControlRequest{
			ProjectID: proj.ID,
			Operation: "refresh",
		},
	})
	if refreshRes == nil || refreshRes.ReplaceCurrentCard == nil {
		t.Fatal("expected ReplaceCurrentCard on refresh")
	}
}

func TestStandingPromptCommunicationRulesAndLeaderSOP(t *testing.T) {
	proj := Project{ID: "p1", Name: "MobileTeam", ChatID: "oc_1"}
	leader := Role{ID: "lead", Name: "负责人", Archetype: "pa-coordinator", IsLeader: true, Backend: "codex"}
	dev := Role{ID: "dev", Name: "开发", Archetype: "operator", Backend: "codex"}
	qa := Role{ID: "qa", Name: "测试", Archetype: "verify-gate", ReviewerIsolation: true, Backend: "codex"}
	roster := []RosterMemberInfo{
		{Role: leader, MemberStatus: MemberActive},
		{Role: dev, MemberStatus: MemberActive},
		{Role: qa, MemberStatus: MemberActive},
	}

	leaderPrompt := BuildStandingPrompt(proj, leader, roster, "/tmp/lead")
	for _, want := range []string{
		"## 2.5 决策卡与开局沟通铁律",
		"--context-file",
		"开局 10 秒防跑偏早回执",
		"## 2.6 协调者默认研发工作流",
		"verify-gate",
		"--mention-owner",
		"--pin-tab",
	} {
		if !strings.Contains(leaderPrompt, want) {
			t.Fatalf("leader standing prompt missing %q", want)
		}
	}

	devPrompt := BuildStandingPrompt(proj, dev, roster, "/tmp/dev")
	if !strings.Contains(devPrompt, "## 2.5 决策卡与开局沟通铁律") {
		t.Fatal("expected dev standing prompt to include section 2.5")
	}
	if strings.Contains(devPrompt, "## 2.6 协调者默认研发工作流") {
		t.Fatal("non-leader operator should not receive section 2.6 coordinator SOP")
	}
}

func TestStatusCardTopNoticePermissionNoticeAndPinStatusCommand(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, _ := seedTestProject(t, store)

	gw := &fakeMultiBotFeishuGateway{}
	surface := &fakeProjectSurfaceClient{
		putTopErr: &feishu.APIError{API: "im.v1.chat.top_notice.put", Code: 232014, Msg: "only group owner"},
	}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir:         t.TempDir(),
		StatusCardClient: gw,
		SurfaceClient:    surface,
	})
	t.Cleanup(coord.CloseStatusCard)

	if err := coord.FlushStatusCardNow(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	msgs, _ := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group", Limit: 20})
	foundDegradeNotice := false
	for _, m := range msgs {
		if strings.Contains(m.Body, "/pin-status") {
			foundDegradeNotice = true
			break
		}
	}
	if !foundDegradeNotice {
		t.Fatalf("expected actionable top_notice permission degrade notice mentioning /pin-status, got %+v", msgs)
	}

	// Restore permission and run /pin-status command -> clears latch & re-pins status card.
	surface.mu.Lock()
	surface.putTopErr = nil
	surface.mu.Unlock()
	ingress := NewGroupIngress(coord)
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:      control.ActionTextMessage,
		GatewayID: lead.GatewayID,
		ChatID:    proj.ChatID,
		MessageID: "om_cmd_pin",
		Text:      "/pin-status",
	})
	calls := surface.snapshotTopCalls()
	if len(calls) < 2 {
		t.Fatalf("expected /pin-status to retry PutTopNotice, calls=%v", calls)
	}
	if coord.statusCard.projects[proj.ID].topNoticeDisabled {
		t.Fatal("expected topNoticeDisabled cleared after /pin-status succeeded")
	}
}
