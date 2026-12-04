package wrapper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type failNativeRestoreRuntime struct{ backendRuntime }

func (failNativeRestoreRuntime) BuildChildRestartRestoreFrame(string) ([]byte, string, bool, error) {
	return nil, "", false, fmt.Errorf("fixture failed to construct stored-thread restore")
}

func TestNativeRestartFailureTerminatesSessionAfterReplacingChild(t *testing.T) {
	for _, scenario := range []string{"launch", "restore"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := nativeFixtureConfig(t, "codex")
			failMarker := filepath.Join(t.TempDir(), "fail-next-launch")
			cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "WRAPPER_NATIVE_FAIL_ON_FILE", failMarker)
			app := New(cfg)
			if scenario == "restore" {
				app.runtime = failNativeRestoreRuntime{app.runtime}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			events := make(nativeTestEvents, 64)
			session, err := app.startNativeSession(ctx, NativeSessionOptions{Events: events})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close(context.Background())
			if scenario == "launch" {
				if err = os.WriteFile(failMarker, []byte("fail bootstrap"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = session.Send(ctx, agentproto.Command{CommandID: "replace", Kind: agentproto.CommandProcessChildRestart})
			var problem agentproto.ErrorInfo
			if !errors.As(err, &problem) || !problem.Retryable {
				t.Fatalf("restart did not return retryable native failure: %v", err)
			}
			want := map[string]string{"launch": "child_restart_launch_failed", "restore": "child_restart_restore_build_failed"}[scenario]
			if problem.Code != want {
				t.Fatalf("problem=%+v", problem)
			}
			select {
			case <-session.Done():
			case <-ctx.Done():
				t.Fatal("stopped child left a live NativeSession")
			}
			if session.Err() == nil {
				t.Fatal("failed restart lost session terminal error")
			}
			retryCtx, retryCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer retryCancel()
			if err = session.Send(retryCtx, nativeTestPrompt("after-failure", "thread-1", cfg.WorkspaceRoot)); err == nil {
				t.Fatal("dead session accepted another prompt")
			}
		})
	}
}

func TestNativeRestartResultKeepsPublishedFailureOnLifetimeCancellation(t *testing.T) {
	expected := agentproto.ErrorInfo{Code: "child_restart_launch_failed", Message: "precise retryable cause", Retryable: true}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 100; i++ {
		result := make(chan error, 1)
		result <- expected
		if err := waitNativeRestartResult(ctx, result); err != expected {
			t.Fatalf("restart failure replaced by cancellation: %v", err)
		}
	}
	success := make(chan error, 1)
	success <- nil
	if err := waitNativeRestartResult(ctx, success); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled prompt resumed after replacement: %v", err)
	}
}
