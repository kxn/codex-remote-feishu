package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func TestNodeLocalCodexIsolationProjectsConfigAndFallsBackForKeyringOnly(t *testing.T) {
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("CODEX_ACCESS_TOKEN", "")

	// 1. Keyring-only (no auth.json) -> graceful fallback (CODEX_HOME not overridden).
	srcHome := t.TempDir()
	_ = os.WriteFile(filepath.Join(srcHome, "config.toml"), []byte("model = \"gpt-5\"\n"), 0o600)
	t.Setenv("CODEX_HOME", srcHome)

	roleHome := filepath.Join(t.TempDir(), "role-codex-keyring")
	workDir := filepath.Join(roleHome, "ws")
	_ = os.MkdirAll(workDir, 0o755)
	matFallback, err := MaterializeBackendConfig(roleHome, workDir, "", team.RunDispatchRequest{
		RunID: "r-codex-keyring", RoleHome: roleHome, WorkDir: workDir, Backend: "codex", ModelSource: team.ModelSourceNodeLocal,
	})
	if err != nil {
		t.Fatalf("MaterializeBackendConfig(keyring fallback): %v", err)
	}
	if _, ok := envutil.Lookup(matFallback.Env, "CODEX_HOME"); ok {
		t.Fatalf("expected keyring-only CODEX_HOME fallback to avoid overriding CODEX_HOME, got %#v", matFallback.Env)
	}

	// 2. File-backed auth.json -> isolates CODEX_HOME and inherits config/instructions/skills/plugins/rules.
	_ = os.WriteFile(filepath.Join(srcHome, "auth.json"), []byte(`{"tokens":{"access_token":"tok"}}`), 0o600)
	_ = os.WriteFile(filepath.Join(srcHome, "AGENTS.md"), []byte("global rules"), 0o600)
	_ = os.WriteFile(filepath.Join(srcHome, "installation_id"), []byte("inst-123"), 0o600)
	_ = os.MkdirAll(filepath.Join(srcHome, "skills", "my-skill"), 0o755)
	_ = os.WriteFile(filepath.Join(srcHome, "skills", "my-skill", "SKILL.md"), []byte("# skill"), 0o600)
	_ = os.MkdirAll(filepath.Join(srcHome, "sessions"), 0o755)
	_ = os.WriteFile(filepath.Join(srcHome, "state_5.sqlite"), []byte("sqlite"), 0o600)

	roleHomeIso := filepath.Join(t.TempDir(), "role-codex-iso")
	matIso, err := MaterializeBackendConfig(roleHomeIso, workDir, "", team.RunDispatchRequest{
		RunID: "r-codex-iso", RoleHome: roleHomeIso, WorkDir: workDir, Backend: "codex", ModelSource: team.ModelSourceNodeLocal,
	})
	if err != nil {
		t.Fatalf("MaterializeBackendConfig(isolated): %v", err)
	}
	wantHome := filepath.Join(roleHomeIso, "codex-local-home")
	if got, ok := envutil.Lookup(matIso.Env, "CODEX_HOME"); !ok || got != wantHome {
		t.Fatalf("CODEX_HOME = %q (ok=%v), want %q", got, ok, wantHome)
	}
	for _, inherited := range []string{"config.toml", "AGENTS.md", "installation_id", "auth.json", filepath.Join("skills", "my-skill", "SKILL.md")} {
		if _, err := os.Stat(filepath.Join(wantHome, inherited)); err != nil {
			t.Fatalf("expected inherited %s in isolated CODEX_HOME: %v", inherited, err)
		}
	}
	for _, excluded := range []string{"sessions", "state_5.sqlite"} {
		if _, err := os.Lstat(filepath.Join(wantHome, excluded)); !os.IsNotExist(err) {
			t.Fatalf("isolated CODEX_HOME must not project %s", excluded)
		}
	}

	// 3. Explicit cli_auth_credentials_store = "keyring" even with stale auth.json -> fallback.
	_ = os.WriteFile(filepath.Join(srcHome, "config.toml"), []byte("cli_auth_credentials_store = \"keyring\"\n"), 0o600)
	roleHomeKeyringCfg := filepath.Join(t.TempDir(), "role-codex-keyring-cfg")
	matCfgFallback, err := MaterializeBackendConfig(roleHomeKeyringCfg, workDir, "", team.RunDispatchRequest{
		RunID: "r-codex-keyring-cfg", RoleHome: roleHomeKeyringCfg, WorkDir: workDir, Backend: "codex", ModelSource: team.ModelSourceNodeLocal,
	})
	if err != nil {
		t.Fatalf("MaterializeBackendConfig(keyring config): %v", err)
	}
	if _, ok := envutil.Lookup(matCfgFallback.Env, "CODEX_HOME"); ok {
		t.Fatalf("expected explicit keyring store config to avoid overriding CODEX_HOME")
	}
}

func TestNodeLocalClaudeIsolationProjectsMCPAndCredentialsAndFallsBackForKeychainOnly(t *testing.T) {
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")

	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)

	srcClaudeDir := filepath.Join(homeDir, ".claude")
	_ = os.MkdirAll(filepath.Join(srcClaudeDir, "skills", "s1"), 0o755)
	_ = os.WriteFile(filepath.Join(srcClaudeDir, "skills", "s1", "SKILL.md"), []byte("skill"), 0o600)
	_ = os.WriteFile(filepath.Join(srcClaudeDir, "settings.json"), []byte(`{"theme":"dark"}`), 0o600)
	_ = os.MkdirAll(filepath.Join(srcClaudeDir, "projects", "proj-a"), 0o755)
	_ = os.WriteFile(filepath.Join(homeDir, ".claude.json"), []byte(`{"mcpServers":{"ctx":{"command":"npx"}},"projects":{"/secret":{"allowed":true}}}`), 0o600)
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	// 1. Keychain-only (no .credentials.json, no API token) -> graceful fallback.
	roleKeychain := filepath.Join(t.TempDir(), "role-claude-keychain")
	workDir := filepath.Join(roleKeychain, "ws")
	_ = os.MkdirAll(workDir, 0o755)
	matKeychain, err := MaterializeBackendConfig(roleKeychain, workDir, "", team.RunDispatchRequest{
		RunID: "r-claude-kc", RoleHome: roleKeychain, WorkDir: workDir, Backend: "claude", ModelSource: team.ModelSourceNodeLocal,
	})
	if err != nil {
		t.Fatalf("MaterializeBackendConfig(claude keychain): %v", err)
	}
	if _, ok := envutil.Lookup(matKeychain.Env, "CLAUDE_CONFIG_DIR"); ok {
		t.Fatalf("expected keychain-only Claude to avoid overriding CLAUDE_CONFIG_DIR, got %#v", matKeychain.Env)
	}

	// 2. File-backed .credentials.json -> isolated CLAUDE_CONFIG_DIR + projected settings/skills/mcpServers without projects.
	_ = os.WriteFile(filepath.Join(srcClaudeDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"tok"}}`), 0o600)
	roleIso := filepath.Join(t.TempDir(), "role-claude-iso")
	matIso, err := MaterializeBackendConfig(roleIso, workDir, "", team.RunDispatchRequest{
		RunID: "r-claude-iso", RoleHome: roleIso, WorkDir: workDir, Backend: "claude", ModelSource: team.ModelSourceNodeLocal,
	})
	if err != nil {
		t.Fatalf("MaterializeBackendConfig(claude iso): %v", err)
	}
	wantDir := filepath.Join(roleIso, "claude-local-home")
	if got, ok := envutil.Lookup(matIso.Env, "CLAUDE_CONFIG_DIR"); !ok || got != wantDir {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q (ok=%v), want %q", got, ok, wantDir)
	}
	for _, inherited := range []string{"settings.json", ".credentials.json", filepath.Join("skills", "s1", "SKILL.md")} {
		if _, err := os.Stat(filepath.Join(wantDir, inherited)); err != nil {
			t.Fatalf("expected inherited %s in isolated CLAUDE_CONFIG_DIR: %v", inherited, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(wantDir, "projects")); !os.IsNotExist(err) {
		t.Fatalf("isolated CLAUDE_CONFIG_DIR must not share user projects/")
	}
	rawState, err := os.ReadFile(filepath.Join(wantDir, ".claude.json"))
	if err != nil {
		t.Fatalf("read isolated .claude.json: %v", err)
	}
	var stateObj map[string]any
	if err := json.Unmarshal(rawState, &stateObj); err != nil {
		t.Fatalf("unmarshal isolated .claude.json: %v", err)
	}
	if stateObj["hasCompletedOnboarding"] != true {
		t.Fatalf("expected hasCompletedOnboarding=true, got %#v", stateObj)
	}
	if _, hasMCP := stateObj["mcpServers"]; !hasMCP {
		t.Fatalf("expected mcpServers projected into isolated .claude.json, got %#v", stateObj)
	}
	if _, hasProjects := stateObj["projects"]; hasProjects {
		t.Fatalf("isolated .claude.json must not copy host projects map: %#v", stateObj)
	}
}

func TestNodeOpenCodeAndDeepSeekIsolateStorageWithoutBreakingUserConfig(t *testing.T) {
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))

	// OpenCode node_local sets OPENCODE_DB under roleHome while preserving XDG_CONFIG_HOME / XDG_DATA_HOME.
	ocRole := filepath.Join(t.TempDir(), "role-oc")
	workDir := filepath.Join(ocRole, "ws")
	_ = os.MkdirAll(workDir, 0o755)
	matOC, err := MaterializeBackendConfig(ocRole, workDir, "", team.RunDispatchRequest{
		RunID: "r-oc-local", RoleHome: ocRole, WorkDir: workDir, Backend: "opencode", ModelSource: team.ModelSourceNodeLocal,
	})
	if err != nil {
		t.Fatalf("MaterializeBackendConfig(opencode): %v", err)
	}
	wantDB := filepath.Join(ocRole, "opencode", "opencode.db")
	if got, ok := envutil.Lookup(matOC.Env, "OPENCODE_DB"); !ok || got != wantDB {
		t.Fatalf("OPENCODE_DB = %q (ok=%v), want %q", got, ok, wantDB)
	}
	for _, forbidden := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if _, ok := envutil.Lookup(matOC.Env, forbidden); ok {
			t.Fatalf("node_local opencode must preserve host %s", forbidden)
		}
	}

	// DeepSeek node_local keeps DSH_HOME on the user's home (not roleHome) and passes SessionStorageRoot via launch spec.
	dsUserHome := filepath.Join(t.TempDir(), "user-dsh")
	t.Setenv(config.DeepSeekHomeDirEnv, dsUserHome)
	dsRole := filepath.Join(t.TempDir(), "role-ds")
	reqDS := team.RunDispatchRequest{
		RunID: "r-ds-local", RoleHome: dsRole, WorkDir: workDir, Backend: "deepseek", ModelSource: team.ModelSourceNodeLocal,
	}
	matDS, err := MaterializeBackendConfig(dsRole, workDir, "", reqDS)
	if err != nil {
		t.Fatalf("MaterializeBackendConfig(deepseek): %v", err)
	}
	wantDSRoot := filepath.Join(dsRole, "deepseek-sessions")
	if matDS.DeepSeekSessionStorageRoot != wantDSRoot {
		t.Fatalf("DeepSeekSessionStorageRoot = %q, want %q", matDS.DeepSeekSessionStorageRoot, wantDSRoot)
	}
	for _, envKey := range []string{"DSH_HOME", "DEEPSEEK_HOME"} {
		if got, ok := envutil.Lookup(matDS.Env, envKey); ok && strings.Contains(got, dsRole) {
			t.Fatalf("node_local deepseek must keep %s on user home, got %q", envKey, got)
		}
	}
	nativeCfg, err := nodeNativeConfig(reqDS, matDS)
	if err != nil {
		t.Fatalf("nodeNativeConfig(deepseek): %v", err)
	}
	var spec wrapper.DeepSeekLaunchSpec
	if err := json.Unmarshal([]byte(nativeCfg.DeepSeekLaunchJSON), &spec); err != nil {
		t.Fatalf("unmarshal DeepSeekLaunchJSON: %v", err)
	}
	if spec.SessionStorageRoot != wantDSRoot {
		t.Fatalf("DeepSeekLaunchSpec.SessionStorageRoot = %q, want %q", spec.SessionStorageRoot, wantDSRoot)
	}
	if !strings.Contains(nativeCfg.DeepSeekLaunchJSON, wantDSRoot) {
		t.Fatalf("unexpected DeepSeekLaunchJSON: %s", nativeCfg.DeepSeekLaunchJSON)
	}
}
