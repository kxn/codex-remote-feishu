package nodehub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestConnectionReplacementSnapshotsOnlyItsUnfinishedRuns(t *testing.T) {
	r := NewRegistry(nil)
	ctx := context.Background()
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := upgrader.Upgrade(w, req, nil)
		if err == nil {
			r.ServeWSConn(ctx, "edge", conn)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(r.CloseAll)
	connect := func(previous *nodeConn) (*websocket.Conn, *nodeConn) {
		t.Helper()
		client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			r.mu.RLock()
			current := r.conns["edge"]
			r.mu.RUnlock()
			if current != nil && current != previous {
				return client, current
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("connection did not register")
		return nil, nil
	}
	dispatch := func(client *websocket.Conn, runID string) {
		t.Helper()
		done := make(chan error, 1)
		callCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		go func() { done <- r.Call(callCtx, "edge", MethodRunStart, &team.RunDispatchRequest{RunID: runID}, nil) }()
		_ = client.SetReadDeadline(time.Now().Add(time.Second))
		var req Envelope
		if err := client.ReadJSON(&req); err != nil {
			t.Fatal(err)
		}
		reply, _ := NewEnvelope(EnvelopeResp, req.ID, req.Method, "edge", map[string]bool{"ok": true}, nil)
		if err := client.WriteJSON(reply); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	offline := make(chan []string, 4)
	r.SetNodeLifecycleHooks(nil, func(nodeID string, runs []string) {
		// Re-entering the registry must not deadlock: hooks cannot hold its lock.
		_ = r.IsOnline(nodeID)
		offline <- runs
	})
	stream := make(chan team.RunStreamEvent, 4)
	r.SetRunStreamHandler(func(_ string, ev team.RunStreamEvent) { stream <- ev })
	firstClient, firstConn := connect(nil)
	dispatch(firstClient, "already-finished")
	finished, _ := NewEnvelope(EnvelopeEvent, "", MethodRunStream, "edge", team.RunStreamEvent{RunID: "already-finished", Kind: "exit"}, nil)
	if err := firstClient.WriteJSON(finished); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stream:
	case <-time.After(time.Second):
		t.Fatal("missing terminal event")
	}
	dispatch(firstClient, "old-active")
	secondClient, secondConn := connect(firstConn)
	select {
	case runs := <-offline:
		if !reflect.DeepEqual(runs, []string{"old-active"}) {
			t.Fatalf("replacement offline snapshot = %v", runs)
		}
	case <-time.After(time.Second):
		t.Fatal("replacement must settle the old connection's active run")
	}
	dispatch(secondClient, "new-active")
	stale, _ := NewEnvelope(EnvelopeEvent, "", MethodRunStream, "edge", team.RunStreamEvent{RunID: "old-active", Kind: "exit"}, nil)
	r.handleInboundEnvelope(ctx, firstConn, stale)
	select {
	case ev := <-stream:
		t.Fatalf("stale connection event reached runtime: %+v", ev)
	default:
	}
	current, _ := NewEnvelope(EnvelopeEvent, "", MethodRunStream, "edge", team.RunStreamEvent{RunID: "new-active", Kind: "phase", Text: "running"}, nil)
	r.handleInboundEnvelope(ctx, secondConn, current)
	if ev := <-stream; ev.RunID != "new-active" {
		t.Fatal(ev)
	}
	r.Disconnect("edge")
	select {
	case runs := <-offline:
		if !reflect.DeepEqual(runs, []string{"new-active"}) {
			t.Fatalf("new connection's offline snapshot = %v", runs)
		}
	case <-time.After(time.Second):
		t.Fatal("missing new connection offline event")
	}
}
