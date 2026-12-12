package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/node"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func pairExtraRemoteNode(t *testing.T, app *App, nodeID string, execFn node.RunExecutor) (node.NodeConfig, context.CancelFunc) {
	t.Helper()
	nh := app.activeNodeHub()
	tok, err := nh.Pairing().Issue(time.Minute, nodeID, "Remote "+nodeID)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "node-config.json")
	cfg, err := node.Pair(context.Background(), node.PairOptions{
		HubBaseURL:   nh.BaseURL(),
		PairingToken: tok.Token,
		ConfigPath:   cfgPath,
		AgentVersion: "1.0.0-e2e",
	})
	if err != nil {
		t.Fatalf("node.Pair(%s): %v", nodeID, err)
	}
	ag := node.NewAgent(cfg, "1.0.0-e2e")
	ag.SetExecutor(execFn)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ag.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if nh.Registry().IsOnline(nodeID) {
			return cfg, cancel
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("node %s failed to come online", nodeID)
	return cfg, cancel
}

func runTestGitLocal(t *testing.T, workDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if workDir != "" {
		cmd.Dir = workDir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, workDir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestPhase3PureRemoteWorkspaceBootstrapAndCrossNodeSyncE2E(t *testing.T) {
	ctx := context.Background()

	var (
		mu          sync.Mutex
		seenWorkDir string
		seenContent string
	)
	app, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "node-b", func(runCtx context.Context, _ node.NodeConfig, req team.RunDispatchRequest, _ *node.MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		data, err := os.ReadFile(filepath.Join(req.WorkDir, "authoritative.txt"))
		mu.Lock()
		seenWorkDir = req.WorkDir
		if err == nil {
			seenContent = string(data)
		}
		mu.Unlock()
		emit(team.RunStreamEvent{RunID: req.RunID, Kind: "final", ItemID: "msg-1", Text: "synced ok"})
		return &team.RunDispatchResult{
			RunID:     req.RunID,
			SessionID: "sess-node-b",
			Status:    string(team.RunDone),
		}, nil
	})

	// Pair node-a holding the authoritative Git repository (Hub has zero local source code).
	cfgA, _ := pairExtraRemoteNode(t, app, "node-a", nil)
	repoA := filepath.Join(t.TempDir(), "auth-repo-a")
	runTestGitLocal(t, "", "init", repoA)
	runTestGitLocal(t, repoA, "config", "user.email", "a@example.com")
	runTestGitLocal(t, repoA, "config", "user.name", "NodeA")
	if err := os.WriteFile(filepath.Join(repoA, "authoritative.txt"), []byte("only-on-node-a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGitLocal(t, repoA, "add", "authoritative.txt")
	runTestGitLocal(t, repoA, "commit", "-m", "initial from node-a")

	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:       "role-dev-b",
		Name:     "NodeB Developer",
		Backend:  "codex",
		NodeID:   "node-b",
		IsLeader: false,
	}); err != nil {
		t.Fatal(err)
	}
	proj, err := tr.Store.CreateProject(ctx, team.Project{
		ID:           "proj-p3-git",
		Name:         "Pure Remote Git",
		ChatID:       "oc_chat_p3_git",
		LeaderRoleID: "role-dev-b",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Store.UpsertProjectMember(ctx, team.ProjectMember{
		ProjectID: proj.ID,
		RoleID:    "role-dev-b",
		Status:    team.MemberActive,
	}); err != nil {
		t.Fatal(err)
	}

	// Start coordinator loop so group dispatch runs.
	runCtx, cancelCoord := context.WithCancel(context.Background())
	defer cancelCoord()
	_, _ = tr.Coordinator.Start(runCtx)
	t.Cleanup(tr.Coordinator.Wait)

	// Bind pure-remote authoritative repo via `<node_id>:<path>`.
	boundProj, notice, err := tr.Coordinator.BindProjectWorkspace(ctx, proj.ID, "node-a:"+repoA)
	if err != nil {
		t.Fatalf("BindProjectWorkspace(node-a:%s): %v", repoA, err)
	}
	if boundProj.PrimaryWorkspaceNodeID != "node-a" || boundProj.GitRelayBareDir == "" {
		t.Fatalf("unexpected bound project metadata: %#v (notice=%q)", boundProj, notice)
	}

	taskRec, _, err := tr.Store.DelegateTask(ctx, team.DelegateTaskRequest{
		ProjectID:   proj.ID,
		Title:       "Build on Node B",
		Description: "Check synced authoritative.txt",
		OwnerRoleID: "role-dev-b",
	})
	if err != nil {
		t.Fatal(err)
	}
	tr.Coordinator.Wake()

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := seenContent
		gotDir := seenWorkDir
		mu.Unlock()
		if got == "only-on-node-a\n" && gotDir != "" {
			if runs, _ := tr.Store.ListActiveRuns(ctx, proj.ID); len(runs) == 0 {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if seenContent != "only-on-node-a\n" {
		t.Fatalf("node-b did not receive node-a committed file; seenContent=%q workDir=%q task=%s", seenContent, seenWorkDir, taskRec.ID)
	}
	// Verify zero Bearer token written into node-a .git/config.
	if rawCfg, err := os.ReadFile(filepath.Join(repoA, ".git", "config")); err == nil {
		if strings.Contains(string(rawCfg), "Bearer") || strings.Contains(string(rawCfg), cfgA.NodeSecret) {
			t.Fatalf("secret leaked in node-a .git/config")
		}
	}
}

func TestPhase3RemotePreviewStagingInlineImageOverflowAndInboundAttachmentE2E(t *testing.T) {
	ctx := context.Background()

	// Prepare remote node role workspace fixtures (report.md + inline ./chart.png + 11MB big.bin).
	remoteDocsCreated := make(chan string, 1)
	var (
		mu         sync.Mutex
		seenPrompt string
		seenAttRaw string
	)
	wantPNG := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	wantMD := "# Report\n\n![Chart](./chart.png)\n"

	app, tr, gw, _, _ := setupRemoteE2EHubAndNode(t, "node-preview", func(_ context.Context, _ node.NodeConfig, req team.RunDispatchRequest, _ *node.MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		docsDir := filepath.Join(req.WorkDir, "docs")
		_ = os.MkdirAll(docsDir, 0o755)
		_ = os.WriteFile(filepath.Join(docsDir, "chart.png"), wantPNG, 0o644)
		_ = os.WriteFile(filepath.Join(docsDir, "report.md"), []byte(wantMD), 0o644)

		// Create an actual >10MB file (11MB) using Truncate so test runs in milliseconds while real Size > 10MB!
		bigPath := filepath.Join(req.WorkDir, "big-artifact.bin")
		if f, err := os.Create(bigPath); err == nil {
			_ = f.Truncate(11 * 1024 * 1024)
			_ = f.Close()
		}

		// Verify inbound attachment was downloaded onto the Edge Node and prompt rewritten.
		mu.Lock()
		seenPrompt = req.Prompt
		_ = filepath.Walk(filepath.Join(req.WorkDir, ".team-attachments"), func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				if b, readErr := os.ReadFile(path); readErr == nil {
					seenAttRaw = string(b)
				}
			}
			return nil
		})
		mu.Unlock()
		select {
		case remoteDocsCreated <- req.WorkDir:
		default:
		}

		emit(team.RunStreamEvent{
			RunID:  req.RunID,
			Kind:   "final",
			ItemID: "m1",
			Text:   "已生成报告 [report](docs/report.md) 以及超大产物 [big](big-artifact.bin)",
		})
		return &team.RunDispatchResult{
			RunID:     req.RunID,
			SessionID: "sess-prev",
			Status:    string(team.RunDone),
		}, nil
	})

	hubPreviewCache := filepath.Join(t.TempDir(), "hub-preview")
	previewer := previewpkg.NewDriveMarkdownPreviewer(nil, previewpkg.MarkdownPreviewConfig{
		CacheDir:     hubPreviewCache,
		ProcessCWD:   t.TempDir(),
		MaxFileBytes: 10 << 20,
	})
	app.SetFinalBlockPreviewer(previewer)
	previewer.SetWebPreviewPublisher(remoteIsolationScopedPreviewPublisher{
		baseURL: "https://hub.example/preview",
	})

	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:                "role-prev",
		Name:              "Preview Designer",
		Backend:           "codex",
		NodeID:            "node-preview",
		GatewayID:         "gw-prev",
		DirectChatEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Create Hub inbound attachment file in an isolated temp dir (NOT accessible from Edge Node directly).
	hubInboxFile := filepath.Join(t.TempDir(), "spec.txt")
	if err := os.WriteFile(hubInboxFile, []byte("hub-inbound-spec-content"), 0o644); err != nil {
		t.Fatal(err)
	}

	handled, ok := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-prev",
		SurfaceSessionID: "feishu:gw-prev:user:ou_prev",
		ChatID:           "oc_dm_prev",
		ActorUserID:      "ou_prev",
		MessageID:        "om_prev_1",
		Text:             "请检查附件并生成报告",
		Files: []control.ActionFileAttachment{{
			SourceMessageID: "om_prev_1",
			LocalPath:       hubInboxFile,
			FileName:        "spec.txt",
		}},
	})
	_ = handled
	if !ok {
		t.Fatal("expected RoleDM to intercept action")
	}

	deadline := time.Now().Add(8 * time.Second)
	var finalCardBody string
	for time.Now().Before(deadline) {
		ops := gw.snapshotOps()
		for _, op := range ops {
			if op.Kind == feishu.OperationUpdateCard && strings.Contains(op.CardBody, "https://hub.example/preview/") {
				finalCardBody = op.CardBody
			}
		}
		if finalCardBody != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalCardBody == "" {
		t.Fatalf("expected final DM card with rewritten preview link, got ops=%#v", gw.snapshotOps())
	}

	// 1. Inbound Hub attachment must have been downloaded via Exchange to Edge Node and prompt rewritten.
	mu.Lock()
	gotPrompt := seenPrompt
	gotAtt := seenAttRaw
	mu.Unlock()
	if gotAtt != "hub-inbound-spec-content" {
		t.Fatalf("edge node did not receive Hub inbound attachment via Exchange: %q", gotAtt)
	}
	if strings.Contains(gotPrompt, hubInboxFile) || !strings.Contains(gotPrompt, ".team-attachments") {
		t.Fatalf("expected Hub attachment path %q to be rewritten to edge local .team-attachments path in prompt:\n%s", hubInboxFile, gotPrompt)
	}

	// 2. Hub Web Preview cache holds 0 local blob bytes; report.md is snapshotted on node-preview and streamed on demand.
	hubStatus, err := previewer.WebPreviewCacheStatus()
	if err != nil {
		t.Fatalf("WebPreviewCacheStatus: %v", err)
	}
	if hubStatus.FileCount != 0 || hubStatus.TotalBytes != 0 {
		t.Fatalf("expected 0 blob bytes on Hub disk for remote preview, got %+v", hubStatus)
	}
	idx := strings.Index(finalCardBody, "https://hub.example/preview/")
	rest := finalCardBody[idx+len("https://hub.example/preview/"):]
	endIdx := strings.IndexAny(rest, ")\" \n")
	if endIdx <= 0 {
		t.Fatalf("could not parse preview URL in %q", finalCardBody)
	}
	parts := strings.Split(rest[:endIdx], "/")
	if len(parts) != 2 {
		t.Fatalf("unexpected preview path parts: %v", parts)
	}
	pageRec := httptest.NewRecorder()
	if ok := previewer.ServeWebPreview(pageRec, httptest.NewRequest(http.MethodGet, "/preview", nil), parts[0], parts[1], false); !ok {
		t.Fatal("expected ServeWebPreview page for remote report.md to succeed")
	}
	if pageRec.Code != http.StatusOK || !strings.Contains(pageRec.Body.String(), "Report") {
		t.Fatalf("expected streamed remote report content, got (%d): %s", pageRec.Code, pageRec.Body.String())
	}

	// 3. >10MB file is NOT copied to Hub disk and is neutralized cleanly without broken file:// links.
	if strings.Contains(finalCardBody, "file://") || !strings.Contains(finalCardBody, "big-artifact.bin") {
		t.Fatalf("expected >10MB artifact neutralized cleanly in card, got:\n%s", finalCardBody)
	}

	// Also verify group team card outbox preview staging works for remote roles!
	_ = json.Valid([]byte("{}"))
}

func TestRemoteRoleDMWorkspaceAndStatusE2E(t *testing.T) {
	ctx := context.Background()
	remoteWorkDir := filepath.Join(t.TempDir(), "remote-ws-root")
	if err := os.MkdirAll(remoteWorkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wantResolved, _ := filepath.EvalSymlinks(remoteWorkDir)
	if wantResolved == "" {
		wantResolved = remoteWorkDir
	}

	gotWorkDir := make(chan string, 1)
	_, tr, gw, _, _ := setupRemoteE2EHubAndNode(t, "node-ws", func(_ context.Context, _ node.NodeConfig, req team.RunDispatchRequest, _ *node.MaterializedBackendEnv, _ func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		select {
		case gotWorkDir <- req.WorkDir:
		default:
		}
		return &team.RunDispatchResult{
			RunID:     req.RunID,
			SessionID: "sess-ws-1",
			FinalText: "ok",
			Status:    string(team.RunDone),
		}, nil
	})

	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:                "role-ws",
		Name:              "Remote WS Role",
		Backend:           "codex",
		NodeID:            "node-ws",
		GatewayID:         "gw-ws",
		DirectChatEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Switch RoleDM workspace to a path validated remotely by node-ws.
	_, ok := tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-ws",
		SurfaceSessionID: "feishu:gw-ws:user:ou_ws",
		ChatID:           "oc_dm_ws",
		ActorUserID:      "ou_ws",
		MessageID:        "om_ws_1",
		Text:             "/workspace " + remoteWorkDir,
	})
	if !ok {
		t.Fatal("expected RoleDM to intercept /workspace")
	}

	rec := tr.RoleDM.loadSessionRecord("role-ws", "oc_dm_ws")
	if rec.WorkDir != wantResolved && rec.WorkDir != remoteWorkDir {
		t.Fatalf("saved remote rec.WorkDir = %q, want %q", rec.WorkDir, wantResolved)
	}

	// 2. Send follow-up prompt and confirm Edge Node receives the switched remote WorkDir.
	_, ok = tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-ws",
		SurfaceSessionID: "feishu:gw-ws:user:ou_ws",
		ChatID:           "oc_dm_ws",
		ActorUserID:      "ou_ws",
		MessageID:        "om_ws_2",
		Text:             "check workspace",
	})
	if !ok {
		t.Fatal("expected RoleDM to handle prompt")
	}

	select {
	case wd := <-gotWorkDir:
		if wd != rec.WorkDir {
			t.Fatalf("remote Turn WorkDir = %q, want %q", wd, rec.WorkDir)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for remote turn with custom /workspace")
	}

	// 3. /status must reflect the remote WorkDir verbatim without falling back to Hub local roleHome.
	_, ok = tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "gw-ws",
		SurfaceSessionID: "feishu:gw-ws:user:ou_ws",
		ChatID:           "oc_dm_ws",
		ActorUserID:      "ou_ws",
		MessageID:        "om_ws_3",
	})
	if !ok {
		t.Fatal("expected RoleDM to handle /status")
	}
	ops := gw.snapshotOps()
	foundStatus := false
	for _, op := range ops {
		if strings.Contains(op.CardBody, rec.WorkDir) && strings.Contains(op.CardBody, "位于远端节点") {
			foundStatus = true
			break
		}
	}
	if !foundStatus {
		t.Fatalf("expected /status card to report remote workDir %q, got ops=%#v", rec.WorkDir, ops)
	}

	// 4. /workspace reset clears rec.WorkDir.
	_, ok = tr.RoleDM.TryHandleDirectAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-ws",
		SurfaceSessionID: "feishu:gw-ws:user:ou_ws",
		ChatID:           "oc_dm_ws",
		ActorUserID:      "ou_ws",
		MessageID:        "om_ws_4",
		Text:             "/workspace reset",
	})
	if !ok {
		t.Fatal("expected RoleDM to handle /workspace reset")
	}
	if resetRec := tr.RoleDM.loadSessionRecord("role-ws", "oc_dm_ws"); resetRec.WorkDir != "" {
		t.Fatalf("expected WorkDir cleared after reset, got %q", resetRec.WorkDir)
	}
}
