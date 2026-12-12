package node

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/codexdaemon"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

func TestBuildInteractiveWrapperConfigAndOAuthGuards(t *testing.T) {
	tempCfgDir := t.TempDir()
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(tempCfgDir, "absent.json"))
	nodeHome := t.TempDir()
	t.Setenv("HOME", nodeHome)

	// 1. OAuth & antigravity fail-closed checks.
	if err := validateInteractiveDispatchPolicy("antigravity", team.ModelSourceHubDispatch, &team.DispatchedModel{ProviderID: "p1", APIKey: "sk-1"}); !errors.Is(err, ErrOAuthDispatchForbidden) {
		t.Fatalf("expected ErrOAuthDispatchForbidden for antigravity hub_dispatch, got %v", err)
	}
	if err := validateInteractiveDispatchPolicy("codex", team.ModelSourceHubDispatch, &team.DispatchedModel{ProviderID: "p1", Protocol: "oauth_bearer", APIKey: "tok"}); !errors.Is(err, ErrOAuthDispatchForbidden) {
		t.Fatalf("expected ErrOAuthDispatchForbidden for oauth protocol, got %v", err)
	}
	if err := validateInteractiveDispatchPolicy("codex", team.ModelSourceHubDispatch, &team.DispatchedModel{ProviderID: "p1", APIKey: ""}); !errors.Is(err, ErrOAuthDispatchForbidden) {
		t.Fatalf("expected ErrOAuthDispatchForbidden for empty api key, got %v", err)
	}
	if err := validateInteractiveDispatchPolicy("codex", team.ModelSourceHubDispatch, &team.DispatchedModel{ProviderID: "p1", APIKey: "sk-1"}); err == nil || !strings.Contains(err.Error(), "provider_protocol_missing") {
		t.Fatalf("expected provider_protocol_missing for empty protocol, got %v", err)
	}
	if err := validateInteractiveDispatchPolicy("codex", team.ModelSourceHubDispatch, &team.DispatchedModel{ProviderID: "p1", Protocol: config.ModelProviderProtocolAnthropicMessages, APIKey: "sk-1"}); err == nil || !strings.Contains(err.Error(), "provider_protocol_incompatible") {
		t.Fatalf("expected provider_protocol_incompatible for mismatched protocol, got %v", err)
	}

	// 2. Codex hub_dispatch passes API key only in env + ephemeral CLI flags without writing to user HOME.
	workDir := t.TempDir()
	sessionTemp := t.TempDir()
	cfg, err := buildInteractiveWrapperConfig(sessionTemp, NodeConfig{StateDir: t.TempDir()}, nodehub.SessionStartRequest{
		InstanceID:  "sess-codex",
		Backend:     "codex",
		WorkDir:     workDir,
		ModelSource: team.ModelSourceHubDispatch,
		HubProvider: &team.DispatchedModel{
			ProviderID: "hub-openai",
			Protocol:   config.ModelProviderProtocolOpenAIResponses,
			BaseURL:    "https://api.example.com/v1",
			APIKey:     "sk-ephemeral-codex",
			Model:      "gpt-5.4",
		},
	})
	if err != nil {
		t.Fatalf("codex hub_dispatch config: %v", err)
	}
	if got := envutil.LookupPlatformOrEmpty(cfg.ChildEnv, "CODEX_REMOTE_HUB_API_KEY"); got != "sk-ephemeral-codex" {
		t.Fatalf("expected CODEX_REMOTE_HUB_API_KEY in ChildEnv, got %q", got)
	}
	argsJoined := strings.Join(cfg.Args, " ")
	if !strings.Contains(argsJoined, `cli_auth_credentials_store="ephemeral"`) || !strings.Contains(argsJoined, `model_provider="hub_dispatch"`) {
		t.Fatalf("expected ephemeral codex CLI flags, got args=%v", cfg.Args)
	}
	if _, statErr := os.Stat(filepath.Join(nodeHome, ".codex")); !os.IsNotExist(statErr) {
		t.Fatalf("ephemeral session must not touch user ~/.codex directory")
	}

	// 3. Claude, OpenCode, DeepSeek hub_dispatch stay isolated inside sessionTemp.
	claudeTemp := t.TempDir()
	claudeCfg, err := buildInteractiveWrapperConfig(claudeTemp, NodeConfig{}, nodehub.SessionStartRequest{
		InstanceID:  "sess-claude",
		Backend:     "claude",
		WorkDir:     workDir,
		ModelSource: team.ModelSourceHubDispatch,
		HubProvider: &team.DispatchedModel{
			ProviderID: "hub-anthropic",
			Protocol:   config.ModelProviderProtocolAnthropicMessages,
			BaseURL:    "https://anthropic.example.com",
			APIKey:     "sk-ephemeral-claude",
			Model:      "claude-sonnet-4-5",
		},
	})
	if err != nil {
		t.Fatalf("claude hub_dispatch config: %v", err)
	}
	if got := envutil.LookupPlatformOrEmpty(claudeCfg.ChildEnv, "ANTHROPIC_AUTH_TOKEN"); got != "sk-ephemeral-claude" {
		t.Fatalf("expected ANTHROPIC_AUTH_TOKEN in ChildEnv, got %q", got)
	}

	ocTemp := t.TempDir()
	ocCfg, err := buildInteractiveWrapperConfig(ocTemp, NodeConfig{}, nodehub.SessionStartRequest{
		InstanceID:  "sess-oc",
		Backend:     "opencode",
		WorkDir:     workDir,
		ModelSource: team.ModelSourceHubDispatch,
		HubProvider: &team.DispatchedModel{
			ProviderID: "hub-oc",
			Protocol:   config.ModelProviderProtocolOpenAIChat,
			BaseURL:    "https://api.example.com/v1",
			APIKey:     "sk-ephemeral-oc",
			Model:      "gpt-5-mini",
		},
	})
	if err != nil {
		t.Fatalf("opencode hub_dispatch config: %v", err)
	}
	if ocCfg.Source != string(state.InstanceSourceHeadless) || !strings.HasPrefix(envutil.LookupPlatformOrEmpty(ocCfg.ChildEnv, "OPENCODE_DB"), ocTemp) {
		t.Fatalf("unexpected opencode hub_dispatch config: source=%q env_db=%q", ocCfg.Source, envutil.LookupPlatformOrEmpty(ocCfg.ChildEnv, "OPENCODE_DB"))
	}

	dsTemp := t.TempDir()
	dsCfg, err := buildInteractiveWrapperConfig(dsTemp, NodeConfig{}, nodehub.SessionStartRequest{
		InstanceID:  "sess-ds",
		Backend:     "deepseek",
		WorkDir:     workDir,
		ModelSource: team.ModelSourceHubDispatch,
		HubProvider: &team.DispatchedModel{
			ProviderID: "hub-ds",
			Protocol:   config.ModelProviderProtocolOpenAIChat,
			BaseURL:    "https://api.deepseek.com/v1",
			APIKey:     "sk-ephemeral-ds",
			Model:      "deepseek-chat",
		},
	})
	if err != nil {
		t.Fatalf("deepseek hub_dispatch config: %v", err)
	}
	if !strings.HasPrefix(dsCfg.DeepSeekHomeDir, dsTemp) || !strings.Contains(dsCfg.DeepSeekLaunchJSON, "sk-ephemeral-ds") {
		t.Fatalf("unexpected deepseek hub_dispatch config: home=%q launch=%s", dsCfg.DeepSeekHomeDir, dsCfg.DeepSeekLaunchJSON)
	}
}

func TestSessionManagerLifecycleUpgradeGateAndTempCleanup(t *testing.T) {
	exe := copyNodeBackendFixture(t)
	t.Setenv("NODE_CLI_HELPER", "1")
	t.Setenv("NODE_CLI_BACKEND", "codex")
	t.Setenv("NODE_CLI_SCENARIO", "success")
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv(config.CodexRealBinaryEnv, exe)

	cfg := NodeConfig{StateDir: t.TempDir()}.Normalized("")
	runMgr := NewRunManager(cfg, nil)

	events := make(chan agentproto.EventBatch, 16)
	disconnects := make(chan string, 4)
	var mgr *SessionManager
	mgr = NewSessionManager(cfg, runMgr, SessionCallbacks{
		OnEvent: func(sessionID string, batch agentproto.EventBatch) {
			// Verify callbacks run outside SessionManager.mu.
			_ = mgr.ActiveCount()
			events <- batch
		},
		OnDisconnect: func(sessionID, reason string) {
			_ = mgr.ActiveCount()
			disconnects <- sessionID + ":" + reason
		},
	})
	defer mgr.CloseAll()

	workDir := t.TempDir()

	// 1. Start live interactive session with ephemeral hub_dispatch credentials.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	startRes, startRPCErr := mgr.HandleStartSessionRPC(ctx, mustMarshalJSON(t, nodehub.SessionStartRequest{
		InstanceID:  "sess-live-1",
		Backend:     "codex",
		WorkDir:     workDir,
		ModelSource: team.ModelSourceHubDispatch,
		HubProvider: &team.DispatchedModel{
			ProviderID: "hub-openai",
			Protocol:   config.ModelProviderProtocolOpenAIResponses,
			BaseURL:    "https://api.example.com/v1",
			APIKey:     "sk-live-secret",
			Model:      "gpt-5.4",
		},
	}))
	if startRPCErr != nil {
		t.Fatalf("HandleStartSessionRPC failed: %+v", startRPCErr)
	}
	startResp, ok := startRes.(nodehub.SessionStartResponse)
	if !ok || !startResp.Accepted || startResp.InstanceID != "sess-live-1" {
		t.Fatalf("unexpected start response: %#v", startRes)
	}
	if mgr.ActiveCount() != 1 || !mgr.HasActiveBackendSessions("codex") || mgr.HasActiveBackendSessions("claude") {
		t.Fatalf("unexpected active session counts/backends: count=%d codex=%v claude=%v", mgr.ActiveCount(), mgr.HasActiveBackendSessions("codex"), mgr.HasActiveBackendSessions("claude"))
	}

	mgr.mu.Lock()
	entry := mgr.sessions["sess-live-1"]
	tempDir := entry.tempDir
	mgr.mu.Unlock()
	if _, statErr := os.Stat(tempDir); statErr != nil {
		t.Fatalf("expected tempDir %q while running, err=%v", tempDir, statErr)
	}

	// 3. Send interactive prompt command (including wrapped remote CWD) and observe live streamed EventBatch.
	_, cmdRPCErr := mgr.HandleSessionCommandRPC(ctx, mustMarshalJSON(t, nodehub.SessionCommandEnvelope{
		InstanceID: "sess-live-1",
		Command: agentproto.Command{
			CommandID: "cmd-1",
			Kind:      agentproto.CommandPromptSend,
			Target:    agentproto.Target{CWD: state.FormatRemoteWorkspaceKey("edge-test", workDir)},
			Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
		},
	}))
	if cmdRPCErr != nil {
		t.Fatalf("HandleSessionCommandRPC failed: %+v", cmdRPCErr)
	}

	sawDeltaOrCompleted := false
	timeout := time.After(3 * time.Second)
	for !sawDeltaOrCompleted {
		select {
		case batch := <-events:
			for _, ev := range batch.Events {
				if ev.Kind == agentproto.EventItemDelta || ev.Kind == agentproto.EventTurnCompleted || ev.Kind == agentproto.EventItemCompleted {
					sawDeltaOrCompleted = true
				}
			}
		case <-timeout:
			t.Fatal("timed out waiting for streamed session event batch")
		}
	}

	// 4. Kill session and verify cleanup (ActiveCount=0, OnDisconnect fired, tempDir removed).
	_, killRPCErr := mgr.HandleKillSessionRPC(ctx, mustMarshalJSON(t, nodehub.SessionKillRequest{
		InstanceID: "sess-live-1",
		Reason:     "user_closed",
	}))
	if killRPCErr != nil {
		t.Fatalf("HandleKillSessionRPC failed: %+v", killRPCErr)
	}

	select {
	case got := <-disconnects:
		if got != "sess-live-1:user_closed" {
			t.Fatalf("unexpected disconnect event: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnDisconnect after KillSession")
	}

	if mgr.ActiveCount() != 0 || mgr.HasActiveBackendSessions("codex") {
		t.Fatalf("expected 0 active sessions after KillSession, count=%d", mgr.ActiveCount())
	}
	if _, statErr := os.Stat(tempDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected tempDir %q deleted after session exit, err=%v", tempDir, statErr)
	}

	// 5. Missing session returns ERR_SESSION_NOT_FOUND.
	if _, missingErr := mgr.HandleKillSessionRPC(ctx, mustMarshalJSON(t, nodehub.SessionKillRequest{InstanceID: "sess-live-1"})); missingErr == nil || missingErr.Code != ErrSessionNotFound.Error() {
		t.Fatalf("expected ERR_SESSION_NOT_FOUND on second kill, got %+v", missingErr)
	}
}

func TestAgentConnectAndServeOnceClosesSessionsOnDisconnect(t *testing.T) {
	exe := copyNodeBackendFixture(t)
	t.Setenv("NODE_CLI_HELPER", "1")
	t.Setenv("NODE_CLI_BACKEND", "codex")
	t.Setenv("NODE_CLI_SCENARIO", "success")
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv(config.CodexRealBinaryEnv, exe)

	workDir := t.TempDir()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	serverConnCh := make(chan *websocket.Conn, 1)
	startAckCh := make(chan nodehub.Envelope, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("ws upgrade: %v", err)
			return
		}
		serverConnCh <- conn
		for {
			var env nodehub.Envelope
			if err := conn.ReadJSON(&env); err != nil {
				return
			}
			if env.Type == nodehub.EnvelopeReq && env.Method == nodehub.MethodNodeRegister {
				ack, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, env.ID, env.Method, "edge-ws-test", map[string]any{"accepted": true}, nil)
				_ = conn.WriteJSON(ack)
				reqEnv, _ := nodehub.NewEnvelope(nodehub.EnvelopeReq, "start-1", nodehub.MethodSessionStartHeadless, "edge-ws-test", nodehub.SessionStartRequest{
					InstanceID: "sess-ws-1",
					Backend:    "codex",
					WorkDir:    workDir,
				}, nil)
				_ = conn.WriteJSON(reqEnv)
				continue
			}
			if env.Type == nodehub.EnvelopeResp && env.ID == "start-1" {
				startAckCh <- env
			}
		}
	}))
	defer srv.Close()

	cfg := NodeConfig{
		NodeID:     "edge-ws-test",
		NodeSecret: "secret-1",
		HubBaseURL: srv.URL,
		StateDir:   t.TempDir(),
	}.Normalized("")
	agent := NewAgent(cfg, "test")

	serveDone := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		serveDone <- agent.connectAndServeOnce(ctx)
	}()

	var srvConn *websocket.Conn
	select {
	case srvConn = <-serverConnCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for agent WS connection")
	}
	select {
	case ack := <-startAckCh:
		if ack.Error != nil {
			t.Fatalf("SessionStart failed: %+v", ack.Error)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SessionStart ack")
	}

	if agent.ActiveSessionCount() != 1 {
		t.Fatalf("expected 1 active session before WS disconnect, got %d", agent.ActiveSessionCount())
	}
	agent.sessionMgr.mu.Lock()
	entry := agent.sessionMgr.sessions["sess-ws-1"]
	agent.sessionMgr.mu.Unlock()
	if entry == nil || entry.session == nil {
		t.Fatal("expected managed session entry before WS disconnect")
	}

	// Simulate abrupt Hub restart / WS drop: Edge Node must close all conn-fenced sessions.
	_ = srvConn.Close()
	select {
	case <-serveDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for connectAndServeOnce to exit after WS close")
	}
	if agent.ActiveSessionCount() != 0 {
		t.Fatalf("expected 0 active sessions after WS disconnect, got %d", agent.ActiveSessionCount())
	}
	select {
	case <-entry.session.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("expected NativeSession process to exit after WS disconnect")
	}
}

func TestStartSessionFencesSupersededSurfaceAndThreadWriters(t *testing.T) {
	exe := copyNodeBackendFixture(t)
	t.Setenv("NODE_CLI_HELPER", "1")
	t.Setenv("NODE_CLI_BACKEND", "codex")
	t.Setenv("NODE_CLI_SCENARIO", "success")
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv(config.CodexRealBinaryEnv, exe)

	mgr := NewSessionManager(NodeConfig{NodeID: "node-fence", StateDir: t.TempDir()}, nil, SessionCallbacks{})
	defer mgr.CloseAll()

	workDir := evalNodePath(t, t.TempDir())
	var mu sync.Mutex
	active := 0
	maxConcurrent := 0
	var closedOrder []string

	// Wrap real wrapper.StartNativeSession to track exact active child lifetime across fencing.
	mgr.SetStarter(func(ctx context.Context, cfg wrapper.Config, opts wrapper.NativeSessionOptions) (*wrapper.NativeSession, error) {
		mu.Lock()
		active++
		if active > maxConcurrent {
			maxConcurrent = active
		}
		mu.Unlock()
		native, err := wrapper.StartNativeSession(ctx, cfg, opts)
		if err != nil {
			mu.Lock()
			active--
			mu.Unlock()
			return nil, err
		}
		go func() {
			<-native.Done()
			mu.Lock()
			active--
			closedOrder = append(closedOrder, cfg.InstanceID)
			mu.Unlock()
		}()
		return native, nil
	})

	// 1. Start first codex session for surface+thread.
	if _, err := mgr.StartSession(context.Background(), nodehub.SessionStartRequest{
		InstanceID:       "sess-codex-1",
		SurfaceSessionID: "surface-1",
		Backend:          "codex",
		WorkDir:          workDir,
		ThreadID:         "thr-exclusive-1",
	}); err != nil {
		t.Fatalf("StartSession(sess-codex-1): %v", err)
	}

	// 2. Starting a replacement codex session on the same thread must synchronously close
	// sess-codex-1 BEFORE launching sess-codex-2 (maxConcurrent stays 1).
	if _, err := mgr.StartSession(context.Background(), nodehub.SessionStartRequest{
		InstanceID:       "sess-codex-2",
		SurfaceSessionID: "surface-2",
		Backend:          "codex",
		WorkDir:          workDir,
		ThreadID:         "thr-exclusive-1",
	}); err != nil {
		t.Fatalf("StartSession(sess-codex-2): %v", err)
	}

	// Allow Done watcher goroutine a tick to record closedOrder.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		doneLen := len(closedOrder)
		mu.Unlock()
		if doneLen >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	gotMax := maxConcurrent
	gotClosed := append([]string(nil), closedOrder...)
	mu.Unlock()
	if gotMax != 1 || len(gotClosed) != 1 || gotClosed[0] != "sess-codex-1" {
		t.Fatalf("expected sess-codex-1 synchronously closed before sess-codex-2 started: max=%d closed=%v", gotMax, gotClosed)
	}

	// 3. Spin up a minimal mock codex-live Unix socket to verify codex-live sessions are NOT evicted.
	sock := filepath.Join(t.TempDir(), "codex-live.sock")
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
				_, raw, err := ws.ReadMessage()
				if err != nil {
					return
				}
				var msg map[string]any
				if json.Unmarshal(raw, &msg) == nil && msg["method"] == "initialize" {
					resp, _ := json.Marshal(map[string]any{
						"id":     msg["id"],
						"result": map[string]any{"userAgent": "mock-codex-live"},
					})
					_ = ws.WriteMessage(websocket.TextMessage, resp)
				}
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Setenv(codexdaemon.SocketOverrideEnv, sock)

	if _, err := mgr.StartSession(context.Background(), nodehub.SessionStartRequest{
		InstanceID:       "sess-live-1",
		SurfaceSessionID: "surface-live-1",
		Backend:          "codex-live",
		WorkDir:          workDir,
		ThreadID:         "thr-shared-live",
	}); err != nil {
		t.Fatalf("StartSession(sess-live-1): %v", err)
	}
	if _, err := mgr.StartSession(context.Background(), nodehub.SessionStartRequest{
		InstanceID:       "sess-live-2",
		SurfaceSessionID: "surface-live-2",
		Backend:          "codex-live",
		WorkDir:          workDir,
		ThreadID:         "thr-shared-live",
	}); err != nil {
		t.Fatalf("StartSession(sess-live-2): %v", err)
	}
	if got := mgr.ActiveCount(); got != 3 {
		t.Fatalf("expected sess-codex-2 + 2 codex-live sessions active, got %d", got)
	}

	// 4. Starting a replacement codex-live session on the SAME SurfaceSessionID must evict the old one.
	if _, err := mgr.StartSession(context.Background(), nodehub.SessionStartRequest{
		InstanceID:       "sess-live-1b",
		SurfaceSessionID: "surface-live-1",
		Backend:          "codex-live",
		WorkDir:          workDir,
		ThreadID:         "thr-shared-live",
	}); err != nil {
		t.Fatalf("StartSession(sess-live-1b): %v", err)
	}
	if got := mgr.ActiveCount(); got != 3 {
		t.Fatalf("expected replacement codex-live session on same surface to evict sess-live-1 and keep count=3, got %d", got)
	}
	procsByID := map[string]bool{}
	for _, proc := range mgr.ListProcs() {
		procsByID[proc.RunID] = true
	}
	if procsByID["sess-live-1"] {
		t.Fatalf("expected superseded sess-live-1 to be removed, procs=%+v", procsByID)
	}
	if !procsByID["sess-live-1b"] {
		t.Fatalf("expected replacement sess-live-1b to be active, procs=%+v", procsByID)
	}
}

func TestCloseAllWithReasonWaitsForInFlightStartSession(t *testing.T) {
	mgr := NewSessionManager(NodeConfig{NodeID: "node-inflight", StateDir: t.TempDir()}, nil, SessionCallbacks{})
	workDir := evalNodePath(t, t.TempDir())

	startedCh := make(chan struct{})
	canceledCh := make(chan struct{})
	releaseStarter := make(chan struct{})

	mgr.SetStarter(func(ctx context.Context, cfg wrapper.Config, opts wrapper.NativeSessionOptions) (*wrapper.NativeSession, error) {
		close(startedCh)
		<-ctx.Done()
		close(canceledCh)
		<-releaseStarter
		return nil, ctx.Err()
	})

	startDone := make(chan error, 1)
	go func() {
		_, err := mgr.StartSession(context.Background(), nodehub.SessionStartRequest{
			InstanceID: "sess-inflight-1",
			Backend:    "codex",
			WorkDir:    workDir,
		})
		startDone <- err
	}()

	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight starter")
	}

	closeDone := make(chan struct{})
	go func() {
		mgr.CloseAllWithReason("hub_disconnected")
		close(closeDone)
	}()

	select {
	case <-canceledCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected CloseAllWithReason to cancel in-flight StartSession ctx")
	}

	// CloseAllWithReason must still wait until starter releases and cleans up.
	select {
	case <-closeDone:
		t.Fatal("CloseAllWithReason returned before in-flight StartSession finished cleanup")
	case <-time.After(50 * time.Millisecond):
	}

	close(releaseStarter)
	select {
	case <-closeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for CloseAllWithReason after starter exited")
	}
	if err := <-startDone; err == nil {
		t.Fatal("expected canceled in-flight StartSession to return error")
	}
}

func evalNodePath(t *testing.T, p string) string {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != "" {
		return resolved
	}
	return p
}

func mustMarshalJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
