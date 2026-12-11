package team

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type fakeAnnouncementClient struct {
	mu       sync.Mutex
	revision int
	content  string
	getCalls int
	err      error
}

func (f *fakeAnnouncementClient) GetChatAnnouncement(_ context.Context, _, _ string) (feishu.ProjectChatAnnouncementMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getCalls++
	if f.err != nil {
		return feishu.ProjectChatAnnouncementMeta{}, f.err
	}
	return feishu.ProjectChatAnnouncementMeta{RevisionID: f.revision, AnnouncementType: "docx"}, nil
}

func (f *fakeAnnouncementClient) ReadChatAnnouncementText(_ context.Context, _, _ string) (feishu.ProjectChatAnnouncement, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return feishu.ProjectChatAnnouncement{}, f.err
	}
	return feishu.ProjectChatAnnouncement{RevisionID: f.revision, Content: f.content}, nil
}

func (f *fakeAnnouncementClient) ReplaceChatAnnouncement(_ context.Context, _, _, markdown string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	f.revision++
	f.content = markdown
	return f.revision, nil
}

func TestHandbookSyncNoticeStandingPromptAndHashRefresh(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)

	nowMu := sync.Mutex{}
	curNow := time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC)
	ann := &fakeAnnouncementClient{
		revision: 1,
		content:  "## 协作与开发原则\n- 协作粒度：只看最终结果\n- Git: repo/main",
	}
	rt := &fakeCarrierRuntime{}
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), nil, rt, CoordinatorConfig{
		StateDir:           t.TempDir(),
		Now:                func() time.Time { nowMu.Lock(); defer nowMu.Unlock(); return curNow },
		AnnouncementClient: ann,
	})
	t.Cleanup(coord.CloseStatusCard)

	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "hb-1",
		ProjectID:    proj.ID,
		TargetRoleID: eng.ID,
		FromActor:    "human:owner",
		Content:      "请修复登录页",
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce #1: n=%d err=%v", n, err)
	}
	rt.mu.Lock()
	launch1 := rt.launches[0]
	rt.mu.Unlock()
	if !strings.Contains(launch1.Prompt, "## 1.8 本项目共享手册") || !strings.Contains(launch1.Prompt, "只看最终结果") {
		t.Fatalf("expected handbook in fresh prompt, got:\n%s", launch1.Prompt)
	}
	if strings.Contains(launch1.StandingPrompt, "## 1.8 本项目共享手册") {
		t.Fatalf("expected static StandingPrompt to exclude volatile handbook, got:\n%s", launch1.StandingPrompt)
	}
	if err := coord.HandleCarrierTurnCompleted(ctx, launch1.RunID, "sess-hb-1", RunDone, "done"); err != nil {
		t.Fatal(err)
	}

	// Lightweight group sync notice was enqueued for rev 1.
	msgs, err := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	foundRev1Notice := false
	for _, m := range msgs {
		if strings.Contains(m.Body, "已同步最新版群公告「项目手册」(rev 1)") {
			foundRev1Notice = true
			break
		}
	}
	if !foundRev1Notice {
		t.Fatalf("expected lightweight sync notice for rev 1, msgs=%+v", msgs)
	}

	// Within cooldown (<5s), DispatchOnce does not re-hit Feishu announcement API.
	prevCalls := ann.getCalls
	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "hb-2", ProjectID: proj.ID, TargetRoleID: eng.ID, FromActor: "human:owner", Content: "继续下一项",
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce #2: n=%d err=%v", n, err)
	}
	if ann.getCalls != prevCalls {
		t.Fatalf("expected cooldown to skip GetChatAnnouncement, calls went from %d to %d", prevCalls, ann.getCalls)
	}
	rt.mu.Lock()
	launch2 := rt.launches[1]
	rt.mu.Unlock()
	if err := coord.HandleCarrierTurnCompleted(ctx, launch2.RunID, "sess-hb-1", RunDone, "done"); err != nil {
		t.Fatal(err)
	}

	// Advance clock past cooldown and simulate human editing group announcement -> rev 2.
	nowMu.Lock()
	curNow = curNow.Add(10 * time.Second)
	nowMu.Unlock()
	ann.mu.Lock()
	ann.revision = 2
	ann.content = "## 协作与开发原则\n- 协作粒度：精管互动模式，需要和人类先确认细节"
	ann.mu.Unlock()

	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "hb-3", ProjectID: proj.ID, TargetRoleID: lead.ID, FromActor: "human:owner", Content: "按新规范来",
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce #3: n=%d err=%v", n, err)
	}
	rt.mu.Lock()
	launch3 := rt.launches[2]
	rt.mu.Unlock()
	if !strings.Contains(launch3.Prompt, "精管互动模式") {
		t.Fatalf("expected updated handbook rev 2 in prompt, got:\n%s", launch3.Prompt)
	}
	if strings.Contains(launch3.StandingPrompt, "精管互动模式") || launch2.StandingPrompt != launch1.StandingPrompt {
		t.Fatalf("expected StandingPrompt prefix to exclude handbook and stay identical across turns")
	}
	msgs, _ = store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group", Limit: 20})
	foundRev2Notice := false
	for _, m := range msgs {
		if strings.Contains(m.Body, "已同步最新版群公告「项目手册」(rev 2)") {
			foundRev2Notice = true
			break
		}
	}
	if !foundRev2Notice {
		t.Fatalf("expected lightweight sync notice for rev 2, msgs=%+v", msgs)
	}
}

func TestHandbookCLILeaderWriteDedupAndPermissionDegrade(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)

	ann := &fakeAnnouncementClient{revision: 9, content: ""}
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir:           t.TempDir(),
		AnnouncementClient: ann,
	})
	t.Cleanup(coord.CloseStatusCard)

	if _, _, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "Lead init", OwnerRoleID: lead.ID}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "Eng task", OwnerRoleID: eng.ID}); err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 2 {
		t.Fatalf("DispatchOnce = (%d, %v)", n, err)
	}
	var leadTok, engTok string
	rt.mu.Lock()
	for _, l := range rt.launches {
		if l.RoleID == lead.ID {
			leadTok = l.ToolToken
		} else if l.RoleID == eng.ID {
			engTok = l.ToolToken
		}
	}
	rt.mu.Unlock()

	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	// Non-leader cannot write handbook.
	var errOut bytes.Buffer
	err := RunCLIWithIO(ctx, []string{"--url", srv.URL, "--token", engTok, "handbook", "set", "--preset", "fine"}, nil, nil, &bytes.Buffer{}, &errOut)
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected HTTP 403 for non-leader handbook set, got %v", err)
	}

	// Leader sets preset `fine` -> writes to announcement rev 10 and caches in DB.
	var out bytes.Buffer
	if err := RunCLIWithIO(ctx, []string{"--url", srv.URL, "--token", leadTok, "handbook", "set", "--preset", "fine"}, nil, nil, &out, &errOut); err != nil {
		t.Fatalf("leader handbook set failed: %v", err)
	}
	var setResp struct {
		AnnouncementSynced bool `json:"announcementSynced"`
		SavedLocally       bool `json:"savedLocally"`
		Revision           int  `json:"revision"`
	}
	if err := json.Unmarshal(out.Bytes(), &setResp); err != nil {
		t.Fatalf("decode handbook set output: %v (%s)", err, out.String())
	}
	if !setResp.AnnouncementSynced || setResp.Revision != 10 {
		t.Fatalf("unexpected handbook set output: %+v (%s)", setResp, out.String())
	}

	// Force sync immediately after our own write must NOT emit a duplicate "已同步最新版群公告" notice.
	_, syncRes, err := coord.SyncProjectHandbook(ctx, proj.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if syncRes.Notified {
		t.Fatal("own handbook write triggered redundant sync notice")
	}

	// Presets & get commands succeed.
	out.Reset()
	if err := RunCLIWithIO(ctx, []string{"--url", srv.URL, "--token", engTok, "handbook", "presets"}, nil, nil, &out, &errOut); err != nil {
		t.Fatalf("handbook presets failed: %v", err)
	}
	if !strings.Contains(out.String(), "精管互动模式") || !strings.Contains(out.String(), "只看最终结果") {
		t.Fatalf("unexpected presets output: %s", out.String())
	}

	// Permission failure on write degrades gracefully and still persists locally.
	ann.mu.Lock()
	ann.err = &feishu.APIError{API: "docx.v1.chat.announcement.get", Code: 232014, Msg: "only owner"}
	ann.mu.Unlock()
	out.Reset()
	if err := RunCLIWithIO(ctx, []string{"--url", srv.URL, "--token", leadTok, "handbook", "set", "--content", "## 协作原则\n- 本地降级保存"}, nil, nil, &out, &errOut); err != nil {
		t.Fatalf("degraded handbook set failed: %v", err)
	}
	setResp = struct {
		AnnouncementSynced bool `json:"announcementSynced"`
		SavedLocally       bool `json:"savedLocally"`
		Revision           int  `json:"revision"`
	}{}
	if err := json.Unmarshal(out.Bytes(), &setResp); err != nil {
		t.Fatalf("decode degraded handbook set output: %v (%s)", err, out.String())
	}
	if !setResp.SavedLocally || setResp.AnnouncementSynced {
		t.Fatalf("expected graceful local degrade output, got: %+v (%s)", setResp, out.String())
	}
	saved, _ := store.GetProject(ctx, proj.ID)
	if !strings.Contains(saved.HandbookContent, "本地降级保存") {
		t.Fatalf("expected local DB persistence on Feishu write failure, got %q", saved.HandbookContent)
	}
}

func TestGroupOnboardingAsksUserWhenAnnouncementEmpty(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	lead, err := store.UpsertRole(ctx, Role{
		ID:        "lead-onboard",
		Name:      "总控",
		IsLeader:  true,
		Archetype: "pa-coordinator",
		Backend:   "codex",
		GatewayID: "gw-lead",
	})
	if err != nil {
		t.Fatal(err)
	}

	ann := &fakeAnnouncementClient{revision: 1, content: ""}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), nil, &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir:           t.TempDir(),
		AnnouncementClient: ann,
	})
	t.Cleanup(coord.CloseStatusCard)
	ingress := NewGroupIngress(coord)

	ingress.HandleGroupAction(ctx, control.Action{
		Kind:      control.ActionFeishuBotAddedToGroup,
		GatewayID: lead.GatewayID,
		ChatID:    "oc_new_group_empty",
	})
	proj, err := store.GetProjectByChatID(ctx, "oc_new_group_empty")
	if err != nil {
		t.Fatal(err)
	}
	if cnt := store.CountPendingInboxForRole(ctx, proj.ID, lead.ID); cnt != 0 {
		t.Fatalf("expected 0 onboarding inbox items on empty announcement, got %d", cnt)
	}
	inboxMsg, err := store.ClaimNextInbox(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if inboxMsg != nil {
		t.Fatalf("expected no static onboarding quiz inbox item for empty announcement, got %+v", inboxMsg)
	}

	// Second new group WITH existing announcement loads it directly without onboarding prompt.
	ann.mu.Lock()
	ann.revision = 4
	ann.content = "## 协作与开发原则\n- 已有规范"
	ann.mu.Unlock()
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:      control.ActionFeishuBotAddedToGroup,
		GatewayID: lead.GatewayID,
		ChatID:    "oc_new_group_prefilled",
	})
	proj2, err := store.GetProjectByChatID(ctx, "oc_new_group_prefilled")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(proj2.HandbookContent, "已有规范") {
		t.Fatalf("expected prefilled announcement loaded into project handbook, got %+v", proj2)
	}
	if cnt := store.CountPendingInboxForRole(ctx, proj2.ID, lead.ID); cnt != 0 {
		t.Fatalf("expected zero onboarding inbox when announcement already present, got %d", cnt)
	}
}

func TestWorkspaceModeAwarePromptsAndHandbookCrossNodeRules(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	remoteRole := Role{
		ID:       "dev-linux",
		Name:     "后端开发",
		NodeID:   "linux-deepl2",
		Backend:  "codex",
		IsLeader: false,
	}
	baseMsg := InboxMessage{
		ID:        "inb_1",
		FromActor: "user:ou_1",
		Content:   "实现功能并交接",
	}

	// 1. Non-Git Seed mode must NOT advise `teamctl git sync/push`; must mandate `teamctl exchange put/get`.
	nonGitProj := Project{
		ID:                     "proj-seed",
		Name:                   "非Git快照项目",
		PrimaryWorkspaceNodeID: LocalNodeID,
		SeedObjectID:           "obj_seed123",
		HandbookContent:        "# 项目手册\n- Git/非Git按实际工作区模式",
	}
	nonGitStanding := BuildStandingPrompt(nonGitProj, remoteRole, nil, "/tmp/team")
	if !strings.Contains(nonGitStanding, "非 Git 资料快照") || !strings.Contains(nonGitStanding, "手册公共信息跨机使用铁律") {
		t.Fatalf("standing prompt missing non-git workspace summary or cross-node handbook rule: %s", nonGitStanding)
	}
	nonGitPrompt, err := BuildRunPromptWithOptions(ctx, store, nonGitProj, remoteRole, nil, baseMsg, RunPromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(nonGitPrompt, "切勿依赖 `teamctl git push/sync`") || !strings.Contains(nonGitPrompt, "teamctl exchange put <path>") {
		t.Fatalf("expected non-git run prompt to warn against git push/sync and require exchange put/get, got:\n%s", nonGitPrompt)
	}

	// 2. Unbound remote default directory must also clarify no Git relay and exchange:// handoff.
	defaultProj := Project{
		ID:                     "proj-default",
		Name:                   "未绑定默认项目",
		PrimaryWorkspaceNodeID: LocalNodeID,
	}
	defaultPrompt, err := BuildRunPromptWithOptions(ctx, store, defaultProj, remoteRole, nil, baseMsg, RunPromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(defaultPrompt, "未启用 Git 中继") || !strings.Contains(defaultPrompt, "/workspace <git仓库路径>") {
		t.Fatalf("expected unbound default run prompt to explain no git relay, got:\n%s", defaultPrompt)
	}

	// 3. Git relay mode explicitly enables git sync/push + exchange for artifacts.
	gitProj := Project{
		ID:                     "proj-git",
		Name:                   "Git中继项目",
		PrimaryWorkspaceNodeID: LocalNodeID,
		GitRelayBareDir:        "/tmp/bare.git",
	}
	gitPrompt, err := BuildRunPromptWithOptions(ctx, store, gitProj, remoteRole, nil, baseMsg, RunPromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gitPrompt, "已启用 Git 中继；拉取跨机同事分支前先执行 `teamctl git sync`") || !strings.Contains(gitPrompt, "teamctl git push") {
		t.Fatalf("expected git relay run prompt guidance, got:\n%s", gitPrompt)
	}
	for _, p := range ListHandbookPresets() {
		if !strings.Contains(p.Template, "项目公共知识（跨机可读约定）") || !strings.Contains(p.Template, "teamctl exchange put/get") {
			t.Fatalf("preset %q missing cross-machine public knowledge guidance: %s", p.ID, p.Template)
		}
	}
}
