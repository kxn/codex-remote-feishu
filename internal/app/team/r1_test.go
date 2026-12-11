package team

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func TestStoreMigrateFromLegacyTenTableDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy_team.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyDDL := []string{
		`CREATE TABLE roles (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			is_leader INTEGER NOT NULL DEFAULT 0,
			responsibilities TEXT NOT NULL DEFAULT '',
			backend TEXT NOT NULL,
			model_profile TEXT NOT NULL DEFAULT '',
			gateway_id TEXT NOT NULL DEFAULT '',
			bot_app_id TEXT NOT NULL DEFAULT '',
			bot_open_id TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE projects (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			chat_id TEXT NOT NULL UNIQUE,
			leader_role_id TEXT NOT NULL DEFAULT '',
			workspace_root TEXT NOT NULL DEFAULT '',
			repo_origin TEXT NOT NULL DEFAULT '',
			participation_mode TEXT NOT NULL DEFAULT 'standard',
			doc_home_token TEXT NOT NULL DEFAULT '',
			wiki_space_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE project_members (
			project_id TEXT NOT NULL,
			role_id TEXT NOT NULL,
			worktree_path TEXT NOT NULL DEFAULT '',
			native_session_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			joined_at TEXT NOT NULL,
			PRIMARY KEY (project_id, role_id)
		);`,
		`CREATE TABLE tasks (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			parent_task_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			owner_role_id TEXT NOT NULL DEFAULT '',
			thread_root_msg_id TEXT NOT NULL DEFAULT '',
			spec_version INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'pending',
			result_summary TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE inbox_messages (
			id TEXT PRIMARY KEY,
			dedup_key TEXT NOT NULL UNIQUE,
			project_id TEXT NOT NULL,
			task_id TEXT NOT NULL DEFAULT '',
			target_role_id TEXT NOT NULL,
			from_actor TEXT NOT NULL DEFAULT '',
			source_msg_id TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL,
			attachments_json TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT 'pending',
			created_at TEXT NOT NULL,
			claimed_at TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE agent_runs (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			role_id TEXT NOT NULL,
			task_id TEXT NOT NULL DEFAULT '',
			carrier_instance_id TEXT NOT NULL DEFAULT '',
			native_session_id TEXT NOT NULL DEFAULT '',
			native_turn_id TEXT NOT NULL DEFAULT '',
			worktree_path TEXT NOT NULL DEFAULT '',
			spec_version INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			exit_reason TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL,
			ended_at TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE artifacts (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			task_id TEXT NOT NULL DEFAULT '',
			author_role_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			title TEXT NOT NULL,
			version INTEGER NOT NULL DEFAULT 1,
			external_url TEXT NOT NULL DEFAULT '',
			doc_token TEXT NOT NULL DEFAULT '',
			local_path TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);`,
		`CREATE TABLE memories (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL,
			scope_id TEXT NOT NULL DEFAULT '',
			key TEXT NOT NULL,
			content TEXT NOT NULL,
			source_msg_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			version INTEGER NOT NULL DEFAULT 1,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE human_decisions (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			task_id TEXT NOT NULL DEFAULT '',
			requested_by_role_id TEXT NOT NULL,
			question TEXT NOT NULL,
			options_json TEXT NOT NULL DEFAULT '[]',
			card_msg_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			decision TEXT NOT NULL DEFAULT '',
			decided_by TEXT NOT NULL DEFAULT '',
			decided_at TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE outbox (
			id TEXT PRIMARY KEY,
			gateway_id TEXT NOT NULL,
			chat_id TEXT NOT NULL,
			reply_to_msg_id TEXT NOT NULL DEFAULT '',
			thread_id TEXT NOT NULL DEFAULT '',
			msg_kind TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			external_msg_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			attempts INTEGER NOT NULL DEFAULT 0,
			next_retry_at TEXT NOT NULL,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`INSERT INTO roles (id, name, is_leader, responsibilities, backend, created_at, updated_at) VALUES ('r1', 'Lead', 1, 'Coordinate', 'codex', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`,
		`INSERT INTO projects (id, name, chat_id, leader_role_id, created_at, updated_at) VALUES ('p1', 'LegacyProj', 'oc_legacy', 'r1', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`,
		`INSERT INTO project_members (project_id, role_id, joined_at) VALUES ('p1', 'r1', '2026-01-01T00:00:00Z');`,
	}
	for _, stmt := range legacyDDL {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatalf("seed legacy stmt failed: %v", err)
		}
	}
	_ = rawDB.Close()

	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore on legacy db failed: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	r, err := store.GetRole(ctx, "r1")
	if err != nil || r.Name != "Lead" || r.ReviewerIsolation {
		t.Fatalf("unexpected migrated role: %+v err=%v", r, err)
	}
	r.Archetype = "pa-coordinator"
	r.ReviewerIsolation = true
	if _, err := store.UpsertRole(ctx, r); err != nil {
		t.Fatal(err)
	}
	rReload, err := store.GetRole(ctx, "r1")
	if err != nil || rReload.Archetype != "pa-coordinator" || !rReload.ReviewerIsolation {
		t.Fatalf("reloaded role mismatch: %+v err=%v", rReload, err)
	}

	// Second open is strictly idempotent.
	_ = store.Close()
	store2, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("second OpenStore failed: %v", err)
	}
	_ = store2.Close()
}

func TestEnsureTeamctlWrapperHeredocAndTaskCompletionAutoWake(t *testing.T) {
	stateDir := t.TempDir()
	binaryPath := "/opt/bin/codex-remote"
	if runtime.GOOS == "windows" {
		binaryPath = filepath.Join(stateDir, "codex-remote.exe")
		if err := os.WriteFile(binaryPath, []byte("MZ-fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	binDir, err := EnsureTeamctlWrapper(stateDir, binaryPath)
	if err != nil {
		t.Fatal(err)
	}
	if binDir == "" {
		t.Fatal("expected non-empty wrapper binDir")
	}
	env := PrependPathEnv([]string{"PATH=/usr/bin:/bin"}, binDir)
	if !strings.HasPrefix(envutil.LookupOrEmpty(env, "PATH"), binDir) {
		t.Fatalf("PATH missing wrapper dir prefix: %v", env)
	}
	if runtime.GOOS != "windows" {
		data, err := os.ReadFile(filepath.Join(binDir, "teamctl"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "exec '/opt/bin/codex-remote' teamctl") {
			t.Fatalf("unexpected wrapper script: %s", string(data))
		}
		if out, err := exec.Command("sh", "-n", filepath.Join(binDir, "teamctl")).CombinedOutput(); err != nil {
			t.Fatalf("wrapper syntax invalid: %v out=%s", err, string(out))
		}
	}

	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)
	qa, err := store.UpsertRole(context.Background(), Role{
		ID: "qa", Name: "QA", Archetype: "verify-gate", ReviewerIsolation: true, Backend: "opencode", GatewayID: "gw-qa",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProjectMember(context.Background(), ProjectMember{ProjectID: proj.ID, RoleID: qa.ID, Status: MemberActive}); err != nil {
		t.Fatal(err)
	}

	coord := NewCoordinator(store, nil, nil, NewTokenRegistry(), nil, CoordinatorConfig{})
	srv := httptest.NewServer(NewToolHandler(coord))
	defer srv.Close()

	ctx := context.Background()
	parentTask, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Parent Epic", OwnerRoleID: lead.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	subTask, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, ParentTaskID: parentTask.ID, Title: "Child API", OwnerRoleID: eng.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := store.CreateRun(ctx, AgentRun{
		ProjectID: proj.ID, RoleID: eng.ID, TaskID: subTask.ID, SpecVersion: 1, Status: RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	engToken := coord.Tokens().Issue(RunAuth{
		RunID: run.ID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: subTask.ID, SpecVersion: 1,
	})
	cliEnv := []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + engToken}

	// Test stdin heredoc mode when --text is omitted.
	var stdout, stderr bytes.Buffer
	heredocBody := "line 1 with 'quotes' and $VARS\nline 2"
	if err := RunCLIWithIO(ctx, []string{"msg", "send", "--to", "group"}, cliEnv, strings.NewReader(heredocBody), &stdout, &stderr); err != nil {
		t.Fatalf("stdin msg send failed: %v stderr=%s", err, stderr.String())
	}
	var sentOut struct {
		OK       bool   `json:"ok"`
		OutboxID string `json:"outboxId"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &sentOut); err != nil || !sentOut.OK || sentOut.OutboxID == "" {
		t.Fatalf("unexpected msg send output: %s err=%v", stdout.String(), err)
	}
	outItem, err := store.GetOutboxItem(ctx, sentOut.OutboxID)
	if err != nil || !strings.Contains(outItem.PayloadJSON, "quotes") {
		t.Fatalf("outbox item missing stdin text: %+v err=%v", outItem, err)
	}

	// Mark pending inbox for lead done so ClaimNextInbox only sees our completion wake.
	for {
		claimed, err := store.ClaimNextInbox(ctx, store.nowUTC())
		if err != nil {
			t.Fatal(err)
		}
		if claimed == nil {
			break
		}
		_ = store.MarkInboxDone(ctx, claimed.ID)
	}

	stdout.Reset()
	stderr.Reset()
	if err := RunCLIWithIO(ctx, []string{"task", "update", "--status", "done", "--summary", "Verified with go test"}, cliEnv, nil, &stdout, &stderr); err != nil {
		t.Fatalf("task update failed: %v stderr=%s", err, stderr.String())
	}

	wakeMsg, err := store.ClaimNextInbox(ctx, store.nowUTC())
	if err != nil || wakeMsg == nil {
		t.Fatalf("expected parent owner wake inbox after subtask completion, got %+v err=%v", wakeMsg, err)
	}
	if wakeMsg.TargetRoleID != lead.ID || !strings.Contains(wakeMsg.Content, "Verified with go test") {
		t.Fatalf("unexpected auto-wake message: %+v", wakeMsg)
	}
}

type fakeMembershipChecker struct {
	present map[string]bool
}

func (f fakeMembershipChecker) IsBotInChat(_ context.Context, gatewayID, chatID string) (bool, error) {
	return f.present[gatewayID+":"+chatID], nil
}

func TestRealGroupMembershipSyncAddAndRemove(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	lead, _ := store.UpsertRole(ctx, Role{ID: "lead", Name: "Lead", IsLeader: true, Backend: "codex", GatewayID: "gw-lead"})
	eng, _ := store.UpsertRole(ctx, Role{ID: "eng", Name: "Eng", Backend: "claude", GatewayID: "gw-eng"})
	outsider, _ := store.UpsertRole(ctx, Role{ID: "outsider", Name: "Outsider", Backend: "opencode", GatewayID: "gw-outsider"})

	outbox := NewOutboxWorker(store, OutboxSenderFunc(func(_ context.Context, it OutboxItem) (string, bool, error) {
		return "om_" + it.ID, false, nil
	}), OutboxConfig{})
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, outbox, nil, NewTokenRegistry(), rt, CoordinatorConfig{StopTimeout: 20 * time.Millisecond})
	ingress := NewGroupIngress(coord)
	ingress.SetMembershipChecker(fakeMembershipChecker{
		present: map[string]bool{
			"gw-lead:oc_sync": true,
			"gw-eng:oc_sync":  true,
		},
	})

	// Trigger BotAdded from lead -> outsider is NOT in chat, so excluded from project_members.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:             control.ActionFeishuBotAddedToGroup,
		GatewayID:        "gw-lead",
		SurfaceSessionID: "feishu:gw-lead:chat:oc_sync",
		ChatID:           "oc_sync",
		ActorUserID:      "ou_owner",
	})

	proj, err := store.GetProjectByChatID(ctx, "oc_sync")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetProjectMember(ctx, proj.ID, lead.ID); err != nil {
		t.Fatalf("lead should be enrolled: %v", err)
	}
	if _, err := store.GetProjectMember(ctx, proj.ID, eng.ID); err != nil {
		t.Fatalf("eng should be enrolled: %v", err)
	}
	if _, err := store.GetProjectMember(ctx, proj.ID, outsider.ID); err != ErrNotFound {
		t.Fatalf("outsider not in chat should not be enrolled, got %v", err)
	}

	// Simulate outsider later added to group -> automatically enrolled.
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:             control.ActionFeishuBotAddedToGroup,
		GatewayID:        "gw-outsider",
		SurfaceSessionID: "feishu:gw-outsider:chat:oc_sync",
		ChatID:           "oc_sync",
		ActorUserID:      "ou_owner",
	})
	if mem, err := store.GetProjectMember(ctx, proj.ID, outsider.ID); err != nil || mem.Status != MemberActive {
		t.Fatalf("outsider added later should become active: %+v err=%v", mem, err)
	}

	// Simulate active run on outsider, then outsider removed from group -> stops run & marks removed.
	run, err := store.CreateRun(ctx, AgentRun{
		ProjectID: proj.ID, RoleID: outsider.ID, CarrierInstanceID: "inst-out-1", Status: RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	ingress.HandleGroupAction(ctx, control.Action{
		Kind:             control.ActionFeishuBotRemovedFromGroup,
		GatewayID:        "gw-outsider",
		SurfaceSessionID: "feishu:gw-outsider:chat:oc_sync",
		ChatID:           "oc_sync",
		ActorUserID:      "ou_owner",
	})
	memAfter, err := store.GetProjectMember(ctx, proj.ID, outsider.ID)
	if err != nil || memAfter.Status != MemberRemoved {
		t.Fatalf("outsider should be marked removed, got %+v err=%v", memAfter, err)
	}
	runAfter, err := store.GetRun(ctx, run.ID)
	if err != nil || runAfter.Status != RunCanceled {
		t.Fatalf("removed member active run should be canceled, got %+v err=%v", runAfter, err)
	}
}

func TestStandingPromptRosterAndOpenCodeFallback(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, lead, eng := seedTestProject(t, store)
	wsMgr := NewWorkspaceManager(t.TempDir())
	rt := &fakeCarrierRuntime{}
	coord := NewCoordinator(store, nil, wsMgr, NewTokenRegistry(), rt, CoordinatorConfig{
		TeamctlPath: "/opt/bin/codex-remote",
	})

	// Switch eng to OpenCode and test fresh vs resumed wake prompt.
	eng.Backend = string(agentproto.BackendOpenCode)
	eng.Archetype = "operator"
	eng, err := store.UpsertRole(ctx, eng)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Build UI", OwnerRoleID: eng.ID,
	}); err != nil {
		t.Fatal(err)
	}

	n, err := coord.DispatchOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("DispatchOnce = (%d,%v)", n, err)
	}
	rt.mu.Lock()
	launchFresh := rt.launches[0]
	rt.mu.Unlock()

	if !strings.Contains(launchFresh.StandingPrompt, "严禁让子代理直接调用 `teamctl msg send`") {
		t.Fatalf("standing prompt missing boundary rule: %s", launchFresh.StandingPrompt)
	}
	if !strings.Contains(launchFresh.Prompt, lead.ID) {
		t.Fatalf("fresh prompt missing roster: %s", launchFresh.Prompt)
	}
	if !strings.Contains(launchFresh.Prompt, "<standing-instructions>") {
		t.Fatalf("expected OpenCode fresh session prompt to embed <standing-instructions>: %s", launchFresh.Prompt)
	}
	if launchFresh.TeamBinDir == "" || launchFresh.TeamHomeDir == "" {
		t.Fatalf("expected TeamBinDir & TeamHomeDir populated, got %+v", launchFresh)
	}

	// Simulate session persisted -> second turn should NOT re-embed <standing-instructions>.
	_ = coord.HandleCarrierTurnCompleted(ctx, launchFresh.RunID, "oc-sess-1", RunDone, "completed")
	if _, _, err := store.EnqueueInbox(ctx, InboxMessage{
		DedupKey: "follow:1", ProjectID: proj.ID, TargetRoleID: eng.ID, Content: "next question",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	launchResumed := rt.launches[1]
	rt.mu.Unlock()
	if strings.Contains(launchResumed.Prompt, "<standing-instructions>") {
		t.Fatalf("resumed OpenCode prompt should stay lean without <standing-instructions>")
	}
}
