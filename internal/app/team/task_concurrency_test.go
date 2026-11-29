package team

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func TestRoleSpecialtiesConcurrencyNormalizationAndSchemaCount(t *testing.T) {
	if NormalizeMaxConcurrency(0) != 1 || NormalizeMaxConcurrency(-5) != 1 || NormalizeMaxConcurrency(3) != 3 || NormalizeMaxConcurrency(99) != MaxRoleConcurrencyLimit {
		t.Fatal("unexpected NormalizeMaxConcurrency behavior")
	}

	ctx := context.Background()
	store := openTestStore(t)

	var tableCount int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&tableCount); err != nil {
		t.Fatal(err)
	}
	if tableCount > 12 {
		t.Fatalf("team.db exceeded 12-table limit: got %d", tableCount)
	}

	saved, err := store.UpsertRole(ctx, Role{
		ID:               "dev-pool",
		Name:             "普通开发",
		Archetype:        "operator",
		Specialties:      "  负责边界清晰的后端 CRUD、工具脚本、迁移与单元测试，适合高并发并行推进  ",
		MaxConcurrency:   12,
		Responsibilities: "端到端负责实现与运行证明",
		Backend:          "codex",
		GatewayID:        "gw-pool",
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.MaxConcurrency != MaxRoleConcurrencyLimit {
		t.Fatalf("expected clamped maxConcurrency=%d, got %d", MaxRoleConcurrencyLimit, saved.MaxConcurrency)
	}
	loaded, err := store.GetRole(ctx, "dev-pool")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.MaxConcurrency != MaxRoleConcurrencyLimit || !strings.Contains(loaded.Specialties, "适合高并发并行推进") {
		t.Fatalf("unexpected persisted role: %+v", loaded)
	}
}

func TestConcurrentRoleDispatchIsolationAndTokenSeparation(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, lead, _ := seedTestProject(t, store)

	poolDev, err := store.UpsertRole(ctx, Role{
		ID:               "pool-dev",
		Name:             "普通开发",
		Archetype:        "operator",
		Specialties:      "独立脚本/接口/单测并发池",
		MaxConcurrency:   3,
		Responsibilities: "写代码",
		Backend:          "codex",
		GatewayID:        "gw-pool-dev",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{
		ProjectID: proj.ID,
		RoleID:    poolDev.ID,
		Status:    MemberActive,
	}); err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), rt, CoordinatorConfig{
		StateDir: stateDir,
	})
	t.Cleanup(coord.CloseStatusCard)
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	// Create 4 distinct tasks delegated to poolDev.
	var taskIDs []string
	for i := 1; i <= 4; i++ {
		task, _, delErr := store.DelegateTask(ctx, DelegateTaskRequest{
			ProjectID:   proj.ID,
			Title:       "并发模块",
			OwnerRoleID: poolDev.ID,
		})
		if delErr != nil {
			t.Fatal(delErr)
		}
		taskIDs = append(taskIDs, task.ID)
	}
	// Enqueue an extra message on task 1 (must wait while task 1 is running) and a task-less message.
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "extra-t1",
		ProjectID:    proj.ID,
		TaskID:       taskIDs[0],
		TargetRoleID: poolDev.ID,
		FromActor:    "role:" + lead.ID,
		Content:      "task1 followup",
	})
	_, _, _ = store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "non-task-dm",
		ProjectID:    proj.ID,
		TargetRoleID: poolDev.ID,
		FromActor:    "role:" + lead.ID,
		Content:      "general chat",
	})

	// First dispatch must launch exactly 3 concurrent runs for task1, task2, task3.
	n, err := coord.DispatchOnce(ctx)
	if err != nil {
		t.Fatalf("DispatchOnce failed: %v", err)
	}
	if n != 3 {
		t.Fatalf("expected 3 concurrent dispatches capped by max_concurrency=3, got %d", n)
	}

	rt.mu.Lock()
	launches := append([]CarrierLaunchRequest(nil), rt.launches...)
	rt.mu.Unlock()
	if len(launches) != 3 {
		t.Fatalf("expected 3 launches, got %d", len(launches))
	}

	seenTasks := map[string]bool{}
	seenDirs := map[string]bool{}
	seenTokens := map[string]bool{}
	for _, l := range launches {
		if !l.TaskIsolated {
			t.Fatalf("expected TaskIsolated=true for concurrent role launch, got %+v", l)
		}
		if seenTasks[l.TaskID] || seenDirs[l.WorktreePath] || seenTokens[l.TokenFilePath] {
			t.Fatalf("expected unique task/dir/token file per concurrent launch, got %+v", launches)
		}
		seenTasks[l.TaskID] = true
		seenDirs[l.WorktreePath] = true
		seenTokens[l.TokenFilePath] = true
		if _, statErr := os.Stat(l.TokenFilePath); statErr != nil {
			t.Fatalf("expected isolated token file %q to exist: %v", l.TokenFilePath, statErr)
		}
	}
	if seenTasks[taskIDs[3]] {
		t.Fatalf("task4 must wait while 3 slots are occupied")
	}

	// Finish task 1 run with native session ID -> saved on task, NOT member; token 1 removed, token 2 kept!
	run1 := launches[0]
	run2 := launches[1]
	if err := coord.HandleCarrierTurnCompleted(ctx, run1.RunID, "sess-isolated-t1", RunDone, "completed"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(run1.TokenFilePath); !os.IsNotExist(err) {
		t.Fatalf("expected finished run1 token file removed, err=%v", err)
	}
	if _, err := os.Stat(run2.TokenFilePath); err != nil {
		t.Fatalf("run2 token file must still exist: %v", err)
	}
	t1Row, _ := store.GetTask(ctx, run1.TaskID)
	memRow, _ := store.GetProjectMember(ctx, proj.ID, poolDev.ID)
	if t1Row.NativeSessionID != "sess-isolated-t1" {
		t.Fatalf("expected session saved on task, got %+v", t1Row)
	}
	if memRow.NativeSessionID != "" {
		t.Fatalf("expected member NativeSessionID untouched during isolated run, got %q", memRow.NativeSessionID)
	}

	// Next dispatch starts task4 and leaves existing task2/task3 untouched.
	n2, err := coord.DispatchOnce(ctx)
	if err != nil {
		t.Fatalf("DispatchOnce round 2 failed: %v", err)
	}
	if n2 != 1 {
		t.Fatalf("expected 1 more task dispatched after freeing 1 slot, got %d", n2)
	}
}

func TestTaskGitWorkspaceIsolationAndConflictPreflight(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test User"},
	} {
		if _, stderr, err := runGit(ctx, repo, args...); err != nil {
			t.Fatalf("git %v: %v %s", args, err, stderr)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runGit(ctx, repo, "add", "shared.txt"); err != nil {
		t.Fatalf("git add: %v %s", err, stderr)
	}
	if _, stderr, err := runGit(ctx, repo, "commit", "-m", "initial"); err != nil {
		t.Fatalf("git commit: %v %s", err, stderr)
	}

	store := openTestStore(t)
	lead, _ := store.UpsertRole(ctx, Role{ID: "lead", Name: "负责人", Archetype: "pa-coordinator", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	poolDev, _ := store.UpsertRole(ctx, Role{ID: "dev", Name: "普通开发", Archetype: "operator", MaxConcurrency: 2, Backend: "codex", GatewayID: "gw-dev"})
	proj, _ := store.CreateProject(ctx, Project{ID: "proj-git", Name: "GitProj", ChatID: "oc_git", LeaderRoleID: lead.ID, WorkspaceRoot: repo})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: poolDev.ID, Status: MemberActive})

	stateDir := t.TempDir()
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), rt, CoordinatorConfig{StateDir: stateDir})
	t.Cleanup(coord.CloseStatusCard)
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	_, _, _ = store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "分支一", OwnerRoleID: poolDev.ID})
	_, _, _ = store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "分支二", OwnerRoleID: poolDev.ID})

	if n, err := coord.DispatchOnce(ctx); err != nil || n != 2 {
		t.Fatalf("DispatchOnce = (%d, %v)", n, err)
	}

	rt.mu.Lock()
	l1, l2 := rt.launches[0], rt.launches[1]
	rt.mu.Unlock()
	if l1.WorktreePath == l2.WorktreePath || l1.WorktreePath == repo {
		t.Fatalf("expected isolated task worktrees outside main repo, got %q and %q", l1.WorktreePath, l2.WorktreePath)
	}

	// Mutate shared.txt differently in both worktrees and commit.
	_ = os.WriteFile(filepath.Join(l1.WorktreePath, "shared.txt"), []byte("branch1-change\nline2\n"), 0o644)
	if _, stderr, err := runGit(ctx, l1.WorktreePath, "commit", "-am", "t1 change"); err != nil {
		t.Fatalf("commit t1: %v %s", err, stderr)
	}
	_ = os.WriteFile(filepath.Join(l2.WorktreePath, "shared.txt"), []byte("branch2-change\nline2\n"), 0o644)
	if _, stderr, err := runGit(ctx, l2.WorktreePath, "commit", "-am", "t2 change"); err != nil {
		t.Fatalf("commit t2: %v %s", err, stderr)
	}

	// Task 2 updates status to review -> HTTP response + leader notification carry gitReport with overlap/conflict notice!
	code, resp := postToolJSON(t, srv.URL+"/api/team/v1/task/update", l2.ToolToken, map[string]any{
		"task_id":        l2.TaskID,
		"status":         "review",
		"result_summary": "完成分支二",
	})
	if code != http.StatusOK {
		t.Fatalf("task update failed: %d %+v", code, resp)
	}
	report, _ := resp["gitReport"].(string)
	if !strings.Contains(report, "shared.txt") || !strings.Contains(report, "合并") {
		t.Fatalf("expected gitReport highlighting shared.txt conflict/overlap, got:\n%s", report)
	}
}

func TestReviewRejectionEscalationAndLeaderArbitrationReset(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)
	qa, err := store.UpsertRole(ctx, Role{
		ID:                "qa",
		Name:              "测试验收",
		Archetype:         "verify-gate",
		ReviewerIsolation: true,
		Backend:           "codex",
		GatewayID:         "gw-qa",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: qa.ID, Status: MemberActive})

	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{StateDir: t.TempDir()})
	t.Cleanup(coord.CloseStatusCard)
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	task, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "前端页面还原", OwnerRoleID: eng.ID})
	issueTok := func(role Role, runID string) string {
		_, _ = store.CreateRun(ctx, AgentRun{ID: runID, ProjectID: proj.ID, RoleID: role.ID, TaskID: task.ID, Status: RunRunning})
		return coord.Tokens().Issue(RunAuth{RunID: runID, ProjectID: proj.ID, RoleID: role.ID, TaskID: task.ID, SpecVersion: task.SpecVersion})
	}
	leadTok := issueTok(lead, "r-lead-1")
	devTok := issueTok(eng, "r-dev-1")
	qaTok := issueTok(qa, "r-qa-1")

	// Simulate 3 rejection rounds by QA -> rounds 1 & 2 go back to eng, round 3 escalates to Leader!
	for round := 1; round <= 3; round++ {
		cUpd, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/update", devTok, map[string]any{
			"task_id": task.ID, "status": "review", "result_summary": "提测",
		})
		if cUpd != http.StatusOK {
			t.Fatalf("round %d review update failed: %d", round, cUpd)
		}
		_, _ = postToolJSON(t, srv.URL+"/api/team/v1/msg/read", qaTok, nil)
		// Clear hold baseline for workroom so assign isn't held in test.
		msgs, _ := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group:#1"})
		if len(msgs) > 0 {
			maxSeq := msgs[len(msgs)-1].Seq
			coord.Ledger().RecordSeen(proj.ID, qa.ID, "#group:#1", maxSeq)
			_ = store.AdvanceReadCursor(ctx, proj.ID, qa.ID, "#group:#1", maxSeq, msgs[len(msgs)-1].ID)
		}
		cAss, rAss := postToolJSON(t, srv.URL+"/api/team/v1/task/assign", qaTok, map[string]any{
			"task":       "#1",
			"to_role_id": eng.ID,
			"reason":     "布局和间距仍未按基准还原",
		})
		if cAss != http.StatusOK {
			t.Fatalf("round %d assign failed: %d %+v", round, cAss, rAss)
		}
		curTask, _ := store.GetTask(ctx, task.ID)
		if curTask.RejectCount != round {
			t.Fatalf("round %d expected RejectCount=%d, got %d", round, round, curTask.RejectCount)
		}
		if round < 3 {
			if curTask.OwnerRoleID != eng.ID || rAss["escalatedToLeader"] == true {
				t.Fatalf("round %d should return to dev without escalation, got owner=%s resp=%+v", round, curTask.OwnerRoleID, rAss)
			}
		} else {
			if curTask.OwnerRoleID != lead.ID || rAss["escalatedToLeader"] != true {
				t.Fatalf("round 3 must escalate to leader %s, got owner=%s resp=%+v", lead.ID, curTask.OwnerRoleID, rAss)
			}
		}
	}

	// Verify Leader inbox received arbitration prompt.
	var arbContent string
	if err := store.DB().QueryRow(`SELECT content FROM inbox_messages WHERE target_role_id = ? ORDER BY created_at DESC LIMIT 1`, lead.ID).Scan(&arbContent); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(arbContent, "[连续打回仲裁 #1") || !strings.Contains(arbContent, "累计第 3 轮打回") {
		t.Fatalf("expected leader arbitration inbox content, got:\n%s", arbContent)
	}

	// Leader reassigns to eng -> reject_count resets to 0.
	msgs, _ := store.ListMessages(ctx, ListMessagesQuery{ProjectID: proj.ID, Target: "#group:#1"})
	if len(msgs) > 0 {
		coord.Ledger().RecordSeen(proj.ID, lead.ID, "#group:#1", msgs[len(msgs)-1].Seq)
	}
	cLead, _ := postToolJSON(t, srv.URL+"/api/team/v1/task/assign", leadTok, map[string]any{
		"task":       "#1",
		"to_role_id": eng.ID,
		"reason":     "我已核对截图，只修按钮位置后提交",
	})
	if cLead != http.StatusOK {
		t.Fatalf("leader reassign failed: %d", cLead)
	}
	resetTask, _ := store.GetTask(ctx, task.ID)
	if resetTask.RejectCount != 0 || resetTask.OwnerRoleID != eng.ID {
		t.Fatalf("expected RejectCount reset to 0 after leader assign, got %+v", resetTask)
	}
}

func TestStandingPromptFullSpecialtiesStatusCardMultiSlotAndBotAddedNotice(t *testing.T) {
	longSpec := strings.Repeat("前端组件还原与高保真页面实现；", 8) // > 80 chars, must NOT be truncated!
	proj := Project{ID: "p1", Name: "Multi", ChatID: "oc_multi", LeaderRoleID: "lead"}
	lead := Role{ID: "lead", Name: "负责人", Archetype: "pa-coordinator", IsLeader: true, Backend: "codex", MaxConcurrency: 1}
	feDev := Role{ID: "fe", Name: "前端开发", Archetype: "operator", Backend: "codex", ModelProfile: "kimi", Specialties: longSpec, MaxConcurrency: 3}

	prompt := BuildStandingPrompt(proj, lead, []RosterMemberInfo{
		{Role: lead, MemberStatus: MemberActive},
		{Role: feDev, MemberStatus: MemberActive, ActiveBusy: true, ActiveRunCount: 2},
	}, "/tmp/lead")
	if !strings.Contains(prompt, longSpec) {
		t.Fatalf("expected full unclipped specialties in roster, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "并发=2/3") || !strings.Contains(prompt, "执行中(2/3)") {
		t.Fatalf("expected concurrent slot summary in roster, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "连续打回仲裁") {
		t.Fatalf("expected arbitration rule in leader SOP, got:\n%s", prompt)
	}

	_, h1 := BuildStableStandingPromptForHash(proj, lead, []RosterMemberInfo{
		{Role: lead, MemberStatus: MemberActive},
		{Role: feDev, MemberStatus: MemberActive, ActiveBusy: false, ActiveRunCount: 0},
	}, "/tmp/lead")
	_, h2 := BuildStableStandingPromptForHash(proj, lead, []RosterMemberInfo{
		{Role: lead, MemberStatus: MemberActive},
		{Role: feDev, MemberStatus: MemberActive, ActiveBusy: true, ActiveRunCount: 2},
	}, "/tmp/lead")
	if h1 != h2 {
		t.Fatal("expected BuildStableStandingPromptForHash to ignore ActiveRunCount churn")
	}

	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	op, _ := BuildProjectStatusCardOperation(ProjectStatusSnapshot{
		Project: proj,
		Roles:   map[string]Role{lead.ID: lead, feDev.ID: feDev},
		Members: []ProjectMember{
			{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive},
			{ProjectID: proj.ID, RoleID: feDev.ID, Status: MemberActive},
		},
		Tasks: []Task{
			{ID: "t1", TaskNumber: 1, Title: "登录页", Status: TaskRunning, OwnerRoleID: feDev.ID},
			{ID: "t2", TaskNumber: 2, Title: "设置页", Status: TaskRunning, OwnerRoleID: feDev.ID},
		},
		ActiveRuns: []ActiveRunSnapshot{
			{RunID: "r1", RoleID: feDev.ID, TaskID: "t1", Phase: "改文件", StartedAt: now.Add(-2 * time.Minute)},
			{RunID: "r2", RoleID: feDev.ID, TaskID: "t2", Phase: "跑测试", StartedAt: now.Add(-40 * time.Second)},
		},
		GatewayID:   "gw-lead",
		GeneratedAt: now,
	}, true)
	if !strings.Contains(op.CardBody, "前端开发 (2/3)") || !strings.Contains(op.CardBody, "#1 改文件(2m)") || !strings.Contains(op.CardBody, "#2 跑测试(40s)") {
		t.Fatalf("expected compact multi-slot member line on status card, got:\n%s", op.CardBody)
	}
	if !strings.Contains(op.CardSubtitle, "2 个并发槽位") {
		t.Fatalf("expected concurrent slot subtitle, got %q", op.CardSubtitle)
	}

	// Test welcoming newly joined bot in existing project.
	ctx := context.Background()
	store := openTestStore(t)
	gw := &fakeMultiBotFeishuGateway{}
	outbox := NewOutboxWorker(store, NewFeishuOutboxSender(gw), OutboxConfig{})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{StateDir: t.TempDir()})
	t.Cleanup(coord.CloseStatusCard)
	ingress := NewGroupIngress(coord)
	// Checker rejects gw-extra initially so proj doesn't pre-enroll it.
	_, _ = store.UpsertRole(ctx, Role{ID: "lead", Name: "负责人", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	_, _ = store.UpsertRole(ctx, Role{ID: "extra", Name: "前端开发", Specialties: "UI 页面", MaxConcurrency: 2, Backend: "codex", GatewayID: "gw-extra"})
	_, _ = store.CreateProject(ctx, Project{ID: "proj-e", Name: "Existing", ChatID: "oc_exist", LeaderRoleID: "lead"})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: "proj-e", RoleID: "lead", Status: MemberActive})

	ingress.HandleGroupAction(ctx, control.Action{
		Kind: control.ActionFeishuBotAddedToGroup, GatewayID: "gw-extra", ChatID: "oc_exist", ActorUserID: "ou_owner",
	})
	drainTestOutbox(t, ctx, outbox)
	ops := gw.snapshotOps()
	foundNotice := false
	for _, item := range ops {
		if item.Kind == feishu.OperationSendText && strings.Contains(item.Text, "已加入本项目协作") && strings.Contains(item.Text, "UI 页面") {
			foundNotice = true
			break
		}
	}
	if !foundNotice {
		raw, _ := json.Marshal(ops)
		t.Fatalf("expected lightweight join notice when adding new role to existing project, got %s", string(raw))
	}
}
