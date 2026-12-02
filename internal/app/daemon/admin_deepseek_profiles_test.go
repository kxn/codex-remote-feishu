package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func withDeepSeekRuntimeTestSeam(t *testing.T, resolver func([]string, string) (string, error), nodeProbe func([]string) (string, bool, string)) {
	t.Helper()
	prevResolver := resolveDeepSeekBinaryForRuntimeRequirements
	prevNodeProbe := probeDeepSeekNodeForRuntime
	if resolver != nil {
		resolveDeepSeekBinaryForRuntimeRequirements = resolver
	}
	if nodeProbe != nil {
		probeDeepSeekNodeForRuntime = nodeProbe
	}
	t.Cleanup(func() {
		resolveDeepSeekBinaryForRuntimeRequirements = prevResolver
		probeDeepSeekNodeForRuntime = prevNodeProbe
	})
}

func TestCompareNodeSemverAtLeast(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"v24.9.0", true},
		{"24.9.0", true},
		{"v24.10.1", true},
		{"v25.0.0", true},
		{"24.9.1-rc.1", true},
		{"v24.8.9", false},
		{"v22.14.0", false},
		{"", false},
		{"invalid", false},
	}
	for _, tc := range cases {
		if got := compareNodeSemverAtLeast(tc.version, 24, 9, 0); got != tc.want {
			t.Errorf("compareNodeSemverAtLeast(%q, 24, 9, 0) = %t, want %t", tc.version, got, tc.want)
		}
	}
}

func TestAdminDeepSeekSettingsAndRuntimeRequirementsNodeCheck(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv(config.DeepSeekConfiguredBinaryEnv, "")
	t.Setenv(config.DeepSeekBinaryEnv, "")
	t.Setenv(config.DeepSeekAltBinaryEnv, "")
	t.Setenv(config.DeepSeekHomeDirEnv, "")
	t.Setenv(config.DeepSeekConfiguredHomeDirEnv, "")
	t.Setenv("DEEPSEEK_API_KEY", "")

	wrapperBin := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, wrapperBin, "#!/bin/sh\nexit 0\n")
	dshBin := filepath.Join(home, "bin", executableName("dsh"))
	writeExecutableFile(t, dshBin, "#!/bin/sh\nexit 0\n")
	dshHome := filepath.Join(home, "custom-dsh-home")
	if err := os.MkdirAll(dshHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dshHome, ".credentials.yaml"), []byte("dummy: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	withDeepSeekRuntimeTestSeam(t,
		func(_ []string, configured string) (string, error) {
			if strings.TrimSpace(configured) != "" {
				return configured, nil
			}
			return dshBin, nil
		},
		func([]string) (string, bool, string) {
			return "22.14.0", false, "当前 Node.js 版本为 22.14.0，DeepSeek Harness 需要 Node.js >= 24.9.0。"
		},
	)

	app, configPath, _ := newVSCodeAdminTestApp(t, home, wrapperBin, false)
	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/deepseek/settings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET settings status=%d body=%s", rec.Code, rec.Body.String())
	}
	var gotSettings deepSeekSettingsResponse
	if err := json.NewDecoder(rec.Body).Decode(&gotSettings); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if !gotSettings.BinaryAvailable || gotSettings.NodeSupported || gotSettings.NodeVersion != "22.14.0" || gotSettings.NativeConfigured {
		t.Fatalf("unexpected initial deepseek settings: %#v", gotSettings)
	}

	// PUT updates binaryPath and homeDir.
	putBody := fmt.Sprintf(`{"binaryPath":%q,"homeDir":%q}`, dshBin, dshHome)
	putRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/deepseek/settings", putBody)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT settings status=%d body=%s", putRec.Code, putRec.Body.String())
	}
	var updatedSettings deepSeekSettingsResponse
	if err := json.NewDecoder(putRec.Body).Decode(&updatedSettings); err != nil {
		t.Fatalf("decode PUT settings: %v", err)
	}
	if updatedSettings.Settings.BinaryPath != dshBin || updatedSettings.Settings.HomeDir != dshHome || !updatedSettings.NativeConfigured {
		t.Fatalf("unexpected updated deepseek settings: %#v", updatedSettings)
	}

	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if loaded.Config.DeepSeek.BinaryPath != dshBin || loaded.Config.DeepSeek.HomeDir != dshHome {
		t.Fatalf("persisted deepseek settings mismatch: %#v", loaded.Config.DeepSeek)
	}

	// Runtime requirements check fails deepseek_node_version when Node < 24.9.0.
	detRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if detRec.Code != http.StatusOK {
		t.Fatalf("detect status=%d body=%s", detRec.Code, detRec.Body.String())
	}
	var reqResp runtimeRequirementsResponse
	if err := json.NewDecoder(detRec.Body).Decode(&reqResp); err != nil {
		t.Fatalf("decode detect: %v", err)
	}
	if reqResp.DeepSeekNodeSupported || reqResp.DeepSeekNodeVersion != "22.14.0" {
		t.Fatalf("expected node unsupported in detect response, got %#v", reqResp)
	}
	if got := checkStatusByID(reqResp.Checks, "deepseek_node_version"); got != runtimeRequirementStatusFail {
		t.Fatalf("deepseek_node_version status=%q, want fail", got)
	}
	dsInfo := backendInfoByName(reqResp.Backends, "deepseek")
	if dsInfo.Available || dsInfo.Error == "" {
		t.Fatalf("expected deepseek runtime info unavailable on old Node, got %#v", dsInfo)
	}

	// Upgrade Node seam to >= 24.9.0 -> passes.
	probeDeepSeekNodeForRuntime = func([]string) (string, bool, string) {
		return "24.9.0", true, ""
	}
	detRec2 := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if detRec2.Code != http.StatusOK {
		t.Fatalf("detect2 status=%d body=%s", detRec2.Code, detRec2.Body.String())
	}
	var reqResp2 runtimeRequirementsResponse
	if err := json.NewDecoder(detRec2.Body).Decode(&reqResp2); err != nil {
		t.Fatalf("decode detect2: %v", err)
	}
	if !reqResp2.DeepSeekNodeSupported || checkStatusByID(reqResp2.Checks, "deepseek_node_version") != runtimeRequirementStatusPass {
		t.Fatalf("expected node pass on 24.9.0, got %#v", reqResp2)
	}
	dsInfo2 := backendInfoByName(reqResp2.Backends, "deepseek")
	if !dsInfo2.Available {
		t.Fatalf("expected deepseek runtime info available on Node 24.9.0, got %#v", dsInfo2)
	}
}

func TestAdminDeepSeekProfilesCRUDRedactionPreservationAndReferences(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	wrapperBin := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, wrapperBin, "#!/bin/sh\nexit 0\n")
	app, configPath, _ := newVSCodeAdminTestApp(t, home, wrapperBin, false)

	// Built-in default profile present & read-only.
	listRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/deepseek/profiles", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listPayload deepSeekProfilesResponse
	if err := json.NewDecoder(listRec.Body).Decode(&listPayload); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listPayload.Profiles) != 1 || !listPayload.Profiles[0].BuiltIn || !listPayload.Profiles[0].ReadOnly || listPayload.Profiles[0].ID != config.DeepSeekDefaultProfileID {
		t.Fatalf("unexpected initial profiles: %#v", listPayload.Profiles)
	}

	if rec := performAdminRequest(t, app, http.MethodPut, "/api/admin/deepseek/profiles/default", `{"name":"Hack"}`); rec.Code != http.StatusConflict {
		t.Fatalf("PUT default status=%d, want 409", rec.Code)
	}
	if rec := performAdminRequest(t, app, http.MethodDelete, "/api/admin/deepseek/profiles/default", ""); rec.Code != http.StatusConflict {
		t.Fatalf("DELETE default status=%d, want 409", rec.Code)
	}

	// Create custom profile with APIKey -> secret never returned in HTTP body.
	createBody := `{"name":"Work DeepSeek","providerType":"openai_compatible","baseURL":"https://proxy.example/v1","apiKey":"sk-secret-123","model":"deepseek-v4-pro","visionSupported":true,"reasoningEffort":"high"}`
	createRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/deepseek/profiles", createBody)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), "sk-secret-123") {
		t.Fatalf("create response leaked raw API key: %s", createRec.Body.String())
	}
	var createPayload deepSeekProfileResponse
	if err := json.NewDecoder(createRec.Body).Decode(&createPayload); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	created := createPayload.Profile
	if created.ID != "work-deepseek" || !created.HasAPIKey || !created.VisionSupported || created.ReasoningEffort != "high" {
		t.Fatalf("unexpected created profile: %#v", created)
	}

	// PUT without apiKey preserves existing secret.
	updateRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/deepseek/profiles/"+created.ID, `{"model":"deepseek-v4-flash"}`)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", updateRec.Code, updateRec.Body.String())
	}
	if strings.Contains(updateRec.Body.String(), "sk-secret-123") {
		t.Fatalf("update response leaked raw API key: %s", updateRec.Body.String())
	}
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if len(loaded.Config.DeepSeek.Profiles) != 1 || loaded.Config.DeepSeek.Profiles[0].APIKey != "sk-secret-123" || loaded.Config.DeepSeek.Profiles[0].Model != "deepseek-v4-flash" {
		t.Fatalf("expected preserved API key and updated model, got %#v", loaded.Config.DeepSeek.Profiles)
	}

	// Referencing profile blocks deletion with 409 profile_in_use.
	app.service.MaterializeSurfaceResumeWithDeepSeekProfile("surface-ds-1", "gw-1", "chat-1", "user-1", "normal", agentproto.BackendDeepSeek, created.ID, "", "")
	delConflict := performAdminRequest(t, app, http.MethodDelete, "/api/admin/deepseek/profiles/"+created.ID, "")
	if delConflict.Code != http.StatusConflict {
		t.Fatalf("delete in-use profile status=%d, want 409 body=%s", delConflict.Code, delConflict.Body.String())
	}
	refRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/deepseek/profiles/"+created.ID+"/references", "")
	if refRec.Code != http.StatusOK || !strings.Contains(refRec.Body.String(), "surface-ds-1") {
		t.Fatalf("references response=%d body=%s", refRec.Code, refRec.Body.String())
	}

	// Clear reference and clearAPIKey=true -> key removed; DELETE succeeds -> 204.
	app.service.MaterializeSurfaceResumeWithDeepSeekProfile("surface-ds-1", "gw-1", "chat-1", "user-1", "normal", agentproto.BackendDeepSeek, config.DeepSeekDefaultProfileID, "", "")
	clearRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/deepseek/profiles/"+created.ID, `{"clearAPIKey":true}`)
	if clearRec.Code != http.StatusOK {
		t.Fatalf("clearKey status=%d body=%s", clearRec.Code, clearRec.Body.String())
	}
	var clearPayload deepSeekProfileResponse
	if err := json.NewDecoder(clearRec.Body).Decode(&clearPayload); err != nil {
		t.Fatalf("decode clear: %v", err)
	}
	if clearPayload.Profile.HasAPIKey {
		t.Fatalf("expected hasAPIKey=false after clearAPIKey=true")
	}

	delRec := performAdminRequest(t, app, http.MethodDelete, "/api/admin/deepseek/profiles/"+created.ID, "")
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("delete unreferenced profile status=%d body=%s", delRec.Code, delRec.Body.String())
	}
}

func TestDeepSeekVisionHeadlessEnvTeamLaunchAndCatalog(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	wrapperBin := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, wrapperBin, "#!/bin/sh\nexit 0\n")
	app, configPath, _ := newVSCodeAdminTestApp(t, home, wrapperBin, false)

	// Write custom profiles into config.
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatal(err)
	}
	dshHome := filepath.Join(home, "dsh-home")
	loaded.Config.DeepSeek = config.DeepSeekSettings{
		HomeDir: dshHome,
		Profiles: []config.DeepSeekProfileConfig{
			{
				ID:              "vision-pro",
				Name:            "Vision Pro",
				ProviderType:    config.DeepSeekProviderOpenAICompatible,
				BaseURL:         "https://proxy.example/v1",
				APIKey:          "sk-ds",
				Model:           "ds-vision",
				VisionSupported: true,
			},
			{
				ID:              "text-only",
				Name:            "Text Only",
				ProviderType:    config.DeepSeekProviderDeepSeekOfficial,
				APIKey:          "sk-ds-2",
				VisionSupported: false,
			},
		},
	}
	if err := config.WriteAppConfig(loaded.Path, loaded.Config); err != nil {
		t.Fatal(err)
	}

	// Vision check: default -> false, vision-pro -> true, text-only -> false.
	if deepSeekProfileVisionSupported(loaded.Config, config.DeepSeekDefaultProfileID) {
		t.Fatal("default deepseek profile should return visionSupported=false")
	}
	if !deepSeekProfileVisionSupported(loaded.Config, "vision-pro") {
		t.Fatal("vision-pro should return visionSupported=true")
	}
	if deepSeekProfileVisionSupported(loaded.Config, "text-only") {
		t.Fatal("text-only should return visionSupported=false")
	}

	// Headless launch mode & env with plan/review denyEscalation.
	if got := headlessLaunchModeForBackend(agentproto.BackendDeepSeek); got != relayruntime.HeadlessLaunchModeDeepSeekACP {
		t.Fatalf("headlessLaunchModeForBackend = %q, want %q", got, relayruntime.HeadlessLaunchModeDeepSeekACP)
	}
	env, err := app.applyDeepSeekHeadlessLaunchEnv(nil, control.DaemonCommand{
		Backend:                   agentproto.BackendDeepSeek,
		DeepSeekProfileID:         "vision-pro",
		DeepSeekRuntimeAccessMode: "plan",
	})
	if err != nil {
		t.Fatalf("applyDeepSeekHeadlessLaunchEnv: %v", err)
	}
	if envutil.LookupOrEmpty(env, config.DeepSeekRuntimeProfileIDEnv) != "vision-pro" ||
		envutil.LookupOrEmpty(env, config.DeepSeekRuntimeAccessModeEnv) != "plan" ||
		envutil.LookupOrEmpty(env, config.DeepSeekConfiguredHomeDirEnv) != dshHome {
		t.Fatalf("unexpected headless deepseek env: %v", env)
	}
	var headlessSpec wrapper.DeepSeekLaunchSpec
	if err := json.Unmarshal([]byte(envutil.LookupOrEmpty(env, config.DeepSeekLaunchJSONEnv)), &headlessSpec); err != nil {
		t.Fatalf("unmarshal DeepSeekLaunchJSONEnv: %v", err)
	}
	if !headlessSpec.DenyEscalation {
		t.Fatalf("expected DenyEscalation=true for plan mode, got %#v", headlessSpec)
	}

	// Missing custom profile fails fast.
	if _, err := app.applyDeepSeekHeadlessLaunchEnv(nil, control.DaemonCommand{
		Backend:           agentproto.BackendDeepSeek,
		DeepSeekProfileID: "missing-profile",
	}); err == nil {
		t.Fatal("expected missing custom profile to fail fast")
	}

	// Team launch env preparation.
	teamEnv, err := prepareDeepSeekTeamLaunchEnv(app, nil, team.CarrierLaunchRequest{
		Backend:        agentproto.BackendDeepSeek,
		ModelProfile:   "vision-pro",
		StandingPrompt: "Follow engineering checks.",
	})
	if err != nil {
		t.Fatalf("prepareDeepSeekTeamLaunchEnv: %v", err)
	}
	if envutil.LookupOrEmpty(teamEnv, config.DeepSeekRuntimeAccessModeEnv) != agentproto.AccessModeFullAccess ||
		envutil.LookupOrEmpty(teamEnv, config.DeepSeekTeamModeEnv) != "1" {
		t.Fatalf("unexpected team env: %v", teamEnv)
	}
	var teamSpec wrapper.DeepSeekLaunchSpec
	if err := json.Unmarshal([]byte(envutil.LookupOrEmpty(teamEnv, config.DeepSeekLaunchJSONEnv)), &teamSpec); err != nil {
		t.Fatalf("unmarshal team launch spec: %v", err)
	}
	if teamSpec.TeamMode == nil || !*teamSpec.TeamMode || teamSpec.Profile == nil || teamSpec.Profile.Model != "ds-vision" || teamSpec.AppendSystemPrompt != "Follow engineering checks." {
		t.Fatalf("unexpected team launch spec: %#v", teamSpec)
	}
	if _, err := prepareDeepSeekTeamLaunchEnv(app, nil, team.CarrierLaunchRequest{
		Backend:      agentproto.BackendDeepSeek,
		ModelProfile: "missing-team-profile",
	}); err == nil {
		t.Fatal("expected missing team profile to fail")
	}

	// Persisted thread catalog RefreshDeepSeek reads isolated dshHome/storages/session_projcache/sessions.
	sessDir := filepath.Join(dshHome, "storages", "session_projcache", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	repoDir := filepath.ToSlash(filepath.Join(home, "repo"))
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessJSON := `{"record":{"identity":{"createdAt":1764583200000,"cwd":` + fmt.Sprintf("%q", repoDir) + `,"origin":"acp"},"rows":{"title":{"val":"Refactor Auth"}}}}`
	if err := os.WriteFile(filepath.Join(sessDir, "ds-sess-1.json"), []byte(sessJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog := &daemonPersistedThreadCatalog{}
	catalog.RefreshDeepSeek(dshHome, func(string, ...any) {})
	threads, err := catalog.RecentThreadsForBackend(agentproto.BackendDeepSeek, 10)
	if err != nil || len(threads) != 1 || threads[0].ThreadID != "ds-sess-1" {
		t.Fatalf("RecentThreadsForBackend(deepseek) = %#v err=%v", threads, err)
	}
}

func TestDeepSeekAuditDefaultProbeDuplicateConflictResumeResetAndEnvClean(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	wrapperBin := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, wrapperBin, "#!/bin/sh\nexit 0\n")
	app, _, _ := newVSCodeAdminTestApp(t, home, wrapperBin, false)

	// Unconfigured host -> built-in default reports deepseek_native_unconfigured.
	listRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/deepseek/profiles", "")
	var listPayload deepSeekProfilesResponse
	if err := json.NewDecoder(listRec.Body).Decode(&listPayload); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listPayload.Profiles) != 1 || listPayload.Profiles[0].Available || listPayload.Profiles[0].StatusCode != "deepseek_native_unconfigured" {
		t.Fatalf("expected default unavailable with deepseek_native_unconfigured, got %#v", listPayload.Profiles)
	}

	// Setting DEEPSEEK_API_KEY makes built-in default available.
	t.Setenv("DEEPSEEK_API_KEY", "sk-native-env")
	listRec2 := performAdminRequest(t, app, http.MethodGet, "/api/admin/deepseek/profiles", "")
	var listPayload2 deepSeekProfilesResponse
	_ = json.NewDecoder(listRec2.Body).Decode(&listPayload2)
	if !listPayload2.Profiles[0].Available {
		t.Fatalf("expected default available when DEEPSEEK_API_KEY is set, got %#v", listPayload2.Profiles[0])
	}

	// Duplicate profile name returns 409 duplicate_deepseek_profile_name.
	_ = performAdminRequest(t, app, http.MethodPost, "/api/admin/deepseek/profiles", `{"name":"DupDS","providerType":"openai_compatible","baseURL":"https://api.example.com/v1","model":"deepseek-chat"}`)
	dupRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/deepseek/profiles", `{"name":"dupds","providerType":"openai_compatible","baseURL":"https://api.example.com/v1","model":"deepseek-chat"}`)
	if dupRec.Code != http.StatusConflict || !strings.Contains(dupRec.Body.String(), "duplicate_deepseek_profile_name") {
		t.Fatalf("expected 409 duplicate_deepseek_profile_name, got %d body=%s", dupRec.Code, dupRec.Body.String())
	}

	// Reject creating new inline profiles with deepseek_official.
	officialRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/deepseek/profiles", `{"name":"BlockedOfficial","providerType":"deepseek_official"}`)
	if officialRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when creating inline deepseek_official profile, got %d body=%s", officialRec.Code, officialRec.Body.String())
	}

	// Non-DeepSeek surface remembering custom profile still blocks delete & deduplicates surface_desired.
	app.service.MaterializeSurfaceResumeWithDeepSeekProfile("surface-mem-1", "gw-1", "chat-1", "user-1", "normal", agentproto.BackendDeepSeek, "dupds", "", "")
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionModeCommand, SurfaceSessionID: "surface-mem-1", GatewayID: "gw-1", ChatID: "chat-1", ActorUserID: "user-1", Text: "/mode codex"})
	app.mu.Lock()
	app.syncSurfaceResumeStateLocked(nil)
	app.mu.Unlock()
	app.adminConfigMu.Lock()
	refs := app.deepSeekProfileReferencesLocked("dupds")
	app.adminConfigMu.Unlock()
	surfaceDesiredCount := 0
	for _, ref := range refs {
		if ref.Kind == "surface_desired" && ref.Name == "surface-mem-1" {
			surfaceDesiredCount++
		}
	}
	if surfaceDesiredCount != 1 {
		t.Fatalf("expected 1 deduplicated surface_desired reference even on codex backend, got %#v", refs)
	}

	// applyDeepSeekHeadlessLaunchEnv strips stale launch/team/access env vars.
	cleanEnv, err := app.applyDeepSeekHeadlessLaunchEnv([]string{
		config.DeepSeekRuntimeAccessModeEnv + "=plan",
		config.DeepSeekTeamModeEnv + "=1",
		config.DeepSeekLaunchJSONEnv + `={"teamMode":true}`,
	}, control.DaemonCommand{
		Backend:           agentproto.BackendDeepSeek,
		DeepSeekProfileID: "default",
	})
	if err != nil {
		t.Fatalf("applyDeepSeekHeadlessLaunchEnv clean: %v", err)
	}
	for _, stripped := range []string{config.DeepSeekRuntimeAccessModeEnv, config.DeepSeekTeamModeEnv, config.DeepSeekLaunchJSONEnv} {
		if v := envutil.LookupOrEmpty(cleanEnv, stripped); v != "" {
			t.Fatalf("expected %s stripped from clean single-chat env, got %q", stripped, v)
		}
	}

	// Detached DeepSeek profile switch resets ResumeThreadID.
	app.service.MaterializeSurfaceResumeWithDeepSeekProfile("surface-reset-1", "gw-1", "chat-2", "user-1", "normal", agentproto.BackendDeepSeek, "default", "old-dsh-thread", "/tmp/ws")
	app.mu.Lock()
	app.syncSurfaceResumeStateLocked(nil)
	app.mu.Unlock()
	app.service.MaterializeSurfaceResumeWithDeepSeekProfile("surface-reset-1", "gw-1", "chat-2", "user-1", "normal", agentproto.BackendDeepSeek, "dupds", "", "/tmp/ws")
	app.mu.Lock()
	app.syncSurfaceResumeStateLocked(nil)
	app.mu.Unlock()
	entry, ok := app.surfaceResumeRuntime.store.Get("surface-reset-1")
	if !ok || entry.ResumeThreadID != "" || entry.ResumeHeadless {
		t.Fatalf("expected ResumeThreadID/ResumeHeadless cleared after detached DeepSeek profile switch, got %#v", entry)
	}

	// Clearing providerId on a provider-bound profile without specifying providerType must be rejected (cannot fall back to deepseek_official).
	provCreate := performAdminRequest(t, app, http.MethodPost, "/api/admin/model-providers", `{
		"name": "DS Chat GW",
		"protocol": "openai_chat",
		"baseURL": "https://ds-gw.example/v1",
		"apiKey": "sk-ds-gw"
	}`)
	if provCreate.Code != http.StatusCreated {
		t.Fatalf("create provider status = %d body=%s", provCreate.Code, provCreate.Body.String())
	}
	var provResp modelProviderResponse
	_ = json.NewDecoder(provCreate.Body).Decode(&provResp)

	respCreate := performAdminRequest(t, app, http.MethodPost, "/api/admin/model-providers", `{
		"name": "CX Responses GW",
		"protocol": "openai_responses",
		"baseURL": "https://cx-gw.example/v1",
		"apiKey": "sk-cx-gw"
	}`)
	if respCreate.Code != http.StatusCreated {
		t.Fatalf("create responses provider status = %d body=%s", respCreate.Code, respCreate.Body.String())
	}
	var respProv modelProviderResponse
	_ = json.NewDecoder(respCreate.Body).Decode(&respProv)

	missingProvRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/deepseek/profiles", `{"name":"Missing Prov","sourceKind":"provider","providerId":"mp-missing","model":"deepseek-chat"}`)
	if missingProvRec.Code != http.StatusNotFound || !strings.Contains(missingProvRec.Body.String(), "model_provider_not_found") {
		t.Fatalf("expected 404 model_provider_not_found, got %d body=%s", missingProvRec.Code, missingProvRec.Body.String())
	}
	incompatRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/deepseek/profiles", fmt.Sprintf(`{"name":"Incompat Prov","sourceKind":"provider","providerId":%q,"model":"deepseek-chat"}`, respProv.Provider.ID))
	if incompatRec.Code != http.StatusBadRequest || !strings.Contains(incompatRec.Body.String(), "model_provider_protocol_incompatible") {
		t.Fatalf("expected 400 model_provider_protocol_incompatible, got %d body=%s", incompatRec.Code, incompatRec.Body.String())
	}

	boundCreate := performAdminRequest(t, app, http.MethodPost, "/api/admin/deepseek/profiles", fmt.Sprintf(`{"name":"DS_Canon","sourceKind":"provider","providerId":%q,"model":"deepseek-chat"}`, provResp.Provider.ID))
	if boundCreate.Code != http.StatusCreated {
		t.Fatalf("create bound deepseek profile status = %d body=%s", boundCreate.Code, boundCreate.Body.String())
	}
	var boundResp deepSeekProfileResponse
	_ = json.NewDecoder(boundCreate.Body).Decode(&boundResp)
	clearProvRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/deepseek/profiles/"+boundResp.Profile.ID, `{"sourceKind":"custom","providerId":""}`)
	if clearProvRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting providerId clear without providerType, got %d body=%s", clearProvRec.Code, clearProvRec.Body.String())
	}

	// Canonical ref matching covers uppercase/underscore variants (e.g. ds_canon vs ds-canon).
	app.service.MaterializeSurfaceResumeWithDeepSeekProfile("surface-canon-ds", "gw-1", "chat-canon", "user-1", "normal", agentproto.BackendDeepSeek, strings.ToUpper(strings.ReplaceAll(boundResp.Profile.ID, "-", "_")), "", "")
	app.adminConfigMu.Lock()
	canonRefs := app.deepSeekProfileReferencesLocked(boundResp.Profile.ID)
	app.adminConfigMu.Unlock()
	foundCanon := false
	for _, ref := range canonRefs {
		if ref.Kind == "surface_desired" && ref.Name == "surface-canon-ds" {
			foundCanon = true
		}
	}
	if !foundCanon {
		t.Fatalf("expected canonical DeepSeek ref match for %q, got %#v", boundResp.Profile.ID, canonRefs)
	}
}
