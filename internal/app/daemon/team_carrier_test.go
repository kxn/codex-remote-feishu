package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type recordingTeamCarrierHandler struct {
	mu          sync.Mutex
	hello       []string
	events      []string
	acks        []string
	disconnects []string
	lastConnID  uint64
}

func (h *recordingTeamCarrierHandler) OwnsInstance(instanceID string) bool {
	return strings.HasPrefix(strings.TrimSpace(instanceID), "team-")
}

func (h *recordingTeamCarrierHandler) OnCarrierHello(_ context.Context, meta relayws.ConnectionMeta, hello agentproto.Hello) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastConnID = meta.ConnectionID
	h.hello = append(h.hello, hello.Instance.InstanceID)
}

func (h *recordingTeamCarrierHandler) OnCarrierEvents(_ context.Context, _ relayws.ConnectionMeta, instanceID string, events []agentproto.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for range events {
		h.events = append(h.events, instanceID)
	}
}

func (h *recordingTeamCarrierHandler) OnCarrierCommandAck(_ context.Context, _ relayws.ConnectionMeta, instanceID string, ack agentproto.CommandAck) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.acks = append(h.acks, instanceID+":"+ack.CommandID)
}

func (h *recordingTeamCarrierHandler) OnCarrierDisconnect(_ context.Context, _ relayws.ConnectionMeta, instanceID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disconnects = append(h.disconnects, instanceID)
}

func (h *recordingTeamCarrierHandler) snapshot() (hello, events, acks, disconnects []string, lastConn uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.hello...), append([]string(nil), h.events...),
		append([]string(nil), h.acks...), append([]string(nil), h.disconnects...), h.lastConnID
}

func TestTeamCarrierIsolationOverRelayWSAndPrivateCoexistence(t *testing.T) {
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	handler := &recordingTeamCarrierHandler{}
	app.SetTeamCarrierHandler(handler)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.startIngressPump(ctx, nil)
	defer app.stopIngressPump()

	wsSrv := httptest.NewServer(app.relayServer.Handler)
	defer wsSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http") + "/ws/agent"

	cmdSeen := make(chan string, 1)
	client := relayws.NewClient(wsURL, agentproto.Hello{
		Instance: agentproto.InstanceHello{
			InstanceID:    "team-proj1-eng",
			Backend:       agentproto.BackendCodex,
			PID:           4242,
			WorkspaceRoot: evalSymlinkForTest(t, t.TempDir()),
		},
	}, relayws.ClientCallbacks{
		OnCommand: func(_ context.Context, cmd agentproto.Command) error {
			cmdSeen <- cmd.CommandID
			return nil
		},
	})
	clientCtx, clientCancel := context.WithCancel(ctx)
	defer clientCancel()
	go func() { _ = client.Run(clientCtx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		hello, _, _, _, _ := handler.snapshot()
		if len(hello) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	hello, _, _, _, connID := handler.snapshot()
	if len(hello) != 1 || hello[0] != "team-proj1-eng" || connID == 0 {
		t.Fatalf("team hello not routed exclusively: hello=%v connID=%d", hello, connID)
	}

	if err := app.SendCarrierCommand("team-proj1-eng", agentproto.Command{
		CommandID: "cmd-team-1",
		Kind:      agentproto.CommandTurnInterrupt,
	}); err != nil {
		t.Fatalf("SendCarrierCommand failed: %v", err)
	}
	select {
	case got := <-cmdSeen:
		if got != "cmd-team-1" {
			t.Fatalf("cmdSeen = %q, want cmd-team-1", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for team carrier command")
	}

	app.enqueueEvents(ctx, relayws.ConnectionMeta{ConnectionID: connID}, "team-proj1-eng", []agentproto.Event{{
		Kind:     agentproto.EventTurnCompleted,
		ThreadID: "t1",
		TurnID:   "turn1",
		Status:   "completed",
	}})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, _, acks, _, _ := handler.snapshot()
		if len(acks) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Route an ordinary private instance through the same daemon.
	app.enqueueHello(ctx, relayws.ConnectionMeta{ConnectionID: 999}, agentproto.Hello{
		Instance: agentproto.InstanceHello{
			InstanceID:    "inst-p2p-1",
			Backend:       agentproto.BackendCodex,
			PID:           5151,
			WorkspaceRoot: evalSymlinkForTest(t, t.TempDir()),
		},
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		app.mu.Lock()
		inst := app.service.Instance("inst-p2p-1")
		teamInst := app.service.Instance("team-proj1-eng")
		app.mu.Unlock()
		if teamInst != nil {
			t.Fatalf("team carrier leaked into single-chat orchestrator.Service: %+v", teamInst)
		}
		if inst != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	app.mu.Lock()
	if app.service.Instance("inst-p2p-1") == nil {
		app.mu.Unlock()
		t.Fatal("private carrier did not materialize on orchestrator.Service")
	}
	if app.service.Instance("team-proj1-eng") != nil {
		app.mu.Unlock()
		t.Fatal("team carrier appeared in orchestrator.Service")
	}
	app.mu.Unlock()

	clientCancel()
	_ = app.CloseCarrierConnection("team-proj1-eng", connID)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, _, _, disconnects, _ := handler.snapshot()
		if len(disconnects) >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	hello, events, acks, disconnects, _ := handler.snapshot()
	if len(hello) != 1 || len(events) != 1 || len(acks) != 1 || len(disconnects) == 0 || disconnects[0] != "team-proj1-eng" {
		t.Fatalf("unexpected team handler calls: hello=%v events=%v acks=%v disconnects=%v", hello, events, acks, disconnects)
	}
}

func TestDaemonMountsTeamToolHTTPWithoutAffectingAdminOrHealthz(t *testing.T) {
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})

	// 503 before team handler installed
	rec := httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/team/v1/msg/send", strings.NewReader(`{}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when team tool handler unset, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Custom team tool handler mounted cleanly
	app.SetTeamToolHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "path": r.URL.Path, "method": r.Method})
	}))

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/team/v1/msg/send"},
		{http.MethodGet, "/api/team/v1/memory/list?scope=project"},
	} {
		rec = httptest.NewRecorder()
		app.apiServer.Handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
			t.Fatalf("%s %s = %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// /healthz and /api/admin/config remain unaffected
	recHealth := httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recHealth.Code != http.StatusOK {
		t.Fatalf("/healthz = %d", recHealth.Code)
	}
	recAdmin := httptest.NewRecorder()
	app.apiServer.Handler.ServeHTTP(recAdmin, httptest.NewRequest(http.MethodGet, "/api/admin/config", nil))
	if recAdmin.Code == http.StatusNotFound || strings.Contains(recAdmin.Body.String(), "/api/admin/config") {
		t.Fatalf("unexpected /api/admin/config routing: %d %s", recAdmin.Code, recAdmin.Body.String())
	}
}
