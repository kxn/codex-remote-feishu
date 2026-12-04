package daemon

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestDelayedOfflineSnapshotSettlesOldRunAndPreservesReconnectedRun(t *testing.T) {
	runtime := NewTeamCarrierRuntime(nil, nil)
	oldSink, newSink := newDMTurnSink(nil), newDMTurnSink(nil)
	old := &teamCarrierSlot{instanceID: "old", carrierInstanceID: "old", remoteRunID: "old-run", remoteNodeID: "edge", remoteBacked: true, dmSink: oldSink}
	runtime.slots["old"] = old
	runtime.remoteRunIDs["old-run"] = "old"
	release, finished := make(chan struct{}), make(chan struct{})
	go func() {
		<-release
		runtime.HandleRemoteNodeOffline("edge", []string{"old-run"})
		close(finished)
	}()
	// The replacement connection dispatches a distinct run while the old hook is delayed.
	fresh := &teamCarrierSlot{instanceID: "new", carrierInstanceID: "new", remoteRunID: "new-run", remoteNodeID: "edge", remoteBacked: true, dmSink: newSink}
	runtime.slots["new"] = fresh
	runtime.remoteRunIDs["new-run"] = "new"
	close(release)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("offline hook did not finish")
	}
	select {
	case result := <-oldSink.doneCh:
		if result.status != team.RunFailed || result.reason != "node_disconnected" {
			t.Fatalf("old execution must settle as disconnected: %+v", result)
		}
	default:
		t.Fatal("old execution was left active")
	}
	select {
	case result := <-newSink.doneCh:
		t.Fatalf("stale offline event terminated reconnected execution: %+v", result)
	default:
	}
	if runtime.slots["new"] != fresh || fresh.finished {
		t.Fatal("new execution lost its active slot")
	}
	runtime.HandleRemoteStreamEvent("edge", team.RunStreamEvent{RunID: "new-run", Kind: "exit", Status: string(team.RunDone)})
	if result := <-newSink.doneCh; result.status != team.RunDone {
		t.Fatalf("new execution must still complete normally: %+v", result)
	}
}
