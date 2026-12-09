package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestMaterializeCodexProfileSummariesIncludesAPIModelPolicy(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Codex.Profiles = []config.CodexAPIProfileRecord{{
		ID:              "cp_deepseek",
		CurrentRevision: 2,
		Revisions: []config.CodexAPIProfileSecretConfig{{
			ID:                   "cp_deepseek",
			Revision:             2,
			CredentialGeneration: 1,
			ConnectionGeneration: 1,
			Kind:                 state.CodexProfileKindAPI,
			Name:                 "DeepseekV4Flash",
			BaseURL:              "https://sub.example/v1",
			APIKey:               "secret",
			Model:                "deepseek-v4-flash",
			ReviewModel:          "deepseek-v4-flash-review",
			ReasoningEffort:      "high",
		}},
	}}
	app, _ := newFeishuAdminTestApp(t, cfg, defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")

	profiles := app.materializeCodexProfileSummariesLocked(cfg)
	var got state.CodexProfileSummary
	for _, profile := range profiles {
		if profile.ID == "cp_deepseek" {
			got = profile
			break
		}
	}
	if got.ID == "" {
		t.Fatalf("profile not materialized: %#v", profiles)
	}
	if got.Model != "deepseek-v4-flash" || got.ReviewModel != "deepseek-v4-flash-review" || got.ReasoningEffort != "high" {
		t.Fatalf("profile model policy was not materialized: %#v", got)
	}
}

func TestDaemonSyncsCodexNativeDefaultsAndHonorsLiveConfigEdits(t *testing.T) {
	codexHome := t.TempDir()
	configPath := filepath.Join(codexHome, "config.toml")
	if err := os.WriteFile(configPath, []byte("model = \"gpt-5.6\"\nmodel_reasoning_effort = \"high\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", codexHome)

	app, _ := newUpgradeTestApp(t, newLifecycleGateway())
	defer app.Shutdown(context.Background())
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{})
	const surfaceID = "feishu:app-1:user:user-1"
	const instanceID = "inst-native-1"
	const threadID = "thread-1"
	workspace := evalSymlinkForTest(t, t.TempDir())
	app.service.MaterializeSurfaceResume(surfaceID, "app-1", "chat-1", "user-1", state.ProductModeNormal, agentproto.BackendCodex, "", state.SurfaceVerbosityNormal, "")
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID: instanceID, Online: true, Backend: agentproto.BackendCodex, Source: "headless", Managed: true, WorkspaceRoot: workspace,
		Threads: map[string]*state.ThreadRecord{threadID: {ThreadID: threadID, CWD: workspace, Loaded: true}},
	})
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: surfaceID, ActorUserID: "user-1", InstanceID: instanceID})
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: surfaceID, ActorUserID: "user-1", ThreadID: threadID})

	app.HandleGatewayAction(context.Background(), control.Action{
		Kind: control.ActionStatus, SurfaceSessionID: surfaceID, GatewayID: "app-1", ChatID: "chat-1", ActorUserID: "user-1", Text: "/status",
	})
	snap := app.service.SurfaceSnapshot(surfaceID)
	if snap.NextPrompt.EffectiveModel != "gpt-5.6" || snap.NextPrompt.EffectiveModelSource != "codex_config" {
		t.Fatalf("expected /status snapshot to reflect CODEX_HOME config.toml model, got %#v", snap.NextPrompt)
	}
	if snap.NextPrompt.EffectiveReasoningEffort != "high" || snap.NextPrompt.EffectiveReasoningEffortSource != "codex_config" {
		t.Fatalf("expected /status snapshot to reflect CODEX_HOME config.toml effort, got %#v", snap.NextPrompt)
	}

	// Sending a prompt must not force an explicit Model wire override from codex_config.
	var captured agentproto.Command
	app.sendAgentCommand = func(_ string, cmd agentproto.Command) error {
		captured = cmd
		return nil
	}
	app.HandleGatewayAction(context.Background(), control.Action{
		Kind: control.ActionTextMessage, SurfaceSessionID: surfaceID, GatewayID: "app-1", ChatID: "chat-1", ActorUserID: "user-1", MessageID: "om-1", Text: "hello",
	})
	if captured.Overrides.Model != "" {
		t.Fatalf("codex_config default must not force wire Model override, got %q", captured.Overrides.Model)
	}

	// Live edit to config.toml is reflected on the next /status.
	if err := os.WriteFile(configPath, []byte("model = \"gpt-5.7\"\nmodel_reasoning_effort = \"medium\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app.HandleGatewayAction(context.Background(), control.Action{
		Kind: control.ActionStatus, SurfaceSessionID: surfaceID, GatewayID: "app-1", ChatID: "chat-1", ActorUserID: "user-1", Text: "/status",
	})
	updated := app.service.SurfaceSnapshot(surfaceID)
	if updated.NextPrompt.EffectiveModel != "gpt-5.7" || updated.NextPrompt.EffectiveReasoningEffort != "medium" {
		t.Fatalf("expected live config.toml edit on next /status, got %#v", updated.NextPrompt)
	}
}
