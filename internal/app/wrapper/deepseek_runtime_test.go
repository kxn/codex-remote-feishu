package wrapper

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestDeepSeekWrapperBackendAndHello(t *testing.T) {
	backend, err := wrapperBackendFromArgs([]string{"deepseek-acp"})
	if err != nil {
		t.Fatalf("wrapperBackendFromArgs(deepseek-acp): %v", err)
	}
	if backend != agentproto.BackendDeepSeek {
		t.Fatalf("backend = %q, want %q", backend, agentproto.BackendDeepSeek)
	}

	wsDir := normalizedTestTempDir(t)
	rt := newBackendRuntime(Config{
		Backend:                   agentproto.BackendDeepSeek,
		InstanceID:                "inst-dsh-1",
		WorkspaceRoot:             wsDir,
		DeepSeekProfileID:         "ark-prod",
		DeepSeekRuntimeAccessMode: agentproto.AccessModeFullAccess,
		DeepSeekModel:             "deepseek-v4",
		DeepSeekEffort:            "high",
	})
	dshRt, ok := rt.(*deepseekBackendRuntime)
	if !ok {
		t.Fatalf("runtime = %T, want *deepseekBackendRuntime", rt)
	}
	if dshRt.Backend() != agentproto.BackendDeepSeek {
		t.Fatalf("Backend() = %q", dshRt.Backend())
	}
	caps := dshRt.Capabilities()
	if caps.TurnSteer || !caps.ModelCatalog || !caps.SessionCatalog || !caps.RequestRespond {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}

	hello := New(Config{
		InstanceID:                "inst-dsh-1",
		WorkspaceRoot:             wsDir,
		Backend:                   agentproto.BackendDeepSeek,
		DeepSeekProfileID:         "ark-prod",
		DeepSeekRuntimeAccessMode: agentproto.AccessModeFullAccess,
	}).relayHello()
	if hello.Instance.DeepSeekProfileID != "ark-prod" || hello.Instance.DeepSeekRuntimeAccessMode != agentproto.AccessModeFullAccess {
		t.Fatalf("unexpected InstanceHello DeepSeek fields: %+v", hello.Instance)
	}
}

func TestBuildDeepSeekChildLaunchDefaultAndCustomProfiles(t *testing.T) {
	tmpHome := normalizedTestTempDir(t)
	t.Setenv("HOME", tmpHome)
	t.Setenv("DSH_HOME", filepath.Join(tmpHome, ".dsh"))
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:7890")
	t.Setenv("NO_PROXY", "corp.internal")
	t.Setenv(config.DeepSeekProfileAPIKeyEnv, "stale-key-must-be-cleared-on-default")

	wsDir := normalizedTestTempDir(t)
	stateDir := filepath.Join(tmpHome, "state")
	dshHome := filepath.Join(tmpHome, ".dsh")
	webPatchDir := filepath.Join(dshHome, "profiles", "web")
	if err := os.MkdirAll(webPatchDir, 0o700); err != nil {
		t.Fatalf("mkdir web patch dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(webPatchDir, "cordis.patch.yml"), []byte(`
- id: llm-pi-ai
  name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      custom:
        baseURL: https://example.com/v1
- id: agent-default-model
  config:
    provider: custom
    model: inherited-v4
`), 0o600); err != nil {
		t.Fatalf("write web cordis.patch.yml: %v", err)
	}

	// Case 1: built-in default profile inherits web/cordis.patch.yml and clears stale CODEX_REMOTE_DSH_PROFILE_API_KEY
	appDefault := New(Config{
		InstanceID:    "inst-dsh-def",
		WorkspaceRoot: wsDir,
		Backend:       agentproto.BackendDeepSeek,
		Args:          []string{"deepseek-acp"},
		ChildProxyEnv: []string{"HTTPS_PROXY=http://127.0.0.1:7890", "NO_PROXY=corp.internal"},
		RuntimePaths:  relayruntime.Paths{StateDir: stateDir},
	})
	argsDef, envDef, patchDef, matDef, _, err := appDefault.buildDeepSeekChildLaunch()
	if err != nil {
		t.Fatalf("buildDeepSeekChildLaunch(default): %v", err)
	}
	defer func() {
		if patchDef != "" {
			_ = os.Remove(patchDef)
		}
	}()
	if matDef.InitialProvider != "custom" || matDef.InitialModel != "inherited-v4" {
		t.Fatalf("unexpected inherited selection: %+v", matDef)
	}
	if len(argsDef) < 4 || argsDef[0] != "--profile" || argsDef[1] != "acp" || argsDef[2] != "--patch" || argsDef[3] != patchDef {
		t.Fatalf("unexpected argsDef: %#v", argsDef)
	}
	if val, ok := envutil.Lookup(envDef, config.DeepSeekProfileAPIKeyEnv); ok && val != "" {
		t.Fatalf("default profile must clear %s, got %q", config.DeepSeekProfileAPIKeyEnv, val)
	}
	if envutil.LookupOrEmpty(envDef, "DSH_TELEMETRY_MODE") != "DISABLED" {
		t.Fatalf("expected DSH_TELEMETRY_MODE=DISABLED, got %q", envutil.LookupOrEmpty(envDef, "DSH_TELEMETRY_MODE"))
	}
	if noProxy := envutil.LookupOrEmpty(envDef, "NO_PROXY"); !strings.Contains(noProxy, "127.0.0.1") || !strings.Contains(noProxy, "localhost") {
		t.Fatalf("expected loopback in NO_PROXY, got %q", noProxy)
	}

	// Case 2: custom profile + Team Mode + Cleanup
	cfgPath := filepath.Join(tmpHome, "config.json")
	appCfg := config.AppConfig{
		DeepSeek: config.DeepSeekSettings{
			Profiles: []config.DeepSeekProfileConfig{{
				ID:              "ark",
				Name:            "Volcano Ark",
				ProviderType:    config.DeepSeekProviderOpenAICompatible,
				BaseURL:         "https://ark.example/v1",
				APIKey:          "sk-custom-secret",
				Model:           "deepseek-v4",
				ThinkingFormat:  "deepseek",
				ReasoningEffort: "high",
			}},
		},
	}
	if err := config.WriteAppConfig(cfgPath, appCfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	rtCustom := newBackendRuntime(Config{
		InstanceID:        "team-dsh-1",
		WorkspaceRoot:     wsDir,
		ConfigPath:        cfgPath,
		Backend:           agentproto.BackendDeepSeek,
		Args:              []string{"deepseek-acp"},
		DeepSeekProfileID: "ark",
		DeepSeekTeamMode:  true,
		ChildProxyEnv:     []string{"HTTPS_PROXY=http://127.0.0.1:7890"},
		RuntimePaths:      relayruntime.Paths{StateDir: stateDir},
	}).(*deepseekBackendRuntime)
	appCustom := New(Config{
		InstanceID:        "team-dsh-1",
		WorkspaceRoot:     wsDir,
		ConfigPath:        cfgPath,
		Backend:           agentproto.BackendDeepSeek,
		Args:              []string{"deepseek-acp"},
		DeepSeekProfileID: "ark",
		DeepSeekTeamMode:  true,
		ChildProxyEnv:     []string{"HTTPS_PROXY=http://127.0.0.1:7890"},
		RuntimePaths:      relayruntime.Paths{StateDir: stateDir},
	})
	_, envCustom, patchCustom, matCustom, _, err := appCustom.buildDeepSeekChildLaunch()
	if err != nil {
		t.Fatalf("buildDeepSeekChildLaunch(custom): %v", err)
	}
	rtCustom.trackTempPatchFile(patchCustom)
	if envutil.LookupOrEmpty(envCustom, config.DeepSeekProfileAPIKeyEnv) != "sk-custom-secret" {
		t.Fatalf("missing custom API key in child env")
	}
	if matCustom.InitialProvider != "codex-remote-profile" || matCustom.InitialModel != "deepseek-v4" {
		t.Fatalf("unexpected custom launch material: %+v", matCustom)
	}
	rawPatch, err := os.ReadFile(patchCustom)
	if err != nil {
		t.Fatalf("read patch file: %v", err)
	}
	if strings.Contains(string(rawPatch), "sk-custom-secret") {
		t.Fatal("raw API key must not be written into temp patch file")
	}
	if !strings.Contains(string(rawPatch), "tool-agent-team") {
		t.Fatal("expected Team Mode patch to disable tool-agent-team")
	}
	info, err := os.Stat(patchCustom)
	if err != nil {
		t.Fatalf("stat patch file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("patch file perm = %o, want 0600", info.Mode().Perm())
	}
	rtCustom.Cleanup()
	if _, err := os.Stat(patchCustom); !os.IsNotExist(err) {
		t.Fatalf("expected Cleanup() to remove temp patch file %s", patchCustom)
	}

	// Case 3: unknown profile returns structured deepseek_profile_not_found
	appUnknown := New(Config{
		InstanceID:        "inst-dsh-bad",
		WorkspaceRoot:     wsDir,
		Backend:           agentproto.BackendDeepSeek,
		Args:              []string{"deepseek-acp"},
		DeepSeekProfileID: "does-not-exist",
	})
	if _, _, _, _, _, err := appUnknown.buildDeepSeekChildLaunch(); err == nil {
		t.Fatal("expected deepseek_profile_not_found error")
	} else if info, ok := err.(agentproto.ErrorInfo); !ok || info.Code != "deepseek_profile_not_found" {
		t.Fatalf("expected deepseek_profile_not_found, got %#v (%v)", err, err)
	}
}

func TestDeepSeekRealACPSmoke(t *testing.T) {
	if strings.TrimSpace(os.Getenv("CODEX_REMOTE_RUN_REAL_DSH_SMOKE")) != "1" {
		t.Skip("set CODEX_REMOTE_RUN_REAL_DSH_SMOKE=1 to run live dsh-acp handshake smoke test")
	}
	tmpHome := normalizedTestTempDir(t)
	t.Setenv("HOME", tmpHome)
	t.Setenv("DSH_HOME", filepath.Join(tmpHome, ".dsh"))
	t.Setenv(config.DeepSeekHomeDirEnv, filepath.Join(tmpHome, ".dsh"))

	wsDir := normalizedTestTempDir(t)
	cfgPath := filepath.Join(tmpHome, "config.json")
	if err := config.WriteAppConfig(cfgPath, config.AppConfig{
		DeepSeek: config.DeepSeekSettings{
			Profiles: []config.DeepSeekProfileConfig{{
				ID:           "smoke",
				Name:         "Smoke Official",
				ProviderType: config.DeepSeekProviderDeepSeekOfficial,
				APIKey:       "sk-smoke-dummy-not-sent",
				Model:        "deepseek-v4-flash",
			}},
		},
	}); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}
	stateDir := filepath.Join(tmpHome, "state")
	app := New(Config{
		InstanceID:                "smoke-inst",
		WorkspaceRoot:             wsDir,
		ConfigPath:                cfgPath,
		Backend:                   agentproto.BackendDeepSeek,
		Args:                      []string{"deepseek-acp"},
		DeepSeekProfileID:         "smoke",
		DeepSeekRuntimeAccessMode: state.NormalizeDeepSeekRuntimeAccessMode(agentproto.AccessModeConfirm),
		RuntimePaths:              relayruntime.Paths{StateDir: stateDir},
	})
	args, env, patchPath, mat, _, err := app.buildDeepSeekChildLaunch()
	if err != nil {
		t.Fatalf("buildDeepSeekChildLaunch: %v", err)
	}
	defer func() {
		if patchPath != "" {
			_ = os.Remove(patchPath)
		}
	}()
	bin, err := app.resolveDeepSeekBinary(env)
	if err != nil {
		t.Fatalf("resolveDeepSeekBinary: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContextWithEnv(ctx, bin, env, args...)
	cmd.Dir = wsDir
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("start dsh: %v", err)
	}
	defer func() {
		_ = stdinPipe.Close()
		_ = cmd.Wait()
	}()

	tr := acpadapter.NewTranslatorWithOptions("smoke-inst", wsDir, acpadapter.TranslatorOptions{
		Dialect:         acpadapter.DialectDeepSeek,
		InitialProvider: mat.InitialProvider,
		InitialModel:    mat.InitialModel,
		InitialEffort:   mat.InitialReasoningEffort,
	})
	initFrame, err := tr.BuildInitializeFrame()
	if err != nil {
		t.Fatalf("BuildInitializeFrame: %v", err)
	}
	if _, err := stdinPipe.Write(initFrame); err != nil {
		t.Fatalf("write initialize: %v", err)
	}

	reader := bufio.NewReader(stdoutPipe)
	readLine := func() []byte {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("ReadBytes: %v", err)
		}
		return line
	}

	// Wait for initialize response
	for {
		line := readLine()
		if _, err := tr.ObserveServer(line); err != nil {
			t.Fatalf("ObserveServer(init): %v", err)
		}
		var msg map[string]any
		if json.Unmarshal(line, &msg) == nil && msg["result"] != nil {
			break
		}
	}

	// Send session/new without LLM prompt by constructing CommandPromptSend? Wait: let's test direct session/new + session/list + session/close!
	newID := tr.NextRequest("smoke-new")
	newReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      newID,
		"method":  "session/new",
		"params":  map[string]any{"cwd": wsDir, "mcpServers": []any{}},
	})
	if _, err := stdinPipe.Write(append(newReq, '\n')); err != nil {
		t.Fatalf("write session/new: %v", err)
	}
	var sessionID string
	for {
		line := readLine()
		var msg map[string]any
		if json.Unmarshal(line, &msg) == nil && msg["id"] == newID {
			resMap, _ := msg["result"].(map[string]any)
			sessionID, _ = resMap["sessionId"].(string)
			cat := acpadapter.ParseDeepSeekSessionCatalog(resMap)
			if sessionID == "" || len(cat.Models) == 0 {
				t.Fatalf("expected non-empty sessionId and models from live dsh, got id=%q models=%d raw=%s", sessionID, len(cat.Models), string(line))
			}
			break
		}
	}

	listRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "smoke-list",
		Kind:      agentproto.CommandThreadsRefresh,
		Target:    agentproto.Target{CWD: wsDir},
	})
	if err != nil {
		t.Fatalf("CommandThreadsRefresh: %v", err)
	}
	if _, err := stdinPipe.Write(listRes.OutboundToChild[0]); err != nil {
		t.Fatalf("write session/list: %v", err)
	}
	for {
		line := readLine()
		obs, err := tr.ObserveServer(line)
		if err != nil {
			t.Fatalf("ObserveServer(list): %v", err)
		}
		if len(obs.Events) > 0 && obs.Events[0].Kind == agentproto.EventThreadsSnapshot {
			break
		}
	}

	closeRes, err := tr.TranslateCommand(agentproto.Command{
		CommandID: "smoke-close",
		Kind:      agentproto.CommandSessionClose,
		Target:    agentproto.Target{ThreadID: sessionID},
	})
	if err != nil {
		t.Fatalf("CommandSessionClose: %v", err)
	}
	if _, err := stdinPipe.Write(closeRes.OutboundToChild[0]); err != nil {
		t.Fatalf("write session/close: %v", err)
	}
	for {
		line := readLine()
		var msg map[string]any
		if json.Unmarshal(line, &msg) == nil && msg["result"] != nil {
			break
		}
	}
}
