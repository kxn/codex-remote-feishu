package codexdaemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestProbeParsesRunningDaemonAndOverride(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "control.sock")
	if err := os.WriteFile(sock, []byte{}, 0o600); err != nil {
		t.Fatalf("write dummy sock: %v", err)
	}

	orig := runDaemonCommand
	t.Cleanup(func() { runDaemonCommand = orig })
	runDaemonCommand = func(_ context.Context, binary string, _ []string, args ...string) ([]byte, []byte, error) {
		if len(args) != 3 || args[0] != "app-server" || args[1] != "daemon" || args[2] != "version" {
			t.Fatalf("unexpected args: %v", args)
		}
		payload, _ := json.Marshal(DaemonInfo{
			Status:           "running",
			Backend:          "pid",
			SocketPath:       sock,
			CLIVersion:       "0.177.3",
			AppServerVersion: "0.177.3",
		})
		return payload, nil, nil
	}

	info, err := Probe(context.Background(), "codex", nil)
	if err != nil {
		t.Fatalf("Probe failed: %v", err)
	}
	if !info.Running || info.SocketPath != sock || info.AppServerVersion != "0.177.3" {
		t.Fatalf("unexpected info: %+v", info)
	}

	overrideInfo, err := Probe(context.Background(), "codex", []string{SocketOverrideEnv + "=" + sock})
	if err != nil {
		t.Fatalf("Probe with override failed: %v", err)
	}
	if !overrideInfo.Running || overrideInfo.SocketPath != sock {
		t.Fatalf("unexpected override info: %+v", overrideInfo)
	}
}

func TestProbeStoppedAndLegacyErrors(t *testing.T) {
	orig := runDaemonCommand
	t.Cleanup(func() { runDaemonCommand = orig })

	runDaemonCommand = func(context.Context, string, []string, ...string) ([]byte, []byte, error) {
		return []byte(`{"status":"stopped"}`), nil, nil
	}
	info, err := Probe(context.Background(), "codex", nil)
	if err == nil || info.Running {
		t.Fatalf("expected stopped daemon error, got info=%+v err=%v", info, err)
	}

	runDaemonCommand = func(context.Context, string, []string, ...string) ([]byte, []byte, error) {
		return nil, []byte("error: unrecognized subcommand 'daemon'"), fmt.Errorf("exit 2")
	}
	info, err = Probe(context.Background(), "codex", nil)
	if err == nil || !strings.Contains(info.Reason, "不支持") {
		t.Fatalf("expected legacy unsupported reason, got info=%+v err=%v", info, err)
	}
}

func TestDialAndLiveCatalogIncludeLoadedZeroTurnAndSortLoadedFirst(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "codex-live-test.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	upgrader := websocket.Upgrader{}
	var mu sync.Mutex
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
				var req struct {
					ID     any            `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if err := json.Unmarshal(raw, &req); err != nil {
					continue
				}
				var res any
				switch req.Method {
				case "initialize":
					res = map[string]any{"userAgent": "mock-codex"}
				case "initialized":
					continue
				case "thread/loaded/list":
					res = map[string]any{"data": []string{"t-zero", "t-loaded"}}
				case "thread/list":
					res = map[string]any{
						"data": []map[string]any{
							{
								"id":        "t-history",
								"cwd":       "/tmp/proj-history",
								"preview":   "older history",
								"updatedAt": 2000,
								"status":    map[string]any{"type": "notLoaded"},
							},
							{
								"id":        "t-loaded",
								"cwd":       "/tmp/proj-loaded",
								"name":      "Active Desktop Chat",
								"updatedAt": 1000,
								"status":    map[string]any{"type": "idle"},
							},
						},
					}
				case "thread/read":
					tid, _ := req.Params["threadId"].(string)
					mu.Lock()
					res = map[string]any{
						"thread": map[string]any{
							"id":        tid,
							"cwd":       "/tmp/proj-zero",
							"preview":   "",
							"createdAt": 1500,
							"status":    map[string]any{"type": "idle"},
						},
					}
					mu.Unlock()
				default:
					res = map[string]any{}
				}
				resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
				_ = ws.WriteMessage(websocket.TextMessage, resp)
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	cat := NewLiveCatalog(func() (string, []string) {
		return "codex", []string{SocketOverrideEnv + "=" + sock}
	}, nil, nil)
	now := time.Unix(5000, 0).UTC()
	cat.nowOverride = func() time.Time { return now }

	threads, err := cat.RecentThreads(10)
	if err != nil {
		t.Fatalf("RecentThreads failed: %v", err)
	}
	if len(threads) != 3 {
		t.Fatalf("expected 3 threads (including 0-turn loaded), got %d: %+v", len(threads), threads)
	}
	// Loaded threads must sort ahead of notLoaded t-history even if t-history has newer updatedAt.
	if !threads[0].Loaded || !threads[1].Loaded || threads[2].Loaded {
		t.Fatalf("expected loaded threads sorted first, got: %+v", threads)
	}
	if threads[0].ThreadID != "t-zero" || threads[1].ThreadID != "t-loaded" || threads[2].ThreadID != "t-history" {
		t.Fatalf("unexpected thread order: %s, %s, %s", threads[0].ThreadID, threads[1].ThreadID, threads[2].ThreadID)
	}

	workspaces, err := cat.RecentWorkspaces(10)
	if err != nil {
		t.Fatalf("RecentWorkspaces failed: %v", err)
	}
	if !workspaces["/tmp/proj-loaded"].Equal(now) || !workspaces["/tmp/proj-zero"].Equal(now) {
		t.Fatalf("expected loaded workspaces boosted to now=%v, got %+v", now, workspaces)
	}

	// Verify LineBridge round-trip.
	info, err := Probe(context.Background(), "codex", []string{SocketOverrideEnv + "=" + sock})
	if err != nil {
		t.Fatalf("Probe override: %v", err)
	}
	conn, err := Dial(context.Background(), info, nil)
	if err != nil {
		t.Fatalf("Dial override: %v", err)
	}
	bridge := conn.NewLineBridge()
	if _, err := bridge.Stdin.Write([]byte(`{"jsonrpc":"2.0","id":"1","method":"initialize","params":{}}` + "\n")); err != nil {
		t.Fatalf("bridge write: %v", err)
	}
	buf := make([]byte, 1024)
	n, err := bridge.Stdout.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "mock-codex") {
		t.Fatalf("bridge read: n=%d err=%v payload=%q", n, err, string(buf[:n]))
	}
	_ = conn.Close()
	<-bridge.Exited

	var _ state.ThreadRecord = threads[0]
}

type stubFallbackCatalog struct {
	recent []state.ThreadRecord
	byID   map[string]state.ThreadRecord
}

func (s *stubFallbackCatalog) RecentWorkspaces(limit int) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for _, rec := range s.recent {
		if rec.WorkspaceKey != "" {
			out[rec.WorkspaceKey] = rec.LastUsedAt
		}
	}
	return out, nil
}

func (s *stubFallbackCatalog) RecentThreads(limit int) ([]state.ThreadRecord, error) {
	if limit > 0 && len(s.recent) > limit {
		return append([]state.ThreadRecord(nil), s.recent[:limit]...), nil
	}
	return append([]state.ThreadRecord(nil), s.recent...), nil
}

func (s *stubFallbackCatalog) ThreadByID(threadID string) (*state.ThreadRecord, error) {
	rec, ok := s.byID[threadID]
	if !ok {
		return nil, nil
	}
	copyRec := rec
	return &copyRec, nil
}

func TestLiveCatalogPaginationFiltersHiddenAndMergesFallback(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "live-paginated.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var mu sync.Mutex
	var listParams []map[string]any
	upgrader := websocket.Upgrader{}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer ws.Close()
			for {
				_, raw, err := ws.ReadMessage()
				if err != nil {
					return
				}
				var req struct {
					ID     any            `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if err := json.Unmarshal(raw, &req); err != nil {
					continue
				}
				if req.ID == nil {
					continue
				}
				var res any
				switch req.Method {
				case "initialize":
					res = map[string]any{"userAgent": "mock-codex/0.177.3"}
				case "thread/loaded/list":
					res = map[string]any{
						"data": []string{
							"t-loaded-non-openai",
							"t-subagent-parent",
							"t-subagent-source",
							"t-empty-ephemeral",
							"t-needs-fallback",
						},
					}
				case "thread/list":
					mu.Lock()
					listParams = append(listParams, req.Params)
					mu.Unlock()
					cursor, _ := req.Params["cursor"].(string)
					if cursor == "" {
						res = map[string]any{
							"data": []map[string]any{
								{
									"id":            "t-loaded-non-openai",
									"cwd":           "/tmp/iptv-gateway",
									"modelProvider": "codex_remote_profile_abc",
									"name":          "IPTV EPG Fix",
									"updatedAt":     3000,
									"status":        map[string]any{"type": "idle"},
								},
								{
									"id":             "t-subagent-parent",
									"parentThreadId": "t-loaded-non-openai",
									"cwd":            "/tmp/iptv-gateway",
									"updatedAt":      3100,
									"status":         map[string]any{"type": "idle"},
								},
							},
							"nextCursor": "page-2",
						}
					} else {
						res = map[string]any{
							"data": []map[string]any{
								{
									"id":        "t-page2",
									"cwd":       "/tmp/other",
									"preview":   "page 2 item",
									"updatedAt": 2500,
									"status":    map[string]any{"type": "notLoaded"},
								},
							},
							"nextCursor": "",
						}
					}
				case "thread/read":
					tid, _ := req.Params["threadId"].(string)
					switch tid {
					case "t-subagent-source":
						res = map[string]any{"thread": map[string]any{
							"id":     tid,
							"cwd":    "/tmp/fschannel",
							"source": map[string]any{"subagent": map[string]any{"depth": 1}},
							"status": map[string]any{"type": "idle"},
						}}
					case "t-empty-ephemeral":
						res = map[string]any{"thread": map[string]any{
							"id":        tid,
							"cwd":       "/tmp/fschannel",
							"ephemeral": true,
							"status":    map[string]any{"type": "idle"},
						}}
					case "t-needs-fallback":
						res = map[string]any{"thread": map[string]any{
							"id":        tid,
							"cwd":       "/tmp/fschannel",
							"createdAt": 1200,
							"status":    map[string]any{"type": "idle"},
						}}
					default:
						res = map[string]any{"thread": map[string]any{"id": tid}}
					}
				default:
					res = map[string]any{}
				}
				resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
				_ = ws.WriteMessage(websocket.TextMessage, resp)
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	fallback := &stubFallbackCatalog{
		recent: []state.ThreadRecord{
			{
				ThreadID:      "t-sqlite-only",
				Name:          "SQLite Older Thread",
				Preview:       "old prompt",
				WorkspaceKey:  "/tmp/sqlite-repo",
				CWD:           "/tmp/sqlite-repo",
				ExplicitModel: "gpt-5.4",
				LastUsedAt:    time.Unix(1800, 0).UTC(),
				PersistedName: "SQLite Older Thread",
			},
			{
				ThreadID:     "t-subagent-parent",
				Name:         "Subagent Should Stay Hidden",
				WorkspaceKey: "/tmp/iptv-gateway",
				CWD:          "/tmp/iptv-gateway",
				LastUsedAt:   time.Unix(3200, 0).UTC(),
			},
			{
				ThreadID:     "t-subagent-source",
				Name:         "Subagent Source Should Stay Hidden",
				WorkspaceKey: "/tmp/fschannel",
				CWD:          "/tmp/fschannel",
				LastUsedAt:   time.Unix(3300, 0).UTC(),
			},
		},
		byID: map[string]state.ThreadRecord{
			"t-needs-fallback": {
				ThreadID:     "t-needs-fallback",
				Name:         "Hydrated Title",
				Preview:      "Hydrated Preview",
				WorkspaceKey: "/tmp/fschannel",
				CWD:          "/tmp/fschannel",
				LastUsedAt:   time.Unix(2900, 0).UTC(),
			},
		},
	}

	cat := NewLiveCatalog(func() (string, []string) {
		return "codex", []string{SocketOverrideEnv + "=" + sock}
	}, fallback, nil)

	threads, err := cat.RecentThreads(50)
	if err != nil {
		t.Fatalf("RecentThreads failed: %v", err)
	}

	mu.Lock()
	if len(listParams) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 thread/list pages, got %d", len(listParams))
	}
	for i, p := range listParams {
		if p["sortKey"] != "updated_at" || p["archived"] != false {
			mu.Unlock()
			t.Fatalf("page %d missing sortKey/archived: %#v", i, p)
		}
		if mp, ok := p["modelProviders"].([]any); !ok || len(mp) != 0 {
			mu.Unlock()
			t.Fatalf("page %d must pass empty modelProviders slice to include all providers: %#v", i, p)
		}
		if sk, ok := p["sourceKinds"].([]any); !ok || len(sk) != 0 {
			mu.Unlock()
			t.Fatalf("page %d must pass empty sourceKinds slice: %#v", i, p)
		}
	}
	mu.Unlock()

	got := map[string]state.ThreadRecord{}
	for _, th := range threads {
		got[th.ThreadID] = th
	}
	for _, hidden := range []string{"t-subagent-parent", "t-subagent-source", "t-empty-ephemeral"} {
		if _, ok := got[hidden]; ok {
			t.Fatalf("expected hidden thread %s to be excluded, got %+v", hidden, got[hidden])
		}
	}
	if th, ok := got["t-loaded-non-openai"]; !ok || !th.Loaded {
		t.Fatalf("expected loaded non-openai thread included and marked Loaded: %+v", th)
	}
	if _, ok := got["t-page2"]; !ok {
		t.Fatalf("expected page 2 thread included, got keys=%v", got)
	}
	if th, ok := got["t-needs-fallback"]; !ok || !th.Loaded || th.Name != "Hydrated Title" {
		t.Fatalf("expected loaded thread hydrated from fallback, got %+v", th)
	}
	if th, ok := got["t-sqlite-only"]; !ok || th.Loaded || th.Name != "SQLite Older Thread" {
		t.Fatalf("expected fallback-only thread merged as notLoaded, got %+v", th)
	}
	if len(threads) < 2 || !threads[0].Loaded || !threads[1].Loaded || threads[len(threads)-1].Loaded {
		t.Fatalf("expected loaded threads sorted before non-loaded threads, got %+v", threads)
	}
}

func TestConnCallRespectsContextDeadlineOnStdioNetConn(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "silent-rpc.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	upgrader := websocket.Upgrader{}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = ws.Close() }()
			for {
				if _, _, err := ws.ReadMessage(); err != nil {
					return
				}
				// Intentionally never reply to exercise Call context cancellation.
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	rawConn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("dial unix: %v", err)
	}
	// Wrap rawConn with no-op deadlines (matching stdioNetConn on Windows pipes).
	noopDeadlineConn := &noopDeadlineNetConn{Conn: rawConn}
	dialer := websocket.Dialer{
		HandshakeTimeout: 2 * time.Second,
		NetDialContext: func(context.Context, string, string) (net.Conn, error) {
			return noopDeadlineConn, nil
		},
	}
	ws, _, err := dialer.Dial("ws://localhost/", nil)
	if err != nil {
		_ = rawConn.Close()
		t.Fatalf("ws dial: %v", err)
	}
	c := &Conn{ws: ws}
	defer func() { _ = c.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, callErr := c.Call(ctx, "initialize", map[string]any{})
	elapsed := time.Since(start)
	if callErr == nil {
		t.Fatalf("expected error on expired Call context")
	}
	if elapsed > time.Second {
		t.Fatalf("Conn.Call took too long to unblock on expired ctx: %v", elapsed)
	}
}

type noopDeadlineNetConn struct {
	net.Conn
}

func (n *noopDeadlineNetConn) SetDeadline(time.Time) error      { return nil }
func (n *noopDeadlineNetConn) SetReadDeadline(time.Time) error  { return nil }
func (n *noopDeadlineNetConn) SetWriteDeadline(time.Time) error { return nil }
