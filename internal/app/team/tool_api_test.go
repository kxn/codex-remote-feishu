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
	"testing"
)

func setupToolAPITest(t *testing.T) (*Store, *Coordinator, *httptest.Server, string, Project, Role, Role) {
	t.Helper()
	store := openTestStore(t)
	proj, leader, eng := seedTestProject(t, store)
	tokens := NewTokenRegistry()
	runtime := &fakeCarrierRuntime{}
	outbox := NewOutboxWorker(store, nil, OutboxConfig{})
	coord := NewCoordinator(store, outbox, NewWorkspaceManager(t.TempDir()), tokens, runtime, CoordinatorConfig{})
	srv := httptest.NewServer(NewToolHandler(coord))
	t.Cleanup(srv.Close)

	ctx := context.Background()
	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{
		ProjectID: proj.ID, Title: "Root task", Description: "Initial scope", OwnerRoleID: leader.ID, ThreadRootMsgID: "om_thread_root",
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := coord.DispatchOnce(ctx); err != nil || n != 1 {
		t.Fatalf("DispatchOnce = (%d,%v)", n, err)
	}
	runtime.mu.Lock()
	token := runtime.launches[0].ToolToken
	runtime.mu.Unlock()
	_ = task
	return store, coord, srv, token, proj, leader, eng
}

func runCLIOK(t *testing.T, url, token string, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	env := []string{"TEAMCTL_URL=" + url, "TEAMCTL_TOKEN=" + token}
	if err := RunCLI(context.Background(), args, env, &stdout, &stderr); err != nil {
		t.Fatalf("RunCLI(%v) failed: %v stderr=%s", args, err, stderr.String())
	}
	return stdout.String()
}

func TestToolAPIAndCLIAllSixCommandFamilies(t *testing.T) {
	store, coord, srv, leaderToken, proj, leader, eng := setupToolAPITest(t)
	ctx := context.Background()

	// 1. msg send (group + thread + peer)
	out := runCLIOK(t, srv.URL, leaderToken, "msg", "send", "--to", "group", "--text", "Started working")
	var msgResp struct {
		OutboxID string `json:"outboxId"`
	}
	if err := json.Unmarshal([]byte(out), &msgResp); err != nil || msgResp.OutboxID == "" {
		t.Fatalf("msg send group resp = %q err=%v", out, err)
	}
	runCLIOK(t, srv.URL, leaderToken, "msg", "send", "--to", "thread", "--text", "Thread detail")
	outPeer := runCLIOK(t, srv.URL, leaderToken, "msg", "send", "--to", "role:"+eng.ID, "--text", "Heads up")
	if !strings.Contains(outPeer, `"inboxId"`) {
		t.Fatalf("peer send resp = %s", outPeer)
	}

	// 2. delegate
	delOut := runCLIOK(t, srv.URL, leaderToken, "delegate", "--to", eng.ID, "--title", "Build API", "--desc", "Endpoints")
	var delResp struct {
		Task Task `json:"task"`
	}
	if err := json.Unmarshal([]byte(delOut), &delResp); err != nil || delResp.Task.ID == "" {
		t.Fatalf("delegate resp = %q err=%v", delOut, err)
	}

	// 3. task update
	runCLIOK(t, srv.URL, leaderToken, "task", "update", "--id", delResp.Task.ID, "--status", "review", "--summary", "Ready for review")
	gotTask, err := store.GetTask(ctx, delResp.Task.ID)
	if err != nil || gotTask.Status != TaskReview || gotTask.ResultSummary != "Ready for review" {
		t.Fatalf("gotTask = %+v err=%v", gotTask, err)
	}

	// 4. artifact publish + version bump
	runCLIOK(t, srv.URL, leaderToken, "artifact", "publish", "--kind", "doc", "--title", "Spec", "--doc-token", "doc1", "--summary", "v1", "--notify")
	art2 := runCLIOK(t, srv.URL, leaderToken, "artifact", "publish", "--kind", "doc", "--title", "Spec", "--doc-token", "doc1", "--summary", "v2")
	if !strings.Contains(art2, `"version":2`) {
		t.Fatalf("expected artifact v2, got %s", art2)
	}

	// 5. decision ask -> suspends task -> resolve -> resumes task & notifies requester
	decOut := runCLIOK(t, srv.URL, leaderToken, "decision", "ask", "--task", delResp.Task.ID, "--question", "Ship CSV first?", "--option", "yes", "--option", "no")
	var decResp struct {
		Decision HumanDecision `json:"decision"`
	}
	if err := json.Unmarshal([]byte(decOut), &decResp); err != nil || decResp.Decision.ID == "" {
		t.Fatalf("decision ask resp = %q err=%v", decOut, err)
	}
	pausedTask, _ := store.GetTask(ctx, delResp.Task.ID)
	if pausedTask.Status != TaskWaitingHuman {
		t.Fatalf("task should wait human, got %+v", pausedTask)
	}
	if _, err := store.ResolveDecision(ctx, decResp.Decision.ID, "yes", "ou_human"); err != nil {
		t.Fatal(err)
	}
	resumedTask, _ := store.GetTask(ctx, delResp.Task.ID)
	if resumedTask.Status != TaskPending {
		t.Fatalf("task should resume pending after decision, got %+v", resumedTask)
	}

	// 6. memory put / get / revoke
	runCLIOK(t, srv.URL, leaderToken, "memory", "put", "--scope", "project", "--key", "lint", "--content", "run pre-commit")
	memGet := runCLIOK(t, srv.URL, leaderToken, "memory", "get", "--scope", "project", "--key", "lint")
	if !strings.Contains(memGet, "run pre-commit") {
		t.Fatalf("memory get = %s", memGet)
	}
	runCLIOK(t, srv.URL, leaderToken, "memory", "revoke", "--scope", "project", "--key", "lint")
	memGetAfter := runCLIOK(t, srv.URL, leaderToken, "memory", "get", "--scope", "project", "--key", "lint")
	if strings.Contains(memGetAfter, "run pre-commit") {
		t.Fatalf("revoked memory still visible: %s", memGetAfter)
	}

	// Permission & lifecycle boundaries:
	// 401 on missing/bad token
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/team/v1/msg/send", strings.NewReader(`{"to":"group","text":"x"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing auth status = %v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// Temporary helper blocked from group/thread & decision ask (403)
	helperRun, err := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: leader.ID, Status: RunRunning})
	if err != nil {
		t.Fatal(err)
	}
	helperTok := coord.tokens.Issue(RunAuth{
		RunID: helperRun.ID, ProjectID: proj.ID, RoleID: leader.ID, IsTemporaryHelper: true,
	})
	if err := RunCLI(ctx, []string{"msg", "send", "--to", "group", "--text", "leak"}, []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + helperTok}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("helper should be 403 on group send, got %v", err)
	}
	// Temporary helper CAN still message a peer role
	runCLIOK(t, srv.URL, helperTok, "msg", "send", "--to", "role:"+eng.ID, "--text", "helper report")

	// Paused member rejected on delegate (403)
	if _, err := store.UpsertProjectMember(ctx, ProjectMember{ProjectID: proj.ID, RoleID: eng.ID, Status: MemberPaused}); err != nil {
		t.Fatal(err)
	}
	if err := RunCLI(ctx, []string{"delegate", "--to", eng.ID, "--title", "Should fail"}, []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + leaderToken}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("paused delegate target should be 403, got %v", err)
	}

	// Revoked/superseded run token rejected (409 Conflict)
	coord.tokens.RevokeByRun(helperRun.ID, "superseded_by_spec_change")
	if err := RunCLI(ctx, []string{"msg", "send", "--to", "role:" + leader.ID, "--text", "stale"}, []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + helperTok}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("revoked run token should be 409, got %v", err)
	}
}

func TestTaskUpdateToReviewCancelsStaleOwnerTaskInbox(t *testing.T) {
	store, coord, srv, leaderToken, proj, _, eng := setupToolAPITest(t)
	ctx := context.Background()

	delOut := runCLIOK(t, srv.URL, leaderToken, "delegate", "--to", eng.ID, "--title", "Implement UI", "--desc", "Fix layout")
	var delResp struct {
		Task Task `json:"task"`
	}
	if err := json.Unmarshal([]byte(delOut), &delResp); err != nil || delResp.Task.ID == "" {
		t.Fatalf("delegate resp = %q err=%v", delOut, err)
	}
	if pending := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); pending != 1 {
		t.Fatalf("expected 1 pending task inbox before review, got %d", pending)
	}
	run, err := store.CreateRun(ctx, AgentRun{ProjectID: proj.ID, RoleID: eng.ID, TaskID: delResp.Task.ID, Status: RunRunning})
	if err != nil {
		t.Fatal(err)
	}
	engTok := coord.tokens.Issue(RunAuth{RunID: run.ID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: delResp.Task.ID, SpecVersion: delResp.Task.SpecVersion})

	runCLIOK(t, srv.URL, engTok, "task", "update", "--id", delResp.Task.ID, "--status", "review", "--summary", "Fixed")
	if pending := store.CountPendingInboxForRole(ctx, proj.ID, eng.ID); pending != 0 {
		t.Fatalf("expected pre-review task inbox canceled on review update, got %d", pending)
	}
}

func TestMsgSendRejectsOversizedFeishuFileButAllowsPeerDM(t *testing.T) {
	_, _, srv, leaderToken, _, _, eng := setupToolAPITest(t)
	ctx := context.Background()

	bigPath := filepath.Join(t.TempDir(), "bundle.zip")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate((30 << 20) + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	var stdout, stderr bytes.Buffer
	err = RunCLI(ctx, []string{"msg", "send", "--to", "#group", "--file", bigPath}, []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + leaderToken}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "media_too_large") {
		t.Fatalf("expected oversized Feishu group upload to fail with media_too_large, got %v", err)
	}

	// Internal peer DM does not go through Feishu im.v1.file.create and remains allowed.
	dmOut := runCLIOK(t, srv.URL, leaderToken, "msg", "send", "--to", "role:"+eng.ID, "--file", bigPath)
	if !strings.Contains(dmOut, `"inboxId"`) {
		t.Fatalf("expected peer DM to accept large file, got %s", dmOut)
	}
}

func TestRunSupersededAllowsReadOnlyAndDiscardDraftAcrossKinds(t *testing.T) {
	store, coord, srv, leaderToken, proj, leader, eng := setupToolAPITest(t)
	ctx := context.Background()

	delOut := runCLIOK(t, srv.URL, leaderToken, "delegate", "--to", eng.ID, "--title", "Read/Discard guard", "--desc", "desc")
	var delResp struct {
		Task Task `json:"task"`
	}
	if err := json.Unmarshal([]byte(delOut), &delResp); err != nil || delResp.Task.ID == "" {
		t.Fatalf("delegate resp = %q err=%v", delOut, err)
	}
	run, err := store.CreateRun(ctx, AgentRun{
		ProjectID: proj.ID, RoleID: eng.ID, TaskID: delResp.Task.ID, SpecVersion: delResp.Task.SpecVersion,
		CarrierInstanceID: "inst-sup-1", Status: RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	engTok := coord.tokens.Issue(RunAuth{RunID: run.ID, ProjectID: proj.ID, RoleID: eng.ID, TaskID: delResp.Task.ID, SpecVersion: delResp.Task.SpecVersion})

	// Seed an unseen group message and trigger a held task_assign draft for eng.
	if _, _, err := store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group", SenderType: "human", SenderID: "ou_h", SenderName: "Owner", Kind: "chat", Body: "unseen note",
	}); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err = RunCLI(ctx, []string{"msg", "send", "--to", "#group", "--text", "eng msg"}, []string{"TEAMCTL_URL=" + srv.URL, "TEAMCTL_TOKEN=" + engTok}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), `"held":true`) {
		t.Fatalf("expected msg send held 409, got err=%v", err)
	}
	idx := strings.Index(err.Error(), `"draftId":"`)
	if idx < 0 {
		t.Fatalf("missing draftId in error: %v", err)
	}
	rest := err.Error()[idx+len(`"draftId":"`):]
	draftID := rest[:strings.IndexByte(rest, '"')]

	// Cross-kind --send-draft (using msg_send draft on task claim) must still reject with draft_kind_mismatch.
	codeMismatch, bodyMismatch := postToolJSON(t, srv.URL+"/api/team/v1/task/claim", engTok, map[string]any{
		"task_id": delResp.Task.ID, "send_draft": draftID,
	})
	if codeMismatch != http.StatusBadRequest || bodyMismatch["error"] != "draft_kind_mismatch" {
		t.Fatalf("expected 400 draft_kind_mismatch on cross-kind send-draft, got %d %#v", codeMismatch, bodyMismatch)
	}

	// Mark task terminal from leader.
	runCLIOK(t, srv.URL, leaderToken, "task", "update", "--id", delResp.Task.ID, "--status", "done", "--summary", "done by leader")

	// Write operation from stale task run must still return 409 run_superseded.
	codeWrite, bodyWrite := postToolJSON(t, srv.URL+"/api/team/v1/task/reply", engTok, map[string]any{
		"task_id": delResp.Task.ID, "body": "late reply",
	})
	if codeWrite != http.StatusConflict || bodyWrite["error"] != "run_superseded" {
		t.Fatalf("expected 409 run_superseded on stale write, got %d %#v", codeWrite, bodyWrite)
	}

	// Read-only msg/read must remain allowed (200 OK) even after task became terminal.
	readOut := runCLIOK(t, srv.URL, engTok, "msg", "read", "--target", "#group", "--limit", "5")
	if !strings.Contains(readOut, `"envelopes"`) || !strings.Contains(readOut, "unseen note") {
		t.Fatalf("expected 200 OK msg read after task terminal, got %s", readOut)
	}

	// Cross-kind --discard-draft (and --discard-draft after task terminal) must succeed cleanly!
	_ = leader
	codeDiscard, bodyDiscard := postToolJSON(t, srv.URL+"/api/team/v1/task/assign", engTok, map[string]any{
		"task_id": delResp.Task.ID, "to_role_id": leader.ID, "discard_draft": draftID,
	})
	if codeDiscard != http.StatusOK || bodyDiscard["discarded"] != true {
		t.Fatalf("expected 200 OK cross-kind discard_draft after task terminal, got %d %#v", codeDiscard, bodyDiscard)
	}
}
