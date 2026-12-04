package daemon

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestLocalAndRemoteFinalsPreserveAntiSilenceFallback(t *testing.T) {
	for _, remote := range []bool{false, true} {
		name := "local"
		if remote {
			name = "remote"
		}
		t.Run(name, func(t *testing.T) {
			coord := team.NewCoordinator(nil, nil, nil, nil, nil, team.CoordinatorConfig{StateDir: t.TempDir()})
			t.Cleanup(coord.CloseStatusCard)
			guards := coord.Guards()
			telemetry := team.RunTelemetry{RunID: "first", ProjectID: "project", RoleID: "role", TriggerKind: "human", SourceMsgID: "human-message"}
			guards.StartRun(telemetry)
			if first := guards.FinishRun("first", team.RunDone, time.Now()); !first.NeedAntiSilenceNudge {
				t.Fatal("first silent run should request a single reminder")
			}
			telemetry.RunID = "second"
			telemetry.TriggerKind = "anti-silence"
			guards.StartRun(telemetry)
			runtime := NewTeamCarrierRuntime(nil, coord)
			slot := &teamCarrierSlot{runID: "second", instanceID: "carrier", remoteNodeID: "edge", remoteBacked: remote}
			runtime.slots["carrier"] = slot
			runtime.remoteRunIDs["second"] = "carrier"
			const answer = "The requested implementation is ready; here is the evidence."
			if remote {
				runtime.HandleRemoteStreamEvent("edge", team.RunStreamEvent{RunID: "second", Kind: "final", ItemID: "answer", Text: answer})
				// Other nodes and late events after a slot is fenced must not replace it.
				runtime.HandleRemoteStreamEvent("other-edge", team.RunStreamEvent{RunID: "second", Kind: "final", Text: "wrong node"})
				slot.finished = true
				runtime.HandleRemoteStreamEvent("edge", team.RunStreamEvent{RunID: "second", Kind: "final", Text: "late result"})
			} else {
				runtime.observeItemCompleted(0, "carrier", coord, agentproto.Event{ItemID: "answer", ItemKind: "agentMessage", Preview: answer})
			}
			outcome := guards.FinishRun("second", team.RunDone, time.Now())
			if outcome.NeedAntiSilenceNudge || outcome.FallbackRelayText != answer {
				t.Fatalf("second silent completion should deliver retained answer once: %+v", outcome)
			}
		})
	}
}
