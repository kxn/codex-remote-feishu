package node

import (
	"context"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

func setupNodeTestHub(t *testing.T, ctx context.Context) (string, *team.Store, *nodehub.Server, *exchange.LocalCASStore, *nodehub.GitRelay) {
	t.Helper()
	tmp := t.TempDir()
	store, err := team.OpenStore(filepath.Join(tmp, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	exchCfg := config.DefaultNodeHubSettings().Exchange
	exch, err := exchange.NewLocalCASStore(store, filepath.Join(tmp, "exchange"), exchCfg)
	if err != nil {
		t.Fatalf("NewLocalCASStore: %v", err)
	}

	nhCfg := config.NodeHubSettings{
		Enabled:      true,
		BindHost:     "127.0.0.1",
		Port:         0,
		AllowedCIDRs: []string{"127.0.0.1/32"},
	}
	srv, err := nodehub.NewServer(nhCfg, store, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.AttachExchangeRoutes(func(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
		exchange.MountNodeRoutes(mux, wrap, exch)
	})
	relay := nodehub.NewGitRelay(filepath.Join(tmp, "git-relay"), false)
	srv.AttachGitRelay(relay)

	if err := srv.Bind(); err != nil {
		t.Fatalf("srv.Bind: %v", err)
	}
	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	return tmp, store, srv, exch, relay
}

func registerTestNodeConfig(t *testing.T, ctx context.Context, store *team.Store, srv *nodehub.Server, tmp, nodeID string) NodeConfig {
	t.Helper()
	secret := "secret-" + nodeID
	if _, err := store.UpsertNode(ctx, team.NodeRecord{
		ID:         nodeID,
		Hostname:   nodeID,
		SecretHash: nodehub.HashNodeSecret(secret),
		Status:     team.NodeOnline,
	}); err != nil {
		t.Fatalf("UpsertNode %s: %v", nodeID, err)
	}
	return NodeConfig{
		NodeID:           nodeID,
		HubBaseURL:       srv.BaseURL(),
		NodeSecret:       secret,
		StateDir:         filepath.Join(tmp, "state-"+nodeID),
		WorkspaceRootDir: filepath.Join(tmp, "ws-"+nodeID),
	}.Normalized("")
}

func TestPureRemoteGitBootstrapSyncVerifyAndZeroSecretConfig(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmp, store, srv, _, relay := setupNodeTestHub(t, ctx)
	cfgA := registerTestNodeConfig(t, ctx, store, srv, tmp, "node-a")
	cfgB := registerTestNodeConfig(t, ctx, store, srv, tmp, "node-b")

	const projID = "proj-pure-remote"
	if _, err := relay.EnsureBareRepo(ctx, projID); err != nil {
		t.Fatalf("EnsureBareRepo: %v", err)
	}

	// Authoritative repo lives ONLY on Node A; Hub has zero source files.
	repoA := filepath.Join(tmp, "node-a-repo")
	if _, err := runGitCmd(ctx, "", "init", repoA); err != nil {
		t.Fatal(err)
	}
	_, _ = runGitCmd(ctx, repoA, "config", "user.email", "a@example.com")
	_, _ = runGitCmd(ctx, repoA, "config", "user.name", "NodeA")
	if err := os.WriteFile(filepath.Join(repoA, "app.txt"), []byte("v1 remote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = runGitCmd(ctx, repoA, "add", "app.txt")
	if _, err := runGitCmd(ctx, repoA, "commit", "-m", "v1"); err != nil {
		t.Fatal(err)
	}

	bootRes, err := BootstrapRemoteGitRepo(ctx, cfgA, team.GitBootstrapRequest{
		ProjectID: projID,
		LocalPath: repoA,
	})
	if err != nil {
		t.Fatalf("BootstrapRemoteGitRepo: %v", err)
	}

	// Node B prepares a task run and syncs worktree from Hub bare relay.
	prepB, err := PrepareRunContext(ctx, cfgB, team.PrepareRunRequest{
		ProjectID:      projID,
		TaskID:         "task-9",
		Mode:           "team",
		RoleID:         "role-dev",
		Backend:        "codex",
		WorkspaceKind:  "git",
		WorktreeBranch: "team/" + projID + "/task-9",
		RoleToken:      "tok-b",
		HubTeamAPIURL:  srv.BaseURL(),
	})
	if err != nil {
		t.Fatalf("PrepareRunContext NodeB: %v", err)
	}
	if prepB.ResolvedWorktreeSHA != bootRes.HeadSHA {
		t.Fatalf("NodeB SHA=%s, want %s", prepB.ResolvedWorktreeSHA, bootRes.HeadSHA)
	}
	gotApp, err := os.ReadFile(filepath.Join(prepB.WorkDir, "app.txt"))
	if err != nil || string(gotApp) != "v1 remote\n" {
		t.Fatalf("NodeB app.txt=%q err=%v", string(gotApp), err)
	}
	if _, rErr := runGitCmd(ctx, prepB.WorkDir, "rev-parse", "--verify", "refs/remotes/origin/base"); rErr != nil {
		t.Fatalf("expected mirror fetch to populate refs/remotes/origin/base: %v", rErr)
	}

	// Verify git command runner inside synced worktree.
	vRes, err := RunGitVerify(ctx, team.GitVerifyRequest{
		WorktreePath: prepB.WorkDir,
		Commands:     []string{"cat app.txt"},
	})
	if err != nil || !vRes.Passed || vRes.HeadSHA != bootRes.HeadSHA {
		t.Fatalf("RunGitVerify=%#v err=%v", vRes, err)
	}

	// Assert zero Bearer/secret leaked into git configs on Node A or Node B.
	for _, cfgFile := range []string{
		filepath.Join(repoA, ".git", "config"),
		filepath.Join(cfgB.WorkspaceRootDir, projID, "mirror.git", "config"),
	} {
		raw, rErr := os.ReadFile(cfgFile)
		if rErr != nil {
			t.Fatalf("read %s: %v", cfgFile, rErr)
		}
		if strings.Contains(string(raw), "Bearer") || strings.Contains(string(raw), cfgA.NodeSecret) || strings.Contains(string(raw), cfgB.NodeSecret) {
			t.Fatalf("secret leaked into %s:\n%s", cfgFile, string(raw))
		}
	}

	// Commit on Node B's isolated worktree branch and push back to Hub bare relay.
	_, _ = runGitCmd(ctx, prepB.WorkDir, "config", "user.email", "b@example.com")
	_, _ = runGitCmd(ctx, prepB.WorkDir, "config", "user.name", "NodeB")
	if err := os.WriteFile(filepath.Join(prepB.WorkDir, "app.txt"), []byte("v2 from node-b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = runGitCmd(ctx, prepB.WorkDir, "add", "app.txt")
	if _, err := runGitCmd(ctx, prepB.WorkDir, "commit", "-m", "v2"); err != nil {
		t.Fatal(err)
	}
	wantCommit, err := runGitCmd(ctx, prepB.WorkDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := PushWorktreeBranchToRelay(ctx, cfgB, projID, prepB.WorkDir, "team/"+projID+"/task-9"); err != nil {
		t.Fatalf("PushWorktreeBranchToRelay: %v", err)
	}
	bareDir := filepath.Join(tmp, "git-relay", projID+".git")
	gotRelaySHA, err := runGitCmd(ctx, "", "--git-dir", bareDir, "rev-parse", "refs/team/team/"+projID+"/task-9")
	if err != nil || gotRelaySHA != wantCommit {
		t.Fatalf("relay ref SHA=%q want %q err=%v", gotRelaySHA, wantCommit, err)
	}
	for _, cfgFile := range []string{
		filepath.Join(cfgB.WorkspaceRootDir, projID, "mirror.git", "config"),
		filepath.Join(bareDir, "config"),
	} {
		raw, rErr := os.ReadFile(cfgFile)
		if rErr == nil && (strings.Contains(string(raw), "Bearer") || strings.Contains(string(raw), cfgB.NodeSecret)) {
			t.Fatalf("secret leaked into %s after push:\n%s", cfgFile, string(raw))
		}
	}
}

func TestNonGitSeedAndPreviewFetchWithExchangeFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmp, store, srv, _, _ := setupNodeTestHub(t, ctx)
	cfgA := registerTestNodeConfig(t, ctx, store, srv, tmp, "seed-a")
	cfgB := registerTestNodeConfig(t, ctx, store, srv, tmp, "seed-b")

	srcDir := filepath.Join(tmp, "design-assets")
	if err := os.MkdirAll(filepath.Join(srcDir, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(srcDir, "node_modules", "pkg", "ignored.js"), []byte("ignore"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, ".git", "HEAD"), []byte("ignore"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "scratch.tmp"), []byte("ignore"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "spec.md"), []byte("# UI Spec\n"), 0o644)

	seedRes, err := PackageAndUploadSeed(ctx, cfgA, team.SeedPackageRequest{
		ProjectID: "proj-seed-1",
		LocalPath: srcDir,
	})
	if err != nil {
		t.Fatalf("PackageAndUploadSeed: %v", err)
	}

	prepB, err := PrepareRunContext(ctx, cfgB, team.PrepareRunRequest{
		ProjectID:     "proj-seed-1",
		TaskID:        "task-2",
		Mode:          "team",
		RoleID:        "role-ui",
		Backend:       "codex",
		WorkspaceKind: "non_git",
		SeedObjectID:  seedRes.ObjectID,
		RoleToken:     "tok-ui",
		HubTeamAPIURL: srv.BaseURL(),
	})
	if err != nil {
		t.Fatalf("PrepareRunContext non_git seed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(prepB.WorkDir, "spec.md")); err != nil || string(data) != "# UI Spec\n" {
		t.Fatalf("spec.md missing or wrong: %q err=%v", string(data), err)
	}
	for _, excluded := range []string{"node_modules", ".git", "scratch.tmp"} {
		if _, err := os.Stat(filepath.Join(prepB.WorkDir, excluded)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be excluded from seed archive", excluded)
		}
	}

	// Test FetchPreviewRefs: small ok, traversal denied, > maxBytes auto-uploaded to Exchange.
	if err := os.WriteFile(filepath.Join(tmp, "outside-secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prepB.WorkDir, "large.bin"), []byte(strings.Repeat("X", 2048)), 0o644); err != nil {
		t.Fatal(err)
	}

	fetchRes, err := FetchPreviewRefs(ctx, cfgB, team.PreviewFetchRequest{
		BaseDir:  prepB.WorkDir,
		MaxBytes: 1024,
		Refs: []team.PreviewFetchRef{
			{Path: "spec.md", Kind: "file"},
			{Path: "../outside-secret.txt", Kind: "file"},
			{Path: "large.bin", Kind: "file"},
		},
	})
	if err != nil {
		t.Fatalf("FetchPreviewRefs: %v", err)
	}
	if len(fetchRes.Items) != 3 {
		t.Fatalf("got %d preview items, want 3", len(fetchRes.Items))
	}
	if fetchRes.Items[0].Status != "ok" {
		t.Fatalf("item[0]=%#v, want ok", fetchRes.Items[0])
	}
	decoded, _ := base64.StdEncoding.DecodeString(fetchRes.Items[0].ContentBase64)
	if string(decoded) != "# UI Spec\n" {
		t.Fatalf("decoded=%q, want # UI Spec", string(decoded))
	}
	if fetchRes.Items[1].Status != "denied" {
		t.Fatalf("item[1]=%#v, want denied for path traversal", fetchRes.Items[1])
	}
	if fetchRes.Items[2].Status != "too_large" || fetchRes.Items[2].ExchangeID == "" {
		t.Fatalf("item[2]=%#v, want too_large with ExchangeID", fetchRes.Items[2])
	}
}

func TestSyncProjectGitWorktreePreservesBranchCommitsAcrossRoleAndTaskRuns(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmp, store, srv, _, relay := setupNodeTestHub(t, ctx)
	cfgA := registerTestNodeConfig(t, ctx, store, srv, tmp, "node-a")
	const projID = "proj-rework-branch"
	if _, err := relay.EnsureBareRepo(ctx, projID); err != nil {
		t.Fatalf("EnsureBareRepo: %v", err)
	}

	repoA := filepath.Join(tmp, "repo-init")
	if _, err := runGitCmd(ctx, "", "init", repoA); err != nil {
		t.Fatal(err)
	}
	_, _ = runGitCmd(ctx, repoA, "config", "user.email", "a@example.com")
	_, _ = runGitCmd(ctx, repoA, "config", "user.name", "NodeA")
	if err := os.WriteFile(filepath.Join(repoA, "README.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = runGitCmd(ctx, repoA, "add", "README.md")
	if _, err := runGitCmd(ctx, repoA, "commit", "-m", "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := BootstrapRemoteGitRepo(ctx, cfgA, team.GitBootstrapRequest{ProjectID: projID, LocalPath: repoA}); err != nil {
		t.Fatalf("BootstrapRemoteGitRepo: %v", err)
	}

	// Simulate Task #1 on role-scoped branch, commit & push.
	roleBranch := "team/" + projID + "/role_design"
	prep1, err := PrepareRunContext(ctx, cfgA, team.PrepareRunRequest{
		ProjectID:      projID,
		TaskID:         "task_1",
		Mode:           "team",
		RoleID:         "role_design",
		Backend:        "claude",
		WorkspaceKind:  "git",
		WorktreeBranch: roleBranch,
		RoleToken:      "tok-1",
		HubTeamAPIURL:  srv.BaseURL(),
	})
	if err != nil {
		t.Fatalf("PrepareRunContext task_1: %v", err)
	}
	_, _ = runGitCmd(ctx, prep1.WorkDir, "config", "user.email", "d@example.com")
	_, _ = runGitCmd(ctx, prep1.WorkDir, "config", "user.name", "Design")
	if err := os.WriteFile(filepath.Join(prep1.WorkDir, "spec.md"), []byte("spec v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = runGitCmd(ctx, prep1.WorkDir, "add", "spec.md")
	if _, err := runGitCmd(ctx, prep1.WorkDir, "commit", "-m", "spec v1"); err != nil {
		t.Fatal(err)
	}
	specCommit, _ := runGitCmd(ctx, prep1.WorkDir, "rev-parse", "HEAD")
	if err := PushWorktreeBranchToRelay(ctx, cfgA, projID, prep1.WorkDir, roleBranch); err != nil {
		t.Fatalf("PushWorktreeBranchToRelay: %v", err)
	}

	// Simulate room wakeup (TaskID == "") AND Task #2 rework on the same roleBranch.
	prepWake, err := PrepareRunContext(ctx, cfgA, team.PrepareRunRequest{
		ProjectID:     projID,
		TaskID:        "",
		Mode:          "team",
		RoleID:        "role_design",
		Backend:       "claude",
		WorkspaceKind: "git",
		RoleToken:     "tok-2",
		HubTeamAPIURL: srv.BaseURL(),
	})
	if err != nil {
		t.Fatalf("PrepareRunContext room wakeup: %v", err)
	}
	if prepWake.ResolvedWorktreeSHA != specCommit {
		t.Fatalf("room wakeup SHA=%q, want %q (must preserve task_1 commit)", prepWake.ResolvedWorktreeSHA, specCommit)
	}

	prep2, err := PrepareRunContext(ctx, cfgA, team.PrepareRunRequest{
		ProjectID:      projID,
		TaskID:         "task_2",
		Mode:           "team",
		RoleID:         "role_design",
		Backend:        "claude",
		WorkspaceKind:  "git",
		WorktreeBranch: roleBranch,
		RoleToken:      "tok-3",
		HubTeamAPIURL:  srv.BaseURL(),
	})
	if err != nil {
		t.Fatalf("PrepareRunContext task_2 rework: %v", err)
	}
	if prep2.ResolvedWorktreeSHA != specCommit {
		t.Fatalf("task_2 SHA=%q, want %q", prep2.ResolvedWorktreeSHA, specCommit)
	}

	// Also verify distinct worktree for task-scoped branch collides safely via sibling detach.
	prepTaskX, err := PrepareRunContext(ctx, cfgA, team.PrepareRunRequest{
		ProjectID:      projID,
		TaskID:         "task_x",
		Mode:           "team",
		RoleID:         "role_qa",
		Backend:        "codex",
		WorkspaceKind:  "git",
		WorktreeBranch: roleBranch,
		RoleToken:      "tok-4",
		HubTeamAPIURL:  srv.BaseURL(),
	})
	if err != nil {
		t.Fatalf("PrepareRunContext qa sharing roleBranch: %v", err)
	}
	if prepTaskX.ResolvedWorktreeSHA != specCommit {
		t.Fatalf("task_x QA SHA=%q, want %q", prepTaskX.ResolvedWorktreeSHA, specCommit)
	}
}
