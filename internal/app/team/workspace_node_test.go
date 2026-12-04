package team

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestParseAndFormatNodeWorkspaceSpec(t *testing.T) {
	tests := []struct {
		raw      string
		wantNode string
		wantPath string
	}{
		{raw: "", wantNode: LocalNodeID, wantPath: ""},
		{raw: "/var/workspaces/repo", wantNode: LocalNodeID, wantPath: "/var/workspaces/repo"},
		{raw: `D:\repos\app`, wantNode: LocalNodeID, wantPath: `D:\repos\app`},
		{raw: "C:/work/proj", wantNode: LocalNodeID, wantPath: "C:/work/proj"},
		{raw: "node:local:/opt/work", wantNode: LocalNodeID, wantPath: "/opt/work"},
		{raw: `win-dev-01:D:\repos\app`, wantNode: "win-dev-01", wantPath: `D:\repos\app`},
		{raw: "mac-studio:/Volumes/Work/app", wantNode: "mac-studio", wantPath: "/Volumes/Work/app"},
		{raw: "https://github.com/org/repo.git", wantNode: LocalNodeID, wantPath: "https://github.com/org/repo.git"},
	}
	for _, tc := range tests {
		gotNode, gotPath := ParseNodeWorkspaceSpec(tc.raw)
		if gotNode != tc.wantNode || gotPath != tc.wantPath {
			t.Errorf("ParseNodeWorkspaceSpec(%q) = (%q, %q), want (%q, %q)", tc.raw, gotNode, gotPath, tc.wantNode, tc.wantPath)
		}
	}

	if got := FormatNodeWorkspaceSpec(LocalNodeID, "/var/workspaces/repo"); got != "/var/workspaces/repo" {
		t.Fatalf("FormatNodeWorkspaceSpec local = %q", got)
	}
	if got := FormatNodeWorkspaceSpec("win-dev-01", `D:\repos\app`); got != `win-dev-01:D:\repos\app` {
		t.Fatalf("FormatNodeWorkspaceSpec remote = %q", got)
	}
}

func TestPureRemoteWorkspaceAllowsLocalRoleAndShowsRosterNodeStatus(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	wm := NewWorkspaceManager(tmp)
	wm.SetSeedLoader(func(_ context.Context, _, path string) error {
		return writeWorkspaceSeedArchive(t, path, map[string]string{"source.txt": "remote seed"})
	})

	// 1. Non-Git pure-remote project on win-dev-01 (D:\repos\app does NOT exist on Linux Hub).
	nonGitProj := Project{
		ID:                     "proj-remote-nongit",
		WorkspaceRoot:          `D:\assets\missing-on-hub`,
		PrimaryWorkspaceNodeID: "win-dev-01",
		SeedObjectID:           "obj_seed_123",
	}
	memDir, err := wm.EnsureMemberWorkspace(ctx, nonGitProj, "role-hub-qa")
	if err != nil {
		t.Fatalf("EnsureMemberWorkspace non-git remote failed: %v", err)
	}
	if memDir == "" || !strings.HasPrefix(memDir, tmp) {
		t.Fatalf("expected isolated Hub workspace dir under %s, got %q", tmp, memDir)
	}
	taskDir, _, err := wm.EnsureTaskWorkspace(ctx, nonGitProj, Task{ID: "t1", TaskNumber: 1})
	if err != nil || taskDir == "" {
		t.Fatalf("EnsureTaskWorkspace non-git remote failed: %v", err)
	}

	// 2. Git pure-remote project backed by Hub bare relay dir -> local role gets real git worktree.
	srcRepo := filepath.Join(tmp, "src-repo")
	bareDir := filepath.Join(tmp, "git-relay", "proj-remote-git.git")
	runTestGitTeam(t, "", "init", srcRepo)
	runTestGitTeam(t, srcRepo, "config", "user.email", "t@example.com")
	runTestGitTeam(t, srcRepo, "config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(srcRepo, "main.go"), []byte("package main\n"), 0o644)
	runTestGitTeam(t, srcRepo, "add", "main.go")
	runTestGitTeam(t, srcRepo, "commit", "-m", "base")
	runTestGitTeam(t, "", "init", "--bare", bareDir)
	runTestGitTeam(t, srcRepo, "push", bareDir, "HEAD:refs/team/base")

	gitProj := Project{
		ID:                     "proj-remote-git",
		WorkspaceRoot:          `D:\repos\missing-on-hub`,
		PrimaryWorkspaceNodeID: "win-dev-01",
		GitRelayBareDir:        bareDir,
	}
	wtDir, err := wm.EnsureMemberWorkspace(ctx, gitProj, "role-hub-lead")
	if err != nil {
		t.Fatalf("EnsureMemberWorkspace git bare failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wtDir, "main.go")); err != nil {
		t.Fatalf("expected synced file main.go in Hub worktree from bare relay: %v", err)
	}

	// Verify StandingPrompt roster displays remote node ID & online/offline status.
	sp := BuildStandingPromptWithRoleKit(gitProj, Role{ID: "lead", Name: "Lead", IsLeader: true}, []RosterMemberInfo{
		{Role: Role{ID: "win-dev", Name: "WinDev", NodeID: "win-dev-01", Backend: "codex"}, MemberStatus: MemberActive, NodeOnline: true},
		{Role: Role{ID: "mac-ui", Name: "MacUI", NodeID: "mac-studio", Backend: "claude"}, MemberStatus: MemberActive, NodeOnline: false},
	}, nil, "", "")
	if !strings.Contains(sp, "node=`win-dev-01`(在线)") || !strings.Contains(sp, "node=`mac-studio`(离线)") {
		t.Fatalf("expected node online/offline visibility in standing prompt roster, got:\n%s", sp)
	}
}

func runTestGitTeam(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestRemoteSessionAffinityAndLocalUpgradeIsolation(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	if _, err := store.UpsertNode(ctx, NodeRecord{ID: "win-dev-01", Hostname: "win-dev-01", Status: NodeOnline}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertRole(ctx, Role{ID: "r-local", Name: "LocalDev", Backend: "codex", NodeID: LocalNodeID, MaxConcurrency: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertRole(ctx, Role{ID: "r-win", Name: "WinDev", Backend: "codex", NodeID: "win-dev-01", MaxConcurrency: 2}); err != nil {
		t.Fatal(err)
	}
	proj, err := store.CreateProject(ctx, Project{ID: "proj-aff", Name: "ProjAff", ChatID: "oc_aff", LeaderRoleID: "r-local"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: "r-local", Status: MemberActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: "r-win", Status: MemberActive}); err != nil {
		t.Fatal(err)
	}

	// 1. RecordMemberSessionTurnOnNode updates session_node_id, and empty nodeID preserves it.
	if err := store.RecordMemberSessionTurnOnNode(ctx, proj.ID, "r-win", "sess-win-1", "win-dev-01", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordMemberSessionTurn(ctx, proj.ID, "r-win", "sess-win-2", time.Now()); err != nil {
		t.Fatal(err)
	}
	winMember, err := store.GetProjectMember(ctx, proj.ID, "r-win")
	if err != nil {
		t.Fatal(err)
	}
	if winMember.NativeSessionID != "sess-win-2" || winMember.SessionNodeID != "win-dev-01" {
		t.Fatalf("unexpected winMember session/node: %+v", winMember)
	}

	// 2. ClaimTask stamps assigned_node_id with claimer role's NodeID.
	task, _, err := store.CreateTask(ctx, CreateTaskRequest{
		ProjectID: proj.ID,
		Title:     "Unassigned task",
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimTask(ctx, proj.ID, task.ID, "r-win")
	if err != nil {
		t.Fatal(err)
	}
	if claimed.AssignedNodeID != "win-dev-01" {
		t.Fatalf("expected ClaimTask AssignedNodeID=win-dev-01, got %q", claimed.AssignedNodeID)
	}

	// 3. Cross-node session affinity check on local execution must drop stale remote session ID.
	coord := NewCoordinator(store, nil, nil, nil, nil, CoordinatorConfig{})
	localRole, _ := store.GetRole(ctx, "r-local")
	localMem := ProjectMember{ProjectID: proj.ID, RoleID: "r-local", NativeSessionID: "stale-remote-sess", SessionNodeID: "win-dev-01"}
	claimed.NativeSessionID = "stale-task-remote-sess"
	execCtx, err := coord.prepareRunExecutionContext(ctx, proj, localRole, localMem, &claimed, time.Now())
	if err != nil {
		t.Fatalf("prepareRunExecutionContext: %v", err)
	}
	if execCtx.sessionID != "" || !execCtx.isFreshSession {
		t.Fatalf("expected mismatched task node session dropped for local role, got %+v", execCtx)
	}
	execNonIso, err := coord.prepareRunExecutionContext(ctx, proj, Role{ID: "r-local", Name: "LocalDev", Backend: "codex", NodeID: LocalNodeID, MaxConcurrency: 1}, localMem, nil, time.Now())
	if err != nil {
		t.Fatalf("prepareRunExecutionContext non-iso: %v", err)
	}
	if execNonIso.sessionID != "" || !execNonIso.isFreshSession {
		t.Fatalf("expected mismatched member node session dropped for local role, got %+v", execNonIso)
	}

	// 4. Hub HasActiveRunsForBackend must ignore active runs on remote nodes.
	coord.mu.Lock()
	coord.activeRuns["run-remote-codex"] = &activeRunHandle{
		run:     AgentRun{ID: "run-remote-codex", ProjectID: proj.ID, RoleID: "r-win", NodeID: "win-dev-01", Status: RunRunning},
		backend: agentproto.BackendCodex,
	}
	coord.mu.Unlock()
	if coord.HasActiveRunsForBackend(agentproto.BackendCodex) {
		t.Fatal("expected remote codex run NOT to block local hub codex upgrade")
	}
	coord.mu.Lock()
	coord.activeRuns["run-local-codex"] = &activeRunHandle{
		run:     AgentRun{ID: "run-local-codex", ProjectID: proj.ID, RoleID: "r-local", NodeID: LocalNodeID, Status: RunRunning},
		backend: agentproto.BackendCodex,
	}
	coord.mu.Unlock()
	if !coord.HasActiveRunsForBackend(agentproto.BackendCodex) {
		t.Fatal("expected local codex run to report busy for local hub codex upgrade")
	}
}
