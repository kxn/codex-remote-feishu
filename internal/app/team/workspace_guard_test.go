package team

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func initWorkspaceGuardTestRepo(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	raw := t.TempDir()
	repo := raw
	if resolved, err := filepath.EvalSymlinks(raw); err == nil && resolved != "" {
		repo = resolved
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test User"},
		{"config", "user.email", "test@example.local"},
	} {
		if _, stderr, err := runGit(ctx, repo, args...); err != nil {
			t.Fatalf("git %v: %v %s", args, err, stderr)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runGit(ctx, repo, "add", "README.md"); err != nil {
		t.Fatalf("git add: %v %s", err, stderr)
	}
	if _, stderr, err := runGit(ctx, repo, "commit", "-m", "initial"); err != nil {
		t.Fatalf("git commit: %v %s", err, stderr)
	}
	return repo
}

func TestPromptIsolationHidesMainRepoFromNonLeaderWorkers(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	mainRepo := "/tmp/fake-main-repo"
	worktreeDir := "/tmp/fake-wt-designer"
	branch := "team/proj-1/designer"

	lead := Role{ID: "lead", Name: "负责人", Archetype: "pa-coordinator", IsLeader: true, Backend: "codex"}
	designer := Role{ID: "designer", Name: "设计", Archetype: "designer", IsLeader: false, Backend: "claude"}
	proj := Project{ID: "proj-1", Name: "Demo", WorkspaceRoot: mainRepo, ParticipationMode: "full_auto"}
	task := &Task{ID: "task-1", TaskNumber: 1, Title: "前端页面", Status: TaskRunning}
	msg := InboxMessage{ID: "in-1", ProjectID: proj.ID, TargetRoleID: designer.ID, Content: "请实现 web/index.html"}

	leadStanding, _ := BuildStableStandingPromptForRoleKit(proj, lead, nil, nil, "", "")
	if !strings.Contains(leadStanding, mainRepo) {
		t.Fatalf("expected leader standing prompt to retain main workspace root, got:\n%s", leadStanding)
	}
	workerStanding, _ := BuildStableStandingPromptForRoleKit(proj, designer, nil, nil, "", "")
	if strings.Contains(workerStanding, mainRepo) {
		t.Fatalf("expected non-leader standing prompt NOT to leak main workspace root %q, got:\n%s", mainRepo, workerStanding)
	}
	if !strings.Contains(workerStanding, "隔离 worktree") {
		t.Fatalf("expected non-leader standing prompt to include worktree boundary rule, got:\n%s", workerStanding)
	}

	workerPrompt, err := BuildRunPromptWithOptions(ctx, store, proj, designer, task, msg, RunPromptOptions{
		WorktreePath: worktreeDir,
		GitBranch:    branch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(workerPrompt, mainRepo) {
		t.Fatalf("expected non-leader isolated run prompt NOT to expose main repo %q, got:\n%s", mainRepo, workerPrompt)
	}
	if !strings.Contains(workerPrompt, worktreeDir) || !strings.Contains(workerPrompt, branch) || !strings.Contains(workerPrompt, "工作目录铁律") {
		t.Fatalf("expected isolated worktree, branch, and iron rule in non-leader prompt, got:\n%s", workerPrompt)
	}

	nonGitPrompt, err := BuildRunPromptWithOptions(ctx, store, proj, designer, task, msg, RunPromptOptions{
		WorktreePath: mainRepo,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(nonGitPrompt, mainRepo) || !strings.Contains(nonGitPrompt, "当前工作目录") {
		t.Fatalf("expected non-isolated fallback prompt to retain working dir, got:\n%s", nonGitPrompt)
	}
}

func TestSingleConcurrencyTaskRecordsWorktreeAndBlocksMainWorkspacePollution(t *testing.T) {
	ctx := context.Background()
	repo := initWorkspaceGuardTestRepo(t)
	store := openTestStore(t)

	lead, _ := store.UpsertRole(ctx, Role{ID: "lead", Name: "负责人", Archetype: "pa-coordinator", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	designer, _ := store.UpsertRole(ctx, Role{ID: "designer", Name: "前端设计", Archetype: "designer", MaxConcurrency: 1, Backend: "claude", GatewayID: "gw-design"})
	qa, _ := store.UpsertRole(ctx, Role{ID: "qa", Name: "测试", Archetype: "verify-gate", ReviewerIsolation: true, MaxConcurrency: 1, Backend: "codex", GatewayID: "gw-qa"})
	proj, _ := store.CreateProject(ctx, Project{ID: "proj-wg", Name: "WGProj", ChatID: "oc_wg", LeaderRoleID: lead.ID, WorkspaceRoot: repo})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: designer.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: qa.ID, Status: MemberActive})

	stateDir := t.TempDir()
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), rt, CoordinatorConfig{StateDir: stateDir})
	t.Cleanup(coord.CloseStatusCard)
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "极简前端页", OwnerRoleID: designer.ID})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce designer = (%d, %v)", n, err)
	}

	rt.mu.Lock()
	launchDesign := rt.launches[0]
	rt.mu.Unlock()
	if launchDesign.WorktreePath == "" || launchDesign.WorktreePath == repo {
		t.Fatalf("expected isolated worktree for single-concurrency designer, got %q", launchDesign.WorktreePath)
	}
	storedTask, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if storedTask.WorktreePath != launchDesign.WorktreePath || !strings.Contains(storedTask.GitBranch, designer.ID) {
		t.Fatalf("expected single-concurrency task worktree & branch persisted, got wt=%q branch=%q", storedTask.WorktreePath, storedTask.GitBranch)
	}
	if strings.Contains(launchDesign.Prompt, repo) {
		t.Fatalf("expected designer prompt not to expose main repo %q, got:\n%s", repo, launchDesign.Prompt)
	}

	// Simulate Finding #1: designer writes web/index.html directly to main repo while its own worktree stays clean.
	pollutedDir := filepath.Join(repo, "web")
	if err := os.MkdirAll(pollutedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pollutedDir, "index.html"), []byte("<h1>polluted</h1>\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, resp := postToolJSON(t, srv.URL+"/api/team/v1/task/update", launchDesign.ToolToken, map[string]any{
		"task_id":        task.ID,
		"status":         "review",
		"result_summary": "交付 web/index.html",
	})
	if code != http.StatusConflict || resp["error"] != "main_workspace_polluted" {
		t.Fatalf("expected HTTP 409 main_workspace_polluted when writing directly to main repo, got %d %+v", code, resp)
	}
	stillInProg, _ := store.GetTask(ctx, task.ID)
	if stillInProg.Status != TaskRunning {
		t.Fatalf("expected blocked task to stay running, got %s", stillInProg.Status)
	}

	// Move work into designer's isolated worktree, commit it, and clean main repo -> review succeeds with gitReport!
	if err := os.RemoveAll(pollutedDir); err != nil {
		t.Fatal(err)
	}
	wtWeb := filepath.Join(launchDesign.WorktreePath, "web")
	if err := os.MkdirAll(wtWeb, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtWeb, "index.html"), []byte("<h1>isolated</h1>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runGit(ctx, launchDesign.WorktreePath, "add", "web/index.html"); err != nil {
		t.Fatalf("git add wt: %v %s", err, stderr)
	}
	if _, stderr, err := runGit(ctx, launchDesign.WorktreePath, "commit", "-m", "feat: add web ui"); err != nil {
		t.Fatalf("git commit wt: %v %s", err, stderr)
	}

	code, resp = postToolJSON(t, srv.URL+"/api/team/v1/task/update", launchDesign.ToolToken, map[string]any{
		"task_id":        task.ID,
		"status":         "review",
		"result_summary": "已迁回隔离 worktree 并提交",
	})
	if code != http.StatusOK {
		t.Fatalf("expected review transition after clean isolation, got %d %+v", code, resp)
	}
	report, _ := resp["gitReport"].(string)
	if !strings.Contains(report, "web/index.html") {
		t.Fatalf("expected CollectTaskGitReport to report web/index.html on designer branch, got:\n%s", report)
	}
	_ = coord.HandleCarrierTurnCompleted(ctx, launchDesign.RunID, "sess-design", RunDone, "done")

	// Assign to verify-gate (qa) -> must NOT overwrite task.WorktreePath/GitBranch owned by designer.
	if _, _, err := store.AssignTask(ctx, proj.ID, task.ID, lead.ID, "请独立验收", qa.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	afterQA, _ := store.GetTask(ctx, task.ID)
	if afterQA.WorktreePath != storedTask.WorktreePath || afterQA.GitBranch != storedTask.GitBranch {
		t.Fatalf("expected verify-gate not to overwrite implementation worktree/branch, got wt=%q branch=%q", afterQA.WorktreePath, afterQA.GitBranch)
	}
}

func TestMainWorkspaceGuardConcurrentSafetyAndCompletionAudit(t *testing.T) {
	ctx := context.Background()
	repo := initWorkspaceGuardTestRepo(t)
	store := openTestStore(t)

	lead, _ := store.UpsertRole(ctx, Role{ID: "lead", Name: "负责人", Archetype: "pa-coordinator", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	dev, _ := store.UpsertRole(ctx, Role{ID: "dev", Name: "开发", Archetype: "operator", MaxConcurrency: 1, Backend: "codex", GatewayID: "gw-dev"})
	designer, _ := store.UpsertRole(ctx, Role{ID: "designer", Name: "前端设计", Archetype: "designer", MaxConcurrency: 1, Backend: "claude", GatewayID: "gw-design"})
	proj, _ := store.CreateProject(ctx, Project{ID: "proj-conc", Name: "ConcProj", ChatID: "oc_conc", LeaderRoleID: lead.ID, WorkspaceRoot: repo})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: lead.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: dev.ID, Status: MemberActive})
	_, _ = store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: designer.ID, Status: MemberActive})

	stateDir := t.TempDir()
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(stateDir), NewTokenRegistry(), rt, CoordinatorConfig{StateDir: stateDir})
	t.Cleanup(coord.CloseStatusCard)
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	tDev, _, _ := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "后端", OwnerRoleID: dev.ID})
	_, _, _ = store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: proj.ID, Title: "前端", OwnerRoleID: designer.ID})
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 2 {
		t.Fatalf("DispatchOnce = (%d, %v)", n, err)
	}
	rt.mu.Lock()
	var launchDev, launchDesign CarrierLaunchRequest
	for _, l := range rt.launches {
		if l.RoleID == dev.ID {
			launchDev = l
		} else if l.RoleID == designer.ID {
			launchDesign = l
		}
	}
	rt.mu.Unlock()

	// Innocent dev commits in its own worktree while peer designer pollutes main repo!
	if err := os.WriteFile(filepath.Join(launchDev.WorktreePath, "server.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, _ = runGit(ctx, launchDev.WorktreePath, "add", "server.go")
	_, _, _ = runGit(ctx, launchDev.WorktreePath, "commit", "-m", "feat: server")
	if err := os.WriteFile(filepath.Join(repo, "leak.txt"), []byte("oops\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Dev should NOT be blocked (otherActive > 0 && dev has worktree changes), but warning must surface!
	code, resp := postToolJSON(t, srv.URL+"/api/team/v1/task/update", launchDev.ToolToken, map[string]any{
		"task_id":        tDev.ID,
		"status":         "review",
		"result_summary": "后端完成",
	})
	if code != http.StatusOK {
		t.Fatalf("expected concurrent innocent worker not to be blocked, got %d %+v", code, resp)
	}
	report, _ := resp["gitReport"].(string)
	if !strings.Contains(report, "leak.txt") || !strings.Contains(report, "主工作区污染提醒") {
		t.Fatalf("expected pollution warning in gitReport, got:\n%s", report)
	}

	// Dev completes cleanly, leaving designer as the sole active non-leader run with main repo leak -> turn completion alerts Leader!
	_ = coord.HandleCarrierTurnCompleted(ctx, launchDev.RunID, "sess-dev", RunDone, "done")
	_ = coord.HandleCarrierTurnCompleted(ctx, launchDesign.RunID, "sess-des", RunDone, "done")

	rows, err := store.DB().Query(`SELECT target_role_id, from_actor, content FROM inbox_messages WHERE project_id = ?`, proj.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var foundAlert bool
	for rows.Next() {
		var targetRole, fromActor, content string
		if scanErr := rows.Scan(&targetRole, &fromActor, &content); scanErr != nil {
			t.Fatal(scanErr)
		}
		if targetRole == lead.ID && fromActor == "system:workspace-guard" && strings.Contains(content, "leak.txt") {
			foundAlert = true
		}
	}
	if !foundAlert {
		t.Fatalf("expected system:workspace-guard alert in leader inbox")
	}
}
