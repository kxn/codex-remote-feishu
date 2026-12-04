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

	// 2. Valid PrepareRunContext creates roleHome, token file 0600, teamctl shim, and clears cross-node session.
	res, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{
		ProjectID:           "proj-1",
		TaskID:              "task-9",
		RoleID:              "role-dev",
		Backend:             "codex",
		ModelSource:         team.ModelSourceHubDispatch,
		HubProvider:         &team.DispatchedModel{ProviderID: "prov-1", BaseURL: "https://api.example.com/v1", APIKey: "sk-valid", Model: "gpt-5"},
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
			provider:    &team.DispatchedModel{ProviderID: "p1", BaseURL: "https://ex/v1", APIKey: "sk-1", Model: "gpt-5"},
			wantEnvKey:  "CODEX_HOME=",
		},
		{
			backend:     "claude",
			modelSource: team.ModelSourceHubDispatch,
			provider:    &team.DispatchedModel{ProviderID: "p2", BaseURL: "https://anth/v1", APIKey: "sk-2", Model: "claude-4"},
			wantEnvKey:  "ANTHROPIC_AUTH_TOKEN=sk-2",
		},
		{
			backend:     "opencode",
			modelSource: team.ModelSourceHubDispatch,
			provider:    &team.DispatchedModel{ProviderID: "p3", BaseURL: "https://oc/v1", APIKey: "sk-3", Model: "kimi"},
			wantEnvKey:  "XDG_CONFIG_HOME=",
		},
		{
			backend:     "deepseek",
			modelSource: team.ModelSourceHubDispatch,
			provider:    &team.DispatchedModel{ProviderID: "p4", BaseURL: "https://ds/v1", APIKey: "sk-4", Model: "deepseek-chat"},
			wantEnvKey:  "DEEPSEEK_API_KEY=sk-4",
		},
		{
			backend:     "antigravity",
			modelSource: team.ModelSourceNodeLocal,
			wantEnvKey:  "ANTIGRAVITY_ROLE_HOME=",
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
				cfgRaw, err := os.ReadFile(filepath.Join(roleHome, "codex-home", "config.toml"))
				if err != nil {
					t.Fatalf("read materialized codex config.toml: %v", err)
				}
				for _, want := range []string{
					`cli_auth_credentials_store = "ephemeral"`,
					`env_key = "CODEX_REMOTE_HUB_API_KEY"`,
					`requires_openai_auth = false`,
					`supports_websockets = false`,
				} {
					if !strings.Contains(string(cfgRaw), want) {
						t.Fatalf("codex config.toml missing %q:\n%s", want, string(cfgRaw))
					}
				}
				if runtime.GOOS != "windows" {
					if !strings.Contains(string(cfgRaw), "allow_login_shell = false") {
						t.Fatalf("expected allow_login_shell = false in Unix codex config.toml:\n%s", string(cfgRaw))
					}
					if !strings.Contains(strings.Join(mat.Args, " "), "-c allow_login_shell=false") {
						t.Fatalf("expected -c allow_login_shell=false in Unix codex args: %v", mat.Args)
					}
				}
			}
			if tc.backend == "claude" {
				if _, err := os.Stat(filepath.Join(roleHome, "claude-home", ".claude.json")); err != nil {
					t.Fatalf("expected isolated claude onboarding file: %v", err)
				}
				joinedArgs := strings.Join(mat.Args, " ")
				for _, want := range []string{"--dangerously-skip-permissions", "--output-format stream-json", "--verbose", "--model claude-4"} {
					if !strings.Contains(joinedArgs, want) {
						t.Fatalf("claude args missing %q: %v", want, mat.Args)
					}
				}
			}
		})
	}

	codexLocalArgs := []string{"exec", "resume", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "--json", "sess-codex-1"}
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
			wantArgs:     []string{"-p", "--dangerously-skip-permissions", "--output-format", "stream-json", "--verbose", "--append-system-prompt-file", standing, "--resume", "sess-claude-1"},
		},
		{
			backend:      "opencode",
			sessionID:    "sess-oc-1",
			forbiddenEnv: []string{"XDG_CONFIG_HOME=", "XDG_DATA_HOME="},
			wantArgs:     []string{"run", "--session", "sess-oc-1"},
		},
		{
			backend:      "deepseek",
			sessionID:    "sess-ds-1",
			forbiddenEnv: []string{"DEEPSEEK_HOME="},
			wantArgs:     []string{"--session", "sess-ds-1"},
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
			if strings.Join(mat.Args, " ") != strings.Join(tc.wantArgs, " ") {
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

func TestDefaultCLIRunExecutorReapsBackgroundChildAfterResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh background child")
	}
	origGrace := turnFinishWaitGrace
	turnFinishWaitGrace = 100 * time.Millisecond
	t.Cleanup(func() { turnFinishWaitGrace = origGrace })

	workDir := t.TempDir()
	mat := &MaterializedBackendEnv{
		Backend: "claude",
		Binary:  "sh",
		Args: []string{
			"-c",
			`sleep 30 & printf '{"type":"result","session_id":"sess-bg-1","result":"turn completed cleanly"}\n'`,
		},
	}
	start := time.Now()
	res, err := defaultCLIRunExecutor(
		context.Background(),
		NodeConfig{StateDir: t.TempDir()},
		team.RunDispatchRequest{RunID: "run-bg-pipe", WorkDir: workDir},
		mat,
		nil,
	)
	if err != nil {
		t.Fatalf("expected clean completion after terminal result, got err=%v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("defaultCLIRunExecutor hung waiting on background child (%v)", time.Since(start))
	}
	if res == nil || res.Status != string(team.RunDone) || res.SessionID != "sess-bg-1" || res.FinalText != "turn completed cleanly" {
		t.Fatalf("unexpected RunDispatchResult: %+v", res)
	}
}
