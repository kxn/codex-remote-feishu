package daemon

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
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
