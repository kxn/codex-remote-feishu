package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestAdminTeamRoleSystemPromptDirectChatAndKitAPI(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	cfg := config.DefaultAppConfig()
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
	if _, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir}); err != nil {
		t.Fatal(err)
	}
	defer app.closeTeamRuntime()

	// Create role with systemPrompt and directChatEnabled.
	rec := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "逆向专家",
		"specialties": "二进制分析",
		"responsibilities": "拆包与 Hook",
		"systemPrompt": "默认优先分析导出符号表。",
		"directChatEnabled": true,
		"backend": "claude",
		"modelProfile": "sonnet"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create role status = %d body=%s", rec.Code, rec.Body.String())
	}
	var created adminTeamRoleResponse
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.Role.SystemPrompt != "默认优先分析导出符号表。" || !created.Role.DirectChatEnabled {
		t.Fatalf("unexpected created role: %+v", created.Role)
	}

	// Update role fields.
	rec = doAdminTeamRequest(app, http.MethodPut, "/api/admin/team/roles/"+created.Role.ID, `{
		"name": "逆向专家",
		"specialties": "二进制分析",
		"responsibilities": "拆包与 Hook",
		"systemPrompt": "更新后的系统提示词。",
		"directChatEnabled": false,
		"backend": "claude",
		"modelProfile": "sonnet"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update role status = %d body=%s", rec.Code, rec.Body.String())
	}
	var updated adminTeamRoleResponse
	if err := json.NewDecoder(rec.Body).Decode(&updated); err != nil {
		t.Fatal(err)
	}
	if updated.Role.SystemPrompt != "更新后的系统提示词。" || updated.Role.DirectChatEnabled {
		t.Fatalf("unexpected updated role: %+v", updated.Role)
	}

	// Missing role kit returns 404.
	rec = doAdminTeamRequest(app, http.MethodGet, "/api/admin/team/roles/missing-role/kit", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing role kit, got %d", rec.Code)
	}

	// Provision skill and tool in role's ROLE_HOME and query /kit.
	roleHome, err := team.EnsureRoleKitDirs(stateDir, created.Role.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(roleHome, "skills", "elf-audit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roleHome, "skills", "elf-audit", "SKILL.md"), []byte("---\nname: elf-audit\ndescription: ELF 静态核查\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roleHome, "bin", "radare-wrap"), []byte("#!/bin/sh\necho r2\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	rec = doAdminTeamRequest(app, http.MethodGet, "/api/admin/team/roles/"+created.Role.ID+"/kit", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get kit status = %d body=%s", rec.Code, rec.Body.String())
	}
	var kitResp adminTeamRoleKitResponse
	if err := json.NewDecoder(rec.Body).Decode(&kitResp); err != nil {
		t.Fatal(err)
	}
	if len(kitResp.Kit.Skills) != 1 || kitResp.Kit.Skills[0].DirName != "elf-audit" || len(kitResp.Kit.Tools) != 1 || kitResp.Kit.Tools[0].Name != "radare-wrap" {
		t.Fatalf("unexpected kit response: %+v", kitResp)
	}

	// Hidden/invalid entry names return 400; missing returns 404.
	rec = doAdminTeamRequest(app, http.MethodDelete, "/api/admin/team/roles/"+created.Role.ID+"/kit/skills/.hidden", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on hidden skill name, got %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAdminTeamRequest(app, http.MethodDelete, "/api/admin/team/roles/"+created.Role.ID+"/kit/tools/does-not-exist", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on missing tool, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Delete skill and tool cleanly.
	rec = doAdminTeamRequest(app, http.MethodDelete, "/api/admin/team/roles/"+created.Role.ID+"/kit/skills/elf-audit", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete skill status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAdminTeamRequest(app, http.MethodDelete, "/api/admin/team/roles/"+created.Role.ID+"/kit/tools/radare-wrap", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete tool status = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.NewDecoder(rec.Body).Decode(&kitResp); err != nil {
		t.Fatal(err)
	}
	if len(kitResp.Kit.Skills) != 0 || len(kitResp.Kit.Tools) != 0 {
		t.Fatalf("expected empty kit after deletes, got %+v", kitResp)
	}
}

func TestAdminFeishuAppsIncludesTeamRoleBindingStatus(t *testing.T) {
	stateDir := evalSymlinkForTest(t, t.TempDir())
	cfg := config.DefaultAppConfig()
	cfg.Feishu.Apps = []config.FeishuAppConfig{
		{ID: "bot-leader", Name: "总负责人 Bot", AppID: "cli_leader"},
		{ID: "bot-dev", Name: "开发 Bot", AppID: "cli_dev"},
		{ID: "bot-free", Name: "通用 Bot", AppID: "cli_free"},
	}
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
	if _, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir}); err != nil {
		t.Fatal(err)
	}
	defer app.closeTeamRuntime()

	for _, body := range []string{
		`{"name":"总负责人","isLeader":true,"directChatEnabled":true,"backend":"codex","gatewayId":"bot-leader"}`,
		`{"name":"后端开发","isLeader":false,"directChatEnabled":false,"backend":"codex","gatewayId":"bot-dev"}`,
	} {
		rec := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("create role status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/feishu/apps", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/feishu/apps status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp feishuAppsResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	byID := map[string]adminFeishuAppSummary{}
	for _, item := range resp.Apps {
		byID[item.ID] = item
	}
	if byID["bot-leader"].TeamRole == nil || byID["bot-leader"].TeamRole.RoleName != "总负责人" || !byID["bot-leader"].TeamRole.DirectChatEnabled || !byID["bot-leader"].TeamRole.IsLeader {
		t.Fatalf("expected bound leader teamRole with directChatEnabled=true, got %+v", byID["bot-leader"].TeamRole)
	}
	if byID["bot-dev"].TeamRole == nil || byID["bot-dev"].TeamRole.RoleName != "后端开发" || byID["bot-dev"].TeamRole.DirectChatEnabled {
		t.Fatalf("expected bound dev teamRole with directChatEnabled=false, got %+v", byID["bot-dev"].TeamRole)
	}
	if byID["bot-free"].TeamRole != nil {
		t.Fatalf("expected unbound bot to omit teamRole, got %+v", byID["bot-free"].TeamRole)
	}
}
