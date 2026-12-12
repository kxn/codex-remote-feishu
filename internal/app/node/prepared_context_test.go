package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/testkit/nativesession"
)

func init() {
	if os.Getenv("NODE_PREPARED_CONTEXT_HELPER") != "1" {
		return
	}
	args := strings.Join(os.Args, " ")
	token, err := os.ReadFile(os.Getenv("TEAMCTL_AUTH_FILE"))
	if !strings.Contains(args, "app-server") || err != nil || strings.TrimSpace(string(token)) != "legacy-token" {
		os.Exit(21)
	}
	if os.Getenv("CODEX_REMOTE_TEAM_HOME") != os.Getenv("NODE_PREPARED_EXPECT_TEAM") {
		os.Exit(22)
	}
	paths := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))
	if len(paths) == 0 || paths[0] != filepath.Join(os.Getenv("NODE_PREPARED_EXPECT_RUNTIME"), "bin") {
		os.Exit(23)
	}
	fixture := nativesession.Fixture{Backend: "codex", Text: "legacy context recovered", SessionID: "legacy-session"}
	if err := fixture.Run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

func TestOldHubDTORecoversPreparedContextInProductionExecutor(t *testing.T) {
	cfg := NodeConfig{NodeID: "edge", StateDir: t.TempDir()}
	request := team.PrepareRunRequest{ProjectID: "project", TaskID: "task", RoleID: "dev", Backend: "codex", StandingPrompt: "legacy standing guidance", TaskToken: "legacy-token"}
	prepared, err := PrepareRunContext(context.Background(), cfg, request)
	if err != nil {
		t.Fatal(err)
	}
	// A second prepare for this role must neither replace the first instructions
	// nor lose its own credentials when the first legacy context is cleaned up.
	request.TaskID = "other-task"
	request.StandingPrompt = "other instructions"
	request.TaskToken = "other-token"
	other, err := PrepareRunContext(context.Background(), cfg, request)
	if err != nil {
		t.Fatal(err)
	}
	type oldPrepareResult struct {
		WorkDir       string `json:"work_dir"`
		RoleHome      string `json:"role_home"`
		TokenFilePath string `json:"token_file_path"`
	}
	raw, _ := json.Marshal(prepared)
	var old oldPrepareResult
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	// Exactly the old request DTO: it knows nothing about the three new fields.
	raw, _ = json.Marshal(map[string]any{"run_id": "old-hub-run", "project_id": "project", "task_id": "task", "role_id": "dev", "backend": "codex", "prompt": "continue assigned work", "work_dir": old.WorkDir, "role_home": old.RoleHome, "token_file_path": old.TokenFilePath})
	var dispatch team.RunDispatchRequest
	if err := json.Unmarshal(raw, &dispatch); err != nil {
		t.Fatal(err)
	}
	if dispatch.RuntimeDir != "" || dispatch.StandingPromptPath != "" || dispatch.TeamHome != "" {
		t.Fatal("legacy DTO unexpectedly forwarded new fields")
	}
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv(config.CodexRealBinaryEnv, copyNodeBackendFixture(t))
	t.Setenv("NODE_PREPARED_CONTEXT_HELPER", "1")
	t.Setenv("NODE_PREPARED_EXPECT_TEAM", prepared.TeamHome)
	t.Setenv("NODE_PREPARED_EXPECT_RUNTIME", prepared.RuntimeDir)
	manager := NewRunManager(cfg, nil)
	entry, _, err := manager.StartRun(context.Background(), dispatch, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entry.done:
	case <-time.After(5 * time.Second):
		manager.CancelAll()
		manager.WaitAll()
		t.Fatal("legacy dispatch did not settle")
	}
	manager.WaitAll()
	if entry.err != nil || entry.result == nil || entry.result.Status != string(team.RunDone) || entry.result.FinalText != "legacy context recovered" {
		t.Fatalf("result=%+v err=%v", entry.result, entry.err)
	}
	if _, err := os.Stat(prepared.RuntimeDir); !os.IsNotExist(err) {
		t.Fatal("owned legacy prepare context was not cleaned")
	}
	if _, err := os.Stat(other.TokenFilePath); err != nil {
		t.Fatal("another prepared context was deleted")
	}
	if _, err := os.Stat(prepared.TeamHome); err != nil {
		t.Fatal("project memory was deleted")
	}
}

func TestPreparedContextClaimRejectsOtherOwnerWithoutDeletingFiles(t *testing.T) {
	cfg := NodeConfig{NodeID: "edge", StateDir: t.TempDir()}
	prepared, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{ProjectID: "p", TaskID: "task", RoleID: "dev", Backend: "codex", StandingPrompt: "instructions", TaskToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	original := team.RunDispatchRequest{RunID: "run-a", ProjectID: "p", TaskID: "task", RoleID: "dev", RoleHome: prepared.RoleHome, TokenFilePath: prepared.TokenFilePath}
	for _, field := range []string{"project", "role", "task", "token"} {
		t.Run(field, func(t *testing.T) {
			request := original
			switch field {
			case "project":
				request.ProjectID = "other"
			case "role":
				request.RoleID = "other"
			case "task":
				request.TaskID = "other"
			case "token":
				request.TokenFilePath = filepath.Join(prepared.RuntimeDir, "another.token")
			}
			if _, err := claimPreparedRunContext(cfg, request); err == nil {
				t.Fatal("mismatched owner was accepted")
			}
			cleanupNodeRunContext(cfg, "other-run", prepared.RuntimeDir)
			if _, err := os.Stat(prepared.TokenFilePath); err != nil {
				t.Fatal("mismatched request deleted owner credentials")
			}
		})
	}
	restored, err := claimPreparedRunContext(cfg, original)
	if err != nil {
		t.Fatal(err)
	}
	if restored.RuntimeDir != prepared.RuntimeDir || restored.StandingPromptPath != prepared.StandingPromptPath || restored.TeamHome != prepared.TeamHome {
		t.Fatal("legacy paths were not restored")
	}
	second := original
	second.RunID = "run-b"
	if _, err := claimPreparedRunContext(cfg, second); err == nil {
		t.Fatal("another run stole prepared context")
	}
	cleanupNodeRunContext(cfg, second.RunID, prepared.RuntimeDir)
	if _, err := os.Stat(prepared.TokenFilePath); err != nil {
		t.Fatal("another run cleaned claimed credentials")
	}
	repeated, err := claimPreparedRunContext(cfg, original)
	if err != nil || repeated.RuntimeDir != prepared.RuntimeDir {
		t.Fatalf("same-run claim not idempotent: %v", err)
	}
	cleanupNodeRunContext(cfg, original.RunID, prepared.RuntimeDir)
	if _, err := os.Stat(prepared.RuntimeDir); !os.IsNotExist(err) {
		t.Fatal("claim owner failed to clean its context")
	}
}

func TestPreparedContextDoesNotInferExternalOrMissingMetadata(t *testing.T) {
	cfg := NodeConfig{NodeID: "edge", StateDir: t.TempDir()}
	for _, dir := range []string{t.TempDir(), filepath.Join(cfg.StateDir, "runs", "legacy-without-metadata")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		token := filepath.Join(dir, "role.token")
		if err := os.WriteFile(token, []byte("token"), 0600); err != nil {
			t.Fatal(err)
		}
		request := team.RunDispatchRequest{RunID: "current-run", TokenFilePath: token}
		result, err := claimPreparedRunContext(cfg, request)
		if err != nil || result.RuntimeDir != "" {
			t.Fatalf("unowned path inferred: %s %v", dir, err)
		}
		cleanupNodeRunContext(cfg, request.RunID, dir)
		if _, err := os.Stat(token); err != nil {
			t.Fatal(fmt.Sprintf("unowned token was deleted: %v", err))
		}
	}
}

func TestOldHubPreparedContextCleanupOnDeferredAdmission(t *testing.T) {
	cfg := NodeConfig{NodeID: "edge", StateDir: t.TempDir(), MaxConcurrentRuns: 1}
	prepared, err := PrepareRunContext(context.Background(), cfg, team.PrepareRunRequest{ProjectID: "p", RoleID: "dev", Backend: "codex", TaskToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	manager := NewRunManager(cfg, func(ctx context.Context, _ NodeConfig, _ team.RunDispatchRequest, _ *MaterializedBackendEnv, _ func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	defer func() {
		manager.CancelAll()
		manager.WaitAll()
	}()
	if _, _, err := manager.StartRun(context.Background(), team.RunDispatchRequest{RunID: "busy-run", ProjectID: "p", RoleID: "dev", Backend: "codex", RoleHome: t.TempDir()}, nil); err != nil {
		t.Fatal(err)
	}
	_, _, err = manager.StartRun(context.Background(), team.RunDispatchRequest{RunID: "deferred-run", ProjectID: "p", RoleID: "dev", Backend: "codex", RoleHome: prepared.RoleHome, TokenFilePath: prepared.TokenFilePath}, nil)
	if err == nil {
		t.Fatal("expected deferred run admission to be rejected")
	}
	if _, err := os.Stat(prepared.RuntimeDir); !os.IsNotExist(err) {
		t.Fatal("deferred old-Hub context leaked credentials")
	}
}
