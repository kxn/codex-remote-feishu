package team

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type fakeInviteCall struct {
	GatewayID string
	ChatID    string
	BotAppIDs []string
}

type fakeChatMemberInviter struct {
	mu    sync.Mutex
	calls []fakeInviteCall
	fn    func(gatewayID, chatID string, botAppIDs []string) (ChatInviteResult, error)
}

func (f *fakeChatMemberInviter) AddChatBots(_ context.Context, gatewayID, chatID string, botAppIDs []string) (ChatInviteResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, fakeInviteCall{
		GatewayID: gatewayID,
		ChatID:    chatID,
		BotAppIDs: append([]string(nil), botAppIDs...),
	})
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(gatewayID, chatID, botAppIDs)
	}
	return ChatInviteResult{}, nil
}

func runCLIWithErr(args []string, baseURL, token string) (string, error) {
	var stdout, stderr bytes.Buffer
	env := []string{"TEAMCTL_URL=" + baseURL, "TEAMCTL_TOKEN=" + token}
	err := RunCLI(context.Background(), args, env, &stdout, &stderr)
	return stdout.String() + stderr.String(), err
}

func issueActiveTestToken(t *testing.T, ctx context.Context, store *Store, coord *Coordinator, projectID, roleID string) string {
	t.Helper()
	runID := NewID("run")
	if _, err := store.CreateRun(ctx, AgentRun{
		ID:                runID,
		ProjectID:         projectID,
		RoleID:            roleID,
		CarrierInstanceID: "inst-" + runID,
		Status:            RunRunning,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	return coord.tokens.Issue(RunAuth{
		RunID:     runID,
		ProjectID: projectID,
		RoleID:    roleID,
	})
}

func TestSoloLeaderCandidatePoolVisibilityAndPrompt(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	lead, err := store.UpsertRole(ctx, Role{
		ID: "leader", Name: "总负责人", Archetype: "pa-coordinator",
		IsLeader: true, Backend: "codex", GatewayID: "gw-lead", BotAppID: "cli_lead",
	})
	if err != nil {
		t.Fatal(err)
	}
	feDev, err := store.UpsertRole(ctx, Role{
		ID: "fe", Name: "前端开发", Archetype: "operator",
		Backend: "claude", ModelProfile: "claude-opus", MaxConcurrency: 2,
		Specialties: "React UI 交互设计与视觉还原", GatewayID: "gw-fe", BotAppID: "cli_fe",
	})
	if err != nil {
		t.Fatal(err)
	}
	unbound, err := store.UpsertRole(ctx, Role{
		ID: "unbound", Name: "未绑定角色", Archetype: "verify-gate",
		Backend: "codex", Specialties: "独立盲审测试",
	})
	if err != nil {
		t.Fatal(err)
	}

	proj, err := store.CreateProject(ctx, Project{
		Name: "新项目群", ChatID: "oc_solo_1", LeaderRoleID: lead.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{
		ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive,
	}); err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: stateDir,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()
	coord.SetToolBaseURL(srv.URL)

	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "solo:1",
		ProjectID:    proj.ID,
		TargetRoleID: lead.ID,
		FromActor:    "user:u1",
		Content:      "帮忙开发一个前端管理界面并安排测试",
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce = (%d, %v)", n, err)
	}

	rt.mu.Lock()
	launch := rt.launches[0]
	rt.mu.Unlock()

	for _, want := range []string{
		"## 2.6 协调者默认研发工作流",
		"teamctl channel invite",
	} {
		if !strings.Contains(launch.StandingPrompt, want) {
			t.Fatalf("expected standing prompt to contain %q, got:\n%s", want, launch.StandingPrompt)
		}
	}
	for _, want := range []string{
		"后台可按需拉入的候选队员",
		feDev.Name,
		feDev.Specialties,
		"claude/claude-opus",
		"并发上限=2",
		unbound.Name,
		"[未绑定飞书机器人，需人类先在后台绑定]",
	} {
		if !strings.Contains(launch.Prompt, want) {
			t.Fatalf("expected fresh prompt to contain candidate roster %q, got:\n%s", want, launch.Prompt)
		}
	}

	out := runCLIOK(t, srv.URL, launch.ToolToken, "channel", "members")
	var parsed struct {
		OK             bool                `json:"ok"`
		Members        []map[string]any    `json:"members"`
		AvailableRoles []CandidateRoleView `json:"availableRoles"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("parse channel members JSON: %v\nraw=%s", err, out)
	}
	if len(parsed.Members) != 1 || len(parsed.AvailableRoles) != 2 {
		t.Fatalf("expected 1 member and 2 availableRoles, got members=%d available=%d", len(parsed.Members), len(parsed.AvailableRoles))
	}
	var seenFE, seenUnbound bool
	for _, item := range parsed.AvailableRoles {
		if item.RoleID == feDev.ID && item.CanInvite && item.MaxConcurrency == 2 {
			seenFE = true
		}
		if item.RoleID == unbound.ID && !item.CanInvite {
			seenUnbound = true
		}
	}
	if !seenFE || !seenUnbound {
		t.Fatalf("unexpected availableRoles breakdown: %+v", parsed.AvailableRoles)
	}
}

func TestChannelInviteBatchingImmediateDelegateAndBotAddedDedup(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	lead, _ := store.UpsertRole(ctx, Role{
		ID: "leader", Name: "总负责人", Archetype: "pa-coordinator",
		IsLeader: true, Backend: "codex", GatewayID: "gw-lead", BotAppID: "cli_lead",
	})
	var specialists []Role
	for i := 1; i <= 6; i++ {
		r, err := store.UpsertRole(ctx, Role{
			ID:             "spec-" + string(rune('0'+i)),
			Name:           "专员" + string(rune('A'+i-1)),
			Backend:        "codex",
			MaxConcurrency: 2,
			Specialties:    "专项开发",
			GatewayID:      "gw-spec-" + string(rune('0'+i)),
			BotAppID:       "cli_spec_" + string(rune('0'+i)),
			BotOpenID:      "ou_spec_" + string(rune('0'+i)),
		})
		if err != nil {
			t.Fatal(err)
		}
		specialists = append(specialists, r)
	}

	proj, _ := store.CreateProject(ctx, Project{
		Name: "多人动态拉群", ChatID: "oc_batch_invite", LeaderRoleID: lead.ID,
	})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{
		ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive,
	})

	stateDir := t.TempDir()
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{})
	inviter := &fakeChatMemberInviter{}
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(stateDir), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir:      stateDir,
		MemberInviter: inviter,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	leadTok := issueActiveTestToken(t, ctx, store, coord, proj.ID, lead.ID)

	// Invite 6 roles via repeatable flags + comma-separated refs -> triggers 2 serial batches (5 + 1).
	args := []string{
		"channel", "invite",
		"--role", specialists[0].Name + "," + specialists[1].ID,
		"--role", specialists[2].ID,
		"--role", specialists[3].ID,
		"--role", specialists[4].Name,
		"--role", specialists[5].ID,
	}
	inviteOut := runCLIOK(t, srv.URL, leadTok, args...)
	var resp struct {
		OK               bool             `json:"ok"`
		FallbackRequired bool             `json:"fallbackRequired"`
		Invited          []map[string]any `json:"invited"`
	}
	if err := json.Unmarshal([]byte(inviteOut), &resp); err != nil {
		t.Fatalf("parse invite output: %v\nraw=%s", err, inviteOut)
	}
	if !resp.OK || resp.FallbackRequired || len(resp.Invited) != 6 {
		t.Fatalf("unexpected invite response: %+v", resp)
	}

	inviter.mu.Lock()
	calls := append([]fakeInviteCall(nil), inviter.calls...)
	inviter.mu.Unlock()
	if len(calls) != 2 || len(calls[0].BotAppIDs) != 5 || len(calls[1].BotAppIDs) != 1 {
		t.Fatalf("expected 2 serial batches of sizes [5, 1], got %+v", calls)
	}
	if calls[0].GatewayID != lead.GatewayID || calls[0].ChatID != proj.ChatID {
		t.Fatalf("expected invite call with leader gateway %q & chat %q, got %+v", lead.GatewayID, proj.ChatID, calls[0])
	}

	// Verify invited member is immediately active and Leader can create + assign task in same turn.
	taskOut := runCLIOK(t, srv.URL, leadTok,
		"task", "create", "--title", "编写接口", "--desc", "立刻开工", "--assignee", specialists[0].ID,
	)
	if !strings.Contains(taskOut, "编写接口") {
		t.Fatalf("expected immediate task creation for newly invited role, got: %s", taskOut)
	}

	if _, err := outbox.DrainOnce(ctx); err != nil {
		t.Fatalf("outbox DrainOnce: %v", err)
	}
	joinNoticeCount := 0
	for _, op := range gw.ops {
		if op.Kind == feishu.OperationSendText && strings.Contains(op.Text, "已加入本项目协作") {
			joinNoticeCount++
		}
	}
	if joinNoticeCount != 6 {
		t.Fatalf("expected 6 lightweight join notices, got %d (ops=%+v)", joinNoticeCount, gw.ops)
	}

	// Subsequent Feishu bot.added event for the already-active member must NOT emit a duplicate join notice.
	ingress := NewGroupIngress(coord)
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:      control.ActionFeishuBotAddedToGroup,
		GatewayID: specialists[0].GatewayID,
		ChatID:    proj.ChatID,
	})
	if _, err := outbox.DrainOnce(ctx); err != nil {
		t.Fatalf("outbox DrainOnce after BotAdded: %v", err)
	}
	joinNoticeAfter := 0
	for _, op := range gw.ops {
		if op.Kind == feishu.OperationSendText && strings.Contains(op.Text, "已加入本项目协作") {
			joinNoticeAfter++
		}
	}
	if joinNoticeAfter != 6 {
		t.Fatalf("expected duplicate BotAdded event to stay idempotent at 6 notices, got %d", joinNoticeAfter)
	}
}

func TestChannelInviteLeaderOnlyAndFallbackErrors(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	lead, _ := store.UpsertRole(ctx, Role{
		ID: "leader", Name: "Lead", IsLeader: true, Backend: "codex", GatewayID: "gw-lead", BotAppID: "cli_lead",
	})
	eng, _ := store.UpsertRole(ctx, Role{
		ID: "eng", Name: "Eng", Backend: "codex", GatewayID: "gw-eng", BotAppID: "cli_eng",
	})
	qa, _ := store.UpsertRole(ctx, Role{
		ID: "qa", Name: "QA", Backend: "codex", GatewayID: "gw-qa", BotAppID: "cli_qa",
	})
	proj, _ := store.CreateProject(ctx, Project{Name: "GuardProj", ChatID: "oc_guard", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberActive})

	inviter := &fakeChatMemberInviter{}
	stateDir := t.TempDir()
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir:      stateDir,
		MemberInviter: inviter,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	engTok := issueActiveTestToken(t, ctx, store, coord, proj.ID, eng.ID)
	leadTok := issueActiveTestToken(t, ctx, store, coord, proj.ID, lead.ID)

	// Non-leader blocked with HTTP 403.
	if out, err := runCLIWithErr([]string{"channel", "invite", "--role", qa.ID}, srv.URL, engTok); err == nil || (!strings.Contains(out, "leader_only") && !strings.Contains(err.Error(), "leader_only")) {
		t.Fatalf("expected non-leader 403 leader_only, got err=%v out=%s", err, out)
	}

	assertFallback := func(name string, stub func() (ChatInviteResult, error), wantReason string) {
		t.Helper()
		inviter.mu.Lock()
		inviter.fn = func(_, _ string, _ []string) (ChatInviteResult, error) { return stub() }
		inviter.mu.Unlock()

		out := runCLIOK(t, srv.URL, leadTok, "channel", "invite", "--role", qa.ID)
		var resp map[string]any
		if err := json.Unmarshal([]byte(out), &resp); err != nil {
			t.Fatalf("%s invalid json: %v", name, err)
		}
		if resp["fallbackRequired"] != true {
			t.Fatalf("%s expected fallbackRequired=true, got %+v", name, resp)
		}
		if wantReason != "" && resp["reason"] != wantReason {
			t.Fatalf("%s expected reason=%q, got %+v", name, wantReason, resp)
		}
		if hint, _ := resp["manualActionHint"].(string); strings.TrimSpace(hint) == "" {
			t.Fatalf("%s expected non-empty manualActionHint, got %+v", name, resp)
		}
		if _, err := store.GetProjectMember(ctx, proj.ID, qa.ID); err == nil {
			t.Fatalf("%s must not add fake active member into project_members", name)
		}
	}

	assertFallback("missing_permission", func() (ChatInviteResult, error) {
		return ChatInviteResult{}, &feishu.APIError{
			API:        "im.v1.chat.members.create",
			Code:       99991672,
			Msg:        "no permission",
			StatusCode: http.StatusForbidden,
		}
	}, "missing_permission")

	assertFallback("group_invite_restricted", func() (ChatInviteResult, error) {
		return ChatInviteResult{}, &feishu.APIError{
			API:  "im.v1.chat.members.create",
			Code: 232014,
			Msg:  "only group owner or admin can add members",
		}
	}, "group_invite_restricted")

	assertFallback("pending_approval", func() (ChatInviteResult, error) {
		return ChatInviteResult{PendingApprovalIDs: []string{qa.BotAppID}}, nil
	}, "")
}

func TestCrossGroupTeamHomeConcurrencyAndTwoTierMemoryIsolation(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	lead, err := store.UpsertRole(ctx, Role{
		ID: "leader", Name: "总负责人", Archetype: "pa-coordinator",
		IsLeader: true, MaxConcurrency: 1, Backend: "codex", GatewayID: "gw-lead",
	})
	if err != nil {
		t.Fatal(err)
	}
	projA, _ := store.CreateProject(ctx, Project{Name: "群A项目", ChatID: "oc_iso_a", LeaderRoleID: lead.ID})
	projB, _ := store.CreateProject(ctx, Project{Name: "群B项目", ChatID: "oc_iso_b", LeaderRoleID: lead.ID})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: projA.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: projB.ID, RoleID: lead.ID, Status: MemberActive})

	stateDir := t.TempDir()
	homeA, err := EnsureProjectRoleHome(stateDir, projA.ID, lead.ID)
	if err != nil {
		t.Fatal(err)
	}
	secretNoteA := "PROJECT_A_ONLY_SECRET_TOKEN_XYZ"
	if err := os.WriteFile(filepath.Join(homeA, "MEMORY.md"), []byte("# A\n- "+secretNoteA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutMemory(ctx, Memory{
		Scope:   MemoryScopeRole,
		ScopeID: lead.ID,
		Key:     "global_coding_style",
		Content: "CROSS_PROJECT_ROLE_MEMORY_RULE",
	}); err != nil {
		t.Fatal(err)
	}

	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: stateDir,
	})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()
	coord.SetToolBaseURL(srv.URL)

	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{DedupKey: "iso:a", ProjectID: projA.ID, TargetRoleID: lead.ID, Content: "处理项目 A"})
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{DedupKey: "iso:b", ProjectID: projB.ID, TargetRoleID: lead.ID, Content: "处理项目 B"})

	if n, err := coord.DispatchOnce(ctx); err != nil || n != 2 {
		t.Fatalf("DispatchOnce across two groups = (%d, %v), want 2 concurrent group runs", n, err)
	}

	rt.mu.Lock()
	var launchA, launchB CarrierLaunchRequest
	for _, l := range rt.launches {
		switch l.ProjectID {
		case projA.ID:
			launchA = l
		case projB.ID:
			launchB = l
		}
	}
	rt.mu.Unlock()

	if launchA.TeamHomeDir == "" || launchB.TeamHomeDir == "" || launchA.TeamHomeDir == launchB.TeamHomeDir {
		t.Fatalf("expected distinct TeamHomeDir per project, A=%q B=%q", launchA.TeamHomeDir, launchB.TeamHomeDir)
	}
	if launchA.TokenFilePath == "" || launchB.TokenFilePath == "" || launchA.TokenFilePath == launchB.TokenFilePath {
		t.Fatalf("expected distinct TokenFilePath per project, A=%q B=%q", launchA.TokenFilePath, launchB.TokenFilePath)
	}
	if !strings.Contains(launchA.Prompt, secretNoteA) {
		t.Fatalf("expected Project A prompt to read Project A MEMORY.md")
	}
	if strings.Contains(launchB.Prompt, secretNoteA) {
		t.Fatalf("Project B prompt must NOT leak Project A MEMORY.md:\n%s", launchB.Prompt)
	}
	if !strings.Contains(launchA.Prompt, "CROSS_PROJECT_ROLE_MEMORY_RULE") || !strings.Contains(launchB.Prompt, "CROSS_PROJECT_ROLE_MEMORY_RULE") {
		t.Fatalf("expected role-scoped SQLite memory to inject into both projects")
	}

	// Completing Project B clears Project B's token file, leaving Project A's token intact and valid.
	if err := coord.HandleCarrierTurnCompleted(ctx, launchB.RunID, "sess-b-1", RunDone, "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(launchB.TokenFilePath); !os.IsNotExist(err) {
		t.Fatalf("expected Project B token file removed after completion, stat err=%v", err)
	}
	var outBuf, errBuf bytes.Buffer
	err = RunCLIWithIO(ctx, []string{"channel", "members"}, []string{
		"TEAMCTL_URL=" + srv.URL,
		"TEAMCTL_TOKEN_FILE=" + launchA.TokenFilePath,
	}, strings.NewReader(""), &outBuf, &errBuf)
	if err != nil || !strings.Contains(outBuf.String(), projA.ID) {
		t.Fatalf("expected Project A token file to remain valid for project A after B finished: err=%v out=%s errBuf=%s", err, outBuf.String(), errBuf.String())
	}

	// Verify independent .standing-prompt.json files under Project A and Project B team-home directories.
	coord.RecordRunBinding(ctx, launchA.RunID, "sess-a-1", "turn-a-1")
	if _, err := os.Stat(filepath.Join(launchA.TeamHomeDir, standingPromptLedgerFile)); err != nil {
		t.Fatalf("expected independent standing prompt ledger for project A: %v", err)
	}
	if _, err := os.Stat(filepath.Join(launchB.TeamHomeDir, standingPromptLedgerFile)); err != nil {
		t.Fatalf("expected independent standing prompt ledger for project B: %v", err)
	}
}
