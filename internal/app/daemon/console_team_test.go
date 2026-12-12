package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/externalaccess"
)

func seedDaemonTeamConsoleTestApp(t *testing.T) (*App, string, string) {
	t.Helper()
	tmpDir := evalSymlinkForTest(t, t.TempDir())
	workspaceDir := filepath.Join(tmpDir, "ws")
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	reportPath := filepath.Join(workspaceDir, "qa-report.md")
	if err := os.WriteFile(reportPath, []byte("# 首轮验收结论\n全部通过。"), 0o644); err != nil {
		t.Fatalf("WriteFile(report): %v", err)
	}
	outsidePath := filepath.Join(tmpDir, "outside-secret.txt")
	if err := os.WriteFile(outsidePath, []byte("OUTSIDE_SECRET"), 0o644); err != nil {
		t.Fatalf("WriteFile(outside): %v", err)
	}

	store, err := team.OpenStore(filepath.Join(tmpDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	if _, err := store.UpsertRole(ctx, team.Role{
		ID: "role-lead", Name: "陈策", Archetype: "总控协调", IsLeader: true, Backend: "codex", GatewayID: "gw-1",
	}); err != nil {
		t.Fatalf("UpsertRole: %v", err)
	}
	if _, err := store.CreateProject(ctx, team.Project{
		ID:            "proj-1",
		Name:          "会员节项目",
		ChatID:        "oc_chat_1",
		LeaderRoleID:  "role-lead",
		WorkspaceRoot: workspaceDir,
		Status:        team.ProjectActive,
	}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := store.UpsertProjectMember(ctx, team.ProjectMember{ProjectID: "proj-1", RoleID: "role-lead", Status: team.MemberActive}); err != nil {
		t.Fatalf("UpsertProjectMember: %v", err)
	}

	task, _, err := store.CreateTask(ctx, team.CreateTaskRequest{
		ProjectID:   "proj-1",
		Title:       "核对发布检查清单",
		Description: "检查各项文案与发布前开关",
		OwnerRoleID: "role-lead",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	_, _, _ = store.AppendMessage(ctx, team.TeamMessage{
		ID: "msg-group-1", ProjectID: "proj-1", Target: "#group", SenderType: "agent", SenderID: "role-lead", Body: "主群进度同步", TaskID: task.ID,
	})
	_, _, _ = store.AppendMessage(ctx, team.TeamMessage{
		ID: "msg-work-1", ProjectID: "proj-1", Target: "#group:#1", SenderType: "agent", SenderID: "role-lead", Body: "工作间排查记录", TaskID: task.ID,
	})
	if _, err := store.CreateRun(ctx, team.AgentRun{
		ID: "run-1", ProjectID: "proj-1", RoleID: "role-lead", TaskID: task.ID, Status: team.RunDone, ExitReason: "completed cleanly", StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if _, err := store.PublishArtifact(ctx, team.Artifact{
		ID: "art-safe", ProjectID: "proj-1", TaskID: task.ID, AuthorRoleID: "role-lead", Kind: team.ArtifactReport, Title: "首轮报告", LocalPath: reportPath, Summary: "摘要",
	}); err != nil {
		t.Fatalf("PublishArtifact(safe): %v", err)
	}
	if _, err := store.PublishArtifact(ctx, team.Artifact{
		ID: "art-outside", ProjectID: "proj-1", TaskID: task.ID, AuthorRoleID: "role-lead", Kind: team.ArtifactFile, Title: "越权路径", LocalPath: outsidePath, Summary: "仅安全摘要",
	}); err != nil {
		t.Fatalf("PublishArtifact(outside): %v", err)
	}
	if _, err := store.CreateDecision(ctx, team.HumanDecision{
		ID: "dec-1", ProjectID: "proj-1", TaskID: task.ID, RequestedByRoleID: "role-lead", Question: "确认档位？", OptionsJSON: `["方案A","方案B"]`, Status: team.DecisionPending,
	}, team.OutboxItem{GatewayID: "gw-1", ChatID: "oc_chat_1", MsgKind: team.OutboxKindCard, PayloadJSON: "{}"}); err != nil {
		t.Fatalf("CreateDecision: %v", err)
	}

	coord := team.NewCoordinator(store, nil, team.NewWorkspaceManager(tmpDir), team.NewTokenRegistry(), nil, team.CoordinatorConfig{StateDir: tmpDir})
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.teamRuntime = &TeamRuntime{
		Store:       store,
		Coordinator: coord,
	}
	return app, reportPath, outsidePath
}

func TestConsoleRoutesReadOnlyContractAndSnapshots(t *testing.T) {
	app, _, _ := seedDaemonTeamConsoleTestApp(t)

	// 1. /console redirects preserving query string.
	req := httptest.NewRequest(http.MethodGet, "/console?project=proj-1", nil)
	req.RemoteAddr = "127.0.0.1:42310"
	rec := httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/console/?project=proj-1" {
		t.Fatalf("unexpected /console redirect: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// 2. /console/ injects data-app-route="console" and PWA manifest/icon tags.
	req = httptest.NewRequest(http.MethodGet, "/console/", nil)
	req.RemoteAddr = "127.0.0.1:42310"
	rec = httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-app-route="console"`) || !strings.Contains(rec.Body.String(), `manifest.webmanifest`) {
		t.Fatalf("unexpected /console/ HTML response: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Manifest, icon, sw.js served cleanly; non-GET rejected with 405.
	for _, p := range []string{"/console/manifest.webmanifest", "/console/icon.svg", "/console/sw.js"} {
		req = httptest.NewRequest(http.MethodGet, p, nil)
		req.RemoteAddr = "127.0.0.1:42310"
		rec = httptest.NewRecorder()
		app.apiServer.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d", p, rec.Code)
		}
	}

	req = httptest.NewRequest(http.MethodPost, "/console/api/console/projects", nil)
	req.RemoteAddr = "127.0.0.1:42310"
	rec = httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST to /console/ must be 405, got %d", rec.Code)
	}

	// 4. Snapshot + Artifact path-traversal safety + Run logs.
	req = httptest.NewRequest(http.MethodGet, "/console/api/console/projects/proj-1/snapshot", nil)
	req.RemoteAddr = "127.0.0.1:42310"
	rec = httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot status=%d body=%s", rec.Code, rec.Body.String())
	}
	var snap consoleProjectSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snap.Project.ID != "proj-1" || len(snap.Tasks) != 1 || len(snap.ChannelFeed) != 2 || len(snap.Decisions) != 1 {
		t.Fatalf("unexpected snapshot payload: %+v", snap)
	}

	req = httptest.NewRequest(http.MethodGet, "/console/api/console/projects/proj-1/artifacts/art-safe", nil)
	req.RemoteAddr = "127.0.0.1:42310"
	rec = httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "全部通过") {
		t.Fatalf("safe artifact failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/console/api/console/projects/proj-1/artifacts/art-outside", nil)
	req.RemoteAddr = "127.0.0.1:42310"
	rec = httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "OUTSIDE_SECRET") || !strings.Contains(rec.Body.String(), "仅安全摘要") {
		t.Fatalf("outside artifact leaked or missing fallback: code=%d body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/console/api/console/runs/run-1/logs", nil)
	req.RemoteAddr = "127.0.0.1:42310"
	rec = httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "completed cleanly") {
		t.Fatalf("run logs failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestConsoleExternalGrantIsolatesAdminEndpoints(t *testing.T) {
	app, _, _ := seedDaemonTeamConsoleTestApp(t)
	srv := httptest.NewServer(app.apiServer.Handler)
	defer srv.Close()

	svc := externalaccess.NewService(externalaccess.Options{})
	issued, err := svc.IssueURL(t.Context(), consoleIssueRequest(srv.URL, "proj-1"), "http://127.0.0.1:9512")
	if err != nil {
		t.Fatalf("IssueURL: %v", err)
	}
	parsed, _ := url.Parse(issued.ExternalURL)

	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, parsed.Path+"?"+parsed.RawQuery, nil))
	if rec.Code != http.StatusFound || len(rec.Result().Cookies()) == 0 {
		t.Fatalf("exchange failed: %d", rec.Code)
	}
	cookie := rec.Result().Cookies()[0]

	// Allowed: console keepalive and console projects.
	for _, subPath := range []string{"api/console/keepalive", "api/console/projects"} {
		req := httptest.NewRequest(http.MethodGet, parsed.Path+subPath, nil)
		req.AddCookie(cookie)
		rec = httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s via console grant status=%d body=%s", subPath, rec.Code, rec.Body.String())
		}
	}

	// Blocked: /api/admin/bootstrap-state cannot be reached under console grant prefix.
	req := httptest.NewRequest(http.MethodGet, parsed.Path+"api/admin/bootstrap-state", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
		t.Fatalf("expected 404/403 for admin route through console grant, got %d", rec.Code)
	}
}
