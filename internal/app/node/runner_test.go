package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

func TestPrepareRunContextIsolationSessionResetAndOAuthGuard(t *testing.T) {
	dir := t.TempDir()
	cfg := NodeConfig{
		NodeID:     "win-node-01",
		HubBaseURL: "http://127.0.0.1:9580",
		NodeSecret: "sec-123",
		StateDir:   filepath.Join(dir, "node-state"),
	}.Normalized("")

	// 1. OAuth fail-closed check rejects antigravity hub_dispatch and empty-key provider.
	if _, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{
		ProjectID:   "proj-1",
		RoleID:      "role-agy",
		Backend:     "antigravity",
		ModelSource: team.ModelSourceHubDispatch,
		HubProvider: &team.DispatchedModel{ProviderID: "p1", APIKey: "sk-x"},
	}); !errors.Is(err, ErrOAuthDispatchForbidden) {
		t.Fatalf("expected ErrOAuthDispatchForbidden for antigravity hub_dispatch, got %v", err)
	}
	if _, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{
		ProjectID:   "proj-1",
		RoleID:      "role-codex",
		Backend:     "codex",
		ModelSource: team.ModelSourceHubDispatch,
		HubProvider: &team.DispatchedModel{ProviderID: "p1", APIKey: ""},
	}); !errors.Is(err, ErrOAuthDispatchForbidden) {
		t.Fatalf("expected ErrOAuthDispatchForbidden for empty api key, got %v", err)
	}
	if _, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{
		ProjectID:   "proj-1",
		RoleID:      "role-oauth",
		Backend:     "codex",
		ModelSource: team.ModelSourceHubDispatch,
		HubProvider: &team.DispatchedModel{ProviderID: "p1", Protocol: "oauth_bearer", APIKey: "tok"},
	}); !errors.Is(err, ErrOAuthDispatchForbidden) {
		t.Fatalf("expected ErrOAuthDispatchForbidden for oauth protocol, got %v", err)
	}
	if _, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{
		ProjectID:   "proj-1",
		RoleID:      "role-missing-proto",
		Backend:     "codex",
		ModelSource: team.ModelSourceHubDispatch,
		HubProvider: &team.DispatchedModel{ProviderID: "p1", APIKey: "sk-x"},
	}); err == nil || !strings.Contains(err.Error(), "provider_protocol_missing") {
		t.Fatalf("expected provider_protocol_missing error for empty protocol, got %v", err)
	}
	if _, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{
		ProjectID:   "proj-1",
		RoleID:      "role-bad-proto",
		Backend:     "codex",
		ModelSource: team.ModelSourceHubDispatch,
		HubProvider: &team.DispatchedModel{ProviderID: "p1", Protocol: config.ModelProviderProtocolAnthropicMessages, APIKey: "sk-x"},
	}); err == nil || !strings.Contains(err.Error(), "provider_protocol_incompatible") {
		t.Fatalf("expected provider_protocol_incompatible error, got %v", err)
	}

	// 2. Valid PrepareRunContext creates roleHome, token file 0600, teamctl shim, and clears cross-node session.
	res, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{
		ProjectID:           "proj-1",
		TaskID:              "task-9",
		RoleID:              "role-dev",
		Backend:             "codex",
		ModelSource:         team.ModelSourceHubDispatch,
		HubProvider:         &team.DispatchedModel{ProviderID: "prov-1", Protocol: config.ModelProviderProtocolOpenAIResponses, BaseURL: "https://api.example.com/v1", APIKey: "sk-valid", Model: "gpt-5"},
		StandingPrompt:      "Follow team rules",
		TaskToken:           "tok-abc",
		HubTeamAPIURL:       "http://127.0.0.1:9580",
		PreviousSessionID:   "sess-from-linux",
		PreviousSessionNode: "linux-hub",
		RoleKitSyncManifest: []team.RoleKitSyncItem{
			{Kind: "skill", Name: "pack", RelPath: "skills/pack/SKILL.md", Content: []byte("# pack\n")},
		},
	})
	if err != nil {
		t.Fatalf("PrepareRunContext: %v", err)
	}
	if res.EffectiveSessionID != "" {
		t.Fatalf("expected cross-node session cleared, got %q", res.EffectiveSessionID)
	}
	if _, err := os.Stat(res.TokenFilePath); err != nil {
		t.Fatalf("expected token file written at %s: %v", res.TokenFilePath, err)
	}
	if _, err := os.Stat(filepath.Join(res.RoleHome, "skills", "pack", "SKILL.md")); err != nil {
		t.Fatalf("expected role kit file materialized: %v", err)
	}
}

func TestMaterializeAllFiveBackendsIsolated(t *testing.T) {
	roleHome := filepath.Join(t.TempDir(), "role-home")
	workDir := filepath.Join(roleHome, "workspace")
	_ = os.MkdirAll(workDir, 0o755)
	standing := filepath.Join(roleHome, "standing-prompt.md")
	_ = os.WriteFile(standing, []byte("# standing"), 0o644)

	cases := []struct {
		backend     string
		modelSource string
		provider    *team.DispatchedModel
		wantEnvKey  string
	}{
		{
			backend:     "codex",
			modelSource: team.ModelSourceHubDispatch,
			provider:    &team.DispatchedModel{ProviderID: "p1", Protocol: config.ModelProviderProtocolOpenAIResponses, BaseURL: "https://ex/v1", APIKey: "sk-1", Model: "gpt-5"},
			wantEnvKey:  "CODEX_HOME=",
		},
		{
			backend:     "claude",
			modelSource: team.ModelSourceHubDispatch,
			provider:    &team.DispatchedModel{ProviderID: "p2", Protocol: config.ModelProviderProtocolAnthropicMessages, BaseURL: "https://anth/v1", APIKey: "sk-2", Model: "claude-4"},
			wantEnvKey:  "ANTHROPIC_AUTH_TOKEN=sk-2",
		},
		{
			backend:     "opencode",
			modelSource: team.ModelSourceHubDispatch,
			provider:    &team.DispatchedModel{ProviderID: "p3", Protocol: config.ModelProviderProtocolOpenAIChat, BaseURL: "https://oc/v1", APIKey: "sk-3", Model: "kimi"},
			wantEnvKey:  "OPENCODE_AUTH_CONTENT=",
		},
		{
			backend:     "deepseek",
			modelSource: team.ModelSourceHubDispatch,
			provider:    &team.DispatchedModel{ProviderID: "p4", Protocol: config.ModelProviderProtocolOpenAIChat, BaseURL: "https://ds/v1", APIKey: "sk-4", Model: "deepseek-chat"},
			wantEnvKey:  "CODEX_REMOTE_DSH_PROFILE_API_KEY=sk-4",
		},
		{
			backend:     "antigravity",
			modelSource: team.ModelSourceNodeLocal,
			wantEnvKey:  "CODEX_REMOTE_ROLE_HOME=",
		},
	}

	for _, tc := range cases {
		t.Run(tc.backend, func(t *testing.T) {
			mat, err := MaterializeBackendConfig(roleHome, workDir, standing, team.RunDispatchRequest{
				RunID:       "r-" + tc.backend,
				RoleHome:    roleHome,
				WorkDir:     workDir,
				Backend:     tc.backend,
				ModelSource: tc.modelSource,
				HubProvider: tc.provider,
			})
			if err != nil {
				t.Fatalf("MaterializeBackendConfig(%s): %v", tc.backend, err)
			}
			joined := strings.Join(mat.Env, "\n")
			if !strings.Contains(joined, tc.wantEnvKey) {
				t.Fatalf("expected env %q in %s", tc.wantEnvKey, joined)
			}
			if tc.backend == "codex" {
				if !strings.Contains(joined, "CODEX_REMOTE_HUB_API_KEY=sk-1") {
					t.Fatalf("expected CODEX_REMOTE_HUB_API_KEY in codex hub_dispatch env: %s", joined)
				}
				joinedArgs := strings.Join(mat.Args, " ")
				for _, want := range []string{`cli_auth_credentials_store="ephemeral"`, `env_key="CODEX_REMOTE_HUB_API_KEY"`, `requires_openai_auth=false`, `supports_websockets=false`} {
					if !strings.Contains(joinedArgs, want) {
						t.Fatalf("codex process config missing %s", want)
					}
				}
				if _, err := os.Stat(filepath.Join(roleHome, "codex-home", "config.toml")); !os.IsNotExist(err) {
					t.Fatal("hub model config must not be shared between runs")
				}
				if runtime.GOOS != "windows" && !strings.Contains(joinedArgs, "-c allow_login_shell=false") {
					t.Fatalf("missing non-login shell config: %v", mat.Args)
				}

			}
			if tc.backend == "claude" {
				if _, err := os.Stat(filepath.Join(roleHome, "claude-home", ".claude.json")); err != nil {
					t.Fatalf("expected isolated claude onboarding file: %v", err)
				}
				if strings.Join(mat.Args, " ") != "claude-app-server" || !strings.Contains(joined, "ANTHROPIC_MODEL=claude-4") {
					t.Fatalf("Claude native materialization: args=%v", mat.Args)
				}
			}
		})
	}

	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))
	emptyHome := t.TempDir()
	t.Setenv("HOME", emptyHome)
	t.Setenv("USERPROFILE", emptyHome)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("CODEX_ACCESS_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")

	codexLocalArgs := []string{"app-server"}
	if runtime.GOOS != "windows" {
		codexLocalArgs = append([]string{"-c", "allow_login_shell=false"}, codexLocalArgs...)
	}

	nodeLocalCases := []struct {
		backend      string
		sessionID    string
		forbiddenEnv []string
		wantArgs     []string
	}{
		{
			backend:      "codex",
			sessionID:    "sess-codex-1",
			forbiddenEnv: []string{"CODEX_HOME="},
			wantArgs:     codexLocalArgs,
		},
		{
			backend:      "claude",
			sessionID:    "sess-claude-1",
			forbiddenEnv: []string{"CLAUDE_CONFIG_DIR="},
			wantArgs:     []string{"claude-app-server"},
		},
		{
			backend:      "opencode",
			sessionID:    "sess-oc-1",
			forbiddenEnv: []string{"XDG_CONFIG_HOME=", "XDG_DATA_HOME="},
			wantArgs:     []string{"acp", "--cwd", workDir},
		},
		{
			backend:      "deepseek",
			sessionID:    "sess-ds-1",
			forbiddenEnv: []string{"DEEPSEEK_HOME="},
			wantArgs:     []string{"--profile", "acp"},
		},
	}
	for _, tc := range nodeLocalCases {
		t.Run("node_local_"+tc.backend, func(t *testing.T) {
			mat, err := MaterializeBackendConfig(roleHome, workDir, standing, team.RunDispatchRequest{
				RunID:       "r-local-" + tc.backend,
				RoleHome:    roleHome,
				WorkDir:     workDir,
				Backend:     tc.backend,
				ModelSource: team.ModelSourceNodeLocal,
				SessionID:   tc.sessionID,
			})
			if err != nil {
				t.Fatalf("MaterializeBackendConfig(node_local, %s): %v", tc.backend, err)
			}
			joinedEnv := strings.Join(mat.Env, "\n")
			for _, bad := range tc.forbiddenEnv {
				if strings.Contains(joinedEnv, bad) {
					t.Fatalf("node_local %s should preserve native env, unexpectedly set %q in %s", tc.backend, bad, joinedEnv)
				}
			}
			if mat.ACPOptions != nil {
				if !strings.HasPrefix(strings.Join(mat.Args, " "), strings.Join(tc.wantArgs, " ")) {
					t.Fatalf("invalid ACP launch contract for %s: %v", tc.backend, mat.Args)
				}
			} else if strings.Join(mat.Args, " ") != strings.Join(tc.wantArgs, " ") {
				t.Fatalf("node_local %s args = %v, want %v", tc.backend, mat.Args, tc.wantArgs)
			}
		})
	}
}

func TestRunManagerIdempotencyAndCancel(t *testing.T) {
	roleHome := filepath.Join(t.TempDir(), "rh")
	_ = os.MkdirAll(roleHome, 0o755)
	mgr := NewRunManager(NodeConfig{MaxConcurrentRuns: 2, StateDir: roleHome}, func(ctx context.Context, _ NodeConfig, req team.RunDispatchRequest, _ *MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		<-ctx.Done()
		return &team.RunDispatchResult{RunID: req.RunID, Status: string(team.RunCanceled), Reason: "canceled"}, ctx.Err()
	})

	events := make(chan team.RunStreamEvent, 8)
	req := team.RunDispatchRequest{RunID: "run-idem-1", RoleID: "r1", RoleHome: roleHome, Backend: "codex"}
	_, dup1, err := mgr.StartRun(context.Background(), req, func(ev team.RunStreamEvent) { events <- ev })
	if err != nil || dup1 {
		t.Fatalf("first StartRun err=%v dup=%v", err, dup1)
	}
	_, dup2, err := mgr.StartRun(context.Background(), req, nil)
	if err != nil || !dup2 {
		t.Fatalf("expected second StartRun with same run_id to be idempotent dedup, got err=%v dup=%v", err, dup2)
	}
	if len(mgr.ListProcs()) != 1 {
		t.Fatalf("expected 1 active proc, got %d", len(mgr.ListProcs()))
	}
	if !mgr.CancelRun("run-idem-1", "test") {
		t.Fatal("expected CancelRun true")
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.Kind == "exit" && ev.Status == string(team.RunCanceled) {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for canceled exit stream event")
		}
	}
}

func TestResolveEffectiveHubTeamAPIURL(t *testing.T) {
	cases := []struct {
		nodeHubBase string
		reqTeamURL  string
		want        string
	}{
		{"http://100.64.0.10:9580", "http://0.0.0.0:9580", "http://100.64.0.10:9580"},
		{"http://100.64.0.10:9580", "http://[::]:9580", "http://100.64.0.10:9580"},
		{"http://100.64.0.10:9580", "", "http://100.64.0.10:9580"},
		{"http://100.64.0.10:9580", "http://192.168.1.5:9580", "http://192.168.1.5:9580"},
	}
	for _, tc := range cases {
		if got := resolveEffectiveHubTeamAPIURL(tc.nodeHubBase, tc.reqTeamURL); got != tc.want {
			t.Errorf("resolveEffectiveHubTeamAPIURL(%q, %q) = %q, want %q", tc.nodeHubBase, tc.reqTeamURL, got, tc.want)
		}
	}
}
