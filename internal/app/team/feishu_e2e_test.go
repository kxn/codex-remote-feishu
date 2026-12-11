package team

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type fakeMultiBotFeishuGateway struct {
	mu      sync.Mutex
	seq     int
	ops     []feishu.Operation
	files   []feishu.IMFileSendRequest
	faultFn func(op feishu.Operation) error
}

func (f *fakeMultiBotFeishuGateway) Apply(_ context.Context, operations []feishu.Operation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range operations {
		if f.faultFn != nil {
			if err := f.faultFn(operations[i]); err != nil {
				return err
			}
		}
		if operations[i].Kind != feishu.OperationUpdateCard && strings.TrimSpace(operations[i].MessageID) == "" {
			f.seq++
			operations[i].MessageID = fmt.Sprintf("om_feishu_%d", f.seq)
		}
		f.ops = append(f.ops, operations[i])
	}
	return nil
}

func (f *fakeMultiBotFeishuGateway) SendIMFile(_ context.Context, req feishu.IMFileSendRequest) (feishu.IMFileSendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	f.files = append(f.files, req)
	return feishu.IMFileSendResult{
		GatewayID:        req.GatewayID,
		SurfaceSessionID: req.SurfaceSessionID,
		MessageID:        fmt.Sprintf("om_file_%d", f.seq),
	}, nil
}

func (f *fakeMultiBotFeishuGateway) snapshotOps() []feishu.Operation {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]feishu.Operation(nil), f.ops...)
}

func (f *fakeMultiBotFeishuGateway) snapshotFiles() []feishu.IMFileSendRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]feishu.IMFileSendRequest(nil), f.files...)
}

type scriptableCarrierRuntime struct {
	mu          sync.Mutex
	coord       *Coordinator
	launches    []CarrierLaunchRequest
	launchesCh  chan CarrierLaunchRequest
	interrupted []string
	stopped     []string
	nextPID     int
	onSend      func(ctx context.Context, req CarrierLaunchRequest)
}

func newScriptableCarrierRuntime() *scriptableCarrierRuntime {
	return &scriptableCarrierRuntime{
		launchesCh: make(chan CarrierLaunchRequest, 32),
	}
}

func (r *scriptableCarrierRuntime) Launch(_ context.Context, req CarrierLaunchRequest) (int, error) {
	r.mu.Lock()
	r.nextPID++
	pid := 2000 + r.nextPID
	r.launches = append(r.launches, req)
	r.mu.Unlock()
	select {
	case r.launchesCh <- req:
	default:
	}
	return pid, nil
}

func (r *scriptableCarrierRuntime) SendPrompt(ctx context.Context, instanceID, _, _, _ string) (string, error) {
	r.mu.Lock()
	var matched *CarrierLaunchRequest
	for i := len(r.launches) - 1; i >= 0; i-- {
		if r.launches[i].InstanceID == instanceID {
			reqCopy := r.launches[i]
			matched = &reqCopy
			break
		}
	}
	cb := r.onSend
	r.mu.Unlock()
	if cb != nil && matched != nil {
		go cb(context.Background(), *matched)
	}
	return "turn-" + instanceID, nil
}

func (r *scriptableCarrierRuntime) Interrupt(_ context.Context, instanceID, _, _ string) error {
	r.mu.Lock()
	r.interrupted = append(r.interrupted, instanceID)
	r.mu.Unlock()
	return nil
}

func (r *scriptableCarrierRuntime) Stop(_ context.Context, instanceID string, _ int, _ time.Duration) error {
	r.mu.Lock()
	r.stopped = append(r.stopped, instanceID)
	r.mu.Unlock()
	return nil
}

func (r *scriptableCarrierRuntime) waitLaunch(t *testing.T, roleID string, minSpec int) CarrierLaunchRequest {
	t.Helper()
	deadline := time.After(4 * time.Second)
	for {
		select {
		case req := <-r.launchesCh:
			if req.RoleID != roleID {
				continue
			}
			if minSpec > 0 && req.ToolToken != "" && r.coord != nil {
				auth, ok := r.coord.Tokens().Validate(req.ToolToken)
				if !ok || auth.SpecVersion < minSpec {
					continue
				}
			}
			return req
		case <-deadline:
			t.Fatalf("timed out waiting for launch role=%s spec>=%d", roleID, minSpec)
			return CarrierLaunchRequest{}
		}
	}
}

type fakeDocDeliverer struct {
	mu    sync.Mutex
	calls []DocPublishRequest
}

func (d *fakeDocDeliverer) PublishDoc(_ context.Context, req DocPublishRequest) (DocPublishResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, req)
	token := strings.TrimSpace(req.ExistingDocToken)
	if token == "" {
		token = fmt.Sprintf("doxcn_%d", len(d.calls))
	}
	return DocPublishResult{
		DocToken:    token,
		ExternalURL: "https://feishu.example.invalid/docx/" + token,
	}, nil
}

func seedThreeBotRoles(t *testing.T, store *Store) {
	t.Helper()
	ctx := context.Background()
	for _, r := range []Role{
		{ID: "leader", Name: "TechLead", IsLeader: true, Responsibilities: "Orchestrate tasks", Backend: "codex", GatewayID: "gw-leader", BotOpenID: "ou_bot_leader"},
		{ID: "backend", Name: "Backend", Responsibilities: "Go APIs", Backend: "codex", GatewayID: "gw-backend", BotOpenID: "ou_bot_backend"},
		{ID: "qa", Name: "QA", Responsibilities: "Tests", Backend: "claude", GatewayID: "gw-qa", BotOpenID: "ou_bot_qa"},
	} {
		if _, err := store.UpsertRole(ctx, r); err != nil {
			t.Fatalf("UpsertRole(%s): %v", r.ID, err)
		}
	}
}

func postToolJSON(t *testing.T, url, token string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var parsed map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&parsed)
	return resp.StatusCode, parsed
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestGroupIngressMultiBotDedupAndEchoIsolation(t *testing.T) {
	store := openTestStore(t)
	seedThreeBotRoles(t, store)
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		PollInterval: 20 * time.Millisecond,
		OnSent:       NewTeamOutboxSentHook(store),
	})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), nil, CoordinatorConfig{})
	ingress := NewGroupIngress(coord)
	ctx := context.Background()

	if got := ingress.PrimaryGatewayForChat("oc_team_1"); got != "gw-leader" {
		t.Fatalf("PrimaryGatewayForChat before init = %q, want gw-leader", got)
	}

	// Bot added initializes project + single welcome outbox (2nd bot does not duplicate).
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionFeishuBotAddedToGroup,
		GatewayID:   "gw-leader",
		ChatID:      "oc_team_1",
		ActorUserID: "ou_human_1",
	})
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionFeishuBotAddedToGroup,
		GatewayID:   "gw-backend",
		ChatID:      "oc_team_1",
		ActorUserID: "ou_human_1",
	})
	if _, err := outbox.DrainOnce(ctx); err != nil {
		t.Fatal(err)
	}
	ops := gw.snapshotOps()
	if len(ops) != 1 || !strings.Contains(ops[0].Text, "AI 团队已就绪") {
		t.Fatalf("expected single welcome op, got %+v", ops)
	}

	proj, err := store.GetProjectByChatID(ctx, "oc_team_1")
	if err != nil {
		t.Fatal(err)
	}

	// Duplicate delivery of same human message yields exactly 1 inbox row.
	for i := 0; i < 2; i++ {
		ingress.HandleGroupAction(ctx, control.Action{
			Kind:        control.ActionTextMessage,
			GatewayID:   "gw-leader",
			ChatID:      "oc_team_1",
			ActorUserID: "ou_human_1",
			MessageID:   "om_human_1",
			Text:        "请规划登录改造",
		})
	}

	// Explicit @backend delivered to both bots: leader ignores, backend enqueues once.
	mentionMeta := &control.ActionInboundMeta{
		SenderType:       "user",
		MentionedOpenIDs: []string{"ou_bot_backend"},
	}
	for _, gwID := range []string{"gw-leader", "gw-backend"} {
		ingress.HandleGroupAction(ctx, control.Action{
			Kind:        control.ActionTextMessage,
			GatewayID:   gwID,
			ChatID:      "oc_team_1",
			ActorUserID: "ou_human_1",
			MessageID:   "om_human_mention_be",
			Text:        "@Backend 请先检查数据库迁移",
			Inbound:     mentionMeta,
		})
	}

	// Bot-sent echoes (via SenderType="app" OR known bot open_id) must be completely ignored.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-leader",
		ChatID:      "oc_team_1",
		ActorUserID: "ou_someone",
		MessageID:   "om_bot_echo_1",
		Text:        "AI 回复不应触发回环",
		Inbound:     &control.ActionInboundMeta{SenderType: "app"},
	})
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-leader",
		ChatID:      "oc_team_1",
		ActorUserID: "ou_bot_backend",
		MessageID:   "om_bot_echo_2",
		Text:        "另一个机器人的发言",
	})

	var totalInbox int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM inbox_messages WHERE project_id = ?`, proj.ID).Scan(&totalInbox); err != nil {
		t.Fatal(err)
	}
	if totalInbox != 2 {
		t.Fatalf("inbox count = %d, want 2 (1 leader + 1 backend, zero bot echoes)", totalInbox)
	}
}

func TestEndToEndMultiBotUSJourneyWithDecisionDocsAndControls(t *testing.T) {
	store := openTestStore(t)
	seedThreeBotRoles(t, store)
	repoDir := initTempGitRepo(t)
	gw := &fakeMultiBotFeishuGateway{}
	docDeliverer := &fakeDocDeliverer{}
	runtime := newScriptableCarrierRuntime()
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{
		PollInterval: 5 * time.Millisecond,
		OnSent:       NewTeamOutboxSentHook(store),
	})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), runtime, CoordinatorConfig{
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  15 * time.Millisecond,
		DocDeliverer: docDeliverer,
	})
	runtime.coord = coord
	srv := httptest.NewServer(NewToolHandler(coord))
	t.Cleanup(srv.Close)
	coord.SetToolBaseURL(srv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := coord.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ingress := NewGroupIngress(coord)

	// 1. Add leader bot -> project created -> bind git repo via /workspace.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionFeishuBotAddedToGroup,
		GatewayID:   "gw-leader",
		ChatID:      "oc_journey",
		ActorUserID: "ou_user_1",
	})
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-leader",
		ChatID:      "oc_journey",
		ActorUserID: "ou_user_1",
		MessageID:   "om_ws_cmd",
		Text:        "/workspace " + repoDir,
	})
	waitForCondition(t, 2*time.Second, "workspace confirmation in outbox", func() bool {
		for _, op := range gw.snapshotOps() {
			if strings.Contains(op.Text, repoDir) {
				return true
			}
		}
		return false
	})

	// 2. Human sends feature requirement -> Leader wakes and delegates to backend + qa.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-leader",
		ChatID:      "oc_journey",
		ActorUserID: "ou_user_1",
		MessageID:   "om_req_1",
		Text:        "实现登录认证并在测试通过后输出设计文档",
	})

	leaderLaunch := runtime.waitLaunch(t, "leader", 0)
	code, respBE := postToolJSON(t, srv.URL+"/api/team/v1/delegate", leaderLaunch.ToolToken, map[string]any{
		"to_role_id":         "backend",
		"title":              "Auth API",
		"description":        "Implement session login",
		"thread_root_msg_id": "om_be_thread_root",
	})
	if code != http.StatusOK {
		t.Fatalf("delegate backend status=%d resp=%v", code, respBE)
	}
	beTaskMap := respBE["task"].(map[string]any)
	beTaskID := beTaskMap["id"].(string)

	code, _ = postToolJSON(t, srv.URL+"/api/team/v1/delegate", leaderLaunch.ToolToken, map[string]any{
		"to_role_id":  "qa",
		"title":       "Auth Tests",
		"description": "Write integration suite",
	})
	if code != http.StatusOK {
		t.Fatalf("delegate qa failed status=%d", code)
	}

	// Both backend & qa launch in isolated git worktrees concurrently.
	beV1Launch := runtime.waitLaunch(t, "backend", 1)
	qaLaunch := runtime.waitLaunch(t, "qa", 1)
	if beV1Launch.WorktreePath == "" || qaLaunch.WorktreePath == "" || beV1Launch.WorktreePath == qaLaunch.WorktreePath {
		t.Fatalf("expected distinct worktrees, got be=%q qa=%q", beV1Launch.WorktreePath, qaLaunch.WorktreePath)
	}

	// Finish leader's initial triage run so leader can handle followups later.
	if err := coord.HandleCarrierTurnCompleted(ctx, leaderLaunch.RunID, "sess-leader-1", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}

	// 3. Mid-flight requirement change via /update revokes v1 token (409) and launches v2!
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-leader",
		ChatID:      "oc_journey",
		ActorUserID: "ou_user_1",
		MessageID:   "om_upd_1",
		Text:        "/update " + beTaskID + " --restart 改为支持 OAuth2 登录",
	})
	oldCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/msg/send", beV1Launch.ToolToken, map[string]any{
		"to":   "group",
		"text": "stale result from v1 should be rejected",
	})
	if oldCode != http.StatusConflict {
		t.Fatalf("revoked v1 token HTTP status = %d, want 409 Conflict", oldCode)
	}
	beV2Launch := runtime.waitLaunch(t, "backend", 2)

	// 4. Thread message via msg/send sets ReplyInThread=true, ReplyToMessageID=om_be_thread_root.
	msgCode, _ := postToolJSON(t, srv.URL+"/api/team/v1/msg/send", beV2Launch.ToolToken, map[string]any{
		"to":   "thread",
		"text": "已切换到 OAuth2 设计",
	})
	if msgCode != http.StatusOK {
		t.Fatalf("thread send status = %d", msgCode)
	}
	waitForCondition(t, 2*time.Second, "thread reply op", func() bool {
		for _, op := range gw.snapshotOps() {
			if op.ReplyInThread && op.ReplyToMessageID == "om_be_thread_root" && strings.Contains(op.Text, "OAuth2") {
				return true
			}
		}
		return false
	})

	// 5. Worker decision ask -> escalates to Leader (pending_leader) -> Leader escalates --from to Human -> Human click syncs Leader + closes escalation -> Leader notifies backend.
	escCode, escResp := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", beV2Launch.ToolToken, map[string]any{
		"task_id":  beTaskID,
		"question": "Token 存储用 Redis 还是 SQLite?",
		"options":  []string{"Redis", "SQLite"},
	})
	if escCode != http.StatusOK || escResp["escalated"] != true {
		t.Fatalf("worker decision ask status=%d resp=%v", escCode, escResp)
	}
	escID := escResp["decision"].(map[string]any)["id"].(string)
	if err := coord.HandleCarrierTurnCompleted(ctx, beV2Launch.RunID, "sess-be-1", RunDone, "waiting_escalation"); err != nil {
		t.Fatal(err)
	}

	leadEscLaunch := runtime.waitLaunch(t, "leader", 0)
	if !strings.Contains(leadEscLaunch.Prompt, escID) {
		t.Fatalf("expected leader prompt to contain escalation %s, got %s", escID, leadEscLaunch.Prompt)
	}
	decCode, decResp := postToolJSON(t, srv.URL+"/api/team/v1/decision/ask", leadEscLaunch.ToolToken, map[string]any{
		"from_decision_id": escID,
		"question":         "Token 存储用 Redis 还是 SQLite?",
		"options":          []string{"Redis", "SQLite"},
	})
	if decCode != http.StatusOK {
		t.Fatalf("leader escalated decision ask status=%d resp=%v", decCode, decResp)
	}
	decMap := decResp["decision"].(map[string]any)
	decID := decMap["id"].(string)
	if err := coord.HandleCarrierTurnCompleted(ctx, leadEscLaunch.RunID, "sess-lead-1", RunDone, "waiting_human"); err != nil {
		t.Fatal(err)
	}

	var cardMsgID string
	waitForCondition(t, 2*time.Second, "decision card sent and card_msg_id persisted", func() bool {
		d, err := store.GetDecision(ctx, decID)
		if err != nil || strings.TrimSpace(d.CardMsgID) == "" {
			return false
		}
		cardMsgID = d.CardMsgID
		return true
	})

	// Human clicks decision button -> synchronous sealed card returned; 2nd click is idempotent.
	res1 := ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTeamDecision,
		GatewayID:   "gw-lead",
		ChatID:      "oc_journey",
		ActorUserID: "ou_user_1",
		MessageID:   cardMsgID,
		TeamDecision: &control.ActionTeamDecisionResponse{
			DecisionID: decID,
			OptionID:   "SQLite",
		},
	})
	if res1 == nil || res1.ReplaceCurrentCard == nil || !strings.Contains(res1.ReplaceCurrentCard.CardTitle, "已确认") {
		t.Fatalf("expected synchronous sealed card replacement, got %+v", res1)
	}
	res2 := ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTeamDecision,
		GatewayID:   "gw-lead",
		ChatID:      "oc_journey",
		ActorUserID: "ou_user_1",
		MessageID:   cardMsgID,
		TeamDecision: &control.ActionTeamDecisionResponse{
			DecisionID: decID,
			OptionID:   "Redis",
		},
	})
	if res2 == nil || res2.ReplaceCurrentCard == nil || !strings.Contains(res2.ReplaceCurrentCard.CardBody, "SQLite") {
		t.Fatalf("expected idempotent sealed card keeping SQLite choice, got %+v", res2)
	}

	parentAfter, err := store.GetDecision(ctx, escID)
	if err != nil || parentAfter.Status != DecisionDecided || parentAfter.Decision != "SQLite" {
		t.Fatalf("expected parent escalation closed with SQLite, got %+v err=%v", parentAfter, err)
	}

	leadResumed := runtime.waitLaunch(t, "leader", 0)
	if !strings.Contains(leadResumed.Prompt, "SQLite") {
		t.Fatalf("expected leader wakeup to contain decision SQLite, got %s", leadResumed.Prompt)
	}
	sendCode, sendResp := postToolJSON(t, srv.URL+"/api/team/v1/msg/send", leadResumed.ToolToken, map[string]any{
		"to":   "role:backend",
		"text": "人类已拍板使用 SQLite，请继续完成并发布设计文档。",
	})
	if sendCode != http.StatusOK {
		t.Fatalf("leader forward decision failed: %d %v", sendCode, sendResp)
	}
	_ = coord.HandleCarrierTurnCompleted(ctx, leadResumed.RunID, "sess-lead-1", RunDone, "completed")

	beV3Launch := runtime.waitLaunch(t, "backend", 0)
	if !strings.Contains(beV3Launch.Prompt, "SQLite") {
		t.Fatalf("expected resumed prompt to contain decision SQLite, got %s", beV3Launch.Prompt)
	}

	// 6. Publish Feishu doc artifact v1 then v2 with same doc_token -> DocDeliverer called twice + group notified.
	docPath := filepath.Join(t.TempDir(), "design.md")
	_ = os.WriteFile(docPath, []byte("# OAuth2 Design\n\nDetails v1"), 0o644)
	artCode1, artResp1 := postToolJSON(t, srv.URL+"/api/team/v1/artifact/publish", beV3Launch.ToolToken, map[string]any{
		"kind":       "doc",
		"title":      "OAuth2 设计文档",
		"summary":    "初版架构",
		"local_path": docPath,
		"notify":     true,
	})
	if artCode1 != http.StatusOK {
		t.Fatalf("artifact v1 status=%d resp=%v", artCode1, artResp1)
	}
	art1 := artResp1["artifact"].(map[string]any)
	docToken := art1["docToken"].(string)
	if docToken == "" || !strings.Contains(art1["externalUrl"].(string), docToken) {
		t.Fatalf("expected doc_token + external_url, got %+v", art1)
	}

	artCode2, artResp2 := postToolJSON(t, srv.URL+"/api/team/v1/artifact/publish", beV3Launch.ToolToken, map[string]any{
		"kind":      "doc",
		"title":     "OAuth2 设计文档",
		"summary":   "补充风控细节",
		"doc_token": docToken,
		"notify":    true,
	})
	if artCode2 != http.StatusOK {
		t.Fatalf("artifact v2 status=%d resp=%v", artCode2, artResp2)
	}
	art2 := artResp2["artifact"].(map[string]any)
	if int(art2["version"].(float64)) != 2 {
		t.Fatalf("expected artifact version 2, got %+v", art2)
	}
	waitForCondition(t, 2*time.Second, "artifact notification delivered to group", func() bool {
		for _, op := range gw.snapshotOps() {
			if op.Kind == feishu.OperationSendCard &&
				strings.Contains(op.CardTitle, "OAuth2 设计文档") &&
				strings.Contains(op.CardTitle, "(v2)") &&
				len(op.CardElements) == 0 {
				return true
			}
		}
		return false
	})

	// 7. Direct controls: /status, /pause (interrupts active qa+beV3 runs), /resume, /stop.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-leader",
		ChatID:      "oc_journey",
		ActorUserID: "ou_user_1",
		MessageID:   "om_status_1",
		Text:        "/status",
	})
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-leader",
		ChatID:      "oc_journey",
		ActorUserID: "ou_user_1",
		MessageID:   "om_pause_1",
		Text:        "/pause",
	})
	proj, err := store.GetProjectByChatID(ctx, "oc_journey")
	if err != nil || proj.Status != ProjectPaused {
		t.Fatalf("expected project paused after /pause, got %+v err=%v", proj, err)
	}
	activeAfterPause, _ := store.ListActiveRuns(ctx, proj.ID)
	if len(activeAfterPause) != 0 {
		t.Fatalf("expected 0 active runs after /pause, got %d", len(activeAfterPause))
	}
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionTextMessage,
		GatewayID:   "gw-leader",
		ChatID:      "oc_journey",
		ActorUserID: "ou_user_1",
		MessageID:   "om_resume_1",
		Text:        "/resume",
	})
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:        control.ActionStop,
		GatewayID:   "gw-leader",
		ChatID:      "oc_journey",
		ActorUserID: "ou_user_1",
		MessageID:   "om_stop_1",
		Text:        "/stop",
	})
	waitForCondition(t, 2*time.Second, "stop notice delivered", func() bool {
		for _, op := range gw.snapshotOps() {
			if strings.Contains(op.Text, "已停止") {
				return true
			}
		}
		return false
	})
}

func TestNewFeishuOutboxSenderClassifies230429AsRetryable(t *testing.T) {
	gw := &fakeMultiBotFeishuGateway{
		faultFn: func(feishu.Operation) error {
			return &feishu.APIError{
				API:        "im.v1.message.create",
				Code:       230429,
				StatusCode: http.StatusTooManyRequests,
				Msg:        "frequency limit",
			}
		},
	}
	sender := NewFeishuOutboxSender(gw)
	_, retryable, err := sender.Send(context.Background(), OutboxItem{
		GatewayID:   "gw-leader",
		ChatID:      "oc_chat_a",
		MsgKind:     OutboxKindText,
		PayloadJSON: `{"text":"hello"}`,
	})
	if err == nil || !retryable {
		t.Fatalf("230429 error: retryable=%v err=%v, want retryable=true", retryable, err)
	}

	gw.faultFn = func(feishu.Operation) error {
		return &feishu.APIError{
			API:        "im.v1.message.create",
			Code:       99991663,
			StatusCode: http.StatusBadRequest,
			Msg:        "bad param",
		}
	}
	_, retryable, err = sender.Send(context.Background(), OutboxItem{
		GatewayID:   "gw-leader",
		ChatID:      "oc_chat_b",
		MsgKind:     OutboxKindText,
		PayloadJSON: `{"text":"hello"}`,
	})
	if err == nil || retryable {
		t.Fatalf("non-retryable error: retryable=%v err=%v, want retryable=false", retryable, err)
	}
}

func TestGroupIngressHandlesActionWorkspaceRootAndFatalBootErrors(t *testing.T) {
	store := openTestStore(t)
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{PollInterval: 5 * time.Millisecond})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), nil, CoordinatorConfig{
		PollInterval: 5 * time.Millisecond,
		StopTimeout:  20 * time.Millisecond,
	})
	ingress := NewGroupIngress(coord)
	ctx := context.Background()
	if _, err := store.UpsertRole(ctx, Role{
		ID:        "leader",
		Name:      "Leader",
		IsLeader:  true,
		GatewayID: "gw-leader",
		BotOpenID: "ou_leader",
		Backend:   "codex",
	}); err != nil {
		t.Fatal(err)
	}
	proj, err := store.CreateProject(ctx, Project{
		Name:         "WorkspaceRootProj",
		ChatID:       "oc_ws_root",
		LeaderRoleID: "leader",
	})
	if err != nil {
		t.Fatal(err)
	}
	targetDir := t.TempDir()

	// Bare /workspace ActionWorkspaceRoot must reply with current workspace usage instead of dropping.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:             control.ActionWorkspaceRoot,
		GatewayID:        "gw-leader",
		SurfaceSessionID: "feishu:gw-leader:chat:oc_ws_root",
		ChatID:           "oc_ws_root",
		ActorUserID:      "ou_human",
		MessageID:        "om_ws_bare",
		Text:             "/workspace",
	})
	// Explicit path via ActionWorkspaceRoot updates project workspace.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:             control.ActionWorkspaceRoot,
		GatewayID:        "gw-leader",
		SurfaceSessionID: "feishu:gw-leader:chat:oc_ws_root",
		ChatID:           "oc_ws_root",
		ActorUserID:      "ou_human",
		MessageID:        "om_ws_set",
		Text:             "/workspace " + targetDir,
	})
	if _, err := outbox.DrainOnce(ctx); err != nil {
		t.Fatal(err)
	}
	updated, err := store.GetProject(ctx, proj.ID)
	if err != nil || updated.WorkspaceRoot != targetDir {
		t.Fatalf("expected ActionWorkspaceRoot to update WorkspaceRoot=%q, got %#v err=%v", targetDir, updated, err)
	}
	var sawBareNotice bool
	for _, op := range gw.snapshotOps() {
		if strings.Contains(op.Text, "当前工作区") {
			sawBareNotice = true
			break
		}
	}
	if !sawBareNotice {
		t.Fatalf("expected bare ActionWorkspaceRoot notice in outbox, got ops=%+v", gw.snapshotOps())
	}

	if !IsFatalBootError(agentproto.ErrCodeOpenCodeAuthRequired) || !IsFatalBootError("claude executable not found") {
		t.Fatal("expected IsFatalBootError to match OpenCode error codes and executable-not-found messages")
	}
}
