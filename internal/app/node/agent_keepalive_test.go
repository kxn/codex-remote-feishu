package node

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestAgentKeepaliveSlowDiscoveryDoesNotBlockHeartbeats(t *testing.T) {
	upgrader := websocket.Upgrader{}
	heartbeatCh := make(chan struct{}, 8)
	var refreshCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		for {
			var env nodehub.Envelope
			if err := ws.ReadJSON(&env); err != nil {
				return
			}
			switch env.Method {
			case nodehub.MethodNodeRegister:
				resp, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, env.ID, env.Method, "node-hb", map[string]any{"ok": true}, nil)
				_ = ws.WriteJSON(resp)
			case nodehub.MethodNodeHeartbeat:
				select {
				case heartbeatCh <- struct{}{}:
				default:
				}
				resp, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, env.ID, env.Method, "node-hb", map[string]any{"status": "ok"}, nil)
				_ = ws.WriteJSON(resp)
			}
		}
	}))
	defer srv.Close()

	cfg := NodeConfig{
		NodeID:               "node-hb",
		HubBaseURL:           srv.URL,
		NodeSecret:           "secret",
		StateDir:             t.TempDir(),
		WorkspaceRootDir:     t.TempDir(),
		HeartbeatIntervalSec: 1,
	}
	agent := NewAgent(cfg, "test")
	agent.capRefreshInterval = 50 * time.Millisecond
	agent.discoverFn = func(ctx context.Context, nodeID, agentVersion string, opts DiscoverOptions) team.NodeCapabilitySummary {
		if opts.ForceProbe {
			return team.NodeCapabilitySummary{NodeID: nodeID, AgentVersion: agentVersion}
		}
		// Simulate a slow background probe that exceeds the heartbeat interval.
		refreshCalls.Add(1)
		timer := time.NewTimer(600 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		return team.NodeCapabilitySummary{NodeID: nodeID, AgentVersion: agentVersion}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- agent.connectAndServeOnce(ctx)
	}()

	// Even with a 600ms blocked discovery probe, at least two 1s heartbeats must arrive on schedule.
	for i := 0; i < 2; i++ {
		select {
		case <-heartbeatCh:
		case <-time.After(2500 * time.Millisecond):
			t.Fatalf("timed out waiting for heartbeat #%d while discovery was slow", i+1)
		}
	}
	if refreshCalls.Load() == 0 {
		t.Fatalf("expected background capability refresh to run")
	}
	cancel()
	<-done
}

func TestAgentHeartbeatWriteFailureCancelsConnectionAndResetsBackoff(t *testing.T) {
	upgrader := websocket.Upgrader{}
	var connCount atomic.Int32
	reconnectedCh := make(chan struct{}, 2)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		n := connCount.Add(1)
		if n >= 2 {
			select {
			case reconnectedCh <- struct{}{}:
			default:
			}
		}
		for {
			var env nodehub.Envelope
			if err := ws.ReadJSON(&env); err != nil {
				return
			}
			if env.Method == nodehub.MethodNodeRegister {
				resp, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, env.ID, env.Method, "node-recon", map[string]any{"ok": true}, nil)
				_ = ws.WriteJSON(resp)
				// Force an abrupt transport drop after registration ack to exercise Run backoff reset & reconnect.
				if n == 1 {
					return
				}
			}
		}
	}))
	defer srv.Close()

	cfg := NodeConfig{
		NodeID:               "node-recon",
		HubBaseURL:           srv.URL,
		NodeSecret:           "secret",
		StateDir:             t.TempDir(),
		WorkspaceRootDir:     t.TempDir(),
		HeartbeatIntervalSec: 1,
	}
	agent := NewAgent(cfg, "test")
	agent.discoverFn = func(_ context.Context, nodeID, agentVersion string, _ DiscoverOptions) team.NodeCapabilitySummary {
		return team.NodeCapabilitySummary{NodeID: nodeID, AgentVersion: agentVersion}
	}

	// Simulate prior disconnect by directly calling Run after server returns on first connect:
	// healthy registration resets backoff to 1s so second connect succeeds quickly.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() {
		runDone <- agent.Run(ctx)
	}()

	select {
	case <-reconnectedCh:
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for Run reconnect after healthy connection drop (conns=%d)", connCount.Load())
	}

	// Verify heartbeatLoop calls cancelConn when writeJSON fails on a closed conn.
	canceled := false
	deadServerConn, _, dialErr := websocket.DefaultDialer.Dial("ws"+srv.URL[4:], nil)
	if dialErr != nil {
		t.Fatalf("dial helper: %v", dialErr)
	}
	_ = deadServerConn.Close()
	hbCtx, hbCancel := context.WithCancel(context.Background())
	go agent.heartbeatLoop(hbCtx, func() { canceled = true; hbCancel() }, deadServerConn, 20*time.Millisecond, func() team.NodeCapabilitySummary {
		return team.NodeCapabilitySummary{NodeID: "node-recon"}
	})
	select {
	case <-hbCtx.Done():
	case <-time.After(time.Second):
		t.Fatalf("expected heartbeatLoop to cancel connection context when writeJSON fails")
	}
	if !canceled {
		t.Fatalf("expected cancelConn callback to be invoked")
	}

	cancel()
	<-runDone
}
