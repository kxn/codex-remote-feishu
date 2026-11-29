package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/testutil"
)

func withRuntimeRequirementsClaudeResolver(t *testing.T, fn func(env []string) (string, error)) {
	t.Helper()
	original := resolveClaudeBinaryForRuntimeRequirements
	resolveClaudeBinaryForRuntimeRequirements = fn
	t.Cleanup(func() {
		resolveClaudeBinaryForRuntimeRequirements = original
	})
}

func withRuntimeRequirementsAntigravityResolver(t *testing.T, fn func(env []string, configuredBinary string) (string, error)) {
	t.Helper()
	original := resolveAntigravityBinaryForRuntimeRequirements
	resolveAntigravityBinaryForRuntimeRequirements = fn
	t.Cleanup(func() {
		resolveAntigravityBinaryForRuntimeRequirements = original
	})
}

func TestSameExecutablePathUsesPlatformCanonicalComparison(t *testing.T) {
	if !sameExecutablePath(`\\?\C:\Tools\Codex.exe`, `c:\tools\codex.exe`) {
		t.Fatal("expected sameExecutablePath to use platform canonical path comparison after executable symlink resolution")
	}
}

func TestAdminRuntimeRequirementsDetectWithAbsoluteCodexPath(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	codexPath := filepath.Join(home, "bin", executableName("codex"))
	writeExecutableFile(t, codexPath, "real-codex")

	app, configPath, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	loaded.Config.Wrapper.CodexRealBinary = codexPath
	if err := config.WriteAppConfig(configPath, loaded.Config); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detect status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	var payload runtimeRequirementsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode detect: %v", err)
	}
	if !payload.Ready {
		t.Fatalf("expected runtime requirements to be ready, got %#v", payload)
	}
	if payload.CodexRealBinary != codexPath {
		t.Fatalf("codex real binary = %q, want %q", payload.CodexRealBinary, codexPath)
	}
	if !testutil.SamePath(payload.ResolvedCodexRealBinary, codexPath) {
		t.Fatalf("resolved codex real binary = %q, want %q", payload.ResolvedCodexRealBinary, codexPath)
	}
	if payload.LookupMode != "absolute" {
		t.Fatalf("lookup mode = %q, want absolute", payload.LookupMode)
	}
	if got := checkStatusByID(payload.Checks, "real_codex_binary"); got != runtimeRequirementStatusPass {
		t.Fatalf("real_codex_binary status = %q, want pass", got)
	}
	if got := checkStatusByID(payload.Checks, "lookup_mode"); got != runtimeRequirementStatusPass {
		t.Fatalf("lookup_mode status = %q, want pass", got)
	}
}

func TestAdminRuntimeRequirementsAcceptManagedPathSearchWithoutWarning(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	pathDir := filepath.Join(home, "bin")
	codexPath := filepath.Join(pathDir, executableName("codex"))
	writeExecutableFile(t, codexPath, "real-codex")
	t.Setenv("PATH", pathDir)

	app, _, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detect status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	var payload runtimeRequirementsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode detect: %v", err)
	}
	if !payload.Ready {
		t.Fatalf("expected runtime requirements to remain ready, got %#v", payload)
	}
	if payload.LookupMode != "path_search" {
		t.Fatalf("lookup mode = %q, want path_search", payload.LookupMode)
	}
	if !testutil.SamePath(payload.ResolvedCodexRealBinary, codexPath) {
		t.Fatalf("resolved codex real binary = %q, want %q", payload.ResolvedCodexRealBinary, codexPath)
	}
	if got := checkStatusByID(payload.Checks, "lookup_mode"); got != runtimeRequirementStatusPass {
		t.Fatalf("lookup_mode status = %q, want pass", got)
	}
}

func TestAdminRuntimeRequirementsAcceptManagedShimBundleFallback(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("PATH", filepath.Join(home, "missing-bin"))
	t.Setenv("VSCODE_SERVER_EXTENSIONS_DIR", filepath.Join(home, testRuntimeBundleExtensionRoot(), "extensions"))

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	bundleCodex := testVSCodeBundleEntrypoint(home, testRuntimeBundleExtensionRoot(), "26.422.30944")
	writeExecutableFile(t, bundleCodex, "bundle-codex")

	app, _, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detect status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	var payload runtimeRequirementsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode detect: %v", err)
	}
	if !payload.Ready {
		t.Fatalf("expected runtime requirements to remain ready with bundle fallback, got %#v", payload)
	}
	if !testutil.SamePath(payload.ResolvedCodexRealBinary, bundleCodex) {
		t.Fatalf("resolved codex real binary = %q, want %q", payload.ResolvedCodexRealBinary, bundleCodex)
	}
	if payload.LookupMode != "path_search" {
		t.Fatalf("lookup mode = %q, want path_search", payload.LookupMode)
	}
	if got := checkStatusByID(payload.Checks, "real_codex_binary"); got != runtimeRequirementStatusPass {
		t.Fatalf("real_codex_binary status = %q, want pass", got)
	}
	if got := checkStatusByID(payload.Checks, "lookup_mode"); got != runtimeRequirementStatusPass {
		t.Fatalf("lookup_mode status = %q, want pass", got)
	}
}

func TestAdminRuntimeRequirementsFailWhenCodexPointsBackToCurrentBinary(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("PATH", filepath.Join(home, "missing-bin"))
	t.Setenv(config.ClaudeBinaryEnv, "")
	t.Setenv(config.OpenCodeBinaryEnv, "")
	withRuntimeRequirementsClaudeResolver(t, func(env []string) (string, error) {
		_ = env
		return "", fmt.Errorf("claude executable not found")
	})

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")

	app, configPath, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	loaded.Config.Wrapper.CodexRealBinary = binaryPath
	if err := config.WriteAppConfig(configPath, loaded.Config); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detect status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	var payload runtimeRequirementsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode detect: %v", err)
	}
	if got := checkStatusByID(payload.Checks, "binary_loop"); got != runtimeRequirementStatusFail {
		t.Fatalf("binary_loop status = %q, want fail", got)
	}
	if got := checkStatusByID(payload.Checks, "claude_binary"); got != runtimeRequirementStatusFail {
		t.Fatalf("claude_binary status = %q, want fail in isolated env", got)
	}
	if payload.Ready {
		t.Fatalf("expected runtime requirements to fail without usable Codex or Claude, got %#v", payload)
	}
}

func TestAdminRuntimeRequirementsReadyWhenClaudeIsAvailableWithoutCodex(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("PATH", filepath.Join(home, "missing-bin"))

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	claudePath := filepath.Join(home, "bin", executableName("claude"))
	writeExecutableFile(t, claudePath, "real-claude")
	t.Setenv(config.ClaudeBinaryEnv, claudePath)

	app, _, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detect status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	var payload runtimeRequirementsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode detect: %v", err)
	}
	if !payload.Ready {
		t.Fatalf("expected runtime requirements to be ready with Claude fallback, got %#v", payload)
	}
	if got := checkStatusByID(payload.Checks, "real_codex_binary"); got != runtimeRequirementStatusFail {
		t.Fatalf("real_codex_binary status = %q, want fail", got)
	}
	if got := checkStatusByID(payload.Checks, "claude_binary"); got != runtimeRequirementStatusPass {
		t.Fatalf("claude_binary status = %q, want pass", got)
	}
}

func TestAdminRuntimeRequirementsReadyWhenOpenCodeIsAvailableWithoutCodexOrClaude(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("PATH", filepath.Join(home, "missing-bin"))
	t.Setenv(config.ClaudeBinaryEnv, "")
	t.Setenv(config.AntigravityConfiguredBinaryEnv, "")
	withRuntimeRequirementsClaudeResolver(t, func(env []string) (string, error) {
		_ = env
		return "", fmt.Errorf("claude executable not found")
	})

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	opencodePath := filepath.Join(home, "bin", executableName("opencode"))
	writeExecutableFile(t, opencodePath, "real-opencode")
	t.Setenv(config.OpenCodeBinaryEnv, opencodePath)

	app, configPath, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	loaded.Config.Wrapper.CodexRealBinary = filepath.Join(home, "missing-codex")
	if err := config.WriteAppConfig(configPath, loaded.Config); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detect status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	var payload runtimeRequirementsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode detect: %v", err)
	}
	if !payload.Ready {
		t.Fatalf("expected runtime requirements to be ready with OpenCode, got %#v", payload)
	}
	if got := checkStatusByID(payload.Checks, "opencode_binary"); got != runtimeRequirementStatusPass {
		t.Fatalf("opencode_binary status = %q, want pass", got)
	}
	if got := checkStatusByID(payload.Checks, "real_codex_binary"); got != runtimeRequirementStatusFail {
		t.Fatalf("real_codex_binary status = %q, want fail", got)
	}
	if got := checkStatusByID(payload.Checks, "claude_binary"); got != runtimeRequirementStatusFail {
		t.Fatalf("claude_binary status = %q, want fail", got)
	}
}

func TestAdminRuntimeRequirementsFailWhenNeitherCodexNorClaudeIsAvailable(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("PATH", filepath.Join(home, "missing-bin"))
	t.Setenv(config.ClaudeBinaryEnv, "")
	t.Setenv(config.AntigravityConfiguredBinaryEnv, "")
	t.Setenv(config.AntigravityBinaryEnv, "")
	t.Setenv(config.AntigravityAltBinaryEnv, "")
	withRuntimeRequirementsClaudeResolver(t, func(env []string) (string, error) {
		_ = env
		return "", fmt.Errorf("claude executable not found")
	})
	withRuntimeRequirementsAntigravityResolver(t, func(env []string, configuredBinary string) (string, error) {
		_, _ = env, configuredBinary
		return "", fmt.Errorf("antigravity (agy) executable not found")
	})

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")

	app, _, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detect status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	var payload runtimeRequirementsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode detect: %v", err)
	}
	if payload.Ready {
		t.Fatalf("expected runtime requirements to fail without any backend, got %#v", payload)
	}
	if got := checkStatusByID(payload.Checks, "claude_binary"); got != runtimeRequirementStatusFail {
		t.Fatalf("claude_binary status = %q, want fail", got)
	}
	if got := checkStatusByID(payload.Checks, "antigravity_binary"); got != runtimeRequirementStatusFail {
		t.Fatalf("antigravity_binary status = %q, want fail", got)
	}
	if !strings.Contains(payload.Summary, "Claude、Codex、OpenCode 或 Antigravity") {
		t.Fatalf("summary = %q, want Claude/Codex/OpenCode/Antigravity prerequisite hint", payload.Summary)
	}
}

func TestAdminRuntimeRequirementsReadyWhenAntigravityIsAvailableWithoutOtherBackends(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("PATH", filepath.Join(home, "missing-bin"))
	t.Setenv(config.ClaudeBinaryEnv, "")
	t.Setenv(config.AntigravityConfiguredBinaryEnv, "")
	withRuntimeRequirementsClaudeResolver(t, func(env []string) (string, error) {
		_ = env
		return "", fmt.Errorf("claude executable not found")
	})

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	agyPath := filepath.Join(home, "bin", executableName("agy"))
	writeExecutableFile(t, agyPath, "real-agy")
	t.Setenv(config.AntigravityBinaryEnv, agyPath)

	app, configPath, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	loaded.Config.Wrapper.CodexRealBinary = filepath.Join(home, "missing-codex")
	if err := config.WriteAppConfig(configPath, loaded.Config); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detect status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	var payload runtimeRequirementsResponse
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode detect: %v", err)
	}
	if !payload.Ready {
		t.Fatalf("expected runtime requirements to be ready with Antigravity, got %#v", payload)
	}
	if got := checkStatusByID(payload.Checks, "antigravity_binary"); got != runtimeRequirementStatusPass {
		t.Fatalf("antigravity_binary status = %q, want pass", got)
	}
}

func TestAdminRuntimeRequirementsUsesHeadlessBaseEnv(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")

	app, _, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	app.headlessRuntime.BaseEnv = []string{
		"PATH=/custom/headless/bin",
		config.ClaudeBinaryEnv + "=/custom/headless/claude",
	}

	var seenClaudePATH, seenOpenCodePATH, seenAntigravityPATH string
	withRuntimeRequirementsClaudeResolver(t, func(env []string) (string, error) {
		for _, kv := range env {
			if strings.HasPrefix(kv, "PATH=") {
				seenClaudePATH = kv
			}
		}
		return "/custom/headless/claude", nil
	})
	origOpenCode := resolveOpenCodeBinaryForRuntimeRequirements
	resolveOpenCodeBinaryForRuntimeRequirements = func(env []string, _ string) (string, error) {
		for _, kv := range env {
			if strings.HasPrefix(kv, "PATH=") {
				seenOpenCodePATH = kv
			}
		}
		return "/custom/headless/opencode", nil
	}
	t.Cleanup(func() {
		resolveOpenCodeBinaryForRuntimeRequirements = origOpenCode
	})
	withRuntimeRequirementsAntigravityResolver(t, func(env []string, _ string) (string, error) {
		for _, kv := range env {
			if strings.HasPrefix(kv, "PATH=") {
				seenAntigravityPATH = kv
			}
		}
		return "/custom/headless/agy", nil
	})

	rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detect status = %d, want 200", rec.Code)
	}
	if seenClaudePATH != "PATH=/custom/headless/bin" || seenOpenCodePATH != "PATH=/custom/headless/bin" || seenAntigravityPATH != "PATH=/custom/headless/bin" {
		t.Fatalf("expected headless BaseEnv forwarded to all resolvers: claude=%q opencode=%q agy=%q", seenClaudePATH, seenOpenCodePATH, seenAntigravityPATH)
	}
}

func TestSetupRuntimeRequirementsEndpointRemainAvailableAfterCredentialsSaved(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	pathDir := filepath.Join(home, "bin")
	codexPath := filepath.Join(pathDir, executableName("codex"))
	writeExecutableFile(t, codexPath, "real-codex")
	t.Setenv("PATH", pathDir)

	app, token := newRemoteSetupTestApp(t, home)
	cookie := exchangeSetupSessionCookie(t, app, token)

	req := performSetupRequestWithCookie(http.MethodGet, "/api/setup/runtime-requirements/detect", "", cookie)
	rec := performSetupRequestRecorder(app, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("detect status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
}

func TestRuntimeRequirementsBackendInfosRefreshAndResetToFollowShell(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("PATH", os.Getenv("PATH"))

	shellDir := filepath.Join(home, "shell-bin")
	customDir := filepath.Join(home, "custom-bin")
	shellCodex := filepath.Join(shellDir, executableName("codex"))
	customCodex := filepath.Join(customDir, executableName("codex"))
	if runtime.GOOS == "windows" {
		writeExecutableFile(t, shellCodex, "fake-shell-codex")
		writeExecutableFile(t, customCodex, "fake-custom-codex")
	} else {
		writeExecutableFile(t, shellCodex, "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"codex-cli 0.175.0\"; exit 0; fi\n")
		writeExecutableFile(t, customCodex, "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"codex-cli 0.160.0\"; exit 0; fi\n")
	}

	activeShellDir := shellDir
	defer config.SetUserShellEnvLookupForTest(func(env []string, key string) (string, error) {
		if key == "PATH" {
			return activeShellDir, nil
		}
		return "", nil
	})()

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")

	app, configPath, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	app.headlessRuntime.BaseEnv = []string{"HOME=" + home, "PATH=" + filepath.Join(home, "empty")}
	app.headlessRuntime.DynamicShellEnv = true

	// 1. Set manual custom codex path via API.
	setRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex", fmt.Sprintf(`{"binaryPath":%q}`, customCodex))
	if setRec.Code != http.StatusOK {
		t.Fatalf("PUT custom binary status = %d, want 200 body=%s", setRec.Code, setRec.Body.String())
	}
	var customPayload runtimeRequirementsResponse
	if err := json.NewDecoder(setRec.Body).Decode(&customPayload); err != nil {
		t.Fatalf("decode PUT custom: %v", err)
	}
	codexInfo := backendInfoByName(customPayload.Backends, "codex")
	if codexInfo.Mode != "manual_config" || !testutil.SamePath(codexInfo.ResolvedPath, customCodex) {
		t.Fatalf("unexpected custom codex info: %#v", codexInfo)
	}
	if runtime.GOOS != "windows" && codexInfo.Version != "0.160.0" {
		t.Fatalf("custom codex version = %q, want 0.160.0", codexInfo.Version)
	}

	// 2. Reject invalid missing binary path.
	badRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex", fmt.Sprintf(`{"binaryPath":%q}`, filepath.Join(home, "no-such-codex")))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("PUT invalid binary status = %d, want 400 body=%s", badRec.Code, badRec.Body.String())
	}

	// 3. Reset back to follow_shell ("") -> persists symbolic "codex" and resolves shellDir.
	resetRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex", `{"binaryPath":""}`)
	if resetRec.Code != http.StatusOK {
		t.Fatalf("PUT reset binary status = %d, want 200 body=%s", resetRec.Code, resetRec.Body.String())
	}
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if loaded.Config.Wrapper.CodexRealBinary != "codex" {
		t.Fatalf("reset CodexRealBinary = %q, want codex", loaded.Config.Wrapper.CodexRealBinary)
	}
	var resetPayload runtimeRequirementsResponse
	if err := json.NewDecoder(resetRec.Body).Decode(&resetPayload); err != nil {
		t.Fatalf("decode PUT reset: %v", err)
	}
	codexResetInfo := backendInfoByName(resetPayload.Backends, "codex")
	if codexResetInfo.Mode != "follow_shell" || !testutil.SamePath(codexResetInfo.ResolvedPath, shellCodex) {
		t.Fatalf("unexpected reset codex info: %#v", codexResetInfo)
	}
	if runtime.GOOS != "windows" && codexResetInfo.Version != "0.175.0" {
		t.Fatalf("reset codex version = %q, want 0.175.0", codexResetInfo.Version)
	}

	// 4. Simulate NVM switch to v22 dir and call detect?refresh=1 -> picks up new binary immediately.
	v22Dir := filepath.Join(home, "nvm-v22", "bin")
	v22Codex := filepath.Join(v22Dir, executableName("codex"))
	writeExecutableFile(t, v22Codex, "#!/bin/sh\nexit 0\n")
	activeShellDir = v22Dir
	t.Setenv("PATH", "") // process PATH empty; only dynamic shell lookup finds v22

	refreshRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect?refresh=1", "")
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("GET refresh=1 status = %d, want 200 body=%s", refreshRec.Code, refreshRec.Body.String())
	}
	var refreshed runtimeRequirementsResponse
	if err := json.NewDecoder(refreshRec.Body).Decode(&refreshed); err != nil {
		t.Fatalf("decode refresh: %v", err)
	}
	if got := backendInfoByName(refreshed.Backends, "codex"); !testutil.SamePath(got.ResolvedPath, v22Codex) {
		t.Fatalf("refreshed codex path = %q, want %q", got.ResolvedPath, v22Codex)
	}
}

func backendInfoByName(items []backendRuntimeInfo, name string) backendRuntimeInfo {
	for _, item := range items {
		if item.Backend == name {
			return item
		}
	}
	return backendRuntimeInfo{}
}

func checkStatusByID(checks []runtimeRequirementCheck, id string) string {
	for _, check := range checks {
		if check.ID == id {
			return check.Status
		}
	}
	return ""
}

func executableName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func testRuntimeBundleExtensionRoot() string {
	if runtime.GOOS == "linux" {
		return ".vscode-server"
	}
	return ".vscode"
}
