package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/feishufacts"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func installStubBackendsForTeamTest(t *testing.T, app *App, names ...string) {
	t.Helper()
	if len(names) == 0 {
		names = []string{"codex", "claude", "opencode", "agy", "dsh", "node"}
	}
	binDir := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	homeDir := evalSymlinkForTest(t, t.TempDir())
	for _, name := range names {
		script := "#!/bin/sh\necho \"" + name + " 1.0.0\"\n"
		if name == "node" {
			script = "#!/bin/sh\necho \"v22.0.0\"\n"
		}
		path := filepath.Join(binDir, name)
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	app.mu.Lock()
	app.headlessRuntime.BaseEnv = []string{"HOME=" + homeDir, "PATH=" + binDir}
	app.mu.Unlock()
}

func doAdminTeamRequest(app *App, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, req)
	return rec
}

func TestAdminTeamUnavailableWithoutRuntime(t *testing.T) {
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	rec := doAdminTeamRequest(app, http.MethodGet, "/api/admin/team/overview", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminTeamRolesAndProjectsLifecycle(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	cfg := config.DefaultAppConfig()
	cfg.Feishu.Apps = []config.FeishuAppConfig{{
		ID:        "gw-lead",
		Name:      "TechLeadBot",
		AppID:     "cli_lead_app",
		AppSecret: "sec_lead",
	}}
	configPath := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "config.json")

	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	installStubBackendsForTeamTest(t, app)
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadedAppConfig{Path: configPath, Config: cfg}, nil
		},
	})
	if err := app.feishuFactsState.store.Put(feishufacts.Record{
		GatewayID: "gw-lead",
		AppID:     "cli_lead_app",
		BotOpenID: "ou_lead_open",
	}); err != nil {
		t.Fatal(err)
	}

	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer app.closeTeamRuntime()

	// 1. Overview empty slice encoding
	rec := doAdminTeamRequest(app, http.MethodGet, "/api/admin/team/overview", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("overview status = %d body=%s", rec.Code, rec.Body.String())
	}
	var ov adminTeamOverviewResponse
	if err := json.NewDecoder(rec.Body).Decode(&ov); err != nil {
		t.Fatal(err)
	}
	if ov.Roles == nil || len(ov.Roles) != 0 || ov.Projects == nil || len(ov.Projects) != 0 {
		t.Fatalf("expected non-nil empty overview slices, got %+v", ov)
	}

	// 2. Create role resolves botAppId + botOpenId automatically from gatewayId
	rec = doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "架构师",
		"isLeader": true,
		"responsibilities": "方案设计与分工",
		"backend": "codex",
		"modelProfile": "native",
		"gatewayId": "gw-lead"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create role status = %d body=%s", rec.Code, rec.Body.String())
	}
	var createdRole adminTeamRoleResponse
	if err := json.NewDecoder(rec.Body).Decode(&createdRole); err != nil {
		t.Fatal(err)
	}
	if createdRole.Role.ID == "" || createdRole.Role.BotAppID != "cli_lead_app" || createdRole.Role.BotOpenID != "ou_lead_open" {
		t.Fatalf("unexpected created role: %+v", createdRole.Role)
	}

	// 3. Update role preserves CreatedAt and updates fields (including specialties & clamped maxConcurrency)
	rec = doAdminTeamRequest(app, http.MethodPut, "/api/admin/team/roles/"+createdRole.Role.ID, `{
		"name": "总架构师",
		"isLeader": true,
		"planBeforeEdit": true,
		"specialties": "系统架构设计与跨模块分支合流",
		"maxConcurrency": 9,
		"responsibilities": "负责架构与代码审核",
		"backend": "claude",
		"modelProfile": "default",
		"gatewayId": "gw-lead"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update role status = %d body=%s", rec.Code, rec.Body.String())
	}
	var updatedRole adminTeamRoleResponse
	_ = json.NewDecoder(rec.Body).Decode(&updatedRole)
	if updatedRole.Role.Name != "总架构师" || updatedRole.Role.Backend != "claude" ||
		!updatedRole.Role.PlanBeforeEdit ||
		updatedRole.Role.Specialties != "系统架构设计与跨模块分支合流" ||
		updatedRole.Role.MaxConcurrency != team.MaxRoleConcurrencyLimit {
		t.Fatalf("unexpected updated role: %+v", updatedRole.Role)
	}

	// 3b. Reject binding an already-assigned gatewayId to a different role
	rec = doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "重复绑定角色",
		"backend": "codex",
		"gatewayId": "gw-lead"
	}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate gateway binding status = %d, want 409 body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"gateway_already_bound"`) {
		t.Fatalf("expected gateway_already_bound error code, got body=%s", rec.Body.String())
	}

	// 4. Create project + active run, check delete rejection 409, pause/resume, workspace update
	ctx := context.Background()
	proj, err := tr.Store.CreateProject(ctx, team.Project{
		Name:         "研发群项目",
		ChatID:       "oc_admin_test",
		LeaderRoleID: createdRole.Role.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := tr.Store.CreateRun(ctx, team.AgentRun{
		ProjectID: proj.ID, RoleID: createdRole.Role.ID, Status: team.RunRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec = doAdminTeamRequest(app, http.MethodDelete, "/api/admin/team/roles/"+createdRole.Role.ID, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete active role status = %d, want 409 body=%s", rec.Code, rec.Body.String())
	}

	// Invalid workspace path returns 400
	missingPath := filepath.Join(stateDir, "does-not-exist")
	rec = doAdminTeamRequest(app, http.MethodPut, "/api/admin/team/projects/"+proj.ID+"/workspace",
		`{"workspaceRoot":"`+strings.ReplaceAll(missingPath, `\`, `\\`)+`"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid workspace status = %d, want 400 body=%s", rec.Code, rec.Body.String())
	}

	// Valid workspace path updates project
	validWorkspace := evalSymlinkForTest(t, t.TempDir())
	rec = doAdminTeamRequest(app, http.MethodPut, "/api/admin/team/projects/"+proj.ID+"/workspace",
		`{"workspaceRoot":"`+strings.ReplaceAll(validWorkspace, `\`, `\\`)+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid workspace status = %d body=%s", rec.Code, rec.Body.String())
	}

	// Pause + resume project
	rec = doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/projects/"+proj.ID+"/pause", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("pause status = %d body=%s", rec.Code, rec.Body.String())
	}
	var pausedResp adminTeamProjectResponse
	_ = json.NewDecoder(rec.Body).Decode(&pausedResp)
	if pausedResp.Project.Status != team.ProjectPaused {
		t.Fatalf("expected paused status, got %+v", pausedResp.Project)
	}
	rec = doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/projects/"+proj.ID+"/resume", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("resume status = %d body=%s", rec.Code, rec.Body.String())
	}

	// Once run finishes, role can be deleted cleanly
	_ = tr.Store.FinishRun(ctx, run.ID, team.RunDone, "", "done")
	rec = doAdminTeamRequest(app, http.MethodDelete, "/api/admin/team/roles/"+createdRole.Role.ID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete idle role status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminTeamRoleSaveNormalizesAntigravityAlias(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	configPath := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "config.json")
	cfg := config.DefaultAppConfig()

	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	installStubBackendsForTeamTest(t, app)
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadedAppConfig{Path: configPath, Config: cfg}, nil
		},
	})
	if _, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir}); err != nil {
		t.Fatal(err)
	}
	defer app.closeTeamRuntime()

	rec := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "Antigravity 工程师",
		"backend": "agy",
		"gatewayId": "gw-agy"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create role status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp adminTeamRoleResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if resp.Role.Backend != "antigravity" {
		t.Fatalf("saved role backend = %q, want antigravity", resp.Role.Backend)
	}
}
