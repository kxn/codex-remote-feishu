package wrapper

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestWrapperStartupRefreshBorrowsVSCodeThreadList(t *testing.T) {
	repoRoot, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	repoRoot = filepath.Clean(filepath.Join(repoRoot, "..", "..", ".."))

	helloCh := make(chan agentproto.Hello, 1)
	eventsCh := make(chan []agentproto.Event, 8)
	ackCh := make(chan agentproto.CommandAck, 8)
	server := relayws.NewServer(relayws.ServerCallbacks{
		OnCommandAck: func(_ context.Context, _ relayws.ConnectionMeta, _ string, ack agentproto.CommandAck) { ackCh <- ack },
		OnHello: func(_ context.Context, _ relayws.ConnectionMeta, hello agentproto.Hello) {
			helloCh <- hello
		},
		OnEvents: func(_ context.Context, _ relayws.ConnectionMeta, _ string, events []agentproto.Event) {
			eventsCh <- events
		},
	})
	server.SetServerIdentity(agentproto.ServerIdentity{
		BinaryIdentity: agentproto.BinaryIdentity{
			Product:          "codex-remote",
			Version:          "test",
			BuildFingerprint: "fp-test",
			BinaryPath:       "/test/codex-remote",
		},
		PID: 1,
	})
	defer server.Close()

	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.ServeHTTP(w, r)
	}))
	defer httpServer.Close()
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http")

	stdinReader, stdinWriter := io.Pipe()
	defer stdinWriter.Close()
	var stdout testBuffer
	var stderr testBuffer
	rawPath := filepath.Join(t.TempDir(), "wrapper-raw.ndjson")

	fixtureCfg := nativeFixtureConfig(t, "codex")
	barrier := filepath.Join(t.TempDir(), "release-list")
	fixtureCfg.ChildEnv = config.UpsertEnvValue(fixtureCfg.ChildEnv, "WRAPPER_NATIVE_LIST_BARRIER", barrier)
	cfg := Config{
		ChildEnv:         fixtureCfg.ChildEnv,
		RelayServerURL:   wsURL,
		CodexRealBinary:  fixtureCfg.CodexRealBinary,
		InstanceID:       "inst-wrapper-vscode-refresh",
		DisplayName:      "codex-remote",
		WorkspaceRoot:    repoRoot,
		WorkspaceKey:     repoRoot,
		ShortName:        filepath.Base(repoRoot),
		Source:           "vscode",
		Version:          "test",
		BuildFingerprint: "fp-test",
		BinaryPath:       "/test/codex-remote",
		DaemonBinaryPath: "/test/codex-remote",
		DebugRelayRaw:    true,
		RawLogPath:       rawPath,
	}
	app := New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := app.Run(ctx, stdinReader, &stdout, &stderr)
		done <- err
	}()

	waitForHello(t, helloCh, "inst-wrapper-vscode-refresh")

	if _, err := io.WriteString(stdinWriter, mustJSONLine(t, map[string]any{
		"id":     "codex.chatSessionProvider:0",
		"method": "thread/list",
		"params": map[string]any{
			"limit":          50,
			"cursor":         nil,
			"sortKey":        "created_at",
			"modelProviders": []any{},
			"archived":       false,
			"sourceKinds":    []any{},
		},
	})); err != nil {
		t.Fatalf("write vscode thread/list: %v", err)
	}

	// Keep the client-owned list in flight until the refresh has explicitly
	// joined it. Fast fixture responses otherwise make this a scheduling test.
	deadline := time.Now().Add(5 * time.Second)
	for countRawFramesByMethod(t, rawPath, "codex.stdin", "thread/list") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("client list not forwarded")
		}
		time.Sleep(time.Millisecond)
	}

	if err := server.SendCommand("inst-wrapper-vscode-refresh", agentproto.Command{
		CommandID: "cmd-refresh",
		Kind:      agentproto.CommandThreadsRefresh,
	}); err != nil {
		t.Fatalf("send refresh: %v", err)
	}

	waitForAck(t, ackCh, 5*time.Second, func(ack agentproto.CommandAck) bool { return ack.CommandID == "cmd-refresh" && ack.Accepted }, &stdout, &stderr, done)
	if err := os.WriteFile(barrier, []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}

	waitForEvent(t, eventsCh, 15*time.Second, func(events []agentproto.Event) bool {
		return batchHasEvent(events, func(event agentproto.Event) bool {
			return event.Kind == agentproto.EventThreadsSnapshot && len(event.Threads) == 1
		})
	}, &stdout, &stderr, done)

	waitForStdout(t, 10*time.Second, &stdout, &stderr, done, func(out string) bool {
		return strings.Contains(out, `"id":"codex.chatSessionProvider:0"`) &&
			strings.Contains(out, `"result":{"data":[`)
	})

	if count := countRawFramesByMethod(t, rawPath, "codex.stdin", "thread/list"); count != 1 {
		t.Fatalf("expected only the vscode client thread/list to reach codex.stdin, got %d", count)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil && err != context.Canceled {
			t.Fatalf("wrapper run failed: %v\nstderr:\n%s", err, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for wrapper shutdown")
	}
}
