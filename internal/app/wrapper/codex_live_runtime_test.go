package wrapper

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/codexdaemon"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

type captureNativeSink struct {
	mu     sync.Mutex
	events []agentproto.Event
	notify chan struct{}
}

func newCaptureNativeSink() *captureNativeSink {
	return &captureNativeSink{notify: make(chan struct{}, 32)}
}

func (s *captureNativeSink) SendEvents(events []agentproto.Event) error {
	s.mu.Lock()
	s.events = append(s.events, events...)
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
	return nil
}

func (s *captureNativeSink) waitFor(t *testing.T, timeout time.Duration, pred func([]agentproto.Event) bool) []agentproto.Event {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		snap := append([]agentproto.Event(nil), s.events...)
		s.mu.Unlock()
		if pred(snap) {
			return snap
		}
		select {
		case <-s.notify:
		case <-deadline.C:
			t.Fatalf("timed out waiting for event predicate; seen=%d", len(snap))
		}
	}
}

func TestCodexLiveNativeSessionRoundTrip(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "codex-live.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	unsubCh := make(chan struct{}, 1)
	upgrader := websocket.Upgrader{}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = ws.Close() }()
			for {
				_, raw, err := ws.ReadMessage()
				if err != nil {
					return
				}
				var msg map[string]any
				if err := json.Unmarshal(raw, &msg); err != nil {
					continue
				}
				method, _ := msg["method"].(string)
				id := msg["id"]
				switch method {
				case "initialize":
					resp, _ := json.Marshal(map[string]any{
						"id":     id,
						"result": map[string]any{"userAgent": "mock-codex-live"},
					})
					_ = ws.WriteMessage(websocket.TextMessage, resp)
				case "initialized":
				case "thread/resume":
					resp, _ := json.Marshal(map[string]any{
						"id": id,
						"result": map[string]any{
							"cwd":             "/tmp/live-proj",
							"model":           "gpt-5.4",
							"modelProvider":   "openai",
							"reasoningEffort": "high",
							"approvalPolicy":  "on-request",
							"thread":          map[string]any{"id": "thr-live-1"},
						},
					})
					_ = ws.WriteMessage(websocket.TextMessage, resp)
					// Simulate an external turn initiated by another desktop client.
					for _, notif := range []map[string]any{
						{
							"method": "turn/started",
							"params": map[string]any{"threadId": "thr-live-1", "turn": map[string]any{"id": "turn-ext-1"}},
						},
						{
							"method": "item/completed",
							"params": map[string]any{
								"threadId": "thr-live-1",
								"turnId":   "turn-ext-1",
								"item": map[string]any{
									"id":      "item-u1",
									"type":    "userMessage",
									"content": []map[string]any{{"type": "text", "text": "hello from desktop"}},
								},
							},
						},
						{
							"method": "item/completed",
							"params": map[string]any{
								"threadId": "thr-live-1",
								"turnId":   "turn-ext-1",
								"item":     map[string]any{"id": "item-a1", "type": "agentMessage", "text": "hi desktop"},
							},
						},
						{
							"method": "turn/completed",
							"params": map[string]any{"threadId": "thr-live-1", "turn": map[string]any{"id": "turn-ext-1", "status": "completed"}},
						},
					} {
						b, _ := json.Marshal(notif)
						_ = ws.WriteMessage(websocket.TextMessage, b)
					}
				case "turn/start":
					resp, _ := json.Marshal(map[string]any{
						"id":     id,
						"result": map[string]any{"turn": map[string]any{"id": "turn-feishu-1"}},
					})
					_ = ws.WriteMessage(websocket.TextMessage, resp)
					for _, notif := range []map[string]any{
						{
							"method": "turn/started",
							"params": map[string]any{"threadId": "thr-live-1", "turn": map[string]any{"id": "turn-feishu-1"}},
						},
						{
							"method": "item/completed",
							"params": map[string]any{
								"threadId": "thr-live-1",
								"turnId":   "turn-feishu-1",
								"item":     map[string]any{"id": "item-a2", "type": "agentMessage", "text": "hi feishu"},
							},
						},
						{
							"method": "turn/completed",
							"params": map[string]any{"threadId": "thr-live-1", "turn": map[string]any{"id": "turn-feishu-1", "status": "completed"}},
						},
					} {
						b, _ := json.Marshal(notif)
						_ = ws.WriteMessage(websocket.TextMessage, b)
					}
				case "thread/unsubscribe":
					resp, _ := json.Marshal(map[string]any{"id": id, "result": map[string]any{"status": "unsubscribed"}})
					_ = ws.WriteMessage(websocket.TextMessage, resp)
					select {
					case unsubCh <- struct{}{}:
					default:
					}
				}
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	workDir := t.TempDir()
	sink := newCaptureNativeSink()
	cfg := Config{
		InstanceID:    "inst-live-1",
		WorkspaceRoot: workDir,
		WorkspaceKey:  workDir,
		Backend:       agentproto.BackendCodexLive,
		Source:        "headless",
		Args:          []string{"codex-live"},
		ChildEnv:      []string{codexdaemon.SocketOverrideEnv + "=" + sock},
		RuntimePaths:  relayruntime.Paths{StateDir: t.TempDir()},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sess, err := StartNativeSession(ctx, cfg, NativeSessionOptions{Events: sink})
	if err != nil {
		t.Fatalf("StartNativeSession(codex-live): %v", err)
	}
	defer func() {
		closeCtx, cCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cCancel()
		_ = sess.Close(closeCtx)
	}()

	if err := sess.Send(ctx, agentproto.Command{
		CommandID: "cmd-sub",
		Kind:      agentproto.CommandThreadSubscribe,
		Target:    agentproto.Target{ThreadID: "thr-live-1", CWD: "/tmp/live-proj"},
	}); err != nil {
		t.Fatalf("SendCommand(subscribe): %v", err)
	}

	events := sink.waitFor(t, 3*time.Second, func(evs []agentproto.Event) bool {
		for _, ev := range evs {
			if ev.Kind == agentproto.EventTurnCompleted && ev.TurnID == "turn-ext-1" {
				return true
			}
		}
		return false
	})
	var sawUserEcho, sawLocalTurn bool
	for _, ev := range events {
		if ev.Kind == agentproto.EventItemCompleted && ev.ItemKind == "user_message" && ev.Metadata["text"] == "hello from desktop" {
			sawUserEcho = true
		}
		if ev.Kind == agentproto.EventTurnStarted && ev.TurnID == "turn-ext-1" && ev.Initiator.Kind == agentproto.InitiatorLocalUI {
			sawLocalTurn = true
		}
	}
	if !sawUserEcho || !sawLocalTurn {
		t.Fatalf("missing external turn echo/classification: sawUserEcho=%v sawLocalTurn=%v events=%+v", sawUserEcho, sawLocalTurn, events)
	}

	if err := sess.Send(ctx, agentproto.Command{
		CommandID: "cmd-prompt",
		Kind:      agentproto.CommandPromptSend,
		Origin:    agentproto.Origin{Surface: "feishu:gw:user:u1"},
		Target:    agentproto.Target{ThreadID: "thr-live-1", CWD: "/tmp/live-proj"},
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "ping"}}},
	}); err != nil {
		t.Fatalf("SendCommand(prompt): %v", err)
	}
	sink.waitFor(t, 3*time.Second, func(evs []agentproto.Event) bool {
		for _, ev := range evs {
			if ev.Kind == agentproto.EventTurnCompleted && ev.TurnID == "turn-feishu-1" && ev.Initiator.Kind == agentproto.InitiatorRemoteSurface {
				return true
			}
		}
		return false
	})

	closeCtx, cCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cCancel()
	if err := sess.Close(closeCtx); err != nil && !strings.Contains(err.Error(), "context") {
		t.Fatalf("sess.Close: %v", err)
	}

	select {
	case <-unsubCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected thread/unsubscribe to be sent on session close")
	}

	// Verify translator-tracked threads (e.g. from /new turn) are also unsubscribed on Cleanup()
	// even when activeThread on the runtime was unset or switched.
	rt := newCodexLiveBackendRuntime(Config{InstanceID: "inst-unsub-all"})
	gotUnsubCh := make(chan string, 4)
	ln2, err := net.Listen("unix", filepath.Join(t.TempDir(), "u2.sock"))
	if err != nil {
		t.Fatalf("listen u2: %v", err)
	}
	t.Cleanup(func() { _ = ln2.Close() })
	srv2 := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = ws.Close() }()
			for {
				_, raw, err := ws.ReadMessage()
				if err != nil {
					return
				}
				var msg map[string]any
				if json.Unmarshal(raw, &msg) == nil && msg["method"] == "thread/unsubscribe" {
					if params, ok := msg["params"].(map[string]any); ok {
						if tid, _ := params["threadId"].(string); tid != "" {
							gotUnsubCh <- tid
						}
					}
				}
			}
		}),
	}
	go func() { _ = srv2.Serve(ln2) }()
	t.Cleanup(func() { _ = srv2.Close() })

	conn2, err := codexdaemon.Dial(context.Background(), codexdaemon.DaemonInfo{Running: true, SocketPath: ln2.Addr().String()}, nil)
	if err != nil {
		t.Fatalf("dial u2: %v", err)
	}
	rt.conn = conn2
	subRes, err := rt.TranslateCommand(agentproto.Command{
		Kind:   agentproto.CommandThreadSubscribe,
		Target: agentproto.Target{ThreadID: "thr-b", CWD: "/tmp/ws"},
	})
	if err != nil || len(subRes.Phases) == 0 || len(subRes.Phases[0].OutboundToChild) == 0 {
		t.Fatalf("TranslateCommand subscribe thr-b failed: %v", err)
	}
	var sentSub map[string]any
	if err := json.Unmarshal(subRes.Phases[0].OutboundToChild[0], &sentSub); err != nil {
		t.Fatal(err)
	}
	subReqID, _ := sentSub["id"].(string)
	respPayload, _ := json.Marshal(map[string]any{
		"id": subReqID,
		"result": map[string]any{
			"cwd":    "/tmp/ws",
			"thread": map[string]any{"id": "thr-b"},
		},
	})
	_, _ = rt.ObserveServer(respPayload)
	rt.activeThread = ""
	rt.Cleanup()

	select {
	case tid := <-gotUnsubCh:
		if tid != "thr-b" {
			t.Fatalf("expected Cleanup() to unsubscribe thr-b, got %q", tid)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected Cleanup() to unsubscribe translator-tracked threads")
	}
}
