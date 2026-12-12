package node

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func TestCodexLiveCatalogPropagatesLoadedAndNames(t *testing.T) {
	svc := NewCatalogService(nil)
	now := time.Unix(1700000300, 0).UTC()
	svc.SetCatalogOverride(agentproto.BackendCodexLive, &stubPersistedCatalog{
		workspaces: map[string]time.Time{
			"/ws/live": now,
		},
		threads: []state.ThreadRecord{
			{
				ThreadID:      "live-t1",
				Name:          "fallback-live",
				WorkspaceKey:  "/ws/live",
				CWD:           "/ws/live",
				LastUsedAt:    now,
				Loaded:        true,
				RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeActive},
			},
			{
				ThreadID:     "live-t2",
				Name:         "cold-thread",
				WorkspaceKey: "/ws/live",
				CWD:          "/ws/live",
				LastUsedAt:   now.Add(-time.Minute),
			},
		},
		explicitNames: map[string]string{"live-t1": "Active IDE Thread"},
	})

	resp, err := svc.CatalogThreads(context.Background(), nodehub.CatalogThreadsRequest{
		Backend:      "codex-live",
		WorkspaceKey: "/ws/live",
	})
	if err != nil {
		t.Fatalf("CatalogThreads(codex-live) error = %v", err)
	}
	if len(resp.Threads) != 2 {
		t.Fatalf("CatalogThreads len = %d, want 2 (%+v)", len(resp.Threads), resp.Threads)
	}
	if resp.Threads[0].ThreadID != "live-t1" || !resp.Threads[0].Loaded || resp.Threads[0].State != "running" {
		t.Fatalf("expected Loaded=true State=running on live-t1, got %+v", resp.Threads[0])
	}
	if resp.Threads[0].Name != "Active IDE Thread" {
		t.Fatalf("expected hydrated explicit name, got %q", resp.Threads[0].Name)
	}
	if resp.Threads[1].Loaded {
		t.Fatalf("expected Loaded=false on live-t2, got %+v", resp.Threads[1])
	}
}

func TestCodexLiveDispatchPolicyAndWrapperConfig(t *testing.T) {
	tempCfgDir := t.TempDir()
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(tempCfgDir, "absent.json"))

	err := validateInteractiveDispatchPolicy("codex-live", team.ModelSourceHubDispatch, &team.DispatchedModel{
		ProviderID: "p1",
		Protocol:   config.ModelProviderProtocolOpenAIResponses,
		APIKey:     "sk-1",
	})
	if !errors.Is(err, ErrOAuthDispatchForbidden) {
		t.Fatalf("expected ErrOAuthDispatchForbidden for codex-live hub_dispatch, got %v", err)
	}

	if err := validateInteractiveDispatchPolicy("codex-live", team.ModelSourceNodeLocal, nil); err != nil {
		t.Fatalf("unexpected error for codex-live node_local: %v", err)
	}

	workDir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(workDir); err == nil && resolved != "" {
		workDir = resolved
	}
	cfg, err := buildInteractiveWrapperConfig(t.TempDir(), NodeConfig{}, nodehub.SessionStartRequest{
		InstanceID:       "sess-live-1",
		Backend:          "codex-live",
		WorkDir:          workDir,
		ModelSource:      team.ModelSourceNodeLocal,
		LocalProfileName: "should-be-ignored",
	})
	if err != nil {
		t.Fatalf("buildInteractiveWrapperConfig(codex-live) error = %v", err)
	}
	if !reflect.DeepEqual(cfg.Args, []string{"codex-live"}) {
		t.Fatalf("cfg.Args = %#v, want []string{\"codex-live\"}", cfg.Args)
	}
	if cfg.CodexProfileID != "" || cfg.CodexTargetPolicyFromConfig {
		t.Fatalf("expected no profile/target policy for codex-live, got profile=%q policy=%v", cfg.CodexProfileID, cfg.CodexTargetPolicyFromConfig)
	}
	if envHome := envutil.LookupPlatformOrEmpty(cfg.ChildEnv, "CODEX_HOME"); envHome != "" {
		t.Fatalf("expected CODEX_HOME unset unless parent env sets it, got %q", envHome)
	}
}
