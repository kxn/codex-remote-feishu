package daemon

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestAdminAntigravitySettingsReadWriteAndPartialPreservation(t *testing.T) {
	tmpDir := t.TempDir()
	fakeAgy := filepath.Join(tmpDir, "bin", "agy")
	writeExecutableFile(t, fakeAgy, "#!/bin/sh\nexit 0\n")

	initialCfg := config.DefaultAppConfig()
	initialCfg.Antigravity = config.AntigravitySettings{
		BinaryPath:  fakeAgy,
		StateDBPath: "/data/agy/state.vscdb",
	}

	app, configPath := newFeishuAdminTestApp(t, initialCfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
		BaseEnv: []string{
			"PATH=" + filepath.Dir(fakeAgy),
		},
	})

	getRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/antigravity/settings", "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", getRec.Code, getRec.Body.String())
	}
	var got antigravitySettingsResponse
	if err := json.NewDecoder(getRec.Body).Decode(&got); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if got.Settings.PromptInjectionMode != config.AntigravityPromptInjectionRuleFile {
		t.Fatalf("default settings.promptInjectionMode = %q, want %q", got.Settings.PromptInjectionMode, config.AntigravityPromptInjectionRuleFile)
	}
	if got.EffectivePromptInjectionMode != config.AntigravityPromptInjectionRuleFile {
		t.Fatalf("effective = %q, want %q", got.EffectivePromptInjectionMode, config.AntigravityPromptInjectionRuleFile)
	}
	if got.EnvOverridePromptInjectionMode != "" {
		t.Fatalf("expected empty env override, got %q", got.EnvOverridePromptInjectionMode)
	}
	if !got.BinaryAvailable || got.ResolvedBinary == "" {
		t.Fatalf("expected binary available, got %#v", got)
	}

	// Partial PUT updates promptInjectionMode while preserving binaryPath and stateDbPath.
	putRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/antigravity/settings", `{
		"promptInjectionMode": "system_prompt_append"
	}`)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT append status = %d body=%s", putRec.Code, putRec.Body.String())
	}
	var updated antigravitySettingsResponse
	if err := json.NewDecoder(putRec.Body).Decode(&updated); err != nil {
		t.Fatalf("decode PUT: %v", err)
	}
	if updated.Settings.PromptInjectionMode != config.AntigravityPromptInjectionAppend ||
		updated.EffectivePromptInjectionMode != config.AntigravityPromptInjectionAppend ||
		updated.Settings.BinaryPath != fakeAgy ||
		updated.Settings.StateDBPath != "/data/agy/state.vscdb" {
		t.Fatalf("unexpected updated response: %#v", updated)
	}

	reloaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if reloaded.Config.Antigravity.PromptInjectionMode != config.AntigravityPromptInjectionAppend ||
		reloaded.Config.Antigravity.BinaryPath != fakeAgy ||
		reloaded.Config.Antigravity.StateDBPath != "/data/agy/state.vscdb" {
		t.Fatalf("persisted config mismatch: %#v", reloaded.Config.Antigravity)
	}

	// Switch back to rule_file.
	putBack := performAdminRequest(t, app, http.MethodPut, "/api/admin/antigravity/settings", `{
		"promptInjectionMode": "rule_file"
	}`)
	if putBack.Code != http.StatusOK {
		t.Fatalf("PUT rule_file status = %d body=%s", putBack.Code, putBack.Body.String())
	}
	var backResp antigravitySettingsResponse
	if err := json.NewDecoder(putBack.Body).Decode(&backResp); err != nil {
		t.Fatalf("decode PUT back: %v", err)
	}
	if backResp.Settings.PromptInjectionMode != config.AntigravityPromptInjectionRuleFile ||
		backResp.EffectivePromptInjectionMode != config.AntigravityPromptInjectionRuleFile {
		t.Fatalf("expected rule_file after switch back, got %#v", backResp)
	}
}

func TestAdminAntigravitySettingsRejectsInvalidModeAndReportsEnvOverride(t *testing.T) {
	tmpDir := t.TempDir()
	setTestHome(t, tmpDir)
	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
		BaseEnv: []string{
			"HOME=" + tmpDir,
			"PATH=" + filepath.Join(tmpDir, "missing-bin"),
			config.AntigravityPromptInjectionModeEnv + "=system_prompt_append",
		},
	})

	badPut := performAdminRequest(t, app, http.MethodPut, "/api/admin/antigravity/settings", `{
		"promptInjectionMode": "bogus_mode"
	}`)
	if badPut.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mode, got %d body=%s", badPut.Code, badPut.Body.String())
	}
	var errResp apiErrorPayload
	if err := json.NewDecoder(badPut.Body).Decode(&errResp); err != nil {
		t.Fatalf("decode error payload: %v", err)
	}
	if errResp.Error.Code != "antigravity_prompt_injection_mode_invalid" {
		t.Fatalf("error code = %q, want antigravity_prompt_injection_mode_invalid", errResp.Error.Code)
	}

	getRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/antigravity/settings", "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", getRec.Code, getRec.Body.String())
	}
	var resp antigravitySettingsResponse
	if err := json.NewDecoder(getRec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if resp.Settings.PromptInjectionMode != config.AntigravityPromptInjectionRuleFile {
		t.Fatalf("stored mode = %q, want %q", resp.Settings.PromptInjectionMode, config.AntigravityPromptInjectionRuleFile)
	}
	if resp.EnvOverridePromptInjectionMode != config.AntigravityPromptInjectionAppend {
		t.Fatalf("envOverride = %q, want %q", resp.EnvOverridePromptInjectionMode, config.AntigravityPromptInjectionAppend)
	}
	if resp.EffectivePromptInjectionMode != config.AntigravityPromptInjectionAppend {
		t.Fatalf("effective = %q, want %q", resp.EffectivePromptInjectionMode, config.AntigravityPromptInjectionAppend)
	}
	if resp.BinaryAvailable || resp.BinaryError == "" {
		t.Fatalf("expected binary unavailable with error, got %#v", resp)
	}
}

func TestAdminAntigravitySettingsPutHotSyncsAvailabilityAndCatalog(t *testing.T) {
	tmpDir := t.TempDir()
	fakeAgy := filepath.Join(tmpDir, "bin", "agy")
	writeExecutableFile(t, fakeAgy, "#!/bin/sh\nexit 0\n")

	dbPath := filepath.Join(tmpDir, "agy_hot.vscdb")
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open test sqlite: %v", err)
	}
	workspace := filepath.ToSlash(filepath.Join(tmpDir, "agy-hot-ws"))
	if _, err := db.Exec(`
CREATE TABLE conversation_summaries (
	conversation_id TEXT PRIMARY KEY,
	title TEXT NOT NULL DEFAULT "",
	preview TEXT NOT NULL DEFAULT "",
	step_count INTEGER NOT NULL DEFAULT 0,
	last_modified_time DATETIME NOT NULL,
	workspace_uris TEXT NOT NULL,
	parent_conversation_id TEXT NOT NULL DEFAULT "",
	nesting_depth INTEGER NOT NULL DEFAULT 0,
	killed NUMERIC NOT NULL DEFAULT false,
	app_data_dir TEXT NOT NULL DEFAULT ""
);
INSERT INTO conversation_summaries (conversation_id, title, preview, step_count, last_modified_time, workspace_uris, parent_conversation_id, nesting_depth, killed, app_data_dir)
VALUES ('agy-hot-1', 'Hot Sync Task', 'Hot preview', 1, '2026-11-27 08:00:00+00:00', ?, '', 0, 0, 'antigravity-cli');
`, `["file://`+workspace+`"]`); err != nil {
		_ = db.Close()
		t.Fatalf("create antigravity schema: %v", err)
	}
	_ = db.Close()

	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths:   relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
		BaseEnv: []string{"PATH=" + filepath.Join(tmpDir, "empty-bin")},
	})
	catalog, err := newDaemonPersistedThreadCatalog(filepath.Join(tmpDir, "missing.vscdb"), func(string, ...any) {})
	if err != nil {
		t.Fatalf("newDaemonPersistedThreadCatalog: %v", err)
	}
	app.SetPersistedThreadCatalog(catalog)

	app.mu.Lock()
	app.syncAntigravityAvailabilityLocked(config.DefaultAppConfig())
	eventsBefore := app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "feishu-1",
		SurfaceSessionID: "feishu:feishu-1:user:ou_hot",
		ChatID:           "ou_hot",
		ActorUserID:      "ou_hot",
		Text:             "/mode antigravity",
	})
	app.mu.Unlock()
	if len(eventsBefore) == 0 || eventsBefore[0].PageView == nil {
		t.Fatalf("expected repair PageView before PUT when binary unresolved, got %#v", eventsBefore)
	}

	body, err := json.Marshal(map[string]string{
		"binaryPath":  fakeAgy,
		"stateDbPath": dbPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	putRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/antigravity/settings", string(body))
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body=%s", putRec.Code, putRec.Body.String())
	}

	app.mu.Lock()
	eventsAfter := app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "feishu-1",
		SurfaceSessionID: "feishu:feishu-1:user:ou_hot",
		ChatID:           "ou_hot",
		ActorUserID:      "ou_hot",
		Text:             "/mode antigravity",
	})
	app.mu.Unlock()
	if len(eventsAfter) == 0 || eventsAfter[0].Notice == nil || eventsAfter[0].Notice.Code != "surface_mode_current" {
		t.Fatalf("expected clean surface_mode_current notice after PUT hot-synced availability, got %#v", eventsAfter)
	}
	threads, err := catalog.RecentThreadsForBackend(agentproto.BackendAntigravity, 10)
	if err != nil || len(threads) != 1 || threads[0].ThreadID != "agy-hot-1" {
		t.Fatalf("expected catalog hot-reloaded after PUT stateDbPath change, got %#v err=%v", threads, err)
	}
}

func TestAdminAntigravitySettingsPutDoesNotHoldAppLockDuringBinaryProbe(t *testing.T) {
	tmpDir := t.TempDir()
	binDir := filepath.Join(tmpDir, "bin")
	fakeAgy := filepath.Join(binDir, executableName("agy"))
	writeExecutableFile(t, fakeAgy, "#!/bin/sh\nexit 0\n")

	app, _ := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths:   relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
		BaseEnv: []string{"PATH=" + filepath.Join(tmpDir, "empty-bin")},
	})

	restoreLookup := config.SetUserShellEnvLookupForTest(func(_ []string, key string) (string, error) {
		if !app.mu.TryLock() {
			t.Fatal("app.mu must NOT be held while resolving Antigravity binary via shell env")
		}
		app.mu.Unlock()
		if key == "PATH" {
			return binDir, nil
		}
		return "", nil
	})
	defer restoreLookup()

	putRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/antigravity/settings", `{"binaryPath":""}`)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body=%s", putRec.Code, putRec.Body.String())
	}
	var resp antigravitySettingsResponse
	if err := json.NewDecoder(putRec.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if !resp.BinaryAvailable || resp.ResolvedBinary != fakeAgy {
		t.Fatalf("unexpected response: %+v", resp)
	}
}
