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

	"github.com/kxn/codex-remote-feishu/internal/app/daemon/codexupgraderuntime"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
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
	t.Setenv(config.DeepSeekConfiguredBinaryEnv, "")
	t.Setenv(config.DeepSeekBinaryEnv, "")
	t.Setenv(config.DeepSeekAltBinaryEnv, "")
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
	if !strings.Contains(payload.Summary, "Claude、Codex、OpenCode、Antigravity 或 DeepSeek Harness") {
		t.Fatalf("summary = %q, want Claude/Codex/OpenCode/Antigravity/DeepSeek Harness prerequisite hint", payload.Summary)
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

func TestAdminRuntimeRequirementsStaleConfiguredPathFallsBackWithWarningAndEnvKey(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	shellDir := filepath.Join(home, "shell-bin")
	shellCodex := filepath.Join(shellDir, executableName("codex"))
	shellClaude := filepath.Join(shellDir, executableName("claude"))
	envClaude := filepath.Join(home, "env-bin", executableName("claude"))
	writeExecutableFile(t, shellCodex, "shell-codex")
	writeExecutableFile(t, shellClaude, "shell-claude")
	writeExecutableFile(t, envClaude, "env-claude")
	defer config.SetUserShellEnvLookupForTest(func(_ []string, key string) (string, error) {
		if key == "PATH" {
			return shellDir, nil
		}
		return "", nil
	})()
	t.Setenv("PATH", "")

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")

	staleCodex := filepath.Join(home, "removed-nvm", "bin", executableName("codex"))
	staleOpenCode := filepath.Join(home, "removed-opencode", executableName("opencode"))
	shellOpenCode := filepath.Join(shellDir, executableName("opencode"))
	writeExecutableFile(t, shellOpenCode, "shell-opencode")

	app, configPath, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	app.headlessRuntime.DynamicShellEnv = true
	app.headlessRuntime.BaseEnv = []string{
		"HOME=" + home,
		"PATH=",
		config.ClaudeBinaryEnv + "=" + envClaude,
	}

	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	loaded.Config.Wrapper.CodexRealBinary = staleCodex
	loaded.Config.OpenCode.BinaryPath = staleOpenCode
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
		t.Fatalf("expected stale configured path fallback to remain Ready, got %#v", payload)
	}
	if got := checkStatusByID(payload.Checks, "codex_stale_path"); got != runtimeRequirementStatusWarn {
		t.Fatalf("codex_stale_path check = %q, want warn", got)
	}
	if got := checkStatusByID(payload.Checks, "opencode_stale_path"); got != runtimeRequirementStatusWarn {
		t.Fatalf("opencode_stale_path check = %q, want warn", got)
	}

	codexInfo := backendInfoByName(payload.Backends, "codex")
	if !codexInfo.Available || !testutil.SamePath(codexInfo.ResolvedPath, shellCodex) {
		t.Fatalf("expected stale codex to fall back to %q, got %#v", shellCodex, codexInfo)
	}
	if codexInfo.StaleConfiguredPath != staleCodex || codexInfo.Warning == "" {
		t.Fatalf("expected staleConfiguredPath and warning on codex, got %#v", codexInfo)
	}

	openCodeInfo := backendInfoByName(payload.Backends, "opencode")
	if !openCodeInfo.Available || !testutil.SamePath(openCodeInfo.ResolvedPath, shellOpenCode) {
		t.Fatalf("expected stale opencode to fall back to %q, got %#v", shellOpenCode, openCodeInfo)
	}
	if openCodeInfo.StaleConfiguredPath != staleOpenCode || openCodeInfo.Warning == "" {
		t.Fatalf("expected staleConfiguredPath and warning on opencode, got %#v", openCodeInfo)
	}

	claudeInfo := backendInfoByName(payload.Backends, "claude")
	if claudeInfo.Mode != "env_override" || claudeInfo.EnvKey != config.ClaudeBinaryEnv {
		t.Fatalf("expected claude env_override with EnvKey=%q, got %#v", config.ClaudeBinaryEnv, claudeInfo)
	}
}

func TestAdminRuntimeRequirementsBackendUpdateValidationAndBusyGuards(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	validCodex := filepath.Join(home, "bin", executableName("codex"))
	writeExecutableFile(t, validCodex, "real-codex")
	vscodeBundleCodex := filepath.Join(home, testRuntimeBundleExtensionRoot(), "openai.chatgpt-1.0.0", "bin", executableName("codex"))
	writeExecutableFile(t, vscodeBundleCodex, "vscode-codex")

	app, configPath, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)

	// 1. Relative path must be rejected with 400 binary_path_relative.
	relRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex", `{"binaryPath":"bin/codex"}`)
	if relRec.Code != http.StatusBadRequest || !strings.Contains(relRec.Body.String(), "binary_path_relative") {
		t.Fatalf("expected 400 binary_path_relative, got %d body=%s", relRec.Code, relRec.Body.String())
	}

	// 2. Self-executable path must be rejected with 400 binary_path_self_loop.
	selfRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex", fmt.Sprintf(`{"binaryPath":%q}`, binaryPath))
	if selfRec.Code != http.StatusBadRequest || !strings.Contains(selfRec.Body.String(), "binary_path_self_loop") {
		t.Fatalf("expected 400 binary_path_self_loop, got %d body=%s", selfRec.Code, selfRec.Body.String())
	}

	// 3. VS Code bundle path must be rejected with 400 binary_path_vscode_bundle.
	bundleRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex", fmt.Sprintf(`{"binaryPath":%q}`, vscodeBundleCodex))
	if bundleRec.Code != http.StatusBadRequest || !strings.Contains(bundleRec.Body.String(), "binary_path_vscode_bundle") {
		t.Fatalf("expected 400 binary_path_vscode_bundle, got %d body=%s", bundleRec.Code, bundleRec.Body.String())
	}

	// 3b. Legacy managed runtime path must be rejected with 400 binary_path_legacy_managed.
	legacyManagedCodex := filepath.Join(home, ".local", "state", "codex-remote", "codex-runtime", "versions", "0.1.0", executableName("codex"))
	writeExecutableFile(t, legacyManagedCodex, "legacy-codex")
	legacyRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex", fmt.Sprintf(`{"binaryPath":%q}`, legacyManagedCodex))
	if legacyRec.Code != http.StatusBadRequest || !strings.Contains(legacyRec.Body.String(), "binary_path_legacy_managed") {
		t.Fatalf("expected 400 binary_path_legacy_managed, got %d body=%s", legacyRec.Code, legacyRec.Body.String())
	}

	// 4. Busy backend (active turn) rejects PUT with 409 backend_busy.
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-codex-busy",
		Backend:       agentproto.BackendCodex,
		WorkspaceRoot: "/tmp/ws",
		WorkspaceKey:  "/tmp/ws",
		Source:        "headless",
		Managed:       true,
		Online:        true,
		ActiveTurnID:  "turn-1",
		Threads:       map[string]*state.ThreadRecord{},
	})
	busyRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex", fmt.Sprintf(`{"binaryPath":%q}`, validCodex))
	if busyRec.Code != http.StatusConflict || !strings.Contains(busyRec.Body.String(), "backend_busy") {
		t.Fatalf("expected 409 backend_busy on active turn, got %d body=%s", busyRec.Code, busyRec.Body.String())
	}
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-codex-busy",
		Backend:       agentproto.BackendCodex,
		WorkspaceRoot: "/tmp/ws",
		WorkspaceKey:  "/tmp/ws",
		Source:        "headless",
		Managed:       true,
		Online:        true,
		ActiveTurnID:  "",
		Threads:       map[string]*state.ThreadRecord{},
	})

	// 5. Active upgrade transaction on same backend rejects PUT with 409 backend_busy.
	app.mu.Lock()
	app.codexUpgradeRuntime.Active = &codexupgraderuntime.Transaction{ID: "up-1", Backend: agentproto.BackendCodex}
	app.mu.Unlock()
	upBusyRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex", fmt.Sprintf(`{"binaryPath":%q}`, validCodex))
	if upBusyRec.Code != http.StatusConflict || !strings.Contains(upBusyRec.Body.String(), "backend_busy") {
		t.Fatalf("expected 409 backend_busy during upgrade, got %d body=%s", upBusyRec.Code, upBusyRec.Body.String())
	}
	app.mu.Lock()
	app.codexUpgradeRuntime.Active = nil
	app.mu.Unlock()

	// 6. Surrounding quotes are trimmed before saving cleanly.
	quoted := `"` + validCodex + `"`
	quoteRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex", fmt.Sprintf(`{"binaryPath":%q}`, quoted))
	if quoteRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on quoted valid path, got %d body=%s", quoteRec.Code, quoteRec.Body.String())
	}
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if loaded.Config.Wrapper.CodexRealBinary != validCodex {
		t.Fatalf("saved CodexRealBinary = %q, want unquoted %q", loaded.Config.Wrapper.CodexRealBinary, validCodex)
	}
}

func TestOnboardingWorkflowSkipsVersionSubprocessAndSupportsRefresh(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script --version marker test targets POSIX shells")
	}
	home := t.TempDir()
	setTestHome(t, home)

	v1Dir := filepath.Join(home, "v1", "bin")
	v2Dir := filepath.Join(home, "v2", "bin")
	versionMarker := filepath.Join(home, "version-called.marker")
	v1Codex := filepath.Join(v1Dir, "codex")
	v2Codex := filepath.Join(v2Dir, "codex")
	writeExecutableFile(t, v1Codex, fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo called >> %q; echo \"codex-cli 0.170.0\"; fi\n", versionMarker))
	writeExecutableFile(t, v2Codex, "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"codex-cli 0.180.0\"; fi\n")

	activeShellDir := v1Dir
	defer config.SetUserShellEnvLookupForTest(func(_ []string, key string) (string, error) {
		if key == "PATH" {
			return activeShellDir, nil
		}
		return "", nil
	})()
	t.Setenv("PATH", "")

	binaryPath := filepath.Join(home, "codex-remote")
	writeExecutableFile(t, binaryPath, "wrapper-binary")

	app, _, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	app.headlessRuntime.BaseEnv = []string{"HOME=" + home, "PATH="}
	app.headlessRuntime.DynamicShellEnv = true

	// Onboarding workflow must skip spawning --version subprocesses.
	rec := performAdminRequest(t, app, http.MethodGet, "/api/setup/onboarding/workflow", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("onboarding status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(versionMarker); !os.IsNotExist(err) {
		t.Fatalf("expected onboarding workflow to skip --version subprocess, marker err=%v", err)
	}

	// Switch shell PATH and call onboarding?refresh=1 -> refreshes resolved path.
	activeShellDir = v2Dir
	refreshRec := performAdminRequest(t, app, http.MethodGet, "/api/setup/onboarding/workflow?refresh=1", "")
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("onboarding refresh status = %d, want 200 body=%s", refreshRec.Code, refreshRec.Body.String())
	}
	var wf onboardingWorkflowResponse
	if err := json.NewDecoder(refreshRec.Body).Decode(&wf); err != nil {
		t.Fatalf("decode workflow: %v", err)
	}
	if got := backendInfoByName(wf.RuntimeRequirements.Backends, "codex"); !testutil.SamePath(got.ResolvedPath, v2Codex) {
		t.Fatalf("expected refreshed onboarding codex path %q, got %#v", v2Codex, got)
	}

	// Detect endpoint still runs --version.
	activeShellDir = v1Dir
	_ = performAdminRequest(t, app, http.MethodGet, "/api/admin/runtime-requirements/detect?refresh=1", "")
	if _, err := os.Stat(versionMarker); err != nil {
		t.Fatalf("expected admin detect to run --version, marker err=%v", err)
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
