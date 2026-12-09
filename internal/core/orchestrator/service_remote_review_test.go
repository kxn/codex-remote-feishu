package orchestrator

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestRemoteInstanceReviewFailsClosedWithoutProbingHubGit(t *testing.T) {
	hubRepo := initReviewSessionRepo(t)
	readmePath := filepath.Join(hubRepo, "README.md")
	if err := os.WriteFile(readmePath, []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runReviewSessionGit(t, hubRepo, "add", "README.md")
	runReviewSessionGit(t, hubRepo, "commit", "-m", "initial commit")
	// Make the Hub repo genuinely dirty so only the remote guard can block Hub git probing.
	if err := os.WriteFile(readmePath, []byte("dirty on hub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	revCmd := exec.Command("git", "rev-parse", "HEAD")
	revCmd.Dir = hubRepo
	headOut, err := revCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git rev-parse HEAD: %v (%s)", err, string(headOut))
	}
	commitSHA := strings.TrimSpace(string(headOut))

	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		backend agentproto.Backend
	}{
		{name: "codex", backend: agentproto.BackendCodex},
		{name: "claude", backend: agentproto.BackendClaude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newServiceForTest(&now)
			svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
				GatewayID: "gw-1",
				Backend:   tc.backend,
				NodeID:    "mac-01",
			}})
			svc.UpsertInstance(&state.InstanceRecord{
				InstanceID:              "inst-remote-" + tc.name,
				NodeID:                  "mac-01",
				Backend:                 tc.backend,
				DisplayName:             "remote-" + tc.name,
				WorkspaceRoot:           hubRepo, // unwrapped remote-shaped path matching a dirty Hub repo
				WorkspaceKey:            state.FormatRemoteWorkspaceKey("mac-01", hubRepo),
				Online:                  true,
				ObservedFocusedThreadID: "thread-main",
				Threads: map[string]*state.ThreadRecord{
					"thread-main": {
						ThreadID: "thread-main",
						Name:     "Remote Main",
						CWD:      hubRepo, // unwrapped path must still be recognized as remote
						Loaded:   true,
					},
				},
			})

			surfaceID := "feishu:gw-1:user:ou_1"
			svc.ApplySurfaceAction(control.Action{
				Kind:             control.ActionAttachInstance,
				GatewayID:        "gw-1",
				SurfaceSessionID: surfaceID,
				ChatID:           "ou_1",
				ActorUserID:      "ou_1",
				InstanceID:       "inst-remote-" + tc.name,
			})
			svc.ApplySurfaceAction(control.Action{
				Kind:             control.ActionUseThread,
				GatewayID:        "gw-1",
				SurfaceSessionID: surfaceID,
				ThreadID:         "thread-main",
			})

			if svc.CanOfferUncommittedReviewForFinalBlock(surfaceID, render.Block{
				InstanceID: "inst-remote-" + tc.name,
				ThreadID:   "thread-main",
			}) {
				t.Fatal("expected CanOfferUncommittedReviewForFinalBlock=false for remote instance even when Hub repo is dirty")
			}

			svc.RecordFinalCardMessage(surfaceID, render.Block{
				InstanceID: "inst-remote-" + tc.name,
				ThreadID:   "thread-main",
				Final:      true,
			}, "msg-final-src", "om-final-1", "life-1")
			for _, finalCmd := range []string{"/review uncommitted", "/review commit " + commitSHA} {
				finalEvents := svc.ApplySurfaceAction(control.Action{
					Kind:             control.ActionReviewCommand,
					GatewayID:        "gw-1",
					SurfaceSessionID: surfaceID,
					ChatID:           "ou_1",
					ActorUserID:      "ou_1",
					MessageID:        "om-final-1",
					Text:             finalCmd,
				})
				if !hasNoticeCode(finalEvents, "review_remote_git_unsupported") {
					t.Fatalf("final card %s on remote instance = %#v, want review_remote_git_unsupported", finalCmd, finalEvents)
				}
			}

			for _, cmdText := range []string{
				"/review uncommitted",
				"/review commit",
				"/review commit " + commitSHA,
			} {
				events := svc.ApplySurfaceAction(control.Action{
					Kind:             control.ActionReviewCommand,
					GatewayID:        "gw-1",
					SurfaceSessionID: surfaceID,
					ChatID:           "ou_1",
					ActorUserID:      "ou_1",
					Text:             cmdText,
				})
				if !hasNoticeCode(events, "review_remote_git_unsupported") {
					t.Fatalf("%s on remote instance = %#v, want review_remote_git_unsupported notice", cmdText, events)
				}
				for _, ev := range events {
					if ev.Kind == eventcontract.KindAgentCommand || (ev.Notice != nil && ev.Notice.Code == "review_start_requested") {
						t.Fatalf("%s unexpectedly started remote review via Hub git: %#v", cmdText, ev)
					}
				}
			}
		})
	}
}

func TestInspectSurfaceRemoteActionContextBeforeSurfaceExists(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	svc := newServiceForTest(&now)
	svc.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID: "gw-remote",
		Backend:   agentproto.BackendClaude,
		NodeID:    "win-01",
	}})

	// Surface has not been created yet (`surface == nil`), e.g., very first inbound message.
	ctx := svc.InspectSurfaceRemoteActionContext("feishu:gw-remote:user:ou_first", "")
	if ctx.NodeID != "win-01" || ctx.Backend != agentproto.BackendClaude {
		t.Fatalf("InspectSurfaceRemoteActionContext(nil surface) = %+v, want NodeID=win-01 Backend=claude", ctx)
	}

	ctxWithGateway := svc.InspectSurfaceRemoteActionContext("feishu:gw-remote:chat:oc_group", "gw-remote")
	if ctxWithGateway.NodeID != "win-01" || ctxWithGateway.Backend != agentproto.BackendClaude {
		t.Fatalf("InspectSurfaceRemoteActionContext(chat, explicit gw) = %+v, want NodeID=win-01 Backend=claude", ctxWithGateway)
	}

	localCtx := svc.InspectSurfaceRemoteActionContext("feishu:gw-unconfigured:user:ou_other", "")
	if localCtx.NodeID != "node:local" {
		t.Fatalf("InspectSurfaceRemoteActionContext(unconfigured) = %+v, want NodeID=node:local", localCtx)
	}
}

func hasNoticeCode(events []eventcontract.Event, code string) bool {
	for _, ev := range events {
		if ev.Notice != nil && ev.Notice.Code == code {
			return true
		}
	}
	return false
}
