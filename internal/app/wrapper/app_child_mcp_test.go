package wrapper

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func clearFeishuMCPBearerEnv(t *testing.T) {
	t.Helper()
	t.Setenv(feishuMCPBearerEnvName, "")
}

func TestBuildCodexChildLaunchAddsFeishuMCPForHeadless(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "bearer"
}`)
	app := New(Config{
		InstanceID:   "inst-1",
		Source:       "headless",
		RuntimePaths: relayruntime.Paths{ToolServiceFile: statePath},
	})

	args, env := app.buildCodexChildLaunch([]string{"app-server", "-c", `model="gpt-5"`})

	if len(args) != 7 {
		t.Fatalf("expected base args plus MCP overrides, got %d args: %#v", len(args), args)
	}
	if args[0] != "app-server" || args[1] != "-c" || args[2] != `model="gpt-5"` {
		t.Fatalf("expected base args to stay intact, got %#v", args[:3])
	}
	if args[3] != "-c" || args[4] != `mcp_servers.codex_remote_feishu.url="http://127.0.0.1:9702?codex_remote_instance_id=inst-1"` {
		t.Fatalf("unexpected url override args: %#v", args[3:5])
	}
	if args[5] != "-c" || args[6] != `mcp_servers.codex_remote_feishu.bearer_token_env_var="CODEX_REMOTE_FEISHU_MCP_BEARER"` {
		t.Fatalf("unexpected bearer override args: %#v", args[5:7])
	}
	if got := lookupEnv(env, feishuMCPBearerEnvName); got != "secret-token" {
		t.Fatalf("expected injected bearer env, got %q", got)
	}
}

func TestBuildCodexChildLaunchKeepsFeishuMCPForMimoCatalog(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "bearer"
}`)
	app := New(Config{
		InstanceID:   "inst-1",
		Source:       "headless",
		RuntimePaths: relayruntime.Paths{ToolServiceFile: statePath},
	})

	args, env := app.buildCodexChildLaunch([]string{
		"app-server",
		"-c",
		`model_catalog_json="/state/codex-model-catalogs/mimo-models-v1.json"`,
	})

	if len(args) != 7 {
		t.Fatalf("expected mimo catalog args plus MCP overrides, got %d args: %#v", len(args), args)
	}
	if args[3] != "-c" || !strings.Contains(args[4], `mcp_servers.codex_remote_feishu.url=`) ||
		!strings.Contains(args[4], `codex_remote_instance_id=inst-1`) ||
		!strings.Contains(args[6], `bearer_token_env_var="CODEX_REMOTE_FEISHU_MCP_BEARER"`) {
		t.Fatalf("unexpected MCP override args: %#v", args[3:])
	}
	if got := lookupEnv(env, feishuMCPBearerEnvName); got != "secret-token" {
		t.Fatalf("expected injected bearer env for mimo catalog, got %q", got)
	}
}

func TestBuildCodexChildLaunchPreservesRootOptionsBeforeAppServer(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	app := New(Config{Source: "vscode"})

	baseArgs := []string{"-c", "features.code_mode_host=true", "app-server", "--analytics-default-enabled"}
	args, _ := app.buildCodexChildLaunch(baseArgs)

	if strings.Join(args, "\x00") != strings.Join(baseArgs, "\x00") {
		t.Fatalf("expected child args to preserve original order, got %#v want %#v", args, baseArgs)
	}
}

func TestBuildCodexChildLaunchSkipsFeishuMCPForVSCodeSource(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "bearer"
}`)
	app := New(Config{
		Source:       "vscode",
		RuntimePaths: relayruntime.Paths{ToolServiceFile: statePath},
	})

	args, env := app.buildCodexChildLaunch([]string{"app-server"})

	if len(args) != 1 || args[0] != "app-server" {
		t.Fatalf("expected args to remain unchanged, got %#v", args)
	}
	if got := lookupEnv(env, feishuMCPBearerEnvName); got != "" {
		t.Fatalf("expected no injected bearer env for vscode source, got %q", got)
	}
}

func TestBuildCodexChildLaunchSkipsFeishuMCPWhenStateMissing(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	app := New(Config{
		InstanceID:   "inst-1",
		Source:       "headless",
		RuntimePaths: relayruntime.Paths{ToolServiceFile: filepath.Join(t.TempDir(), "missing.json")},
	})

	args, env := app.buildCodexChildLaunch([]string{"app-server"})

	if len(args) != 1 || args[0] != "app-server" {
		t.Fatalf("expected args to remain unchanged, got %#v", args)
	}
	if got := lookupEnv(env, feishuMCPBearerEnvName); got != "" {
		t.Fatalf("expected no injected bearer env when state is missing, got %q", got)
	}
}

func TestBuildCodexChildLaunchSkipsFeishuMCPForUnsupportedTokenType(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "basic"
}`)
	app := New(Config{
		InstanceID:   "inst-1",
		Source:       "headless",
		RuntimePaths: relayruntime.Paths{ToolServiceFile: statePath},
	})

	args, env := app.buildCodexChildLaunch([]string{"app-server"})

	if len(args) != 1 || args[0] != "app-server" {
		t.Fatalf("expected args to remain unchanged, got %#v", args)
	}
	if got := lookupEnv(env, feishuMCPBearerEnvName); got != "" {
		t.Fatalf("expected no injected bearer env for unsupported token type, got %q", got)
	}
}

func TestBuildClaudeChildLaunchAddsFeishuMCPForHeadless(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "bearer"
}`)
	configPath := filepath.Join(t.TempDir(), "claude-mcp.json")
	app := New(Config{
		InstanceID: "inst-1",
		Source:     "headless",
		RuntimePaths: relayruntime.Paths{
			ToolServiceFile:     statePath,
			ClaudeMCPConfigFile: configPath,
		},
	})

	args, env := app.buildClaudeChildLaunch(nil)

	if !containsArg(args, "--allow-dangerously-skip-permissions") {
		t.Fatalf("expected Claude launch args to allow later bypassPermissions switch, got %#v", args)
	}
	if containsArg(args, "--strict-mcp-config") {
		t.Fatalf("did not expect --strict-mcp-config in Claude launch args: %#v", args)
	}
	index := indexOfArg(args, "--mcp-config")
	if index < 0 || index+1 >= len(args) {
		t.Fatalf("expected Claude launch args to include --mcp-config path, got %#v", args)
	}
	if args[index+1] != configPath {
		t.Fatalf("expected mcp config path %q, got %q", configPath, args[index+1])
	}
	if strings.Contains(strings.Join(args, "\x00"), "secret-token") {
		t.Fatalf("Claude launch args leaked bearer token: %#v", args)
	}
	if got := lookupEnv(env, feishuMCPBearerEnvName); got != "secret-token" {
		t.Fatalf("expected injected bearer env, got %q", got)
	}

	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read Claude MCP config: %v", err)
	}
	if strings.Contains(string(raw), "secret-token") {
		t.Fatalf("Claude MCP config leaked bearer token: %s", string(raw))
	}
	if !strings.Contains(string(raw), "Bearer ${"+feishuMCPBearerEnvName+"}") {
		t.Fatalf("expected env placeholder in Claude MCP config, got %s", string(raw))
	}

	var payload struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode Claude MCP config: %v", err)
	}
	server, ok := payload.MCPServers[feishuMCPServerID]
	if !ok {
		t.Fatalf("expected %s server in Claude MCP config: %#v", feishuMCPServerID, payload)
	}
	if server.Type != "http" || server.URL != "http://127.0.0.1:9702?codex_remote_instance_id=inst-1" {
		t.Fatalf("unexpected Claude MCP server config: %#v", server)
	}
	if got := server.Headers["Authorization"]; got != "Bearer ${"+feishuMCPBearerEnvName+"}" {
		t.Fatalf("unexpected authorization header placeholder: %q", got)
	}
}

func TestBuildClaudeChildLaunchAddsRuntimeSettingsOverlayAndStripsPrivateEnv(t *testing.T) {
	rawSettings := `{"env":{"ANTHROPIC_AUTH_TOKEN":"profile-token","ANTHROPIC_MODEL":"claude-4.1","CLAUDE_CODE_EFFORT_LEVEL":"high","CLAUDE_CODE_DISABLE_ADAPTIVE_THINKING":"1","CLAUDE_CODE_DISABLE_THINKING":""}}`
	t.Setenv(config.ClaudeRuntimeSettingsJSONEnv, rawSettings)

	stateDir := t.TempDir()
	app := New(Config{
		Source: "headless",
		RuntimePaths: relayruntime.Paths{
			StateDir: stateDir,
		},
	})

	args, env := app.buildClaudeChildLaunch(nil)

	index := indexOfArg(args, "--settings")
	if index < 0 || index+1 >= len(args) {
		t.Fatalf("expected Claude launch args to include --settings path, got %#v", args)
	}
	settingsPath := args[index+1]
	if !strings.HasPrefix(settingsPath, filepath.Join(stateDir, "claude-settings")+string(os.PathSeparator)) {
		t.Fatalf("expected runtime settings path under state dir, got %q", settingsPath)
	}
	if strings.Contains(strings.Join(args, "\x00"), "profile-token") {
		t.Fatalf("Claude launch args leaked runtime settings secret: %#v", args)
	}
	if got := lookupEnv(env, config.ClaudeRuntimeSettingsJSONEnv); got != "" {
		t.Fatalf("expected runtime settings contract to stay wrapper-private, got env %#v", env)
	}

	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read Claude runtime settings overlay: %v", err)
	}
	var payload config.ClaudeRuntimeSettings
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode Claude runtime settings overlay: %v", err)
	}
	if got := payload.Env[config.ClaudeAuthTokenEnv]; got != "profile-token" {
		t.Fatalf("expected auth token in runtime settings overlay, got %#v", payload)
	}
	if got := payload.Env[config.ClaudeModelEnv]; got != "claude-4.1" {
		t.Fatalf("expected model in runtime settings overlay, got %#v", payload)
	}
	if got := payload.Env[config.ClaudeEffortLevelEnv]; got != "high" {
		t.Fatalf("expected effort in runtime settings overlay, got %#v", payload)
	}
	if got := payload.Env[config.ClaudeDisableAdaptiveEnv]; got != "1" {
		t.Fatalf("expected adaptive-thinking override in runtime settings overlay, got %#v", payload)
	}
	if got := payload.Env[config.ClaudeDisableThinkingEnv]; got != "" {
		t.Fatalf("expected disable-thinking clear marker in runtime settings overlay, got %#v", payload)
	}
}

func TestBuildClaudeChildLaunchSkipsRuntimeSettingsOverlayWhenJSONInvalid(t *testing.T) {
	t.Setenv(config.ClaudeRuntimeSettingsJSONEnv, "{not-json")

	app := New(Config{
		Source: "headless",
		RuntimePaths: relayruntime.Paths{
			StateDir: t.TempDir(),
		},
	})

	args, env := app.buildClaudeChildLaunch(nil)

	if containsArg(args, "--settings") {
		t.Fatalf("expected invalid runtime settings payload to skip --settings, got %#v", args)
	}
	if got := lookupEnv(env, config.ClaudeRuntimeSettingsJSONEnv); got != "" {
		t.Fatalf("expected invalid runtime settings payload to stay wrapper-private, got env %#v", env)
	}
}

func TestBuildClaudeChildLaunchSkipsFeishuMCPForVSCodeSource(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "bearer"
}`)
	configPath := filepath.Join(t.TempDir(), "claude-mcp.json")
	app := New(Config{
		Source: "vscode",
		RuntimePaths: relayruntime.Paths{
			ToolServiceFile:     statePath,
			ClaudeMCPConfigFile: configPath,
		},
	})

	args, env := app.buildClaudeChildLaunch(nil)

	if containsArg(args, "--mcp-config") {
		t.Fatalf("expected no --mcp-config for vscode source, got %#v", args)
	}
	if got := lookupEnv(env, feishuMCPBearerEnvName); got != "" {
		t.Fatalf("expected no injected bearer env for vscode source, got %q", got)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("expected no Claude MCP config file for vscode source, stat err=%v", err)
	}
}

func TestBuildClaudeChildLaunchSkipsFeishuMCPWhenStateMissing(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	configPath := filepath.Join(t.TempDir(), "claude-mcp.json")
	app := New(Config{
		InstanceID: "inst-1",
		Source:     "headless",
		RuntimePaths: relayruntime.Paths{
			ToolServiceFile:     filepath.Join(t.TempDir(), "missing.json"),
			ClaudeMCPConfigFile: configPath,
		},
	})

	args, env := app.buildClaudeChildLaunch(nil)

	if containsArg(args, "--mcp-config") {
		t.Fatalf("expected no --mcp-config when state is missing, got %#v", args)
	}
	if got := lookupEnv(env, feishuMCPBearerEnvName); got != "" {
		t.Fatalf("expected no injected bearer env when state is missing, got %q", got)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("expected no Claude MCP config file when state is missing, stat err=%v", err)
	}
}

func TestBuildClaudeChildLaunchSkipsFeishuMCPWhenConfigPathMissing(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "bearer"
}`)
	app := New(Config{
		InstanceID:   "inst-1",
		Source:       "headless",
		RuntimePaths: relayruntime.Paths{ToolServiceFile: statePath},
	})

	args, env := app.buildClaudeChildLaunch(nil)

	if containsArg(args, "--mcp-config") {
		t.Fatalf("expected no --mcp-config without runtime config path, got %#v", args)
	}
	if got := lookupEnv(env, feishuMCPBearerEnvName); got != "" {
		t.Fatalf("expected no bearer env when Claude config path is missing, got %q", got)
	}
}

func TestBuildOpenCodeFeishuMCPServersPublishesRemoteServer(t *testing.T) {
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "bearer"
}`)
	app := New(Config{
		InstanceID:   "inst-1",
		Source:       "headless",
		RuntimePaths: relayruntime.Paths{ToolServiceFile: statePath},
	})

	servers := app.openCodeFeishuMCPServers()

	if len(servers) != 1 {
		t.Fatalf("expected one OpenCode MCP server, got %#v", servers)
	}
	server := servers[0]
	if server.Type != "http" || server.Name != feishuMCPServerID || server.URL != "http://127.0.0.1:9702?codex_remote_instance_id=inst-1" {
		t.Fatalf("unexpected OpenCode MCP server: %#v", server)
	}
	if len(server.Headers) != 1 || server.Headers[0].Name != "Authorization" || server.Headers[0].Value != "Bearer secret-token" {
		t.Fatalf("unexpected OpenCode MCP headers: %#v", server.Headers)
	}
}

func TestBuildOpenCodeFeishuMCPServersSkipsVSCodeSource(t *testing.T) {
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "bearer"
}`)
	app := New(Config{
		InstanceID:   "inst-1",
		Source:       "vscode",
		RuntimePaths: relayruntime.Paths{ToolServiceFile: statePath},
	})

	if servers := app.openCodeFeishuMCPServers(); len(servers) != 0 {
		t.Fatalf("expected no OpenCode MCP server for VS Code source, got %#v", servers)
	}
}

func writeToolServiceState(t *testing.T, raw string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tool-service.json")
	if err := os.WriteFile(path, []byte(strings.TrimSpace(raw)+"\n"), 0o600); err != nil {
		t.Fatalf("write tool service state: %v", err)
	}
	return path
}

func lookupEnv(env []string, key string) string {
	for _, item := range env {
		k, v, ok := strings.Cut(item, "=")
		if ok && k == key {
			return v
		}
	}
	return ""
}

func indexOfArg(args []string, target string) int {
	for index, arg := range args {
		if arg == target {
			return index
		}
	}
	return -1
}

func containsArg(args []string, target string) bool {
	return indexOfArg(args, target) >= 0
}

func TestFeishuMCPExcludedForTeamInstancesAcrossAllBackends(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "bearer"
}`)
	stateDir := t.TempDir()
	app := New(Config{
		InstanceID: "team-proj1-eng-run1",
		Source:     "headless",
		RuntimePaths: relayruntime.Paths{
			StateDir:            stateDir,
			ToolServiceFile:     statePath,
			ClaudeMCPConfigFile: filepath.Join(stateDir, "codex-remote-claude-mcp.json"),
		},
	})

	codexArgs, codexEnv := app.buildCodexChildLaunch([]string{"app-server"})
	if containsArg(codexArgs, "-c") || lookupEnv(codexEnv, feishuMCPBearerEnvName) != "" {
		t.Fatalf("team-* Codex carrier must not receive single-chat Feishu MCP: args=%#v env=%#v", codexArgs, codexEnv)
	}

	claudeArgs, claudeEnv := app.buildClaudeChildLaunch(nil)
	if containsArg(claudeArgs, "--mcp-config") || lookupEnv(claudeEnv, feishuMCPBearerEnvName) != "" {
		t.Fatalf("team-* Claude carrier must not receive single-chat Feishu MCP: args=%#v env=%#v", claudeArgs, claudeEnv)
	}

	if servers := app.openCodeFeishuMCPServers(); len(servers) != 0 {
		t.Fatalf("team-* OpenCode carrier must not receive single-chat Feishu MCP: %#v", servers)
	}
}

func TestClaudeFeishuMCPConfigIsolatedPerInstance(t *testing.T) {
	clearFeishuMCPBearerEnv(t)
	statePath := writeToolServiceState(t, `{
  "url": "http://127.0.0.1:9702",
  "token": "secret-token",
  "tokenType": "bearer"
}`)
	stateDir := t.TempDir()
	sharedDefault := filepath.Join(stateDir, "codex-remote-claude-mcp.json")

	appA := New(Config{
		InstanceID: "inst-alpha",
		Source:     "headless",
		RuntimePaths: relayruntime.Paths{
			StateDir:            stateDir,
			ToolServiceFile:     statePath,
			ClaudeMCPConfigFile: sharedDefault,
		},
	})
	appB := New(Config{
		InstanceID: "inst-beta",
		Source:     "headless",
		RuntimePaths: relayruntime.Paths{
			StateDir:            stateDir,
			ToolServiceFile:     statePath,
			ClaudeMCPConfigFile: sharedDefault,
		},
	})

	argsA, _ := appA.buildClaudeChildLaunch(nil)
	argsB, _ := appB.buildClaudeChildLaunch(nil)
	pathA := argsA[indexOfArg(argsA, "--mcp-config")+1]
	pathB := argsB[indexOfArg(argsB, "--mcp-config")+1]
	if pathA == pathB || pathA == sharedDefault || pathB == sharedDefault {
		t.Fatalf("expected isolated per-instance Claude MCP config paths, got A=%q B=%q", pathA, pathB)
	}
	rawA, _ := os.ReadFile(pathA)
	rawB, _ := os.ReadFile(pathB)
	if !strings.Contains(string(rawA), "codex_remote_instance_id=inst-alpha") || !strings.Contains(string(rawB), "codex_remote_instance_id=inst-beta") {
		t.Fatalf("expected isolated URLs inside per-instance Claude MCP configs: A=%s B=%s", string(rawA), string(rawB))
	}
}
