package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
