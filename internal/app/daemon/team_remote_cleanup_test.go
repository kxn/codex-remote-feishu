package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestRemotePreparedCarrierStopClearsOwnershipWithoutLocalProcessKill(t *testing.T) {
	app := New(":0", ":0", nil, agentproto.ServerIdentity{})
	localKills := 0
	app.stopProcess = func(int, time.Duration) error { localKills++; return nil }
	runtime := NewTeamCarrierRuntime(app, nil)
	slot := &teamCarrierSlot{instanceID: "prepared-instance", carrierInstanceID: "prepared-instance", remoteRunID: "remote-prepared-run", remoteNodeID: "offline-edge", remoteBacked: true, helloCh: make(chan struct{})}
	runtime.slots[slot.instanceID] = slot
	runtime.carrierSlots[slot.carrierInstanceID] = slot
	runtime.remoteRunIDs[slot.remoteRunID] = slot.instanceID
	if err := runtime.Stop(context.Background(), slot.instanceID, 0, 0); err != nil {
		t.Fatal(err)
	}
	if len(runtime.slots) != 0 || len(runtime.carrierSlots) != 0 || len(runtime.remoteRunIDs) != 0 || !slot.finished || !slot.stopping {
		t.Fatalf("remote preparation ownership leaked: slots=%v carriers=%v runs=%v", runtime.slots, runtime.carrierSlots, runtime.remoteRunIDs)
	}
	if err := runtime.Stop(context.Background(), slot.instanceID, 0, 0); err != nil {
		t.Fatal(err)
	}
	if localKills != 0 {
		t.Fatalf("remote cleanup attempted %d local OS process kills", localKills)
	}
}
