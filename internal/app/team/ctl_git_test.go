package team

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTeamctlMsgSendBodyFileStripsBOMAndPreservesUTF8(t *testing.T) {
	store, _, srv, leaderToken, _, _, eng := setupToolAPITest(t)

	bodyPath := filepath.Join(t.TempDir(), "msg_utf8.txt")
	content := "\ufeff中文跨机协作消息：验收结论 & handoff 正常"
	if err := os.WriteFile(bodyPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	out := runCLIOK(t, srv.URL, leaderToken, "msg", "send", "--to", "role:"+eng.ID, "--body-file", bodyPath)
	var resp struct {
		InboxID string `json:"inboxId"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil || resp.InboxID == "" {
		t.Fatalf("msg send --body-file resp=%q err=%v", out, err)
	}

	var storedText string
	if err := store.db.QueryRow(`SELECT content FROM inbox_messages WHERE id = ?`, resp.InboxID).Scan(&storedText); err != nil {
		t.Fatalf("query stored message: %v", err)
	}
	want := "中文跨机协作消息：验收结论 & handoff 正常"
	if storedText != want {
		t.Fatalf("stored body = %q, want %q", storedText, want)
	}

	aliasOut := runCLIOK(t, srv.URL, leaderToken, "msg", "send", "--to", "role:"+eng.ID, "--body", "别名参数测试")
	var aliasResp struct {
		InboxID string `json:"inboxId"`
	}
	if err := json.Unmarshal([]byte(aliasOut), &aliasResp); err != nil || aliasResp.InboxID == "" {
		t.Fatalf("msg send --body resp=%q err=%v", aliasOut, err)
	}
	var aliasText string
	if err := store.db.QueryRow(`SELECT content FROM inbox_messages WHERE id = ?`, aliasResp.InboxID).Scan(&aliasText); err != nil {
		t.Fatalf("query alias message: %v", err)
	}
	if aliasText != "别名参数测试" {
		t.Fatalf("stored alias body = %q", aliasText)
	}
}

func TestTeamctlTaskReplyBodyFilePreservesUTF8(t *testing.T) {
	store, _, srv, leaderToken, _, _, _ := setupToolAPITest(t)

	bodyPath := filepath.Join(t.TempDir(), "reply_utf8.txt")
	content := "\ufeffWindows 跨机详报：unittest 31/31 PASS，中文无乱码"
	if err := os.WriteFile(bodyPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	out := runCLIOK(t, srv.URL, leaderToken, "task", "reply", "--task", "1", "--body-file", bodyPath)
	var resp struct {
		Message struct {
			Seq  int64  `json:"seq"`
			Body string `json:"body"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil || resp.Message.Seq == 0 {
		t.Fatalf("task reply --body-file resp=%q err=%v", out, err)
	}
	want := "Windows 跨机详报：unittest 31/31 PASS，中文无乱码"
	if resp.Message.Body != want {
		t.Fatalf("response body = %q, want %q", resp.Message.Body, want)
	}
	var dbBody string
	if err := store.db.QueryRow(`SELECT body FROM messages WHERE seq = ?`, resp.Message.Seq).Scan(&dbBody); err != nil {
		t.Fatalf("query messages: %v", err)
	}
	if dbBody != want {
		t.Fatalf("db body = %q, want %q", dbBody, want)
	}
}

func TestTeamctlGitPushSyncAndWorktreeRelayFetch(t *testing.T) {
	store, _, srv, leaderToken, proj, _, _ := setupToolAPITest(t)
	ctx := context.Background()

	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "relay.git")
	if _, stderr, err := runGitBare(ctx, bareDir, "init", "--bare"); err != nil {
		t.Fatalf("git init --bare: %s (%v)", stderr, err)
	}

	repoA := filepath.Join(tmp, "repo-a")
	if _, stderr, err := runGit(ctx, "", "init", repoA); err != nil {
		t.Fatalf("git init repoA: %s (%v)", stderr, err)
	}
	_, _, _ = runGit(ctx, repoA, "config", "user.email", "a@example.com")
	_, _, _ = runGit(ctx, repoA, "config", "user.name", "AuthorA")
	if err := os.WriteFile(filepath.Join(repoA, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, _ = runGit(ctx, repoA, "add", "README.md")
	if _, stderr, err := runGit(ctx, repoA, "commit", "-m", "init"); err != nil {
		t.Fatalf("commit init: %s (%v)", stderr, err)
	}
	if _, stderr, err := runGit(ctx, repoA, "push", bareDir, "HEAD:refs/team/base"); err != nil {
		t.Fatalf("push base: %s (%v)", stderr, err)
	}

	if _, err := store.UpdateProjectWorkspaceBinding(ctx, proj.ID, ProjectWorkspaceBinding{
		WorkspaceRoot:          repoA,
		PrimaryWorkspaceNodeID: LocalNodeID,
		GitRelayBareDir:        bareDir,
		WorkspaceKind:          "git",
	}); err != nil {
		t.Fatalf("UpdateProjectWorkspaceBinding: %v", err)
	}

	// Create branch in repoA and push via `teamctl git push`.
	branchName := "team/" + proj.ID + "/task-99"
	if _, stderr, err := runGit(ctx, repoA, "checkout", "-b", branchName); err != nil {
		t.Fatalf("checkout branch: %s (%v)", stderr, err)
	}
	if err := os.WriteFile(filepath.Join(repoA, "hello.txt"), []byte("cross-node ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, _ = runGit(ctx, repoA, "add", "hello.txt")
	if _, stderr, err := runGit(ctx, repoA, "commit", "-m", "feat"); err != nil {
		t.Fatalf("commit feat: %s (%v)", stderr, err)
	}
	pushOut := runCLIOK(t, srv.URL, leaderToken, "git", "push", "--repo", repoA)
	if !strings.Contains(pushOut, `"pushed": true`) || !strings.Contains(pushOut, "refs/team/"+branchName) {
		t.Fatalf("unexpected git push output: %s", pushOut)
	}

	// Peer repoB starts empty of feature branch and runs `teamctl git sync`.
	repoB := filepath.Join(tmp, "repo-b")
	if _, stderr, err := runGit(ctx, "", "init", repoB); err != nil {
		t.Fatalf("git init repoB: %s (%v)", stderr, err)
	}
	syncOut := runCLIOK(t, srv.URL, leaderToken, "git", "sync", "--repo", repoB)
	if !strings.Contains(syncOut, `"synced": true`) || !strings.Contains(syncOut, "origin/"+branchName) {
		t.Fatalf("unexpected git sync output: %s", syncOut)
	}
	if _, stderr, err := runGit(ctx, repoB, "rev-parse", "--verify", "refs/remotes/origin/"+branchName); err != nil {
		t.Fatalf("missing origin ref after git sync: %s (%v)", stderr, err)
	}

	// Verify WorkspaceManager.syncLocalRepoFromGitRelay also populates origin/* on cleanRoot.
	repoC := filepath.Join(tmp, "repo-c")
	if _, stderr, err := runGit(ctx, "", "init", repoC); err != nil {
		t.Fatalf("git init repoC: %s (%v)", stderr, err)
	}
	wm := NewWorkspaceManager(t.TempDir())
	wm.syncLocalRepoFromGitRelay(ctx, Project{ID: proj.ID, GitRelayBareDir: bareDir}, repoC)
	if _, stderr, err := runGit(ctx, repoC, "rev-parse", "--verify", "refs/remotes/origin/"+branchName); err != nil {
		t.Fatalf("syncLocalRepoFromGitRelay missing origin ref: %s (%v)", stderr, err)
	}

	// Ensure zero credentials written to .git/config.
	for _, cfg := range []string{
		filepath.Join(repoA, ".git", "config"),
		filepath.Join(repoB, ".git", "config"),
		filepath.Join(repoC, ".git", "config"),
	} {
		raw, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatalf("read %s: %v", cfg, err)
		}
		if strings.Contains(string(raw), "Bearer") || strings.Contains(string(raw), leaderToken) {
			t.Fatalf("credential leaked into %s", cfg)
		}
	}

	// Verify `teamctl git --help` returns help cleanly and `teamctl git sync` omits duplicate team/* refs.
	helpOut := runCLIOK(t, srv.URL, leaderToken, "git", "--help")
	if !strings.Contains(helpOut, "teamctl git sync") || !strings.Contains(helpOut, "teamctl git push") {
		t.Fatalf("expected teamctl git --help output, got %q", helpOut)
	}
	if strings.Contains(syncOut, `"team/`+branchName) {
		t.Fatalf("expected git sync branches list to omit raw team/ refs, got: %s", syncOut)
	}
}

func TestTeamctlGitPushPreservesLogicalNameAfterSourceRebind(t *testing.T) {
	store, _, srv, token, project, _, _ := setupToolAPITest(t)
	ctx := context.Background()
	repo := initTempGitRepo(t)
	bare := filepath.Join(t.TempDir(), "relay.git")
	runTestGitTeam(t, "", "init", "--bare", bare)
	runTestGitTeam(t, repo, "push", bare, "HEAD:refs/team/base")
	if _, err := store.UpdateProjectWorkspaceBinding(ctx, project.ID, ProjectWorkspaceBinding{WorkspaceRoot: repo, PrimaryWorkspaceNodeID: LocalNodeID, WorkspaceKind: "git", GitRelayBareDir: bare}); err != nil {
		t.Fatal(err)
	}
	logical := "team/" + project.ID + "/dev"
	runTestGitTeam(t, repo, "checkout", "-b", "team-source/abcdef123456/"+logical)
	out := runCLIOK(t, srv.URL, token, "git", "push", "--repo", repo)
	if !strings.Contains(out, "refs/team/"+logical) || strings.Contains(out, "refs/team/team-source/") {
		t.Fatalf("wrong public branch: %s", out)
	}
	if _, stderr, err := runGitBare(ctx, bare, "rev-parse", "--verify", "refs/team/"+logical); err != nil {
		t.Fatalf("logical publication missing: %s %v", stderr, err)
	}
}

func TestTeamctlGitSyncAndPushReportExchangeHintWhenRelayDisabled(t *testing.T) {
	store, _, srv, token, project, _, _ := setupToolAPITest(t)
	ctx := context.Background()
	nonGitDir := t.TempDir()
	if _, err := store.UpdateProjectWorkspaceBinding(ctx, project.ID, ProjectWorkspaceBinding{
		WorkspaceRoot:          nonGitDir,
		PrimaryWorkspaceNodeID: LocalNodeID,
		WorkspaceKind:          "non_git",
		SeedObjectID:           "obj_seed_only",
	}); err != nil {
		t.Fatal(err)
	}
	oldWD, _ := os.Getwd()
	if err := os.Chdir(nonGitDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })

	pushOut := runCLIOK(t, srv.URL, token, "git", "push", "--repo", nonGitDir)
	if !strings.Contains(pushOut, `"skipped": true`) || !strings.Contains(pushOut, `"pushed": false`) || !strings.Contains(pushOut, "teamctl exchange put") {
		t.Fatalf("expected actionable non-git hint on teamctl git push, got:\n%s", pushOut)
	}

	syncOut := runCLIOK(t, srv.URL, token, "git", "sync", "--repo", nonGitDir)
	if !strings.Contains(syncOut, `"skipped": true`) || !strings.Contains(syncOut, `"synced": false`) || !strings.Contains(syncOut, "teamctl exchange get") {
		t.Fatalf("expected actionable non-git hint on teamctl git sync, got:\n%s", syncOut)
	}
}
