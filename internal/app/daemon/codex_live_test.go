package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestCodexLiveDaemonWiringAndIsolation(t *testing.T) {
	if got := headlessLaunchModeForBackend(agentproto.BackendCodexLive); got != relayruntime.HeadlessLaunchModeCodexLive {
		t.Fatalf("headlessLaunchModeForBackend(codex-live) = %q, want %q", got, relayruntime.HeadlessLaunchModeCodexLive)
	}

	if backend, ok := normalizeTeamRoleBackend("codex-live"); ok || backend != "" {
		t.Fatalf("expected normalizeTeamRoleBackend(codex-live) to reject, got (%q, %v)", backend, ok)
	}

	backendStr := "codex-live"
	hubSource := team.ModelSourceHubDispatch
	hubProvider := "hp-1"
	hubModel := "gpt-5.4"
	localProfile := "prof-1"
	target, apiErr := resolveBotSingleChatMutationTarget(state.BotCapabilitySettingsRecord{
		GatewayID:              "gw-1",
		NodeID:                 "node-remote-1",
		Backend:                agentproto.BackendCodex,
		RemoteModelSource:      team.ModelSourceHubDispatch,
		RemoteLocalProfileName: "stale-prof",
		RemoteHubProviderID:    "hp-1",
		RemoteHubModel:         "gpt-5.4",
	}, adminFeishuAppSingleChatConfigWriteRequest{
		Backend:                &backendStr,
		RemoteModelSource:      &hubSource,
		RemoteLocalProfileName: &localProfile,
		RemoteHubProviderID:    &hubProvider,
		RemoteHubModel:         &hubModel,
	})
	if apiErr != nil {
		t.Fatalf("resolveBotSingleChatMutationTarget returned unexpected error: %+v", apiErr)
	}
	if target.backend != agentproto.BackendCodexLive || target.remoteModelSource != team.ModelSourceNodeLocal {
		t.Fatalf("unexpected target: %+v", target)
	}
	if target.remoteLocalProfileName != "" || target.remoteHubProviderID != "" || target.remoteHubModel != "" {
		t.Fatalf("expected codex-live mutation target to clear profile/provider/model fields, got %+v", target)
	}

	app := New(":0", ":0", nil, agentproto.ServerIdentity{})
	rec := doAdminTeamRequest(app, http.MethodPut, "/api/admin/runtime-requirements/backends/codex-live", `{"binaryPath":"/usr/bin/codex"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "backend_invalid") {
		t.Fatalf("expected 400 backend_invalid when modifying codex-live binaryPath, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestCodexLiveRemoteThreadsPreserveLoaded(t *testing.T) {
	app := New(":0", ":0", nil, agentproto.ServerIdentity{})
	now := time.Now().UTC()
	app.remoteDataCache.putThreads("edge-1", agentproto.BackendCodexLive, []nodehub.CatalogThreadEntry{
		{
			ThreadID:   "thread-live-1",
			Name:       "Loaded Remote Thread",
			CWD:        "/workspace/demo",
			LastUsedAt: now,
			State:      "active",
			Loaded:     true,
		},
		{
			ThreadID:   "thread-cold-2",
			Name:       "Cold Remote Thread",
			CWD:        "/workspace/demo",
			LastUsedAt: now.Add(-time.Hour),
			State:      "notLoaded",
			Loaded:     false,
		},
	})
	provider := daemonRemoteWorkspaceCatalogProvider{app: app}
	entries := provider.ListRemoteThreads("edge-1", agentproto.BackendCodexLive)
	if len(entries) != 2 {
		t.Fatalf("ListRemoteThreads len = %d, want 2", len(entries))
	}
	if !entries[0].Thread.Loaded || entries[0].Thread.RuntimeStatus == nil || entries[0].Thread.RuntimeStatus.Type != agentproto.ThreadRuntimeStatusTypeActive {
		t.Fatalf("expected Loaded=true and Active RuntimeStatus preserved across remote cache, got %+v", entries[0])
	}
	if entries[1].Thread.Loaded || entries[1].Thread.RuntimeStatus == nil || entries[1].Thread.RuntimeStatus.Type != agentproto.ThreadRuntimeStatusTypeNotLoaded {
		t.Fatalf("expected NotLoaded RuntimeStatus on cold thread, got %+v", entries[1])
	}
}

func TestCodexLiveUnsubscribeDispatchesToTargetInstanceAfterDetach(t *testing.T) {
	app := New(":0", ":0", nil, agentproto.ServerIdentity{})
	var sent []struct {
		instanceID string
		kind       agentproto.CommandKind
		threadID   string
	}
	app.sendAgentCommand = func(instanceID string, command agentproto.Command) error {
		sent = append(sent, struct {
			instanceID string
			kind       agentproto.CommandKind
			threadID   string
		}{instanceID: instanceID, kind: command.Kind, threadID: command.Target.ThreadID})
		return nil
	}

	app.mu.Lock()
	app.handleUIEventsLocked(context.Background(), []eventcontract.Event{{
		Kind:             eventcontract.KindAgentCommand,
		SurfaceSessionID: "feishu:gw-detached:user:u1",
		TargetInstanceID: "inst-prev-live",
		Command: &agentproto.Command{
			Kind:   agentproto.CommandThreadUnsubscribe,
			Target: agentproto.Target{ThreadID: "thr-prev-1"},
		},
	}})
	app.mu.Unlock()

	if len(sent) != 1 || sent[0].instanceID != "inst-prev-live" || sent[0].kind != agentproto.CommandThreadUnsubscribe || sent[0].threadID != "thr-prev-1" {
		t.Fatalf("expected TargetInstanceID routing for unsubscribe after detach, got %+v", sent)
	}
}
