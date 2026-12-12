package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestRunContextCleanupOwnershipAndIdempotentAdmission(t *testing.T) {
	state := t.TempDir()
	makeContext := func(id string) string {
		dir := filepath.Join(state, "runs", id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "task.token"), []byte("secret"), 0600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	manager := NewRunManager(NodeConfig{StateDir: state}, func(ctx context.Context, _ NodeConfig, req team.RunDispatchRequest, _ *MaterializedBackendEnv, _ func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	request := team.RunDispatchRequest{RunID: "cleanup-run", RuntimeDir: makeContext("cleanup-run"), Backend: "codex", RoleHome: t.TempDir()}
	entry, _, err := manager.StartRun(context.Background(), request, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, duplicate, err := manager.StartRun(context.Background(), request, nil); err != nil || !duplicate {
		t.Fatalf("duplicate=%v err=%v", duplicate, err)
	}
	if _, err := os.Stat(request.RuntimeDir); err != nil {
		t.Fatal("duplicate admission removed active credentials")
	}
	manager.CancelAll()
	manager.WaitAll()
	<-entry.done
	if _, err := os.Stat(request.RuntimeDir); !os.IsNotExist(err) {
		t.Fatal("completed run context retained credentials")
	}
	managerLimit := NewRunManager(NodeConfig{StateDir: state, MaxConcurrentRuns: 1}, func(ctx context.Context, _ NodeConfig, _ team.RunDispatchRequest, _ *MaterializedBackendEnv, _ func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if _, _, err := managerLimit.StartRun(context.Background(), team.RunDispatchRequest{RunID: "occupant-run", Backend: "codex", RoleHome: t.TempDir()}, nil); err != nil {
		t.Fatal(err)
	}
	request.RunID = "rejected-run"
	request.RuntimeDir = makeContext(request.RunID)
	if _, _, err := managerLimit.StartRun(context.Background(), request, nil); err == nil {
		t.Fatal("expected rejected run due to maxConcurrentRuns")
	}
	managerLimit.CancelAll()
	managerLimit.WaitAll()
	if _, err := os.Stat(request.RuntimeDir); !os.IsNotExist(err) {
		t.Fatal("rejected run context retained credentials")
	}
	external := t.TempDir()
	request.RunID = "external-run"
	request.RuntimeDir = external
	_, _, _ = manager.StartRun(context.Background(), request, nil)
	if _, err := os.Stat(external); err != nil {
		t.Fatal("unowned runtime directory was removed")
	}
	cleanupNodeRunContext(NodeConfig{StateDir: state}, "legacy-run", "")
}
