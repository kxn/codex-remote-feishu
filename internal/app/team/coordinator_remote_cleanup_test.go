package team

import (
	"context"
	"errors"
	"testing"
	"time"
)

type zeroPIDPreparedRuntime struct {
	fakeCarrierRuntime
	prepared  map[string]CarrierLaunchRequest
	launchErr error
	sendErr   error
	stopPIDs  []int
}

func (r *zeroPIDPreparedRuntime) Launch(_ context.Context, req CarrierLaunchRequest) (int, error) {
	r.prepared[req.InstanceID] = req
	r.launches = append(r.launches, req)
	return 0, r.launchErr
}

func (r *zeroPIDPreparedRuntime) SendPrompt(_ context.Context, _, _, _, _ string) (string, error) {
	return "remote-turn", r.sendErr
}

func (r *zeroPIDPreparedRuntime) Stop(_ context.Context, instanceID string, pid int, _ time.Duration) error {
	delete(r.prepared, instanceID)
	r.stopped = append(r.stopped, instanceID)
	r.stopPIDs = append(r.stopPIDs, pid)
	return nil
}

func TestRemoteZeroPIDPreparedCarrierCleanupAndRetry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		launchErr error
		sendErr   error
	}{
		{"launch_offline", ErrNodeOffline, nil},
		{"launch_upgrade", ErrBackendUpgradeInProgress, nil},
		{"launch_workspace_changed", ErrWorkspaceChanged, nil},
		{"send_offline", nil, ErrNodeOffline},
		{"send_upgrade", nil, ErrBackendUpgradeInProgress},
		{"send_failure", nil, errors.New("dispatch rejected")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := openTestStore(t)
			project, _, role := seedTestProject(t, store)
			if _, err := store.UpsertNode(ctx, NodeRecord{ID: "edge", Hostname: "edge", Status: NodeOnline}); err != nil {
				t.Fatal(err)
			}
			role.NodeID = "edge"
			if _, err := store.UpsertRole(ctx, role); err != nil {
				t.Fatal(err)
			}
			runtime := &zeroPIDPreparedRuntime{prepared: map[string]CarrierLaunchRequest{}, launchErr: tc.launchErr, sendErr: tc.sendErr}
			coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), nil, runtime, CoordinatorConfig{StateDir: t.TempDir()})
			t.Cleanup(coord.CloseStatusCard)
			coord.SetNodeOnlineChecker(func(string) bool { return true })
			task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: project.ID, Title: "Remote preparation", Description: "Retry on reconnect or after upgrade", OwnerRoleID: role.ID})
			if err != nil {
				t.Fatal(err)
			}
			_, firstErr := coord.DispatchOnce(ctx)
			if tc.name == "send_failure" && firstErr == nil {
				t.Fatal("generic send error should be reported")
			}
			if len(runtime.prepared) != 0 || len(runtime.stopPIDs) != 1 || runtime.stopPIDs[0] != 0 {
				t.Fatalf("PID-zero remote preparation leaked: prepared=%v stopPIDs=%v", runtime.prepared, runtime.stopPIDs)
			}
			if got := store.CountPendingInboxForRole(ctx, project.ID, role.ID); got != 1 {
				t.Fatalf("retryable work was lost: pending=%d", got)
			}
			first := runtime.launches[0]
			if auth, ok := coord.Tokens().Validate(first.ToolToken); !ok || !auth.Revoked {
				t.Fatal("old prepared run token remained active")
			}
			if errors.Is(tc.launchErr, ErrNodeOffline) || errors.Is(tc.sendErr, ErrNodeOffline) {
				blocked, err := store.GetTask(ctx, task.ID)
				if err != nil || blocked.Status != TaskWaitingNode {
					t.Fatalf("offline send must wait for reconnect: task=%+v err=%v", blocked, err)
				}
				if moved := coord.WakeWaitingNode(ctx, "edge"); moved != 1 {
					t.Fatalf("reconnect did not restore waiting task: moved=%d", moved)
				}
			}
			runtime.launchErr, runtime.sendErr = nil, nil
			if dispatched, err := coord.DispatchOnce(ctx); err != nil || dispatched != 1 {
				t.Fatalf("retry failed: dispatched=%d err=%v", dispatched, err)
			}
			if len(runtime.prepared) != 1 {
				t.Fatalf("retry retained old prepared slots: %+v", runtime.prepared)
			}
			second := runtime.launches[1]
			delete(runtime.prepared, second.InstanceID)
			if err := coord.HandleCarrierTurnCompleted(ctx, second.RunID, "remote-session", RunDone, "completed"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
