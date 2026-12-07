package node

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func TestClaudeNodeLocalProfileUsesSharedSettingsContract(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Claude.Profiles = []config.ClaudeProfileConfig{{ID: "test-profile", Name: "Local Claude", AuthMode: config.ClaudeAuthModeAuthToken, BaseURL: "https://node.example/v1", AuthToken: "node-test-token", Model: "node-model", Instruction: "Use the project convention"}}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := config.WriteAppConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.UnifiedConfigEnvPath, path)
	t.Setenv(config.ClaudeModelEnv, "ambient-model")
	t.Setenv(config.ClaudeDefaultHaikuModelEnv, "ambient-small-model")
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	dir := t.TempDir()
	req := team.RunDispatchRequest{RunID: "profile-contract", Backend: "claude", RoleHome: dir, RuntimeDir: filepath.Join(dir, "run"), WorkDir: dir, ModelSource: team.ModelSourceNodeLocal, LocalProf: "Local Claude"}
	mat, err := MaterializeRunBackendConfig(req)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := envutil.Lookup(mat.Env, "CLAUDE_CONFIG_DIR"); !ok || got != filepath.Join(dir, "claude-local-home") {
		t.Fatalf("API-token node_local Claude profile should isolate CLAUDE_CONFIG_DIR, got %q (ok=%v)", got, ok)
	}
	if strings.Contains(strings.Join(mat.Args, " "), "--profile") {
		t.Fatal("Claude has no --profile flag")
	}
	env := strings.Join(mat.Env, "\n")
	for _, want := range []string{config.ClaudeBaseURLEnv + "=https://node.example/v1", config.ClaudeAuthTokenEnv + "=node-test-token", config.ClaudeModelEnv + "=node-model"} {
		if !strings.Contains(env, want) {
			t.Fatalf("profile lost %s", want)
		}
	}
	nativeCfg, err := nodeNativeConfig(req, mat)
	if err != nil {
		t.Fatal(err)
	}
	if _, stillSet := envutil.Lookup(nativeCfg.ChildEnv, config.ClaudeDefaultHaikuModelEnv); stillSet {
		t.Fatalf("removed ambient key %s should be unset in ChildEnv", config.ClaudeDefaultHaikuModelEnv)
	}
	raw, err := os.ReadFile(filepath.Join(req.RuntimeDir, "claude-system-prompt.md"))
	if err != nil || !strings.Contains(string(raw), "Use the project convention") {
		t.Fatalf("profile instruction missing: %v", err)
	}
	req.LocalProf = "unknown"
	if _, err := MaterializeRunBackendConfig(req); err == nil {
		t.Fatal("unknown profile silently fell back")
	}
	caps := DiscoverCapabilities(context.Background(), "test-node", "test")
	if !strings.Contains(strings.Join(caps.LocalProfiles["claude"], "|"), "Local Claude") {
		t.Fatal("discovery did not advertise the actual local profile")
	}
}

func TestRelayPushFailureCannotEmitSuccessfulExit(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := runCmdOutput(ctx, dir, "git", "init"); err != nil {
		t.Skipf("git unavailable: %v", err)
	}
	if _, err := runCmdOutput(ctx, dir, "git", "-c", "user.name=Node Test", "-c", "user.email=node@example.test", "commit", "--allow-empty", "-m", "seed"); err != nil {
		t.Fatal(err)
	}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer hub.Close()
	manager := NewRunManager(NodeConfig{StateDir: t.TempDir(), HubBaseURL: hub.URL, NodeID: "node-test", NodeSecret: "test-secret"}, func(context.Context, NodeConfig, team.RunDispatchRequest, *MaterializedBackendEnv, func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		return &team.RunDispatchResult{Status: string(team.RunDone), FinalText: "implementation finished"}, nil
	})
	events := make(chan team.RunStreamEvent, 4)
	entry, _, err := manager.StartRun(ctx, team.RunDispatchRequest{RunID: "push-failure", ProjectID: "project-test", RoleID: "role-test", RoleHome: t.TempDir(), Backend: "codex", WorkDir: dir, WorktreeBranch: "team/project-test/role-test"}, func(event team.RunStreamEvent) { events <- event })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entry.done:
	case <-time.After(5 * time.Second):
		t.Fatal("relay failure did not settle")
	}
	manager.WaitAll()
	close(events)
	var exit team.RunStreamEvent
	for event := range events {
		if event.Kind == "exit" {
			exit = event
		}
	}
	if exit.Status != string(team.RunFailed) || !strings.HasPrefix(exit.Reason, "git_relay_push_failed:") {
		t.Fatalf("exit=%+v", exit)
	}
	if entry.result.Status != string(team.RunFailed) {
		t.Fatal("stored run result disagrees with exit")
	}
}

func TestHubDispatchUsesSharedProviderCompatibilityAndCompiler(t *testing.T) {
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))
	protocols := []string{config.ModelProviderProtocolOpenAIResponses, config.ModelProviderProtocolOpenAIChat, config.ModelProviderProtocolAnthropicMessages, config.ModelProviderProtocolGoogleGemini, config.ModelProviderProtocolLegacyDeepSeekOfficial}
	for _, backend := range []string{"codex", "claude", "opencode", "deepseek"} {
		for _, protocol := range protocols {
			t.Run(backend+"/"+protocol, func(t *testing.T) {
				dir := t.TempDir()
				request := team.RunDispatchRequest{RunID: "provider", Backend: backend, RoleHome: dir, RuntimeDir: filepath.Join(dir, "run"), WorkDir: dir, ModelSource: team.ModelSourceHubDispatch, HubProvider: &team.DispatchedModel{ProviderID: "provider", Protocol: protocol, BaseURL: "https://api.example/v1", APIKey: "test-api-key", Model: "test-model"}}
				mat, err := MaterializeRunBackendConfig(request)
				compatible := config.ModelProviderSupportsBackend(protocol, backend)
				if (err == nil) != compatible {
					t.Fatalf("shared compatibility=%v err=%v", compatible, err)
				}
				if compatible && backend == "opencode" && protocol == config.ModelProviderProtocolGoogleGemini && !strings.Contains(strings.Join(mat.Env, "\n"), "@ai-sdk/google") {
					t.Fatal("Gemini protocol compiled as OpenAI chat")
				}
				if compatible && backend == "deepseek" && protocol == config.ModelProviderProtocolAnthropicMessages {
					nativeCfg, nErr := nodeNativeConfig(request, mat)
					if nErr != nil || !strings.Contains(nativeCfg.DeepSeekLaunchJSON, config.DeepSeekProviderAnthropicCompatible) {
						t.Fatalf("Anthropic protocol compiled incorrectly: %v json=%s", nErr, nativeCfg.DeepSeekLaunchJSON)
					}
				}
			})
		}
	}
}

func TestRelayDeliveryRetriesWithoutRepeatingExecution(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tmp, store, srv, _, relay := setupNodeTestHub(t, ctx)
	cfg := registerTestNodeConfig(t, ctx, store, srv, tmp, "retry-node")
	if _, err := relay.EnsureBareRepo(ctx, "retry-project"); err != nil {
		t.Fatal(err)
	}
	var requests, executions atomic.Int32
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		srv.Mux().ServeHTTP(w, r)
	}))
	defer flaky.Close()
	cfg.HubBaseURL = flaky.URL
	dir := t.TempDir()
	if _, err := runCmdOutput(ctx, dir, "git", "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmdOutput(ctx, dir, "git", "-c", "user.name=Node Test", "-c", "user.email=node@example.test", "commit", "--allow-empty", "-m", "seed"); err != nil {
		t.Fatal(err)
	}
	manager := NewRunManager(cfg, func(context.Context, NodeConfig, team.RunDispatchRequest, *MaterializedBackendEnv, func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		executions.Add(1)
		return &team.RunDispatchResult{Status: string(team.RunDone)}, nil
	})
	entry, _, err := manager.StartRun(ctx, team.RunDispatchRequest{RunID: "retry-run", ProjectID: "retry-project", RoleID: "role", RoleHome: t.TempDir(), Backend: "codex", WorkDir: dir, WorktreeBranch: "team/retry-project/role"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entry.done:
	case <-time.After(5 * time.Second):
		t.Fatal("transient delivery did not recover")
	}
	if entry.result == nil || entry.result.Status != string(team.RunDone) || executions.Load() != 1 || requests.Load() < 2 {
		t.Fatalf("result=%+v executions=%d requests=%d", entry.result, executions.Load(), requests.Load())
	}
	manager.WaitAll()
}
