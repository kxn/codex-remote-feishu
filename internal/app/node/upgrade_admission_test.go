package node

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestBackendUpgradeAdmissionSerializesUpgradeAndRun(t *testing.T) {
	for _, upgradeFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "failure"}[upgradeFails], func(t *testing.T) {
			manager := NewRunManager(NodeConfig{StateDir: t.TempDir()}, func(ctx context.Context, _ NodeConfig, req team.RunDispatchRequest, _ *MaterializedBackendEnv, _ func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			})
			started, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			upgrader := func(context.Context, string, string) (string, error) {
				close(started)
				<-release
				if upgradeFails {
					return "", errors.New("upgrade failed")
				}
				return "ok", nil
			}
			go func() {
				_, err := UpgradeHarness(context.Background(), NodeConfig{}, manager, upgrader, team.HarnessUpgradeRequest{Backend: "codex"})
				done <- err
			}()
			<-started
			request := team.RunDispatchRequest{RunID: "during-upgrade", Backend: "codex", RoleHome: t.TempDir()}
			if _, _, err := manager.StartRun(context.Background(), request, nil); !errors.Is(err, ErrBackendBusy) {
				t.Fatalf("run entered active upgrade: %v", err)
			}
			if _, err := UpgradeHarness(context.Background(), NodeConfig{}, manager, upgrader, team.HarnessUpgradeRequest{Backend: "codex"}); !errors.Is(err, ErrBackendBusy) {
				t.Fatalf("second upgrade entered: %v", err)
			}
			// A different backend remains usable while this backend is upgrading.
			other := request
			other.RunID = "other-backend"
			other.Backend = "claude"
			if _, _, err := manager.StartRun(context.Background(), other, nil); err != nil {
				t.Fatalf("unrelated backend blocked: %v", err)
			}
			close(release)
			select {
			case err := <-done:
				if (err != nil) != upgradeFails {
					t.Fatalf("upgrade err=%v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("upgrade did not finish")
			}
			if _, _, err := manager.StartRun(context.Background(), request, nil); err != nil {
				t.Fatalf("upgrade gate leaked after completion: %v", err)
			}
			manager.CancelAll()
			manager.WaitAll()
		})
	}
}
