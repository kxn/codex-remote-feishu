package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/node"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

type remoteSingleChatTestGateway struct {
	mu          sync.Mutex
	operations  []feishu.Operation
	sentFiles   []remoteSentFileRecord
	sendFileErr error
}

type remoteSentFileRecord struct {
	Req     feishu.IMFileSendRequest
	Content []byte
}

func (g *remoteSingleChatTestGateway) Start(context.Context, feishu.ActionHandler) error {
	return nil
}

func (g *remoteSingleChatTestGateway) Apply(_ context.Context, operations []feishu.Operation) error {
	g.mu.Lock()
	g.operations = append(g.operations, operations...)
	g.mu.Unlock()
	return nil
}

func (g *remoteSingleChatTestGateway) SendIMFile(_ context.Context, req feishu.IMFileSendRequest) (feishu.IMFileSendResult, error) {
	data, err := os.ReadFile(req.Path)
	if err != nil {
		return feishu.IMFileSendResult{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sendFileErr != nil {
		return feishu.IMFileSendResult{}, g.sendFileErr
	}
	g.sentFiles = append(g.sentFiles, remoteSentFileRecord{Req: req, Content: data})
	return feishu.IMFileSendResult{
		GatewayID:        req.GatewayID,
		SurfaceSessionID: req.SurfaceSessionID,
		FileName:         filepath.Base(req.Path),
		FileKey:          "file-key-remote",
		MessageID:        "msg-remote-file",
	}, nil
}

func (g *remoteSingleChatTestGateway) snapshotOps() []feishu.Operation {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]feishu.Operation(nil), g.operations...)
}

func (g *remoteSingleChatTestGateway) snapshotSentFiles() []remoteSentFileRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]remoteSentFileRecord(nil), g.sentFiles...)
}

func reserveTestLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve loopback port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func waitUntilRemoteTest(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

type mockRemoteEdgePeer struct {
	t            *testing.T
	nodeID       string
	baseURL      string
	nodeSecret   string
	fsSvc        *node.FSService
	previewStore *node.PreviewStore
	workRoot     string

	mu            sync.Mutex
	conn          *websocket.Conn
	writeMu       sync.Mutex
	starts        []nodehub.SessionStartRequest
	kills         []nodehub.SessionKillRequest
	cmds          []nodehub.SessionCommandEnvelope
	autoStream    bool
	replyText     string
	stopReader    chan struct{}
	closedConnErr error
}

func pairTestEdgeNode(t *testing.T, nh *nodehub.Server, nodeID, displayName, workRoot string, backendsDetail []team.NodeBackendCapability) string {
	return pairTestEdgeNodeWithProtocol(t, nh, nodeID, displayName, workRoot, nodehub.ProtocolVersion, backendsDetail)
}

func pairTestEdgeNodeWithProtocol(t *testing.T, nh *nodehub.Server, nodeID, displayName, workRoot string, protoVer int, backendsDetail []team.NodeBackendCapability) string {
	t.Helper()
	rec, err := nh.Pairing().Issue(10*time.Minute, nodeID, displayName)
	if err != nil {
		t.Fatalf("Issue pairing token: %v", err)
	}
	tok := rec.Token
	var backendNames []string
	for _, b := range backendsDetail {
		if b.Installed {
			backendNames = append(backendNames, b.Backend)
		}
	}
	body, err := json.Marshal(nodehub.PairRequest{
		PairingToken:         tok,
		NodeID:               nodeID,
		DisplayName:          displayName,
		OS:                   "linux",
		Arch:                 "amd64",
		Hostname:             "edge-host",
		AgentVersion:         "1.0.0",
		BootID:               "boot-1",
		ProtocolVersion:      protoVer,
		DefaultWorkspaceRoot: workRoot,
		Backends:             backendNames,
		BackendsDetail:       backendsDetail,
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(nh.BaseURL()+nodehub.PairPath, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST pair: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected pair status %d", resp.StatusCode)
	}
	var paired nodehub.PairResponse
	if err := json.NewDecoder(resp.Body).Decode(&paired); err != nil {
		t.Fatalf("decode pair response: %v", err)
	}
	return paired.NodeSecret
}

func (p *mockRemoteEdgePeer) connect(bootID, version string, backendsDetail []team.NodeBackendCapability) {
	p.connectWithProtocol(bootID, version, nodehub.ProtocolVersion, backendsDetail)
}

func (p *mockRemoteEdgePeer) connectWithProtocol(bootID, version string, protoVer int, backendsDetail []team.NodeBackendCapability) {
	wsURL := "ws" + p.baseURL[len("http"):] + nodehub.WSPath
	headers := http.Header{}
	headers.Set(nodehub.HeaderNodeID, p.nodeID)
	headers.Set(nodehub.HeaderAuthorization, "Bearer "+p.nodeSecret)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, headers)
	if err != nil {
		p.t.Fatalf("edge WS dial: %v", err)
	}
	var backendNames []string
	for _, b := range backendsDetail {
		if b.Installed {
			backendNames = append(backendNames, b.Backend)
		}
	}
	regEnv, err := nodehub.NewEnvelope(nodehub.EnvelopeReq, "reg-"+bootID, nodehub.MethodNodeRegister, p.nodeID, nodehub.RegisterPayload{
		OS:                   "linux",
		Arch:                 "amd64",
		Hostname:             "edge-host",
		AgentVersion:         version,
		DisplayName:          "Windows Dev",
		BootID:               bootID,
		ProtocolVersion:      protoVer,
		DefaultWorkspaceRoot: p.workRoot,
		Backends:             backendNames,
		BackendsDetail:       backendsDetail,
	}, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.writeConnJSON(conn, regEnv); err != nil {
		p.t.Fatalf("write register: %v", err)
	}
	var regAck nodehub.Envelope
	if err := conn.ReadJSON(&regAck); err != nil {
		p.t.Fatalf("read register ack: %v", err)
	}
	if regAck.Error != nil {
		p.t.Fatalf("register ack error: %+v", regAck.Error)
	}

	p.mu.Lock()
	p.conn = conn
	stopCh := make(chan struct{})
	p.stopReader = stopCh
	p.mu.Unlock()

	go p.serveLoop(conn, stopCh)
}

func (p *mockRemoteEdgePeer) writeConnJSON(conn *websocket.Conn, v any) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return conn.WriteJSON(v)
}

func (p *mockRemoteEdgePeer) sendEvent(method string, payload any) error {
	p.mu.Lock()
	conn := p.conn
	p.mu.Unlock()
	if conn == nil {
		return errors.New("edge conn nil")
	}
	env, err := nodehub.NewEnvelope(nodehub.EnvelopeEvent, "", method, p.nodeID, payload, nil)
	if err != nil {
		return err
	}
	return p.writeConnJSON(conn, env)
}

func (p *mockRemoteEdgePeer) closeConn() {
	p.mu.Lock()
	conn := p.conn
	p.conn = nil
	p.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (p *mockRemoteEdgePeer) serveLoop(conn *websocket.Conn, stopCh chan struct{}) {
	defer close(stopCh)
	for {
		var in nodehub.Envelope
		if err := conn.ReadJSON(&in); err != nil {
			p.mu.Lock()
			p.closedConnErr = err
			p.mu.Unlock()
			return
		}
		if in.Type != nodehub.EnvelopeReq {
			continue
		}
		var respPayload any
		var rpcErr *nodehub.RPCError
		switch in.Method {
		case nodehub.MethodSessionStartHeadless:
			var req nodehub.SessionStartRequest
			_ = json.Unmarshal(in.Payload, &req)
			p.mu.Lock()
			p.starts = append(p.starts, req)
			p.mu.Unlock()
			respPayload = nodehub.SessionStartResponse{
				Accepted:   true,
				InstanceID: req.InstanceID,
				WorkDir:    req.WorkDir,
			}
			// Send hello with non-zero Edge PID to verify Hub forces PID=0 on remote instances.
			hello := agentproto.Hello{
				Protocol: agentproto.WireProtocol,
				Instance: agentproto.InstanceHello{
					InstanceID:    req.InstanceID,
					Backend:       agentproto.Backend(req.Backend),
					WorkspaceRoot: req.WorkDir,
					Source:        "headless",
					Managed:       true,
					PID:           9876,
				},
				Capabilities:         agentproto.Capabilities{ThreadsRefresh: false},
				CapabilitiesDeclared: true,
			}
			ack, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, in.ID, in.Method, p.nodeID, respPayload, nil)
			_ = p.writeConnJSON(conn, ack)
			_ = p.sendEvent(nodehub.MethodSessionHello, hello)
			continue

		case nodehub.MethodSessionCommand:
			var req nodehub.SessionCommandEnvelope
			_ = json.Unmarshal(in.Payload, &req)
			p.mu.Lock()
			p.cmds = append(p.cmds, req)
			autoStream := p.autoStream
			reply := p.replyText
			p.mu.Unlock()
			respPayload = map[string]any{"status": "ok"}
			ack, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, in.ID, in.Method, p.nodeID, respPayload, nil)
			_ = p.writeConnJSON(conn, ack)
			_ = p.sendEvent(nodehub.MethodSessionCommandAck, agentproto.CommandAck{
				InstanceID: req.InstanceID,
				CommandID:  req.Command.CommandID,
				Accepted:   true,
			})
			if autoStream && req.Command.Kind == agentproto.CommandPromptSend {
				tid := req.Command.Target.ThreadID
				if tid == "" {
					tid = "thr-remote-1"
				}
				turnID := "turn-remote-1"
				itemID := "item-remote-1"
				_ = p.sendEvent(nodehub.MethodSessionEvents, agentproto.EventBatch{
					InstanceID: req.InstanceID,
					Events: []agentproto.Event{
						{Kind: agentproto.EventTurnStarted, ThreadID: tid, TurnID: turnID},
						{Kind: agentproto.EventItemStarted, ThreadID: tid, TurnID: turnID, ItemID: itemID, ItemKind: "agent_message"},
						{Kind: agentproto.EventItemDelta, ThreadID: tid, TurnID: turnID, ItemID: itemID, ItemKind: "agent_message", Delta: reply},
						{Kind: agentproto.EventItemCompleted, ThreadID: tid, TurnID: turnID, ItemID: itemID, ItemKind: "agent_message", Delta: reply},
						{Kind: agentproto.EventTurnCompleted, ThreadID: tid, TurnID: turnID, Status: "completed"},
					},
				})
			}
			continue

		case nodehub.MethodSessionKillHeadless:
			var req nodehub.SessionKillRequest
			_ = json.Unmarshal(in.Payload, &req)
			p.mu.Lock()
			p.kills = append(p.kills, req)
			p.mu.Unlock()
			respPayload = map[string]any{"status": "ok"}
			ack, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, in.ID, in.Method, p.nodeID, respPayload, nil)
			_ = p.writeConnJSON(conn, ack)
			_ = p.sendEvent(nodehub.MethodSessionDisconnect, nodehub.SessionDisconnectEvent{
				InstanceID: req.InstanceID,
				Reason:     req.Reason,
			})
			continue

		case nodehub.MethodCatalogWorkspaces:
			respPayload = nodehub.CatalogWorkspacesResponse{
				Workspaces: map[string]time.Time{p.workRoot: time.Now().UTC()},
			}
		case nodehub.MethodCatalogThreads:
			respPayload = nodehub.CatalogThreadsResponse{
				Threads: []nodehub.CatalogThreadEntry{{
					ThreadID:     "thr-catalog-1",
					Name:         "Remote Catalog Thread",
					WorkspaceKey: p.workRoot,
					CWD:          p.workRoot,
					LastUsedAt:   time.Now().UTC(),
				}},
			}
		case nodehub.MethodFSList:
			respPayload, rpcErr = p.fsSvc.HandleFSListRPC(context.Background(), in.Payload)
		case nodehub.MethodGitImport:
			respPayload, rpcErr = p.fsSvc.HandleGitImportRPC(context.Background(), in.Payload)
		case nodehub.MethodGitWorktreeCreate:
			respPayload, rpcErr = p.fsSvc.HandleGitWorktreeCreateRPC(context.Background(), in.Payload)
		case nodehub.MethodFileStage:
			respPayload, rpcErr = p.fsSvc.HandleFileStageRPC(context.Background(), in.Payload)
		case nodehub.MethodFileExport:
			respPayload, rpcErr = p.fsSvc.HandleFileExportRPC(context.Background(), in.Payload)
		case nodehub.MethodPreviewSnapshot:
			respPayload, rpcErr = p.previewStore.HandlePreviewSnapshotRPC(context.Background(), in.Payload)
		case nodehub.MethodPreviewRead:
			respPayload, rpcErr = p.previewStore.HandlePreviewReadRPC(context.Background(), in.Payload)
		case nodehub.MethodPreviewCacheStatus:
			respPayload, rpcErr = p.previewStore.HandlePreviewCacheStatusRPC(context.Background())
		case nodehub.MethodPreviewCacheCleanup:
			respPayload, rpcErr = p.previewStore.HandlePreviewCacheCleanupRPC(context.Background(), in.Payload)
		}
		reply, _ := nodehub.NewEnvelope(nodehub.EnvelopeResp, in.ID, in.Method, p.nodeID, respPayload, rpcErr)
		_ = p.writeConnJSON(conn, reply)
	}
}

func setupRemoteSingleChatIntegration(t *testing.T) (
	app *App,
	gw *remoteSingleChatTestGateway,
	peer *mockRemoteEdgePeer,
	stopCalls *atomic.Int32,
	edgeWorkDir string,
	edgeStateDir string,
) {
	t.Helper()
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("ALL_PROXY", "")

	tmpRoot := t.TempDir()
	cfgPath := filepath.Join(tmpRoot, "config.json")
	t.Setenv(config.UnifiedConfigEnvPath, cfgPath)
	appCfg := config.DefaultAppConfig()
	appCfg.Feishu.Apps = []config.FeishuAppConfig{{
		ID:      "app-1",
		Name:    "Remote Bot",
		Enabled: func() *bool { v := true; return &v }(),
	}}
	if err := config.WriteAppConfig(cfgPath, appCfg); err != nil {
		t.Fatalf("WriteAppConfig: %v", err)
	}

	gw = &remoteSingleChatTestGateway{}
	app = New(":0", ":0", gw, agentproto.ServerIdentity{
		BinaryIdentity: agentproto.BinaryIdentity{Version: "1.0.0"},
		StartedAt:      time.Now().UTC(),
	})
	var localStopCount atomic.Int32
	app.stopProcess = func(int, time.Duration) error {
		localStopCount.Add(1)
		return nil
	}
	stopCalls = &localStopCount

	stateDir := filepath.Join(tmpRoot, "hub-state")
	_ = os.MkdirAll(stateDir, 0o755)
	app.ConfigureAdmin(AdminRuntimeOptions{ConfigPath: cfgPath})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: "/nonexistent/hub-cli",
		ConfigPath: cfgPath,
		KillGrace:  50 * time.Millisecond,
		Paths:      relayruntime.Paths{LogsDir: filepath.Join(tmpRoot, "logs"), StateDir: stateDir},
	})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = app.Shutdown(context.Background())
	})
	app.startIngressPump(ctx, nil)

	port := reserveTestLoopbackPort(t)
	app.nodeHubMu.Lock()
	app.nodeHubServeCtx = ctx
	app.nodeHubMu.Unlock()
	if err := app.ConfigureNodeHub(config.NodeHubSettings{
		Enabled:      true,
		BindHost:     "127.0.0.1",
		Port:         port,
		AllowedCIDRs: []string{"127.0.0.1/32"},
	}); err != nil {
		t.Fatalf("ConfigureNodeHub: %v", err)
	}
	nh := app.activeNodeHub()
	if nh == nil {
		t.Fatal("expected active NodeHub server")
	}

	edgeWorkDir = filepath.Join(tmpRoot, "edge-work")
	_ = os.MkdirAll(edgeWorkDir, 0o755)
	edgeStateDir = filepath.Join(tmpRoot, "edge-state")
	_ = os.MkdirAll(edgeStateDir, 0o755)

	backendsDetail := []team.NodeBackendCapability{
		{Backend: "codex", Installed: true, Version: "0.99.0"},
		{Backend: "claude", Installed: true, Version: "1.0.0"},
		{Backend: "opencode", Installed: false, Reason: "not installed"},
		{Backend: "deepseek", Installed: false, Reason: "not installed"},
		{Backend: "antigravity", Installed: false, Reason: "not installed"},
	}
	secret := pairTestEdgeNode(t, nh, "win-01", "Windows Dev", edgeWorkDir, backendsDetail)
	edgeCfg := node.NodeConfig{
		NodeID:           "win-01",
		DisplayName:      "Windows Dev",
		HubBaseURL:       nh.BaseURL(),
		NodeSecret:       secret,
		StateDir:         edgeStateDir,
		WorkspaceRootDir: edgeWorkDir,
	}.Normalized("")
	peer = &mockRemoteEdgePeer{
		t:            t,
		nodeID:       "win-01",
		baseURL:      nh.BaseURL(),
		nodeSecret:   secret,
		fsSvc:        node.NewFSService(edgeCfg),
		previewStore: node.NewPreviewStore(edgeStateDir),
		workRoot:     edgeWorkDir,
		autoStream:   true,
		replyText:    "remote ok",
	}
	peer.connect("boot-1", "1.0.0", backendsDetail)
	waitUntilRemoteTest(t, 3*time.Second, "win-01 online in nodehub", func() bool {
		return nh.Registry().IsOnline("win-01")
	})
	return app, gw, peer, stopCalls, edgeWorkDir, edgeStateDir
}

func TestRemoteSingleChatNodeSwitchModePreferencesAndStreaming(t *testing.T) {
	app, gw, peer, stopCalls, edgeWorkDir, _ := setupRemoteSingleChatIntegration(t)
	surfaceID := "feishu:app-1:user:ou_1"

	// Set global single-chat defaults (full_access + high reasoning) -> preserved across node/mode switches.
	app.service.SetSingleChatDefaults(agentproto.AccessModeFullAccess, "high")

	// 1. Switch to win-01 via /node command.
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/node win-01",
	})
	app.mu.Lock()
	snap := app.service.SurfaceSnapshot(surfaceID)
	app.mu.Unlock()
	if snap == nil || snap.NodeID != "win-01" || !snap.NodeOnline {
		t.Fatalf("expected snapshot bound to online win-01, got %#v", snap)
	}

	// 2. Trying to switch to uninstalled backend (opencode) on win-01 fails closed.
	beforeOps := len(gw.snapshotOps())
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/mode opencode",
	})
	app.mu.Lock()
	gotBackend := app.service.SurfaceSnapshot(surfaceID).Backend
	app.mu.Unlock()
	if gotBackend == agentproto.BackendOpenCode {
		t.Fatalf("expected /mode opencode to be rejected for win-01, got backend=%s", gotBackend)
	}
	ops := gw.snapshotOps()[beforeOps:]
	if len(ops) == 0 {
		t.Fatalf("expected error notice for uninstalled backend on remote node")
	}

	// 3. Switch to installed claude, then codex; verify DesiredAccessMode + closest-match resolution preserved.
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/mode claude",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionModeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		Text:             "/mode codex",
	})

	// 4. Open /list target picker (triggers prewarmRemoteCatalog) and start new session + prompt.
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionListInstances,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
	})
	// Attach remote workspace via /use thread from catalog -> starts remote session over WS.
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionUseThread,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		ThreadID:         "thr-catalog-1",
	})

	waitUntilRemoteTest(t, 4*time.Second, "remote session start + hello attach", func() bool {
		app.mu.Lock()
		s := app.service.SurfaceSnapshot(surfaceID)
		app.mu.Unlock()
		return s != nil && s.Attachment.InstanceID != "" && s.Dispatch.InstanceOnline && s.Attachment.SelectedThreadID == "thr-catalog-1"
	})

	app.mu.Lock()
	snap = app.service.SurfaceSnapshot(surfaceID)
	instID := snap.Attachment.InstanceID
	inst := app.service.Instance(instID)
	_, inLocalPool := app.managedHeadlessRuntime.Processes[instID]
	app.mu.Unlock()
	if inst == nil || inst.PID != 0 || inst.NodeID != "win-01" {
		t.Fatalf("expected remote instance with forced PID=0 and NodeID=win-01, got %#v", inst)
	}
	wantWK := state.FormatRemoteWorkspaceKey("win-01", edgeWorkDir)
	if inst.WorkspaceKey != wantWK {
		t.Fatalf("expected remote workspaceKey %q, got %q", wantWK, inst.WorkspaceKey)
	}
	if inLocalPool {
		t.Fatalf("remote session %s must NOT appear in managedHeadlessRuntime.Processes", instID)
	}

	peer.mu.Lock()
	if len(peer.starts) != 1 || peer.starts[0].AccessMode != agentproto.AccessModeFullAccess || peer.starts[0].ReasoningEffort != "high" {
		peer.mu.Unlock()
		t.Fatalf("expected StartSession with preserved AccessMode=full_access & ReasoningEffort=high, got %+v", peer.starts)
	}
	peer.mu.Unlock()

	// 5. Send prompt and verify streamed response arrives at gateway via remoteSessionIngress.
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_1",
		ActorUserID:      "ou_1",
		MessageID:        "msg-prompt-1",
		Text:             "hello remote",
	})
	waitUntilRemoteTest(t, 4*time.Second, "remote assistant final delivery", func() bool {
		for _, op := range gw.snapshotOps() {
			if op.Text == "remote ok" || bytes.Contains([]byte(op.CardBody), []byte("remote ok")) {
				return true
			}
		}
		return false
	})

	// 6. Kill remote session via DaemonCommandKillHeadless -> sends KillSession to Edge and NEVER calls stopProcess.
	app.mu.Lock()
	killEvents := app.handleDaemonCommandLocked(control.DaemonCommand{
		Kind:             control.DaemonCommandKillHeadless,
		InstanceID:       instID,
		SurfaceSessionID: surfaceID,
		NodeID:           "win-01",
	})
	app.mu.Unlock()
	if len(killEvents) != 0 {
		t.Fatalf("expected silent kill events, got %#v", killEvents)
	}
	waitUntilRemoteTest(t, 3*time.Second, "Edge KillSession received", func() bool {
		peer.mu.Lock()
		defer peer.mu.Unlock()
		return len(peer.kills) == 1 && peer.kills[0].InstanceID == instID
	})
	if stopCalls.Load() != 0 {
		t.Fatalf("expected 0 local stopProcess calls for remote session, got %d", stopCalls.Load())
	}

	// 7. Antigravity hub_dispatch fails closed with ERR_OAUTH_DISPATCH_FORBIDDEN.
	app.mu.Lock()
	if s := app.service.Surface(surfaceID); s != nil {
		s.PendingHeadless = &state.HeadlessLaunchRecord{
			InstanceID:   "inst-antigravity-deny",
			Backend:      agentproto.BackendAntigravity,
			WorkspaceKey: wantWK,
		}
	}
	oauthEvents := app.startManagedHeadlessLocked(control.DaemonCommand{
		Kind:                control.DaemonCommandStartHeadless,
		SurfaceSessionID:    surfaceID,
		InstanceID:          "inst-antigravity-deny",
		Backend:             agentproto.BackendAntigravity,
		NodeID:              "win-01",
		WorkspaceKey:        wantWK,
		RemoteModelSource:   team.ModelSourceHubDispatch,
		RemoteHubProviderID: "some-oauth",
	})
	if s := app.service.Surface(surfaceID); s != nil {
		s.PendingHeadless = nil
	}
	app.mu.Unlock()
	if len(oauthEvents) == 0 || oauthEvents[0].Notice == nil {
		t.Fatalf("expected fail-closed notice for antigravity hub_dispatch, got %#v", oauthEvents)
	}
	peer.mu.Lock()
	if len(peer.starts) != 1 {
		peer.mu.Unlock()
		t.Fatalf("expected antigravity hub_dispatch rejection before Edge StartSession, starts=%+v", peer.starts)
	}
	peer.mu.Unlock()
}

func TestRemoteSingleChatSilentIdleDisconnectActiveNoticeAndBootRestart(t *testing.T) {
	app, gw, peer, _, edgeWorkDir, _ := setupRemoteSingleChatIntegration(t)
	surfaceID := "feishu:app-1:user:ou_disconnect"
	wantWK := state.FormatRemoteWorkspaceKey("win-01", edgeWorkDir)

	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_disconnect",
		ActorUserID:      "ou_disconnect",
		Text:             "/node win-01",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionUseThread,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_disconnect",
		ActorUserID:      "ou_disconnect",
		ThreadID:         "thr-catalog-1",
	})
	waitUntilRemoteTest(t, 4*time.Second, "initial idle remote session attached", func() bool {
		app.mu.Lock()
		s := app.service.SurfaceSnapshot(surfaceID)
		app.mu.Unlock()
		return s != nil && s.Attachment.InstanceID != "" && s.Dispatch.InstanceOnline
	})
	app.mu.Lock()
	idleInstID := app.service.SurfaceSnapshot(surfaceID).Attachment.InstanceID
	app.mu.Unlock()

	// 1. Idle remote disconnect MUST be silent (zero offline notices emitted).
	opCountBeforeIdleDisconnect := len(gw.snapshotOps())
	if err := peer.sendEvent(nodehub.MethodSessionDisconnect, nodehub.SessionDisconnectEvent{
		InstanceID: idleInstID,
		Reason:     "idle_shutdown",
	}); err != nil {
		t.Fatal(err)
	}
	waitUntilRemoteTest(t, 3*time.Second, "idle remote session removed", func() bool {
		app.mu.Lock()
		inst := app.service.Instance(idleInstID)
		offline := inst != nil && !inst.Online
		app.mu.Unlock()
		return offline && !app.isRemoteSession(idleInstID)
	})
	time.Sleep(50 * time.Millisecond)
	for _, op := range gw.snapshotOps()[opCountBeforeIdleDisconnect:] {
		if bytes.Contains([]byte(op.CardTitle+op.CardBody+op.Text), []byte("离线")) ||
			bytes.Contains([]byte(op.CardTitle+op.CardBody+op.Text), []byte("中断")) {
			t.Fatalf("expected silent idle disconnect, got unexpected notice op: %+v", op)
		}
	}

	// 2. Active-turn disconnect MUST notify the user with /node local button when flexible.
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionUseThread,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_disconnect",
		ActorUserID:      "ou_disconnect",
		ThreadID:         "thr-catalog-1",
	})
	waitUntilRemoteTest(t, 4*time.Second, "second remote session attached", func() bool {
		app.mu.Lock()
		s := app.service.SurfaceSnapshot(surfaceID)
		app.mu.Unlock()
		return s != nil && s.Attachment.InstanceID != "" && s.Attachment.InstanceID != idleInstID && s.Dispatch.InstanceOnline
	})
	peer.mu.Lock()
	peer.autoStream = false
	peer.mu.Unlock()
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_disconnect",
		ActorUserID:      "ou_disconnect",
		MessageID:        "msg-active-1",
		Text:             "run long task",
	})
	waitUntilRemoteTest(t, 4*time.Second, "Edge receives long task prompt", func() bool {
		peer.mu.Lock()
		defer peer.mu.Unlock()
		return len(peer.cmds) > 0
	})
	opBeforeDrop := len(gw.snapshotOps())
	peer.closeConn()
	waitUntilRemoteTest(t, 4*time.Second, "active-turn disconnect notice emitted", func() bool {
		for _, op := range gw.snapshotOps()[opBeforeDrop:] {
			if bytes.Contains([]byte(op.CardTitle+op.CardBody), []byte("远端节点连接中断")) {
				return true
			}
		}
		return false
	})

	// Re-verify surface target node still resolves to win-01 via workspace key/bot setting.
	app.mu.Lock()
	surface := app.service.Surface(surfaceID)
	if surface != nil {
		surface.ClaimedWorkspaceKey = wantWK
	}
	app.mu.Unlock()

	// 3. Reconnect with a new BootID -> triggers ONE concise restart/update notice.
	opBeforeRestart := len(gw.snapshotOps())
	peer.connect("boot-2", "1.0.1", []team.NodeBackendCapability{{Backend: "codex", Installed: true}})
	waitUntilRemoteTest(t, 4*time.Second, "remote_node_restarted notice emitted", func() bool {
		count := 0
		for _, op := range gw.snapshotOps()[opBeforeRestart:] {
			if bytes.Contains([]byte(op.CardTitle+op.CardBody), []byte("远端节点重连")) {
				count++
			}
		}
		return count == 1
	})
}

func TestRemoteSingleChatDataPlaneExchangeSendFilePickerAndGit(t *testing.T) {
	app, gw, peer, _, edgeWorkDir, edgeStateDir := setupRemoteSingleChatIntegration(t)
	_ = peer
	surfaceID := "feishu:app-1:user:ou_dataplane"

	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_dataplane",
		ActorUserID:      "ou_dataplane",
		Text:             "/node win-01",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionUseThread,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_dataplane",
		ActorUserID:      "ou_dataplane",
		ThreadID:         "thr-catalog-1",
	})
	waitUntilRemoteTest(t, 4*time.Second, "remote data plane session online", func() bool {
		app.mu.Lock()
		s := app.service.SurfaceSnapshot(surfaceID)
		app.mu.Unlock()
		return s != nil && s.Attachment.InstanceID != "" && s.Dispatch.InstanceOnline
	})

	// 1. Inbound file staging: Hub local file -> Exchange -> Edge FSService.FileStage -> surface StagedFiles holds remote path.
	hubFile := filepath.Join(t.TempDir(), "spec-inbound.txt")
	if err := os.WriteFile(hubFile, []byte("inbound spec body"), 0o600); err != nil {
		t.Fatal(err)
	}
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionFileMessage,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_dataplane",
		ActorUserID:      "ou_dataplane",
		MessageID:        "msg-in-file",
		LocalPath:        hubFile,
		FileName:         "spec-inbound.txt",
	})
	app.mu.Lock()
	surface := app.service.Surface(surfaceID)
	var stagedRemotePath string
	if surface != nil {
		for _, f := range surface.StagedFiles {
			if f != nil {
				stagedRemotePath = f.LocalPath
			}
		}
	}
	app.mu.Unlock()
	if stagedRemotePath == "" || !bytes.Contains([]byte(stagedRemotePath), []byte(edgeStateDir)) {
		t.Fatalf("expected file staged into edge state dir %q, got %q", edgeStateDir, stagedRemotePath)
	}
	stagedBytes, err := os.ReadFile(stagedRemotePath)
	if err != nil || string(stagedBytes) != "inbound spec body" {
		t.Fatalf("unexpected staged remote file content=%q err=%v", string(stagedBytes), err)
	}

	// 2. Remote PathPicker (/sendfile) pre-warmed FSList + FileExport -> Exchange -> IMFileSender.
	reportPath := filepath.Join(edgeWorkDir, "report.txt")
	if err := os.WriteFile(reportPath, []byte("remote report content"), 0o600); err != nil {
		t.Fatal(err)
	}
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionSendFile,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_dataplane",
		ActorUserID:      "ou_dataplane",
	})
	app.mu.Lock()
	picker := app.service.InspectSurfaceRemoteActionContext(surfaceID, "")
	pickerObj := app.service.Surface(surfaceID)
	app.mu.Unlock()
	if picker.PathPickerCurrentPath != edgeWorkDir || pickerObj == nil {
		t.Fatalf("expected remote PathPicker initialized at %q, got %#v", edgeWorkDir, picker)
	}
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionSendFile,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_dataplane",
		ActorUserID:      "ou_dataplane",
		LocalPath:        reportPath,
	})
	// Direct DaemonCommandSendIMFile (or PathPicker select+confirm). Test both PathPicker flow via HandleSendFile confirm:
	app.mu.Lock()
	sendRes := app.handleSendIMFileCommandLocked(control.DaemonCommand{
		Kind:             control.DaemonCommandSendIMFile,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		NodeID:           "win-01",
		LocalPath:        reportPath,
	})
	app.mu.Unlock()
	if len(sendRes) == 0 || sendRes[0].Notice == nil || sendRes[0].Notice.Code != "send_file_sent" {
		t.Fatalf("expected send_file_sent notice, got %#v", sendRes)
	}
	sentFiles := gw.snapshotSentFiles()
	if len(sentFiles) == 0 || string(sentFiles[len(sentFiles)-1].Content) != "remote report content" {
		t.Fatalf("expected IMFileSender to receive remote report content, got %+v", sentFiles)
	}

	// 3. Remote GitImport & GitWorktreeCreate return node:win-01|<path> keys.
	bareOrigin := filepath.Join(t.TempDir(), "origin.git")
	runGitForTest(t, "", "init", "--bare", bareOrigin)
	runGitForTest(t, bareOrigin, "symbolic-ref", "HEAD", "refs/heads/main")
	seedWork := filepath.Join(t.TempDir(), "seed")
	runGitForTest(t, "", "clone", bareOrigin, seedWork)
	_ = os.WriteFile(filepath.Join(seedWork, "README.md"), []byte("hi\n"), 0o644)
	runGitForTest(t, seedWork, "config", "user.email", "test@example.com")
	runGitForTest(t, seedWork, "config", "user.name", "Test")
	runGitForTest(t, seedWork, "add", "README.md")
	runGitForTest(t, seedWork, "commit", "-m", "init")
	runGitForTest(t, seedWork, "push", "origin", "HEAD:main")

	app.mu.Lock()
	impEvents := app.handleGitWorkspaceImportCommandLocked(control.DaemonCommand{
		Kind:             control.DaemonCommandGitWorkspaceImport,
		SurfaceSessionID: surfaceID,
		PickerID:         "git-picker-1",
		NodeID:           "win-01",
		RepoURL:          bareOrigin,
		LocalPath:        edgeWorkDir,
		DirectoryName:    "cloned-app",
	})
	app.mu.Unlock()
	wantCloned := filepath.Join(edgeWorkDir, "cloned-app")
	if _, statErr := os.Stat(filepath.Join(wantCloned, "README.md")); statErr != nil {
		t.Fatalf("expected remote git clone at %q, err=%v events=%#v", wantCloned, statErr, impEvents)
	}

	app.mu.Lock()
	wtEvents := app.handleGitWorkspaceWorktreeCreateCommandLocked(control.DaemonCommand{
		Kind:             control.DaemonCommandGitWorkspaceWorktreeCreate,
		SurfaceSessionID: surfaceID,
		PickerID:         "wt-picker-1",
		NodeID:           "win-01",
		WorkspaceKey:     state.FormatRemoteWorkspaceKey("win-01", wantCloned),
		BranchName:       "feat/remote-wt",
		DirectoryName:    "cloned-app-wt",
	})
	app.mu.Unlock()
	wantWT := filepath.Join(edgeWorkDir, "cloned-app-wt")
	if _, statErr := os.Stat(filepath.Join(wantWT, "README.md")); statErr != nil {
		t.Fatalf("expected remote git worktree at %q, err=%v events=%#v", wantWT, statErr, wtEvents)
	}
	wantWTKey := state.FormatRemoteWorkspaceKey("win-01", wantWT)
	if len(wtEvents) == 0 || wtEvents[0].Notice == nil || !bytes.Contains([]byte(wtEvents[0].Notice.Text), []byte(wantWTKey)) {
		t.Fatalf("expected remote worktree notice mentioning %q, got %#v", wantWTKey, wtEvents)
	}
}

func runGitForTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

type countingFinalBlockPreviewer struct {
	mu    sync.Mutex
	calls []previewpkg.FinalBlockPreviewRequest
}

func (p *countingFinalBlockPreviewer) RewriteFinalBlock(_ context.Context, req previewpkg.FinalBlockPreviewRequest) (previewpkg.FinalBlockPreviewResult, error) {
	p.mu.Lock()
	p.calls = append(p.calls, req)
	p.mu.Unlock()
	return previewpkg.FinalBlockPreviewResult{Block: req.Block}, nil
}

func (p *countingFinalBlockPreviewer) snapshotCalls() []previewpkg.FinalBlockPreviewRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]previewpkg.FinalBlockPreviewRequest(nil), p.calls...)
}

func TestRemoteAuditGuardsPreviewUpgradeAndFirstMessageContext(t *testing.T) {
	app, _, _, _, _, edgeStateDir := setupRemoteSingleChatIntegration(t)

	// 1. Pre-configure bot capability settings on app-1 to target win-01 BEFORE any surface exists.
	app.mu.Lock()
	app.service.MaterializeBotCapabilitySettings([]state.BotCapabilitySettingsRecord{{
		GatewayID: "app-1",
		Backend:   agentproto.BackendCodex,
		NodeID:    "win-01",
	}})
	firstSurfaceID := "feishu:app-1:user:ou_first_msg"
	ctxInfo := app.service.InspectSurfaceRemoteActionContext(firstSurfaceID, "app-1")
	app.mu.Unlock()
	if ctxInfo.NodeID != "win-01" {
		t.Fatalf("expected InspectSurfaceRemoteActionContext before surface creation to resolve win-01, got %+v", ctxInfo)
	}

	// First-ever inbound file message must still stage to edgeStateDir when surface == nil.
	hubFile := filepath.Join(t.TempDir(), "first-msg.txt")
	if err := os.WriteFile(hubFile, []byte("first remote file"), 0o600); err != nil {
		t.Fatal(err)
	}
	preparedAction, err := app.prepareRemoteSingleChatActionBeforeLock(context.Background(), control.Action{
		Kind:             control.ActionFileMessage,
		GatewayID:        "app-1",
		SurfaceSessionID: firstSurfaceID,
		ChatID:           "ou_first_msg",
		ActorUserID:      "ou_first_msg",
		MessageID:        "msg-first-1",
		LocalPath:        hubFile,
		FileName:         "first-msg.txt",
	})
	if err != nil {
		t.Fatalf("prepareRemoteSingleChatActionBeforeLock: %v", err)
	}
	if preparedAction.LocalPath == hubFile || !bytes.Contains([]byte(preparedAction.LocalPath), []byte(edgeStateDir)) {
		t.Fatalf("expected first-message inbound file staged into edgeStateDir %q, got %q", edgeStateDir, preparedAction.LocalPath)
	}

	// 2. Final block previewer must NEVER run Hub OS FS rewrites for remote sessions (locked or unlocked).
	previewer := &countingFinalBlockPreviewer{}
	app.SetFinalBlockPreviewer(previewer)

	remoteSurfaceID := "feishu:app-1:user:ou_preview_remote"
	localSurfaceID := "feishu:app-local:user:ou_preview_local"
	app.mu.Lock()
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-remote-prev",
		NodeID:        "win-01",
		Backend:       agentproto.BackendCodex,
		Source:        string(state.InstanceSourceHeadless),
		WorkspaceKey:  state.FormatRemoteWorkspaceKey("win-01", "/remote/app"),
		WorkspaceRoot: "/remote/app",
		Online:        true,
	})
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-local-prev",
		Backend:       agentproto.BackendCodex,
		Source:        string(state.InstanceSourceHeadless),
		WorkspaceKey:  "/tmp/local-app",
		WorkspaceRoot: "/tmp/local-app",
		Online:        true,
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		GatewayID:        "app-1",
		SurfaceSessionID: remoteSurfaceID,
		ChatID:           "ou_preview_remote",
		ActorUserID:      "ou_preview_remote",
		InstanceID:       "inst-remote-prev",
	})
	app.service.ApplySurfaceAction(control.Action{
		Kind:             control.ActionAttachInstance,
		GatewayID:        "app-local",
		SurfaceSessionID: localSurfaceID,
		ChatID:           "ou_preview_local",
		ActorUserID:      "ou_preview_local",
		InstanceID:       "inst-local-prev",
	})
	errRemoteLocked := app.deliverUIEventWithContextMode(context.Background(), eventcontract.Event{
		Kind:             eventcontract.KindBlockCommitted,
		GatewayID:        "app-1",
		SurfaceSessionID: remoteSurfaceID,
		Block: &render.Block{
			InstanceID: "inst-remote-prev",
			ThreadID:   "thr-1",
			ItemID:     "item-1",
			Kind:       render.BlockAssistantMarkdown,
			Text:       "See [report](docs/report.md)",
			Final:      true,
		},
	}, true)
	app.mu.Unlock()
	if errRemoteLocked != nil {
		t.Fatalf("deliverUIEventWithContextMode(remote, locked): %v", errRemoteLocked)
	}
	if errRemoteUnlocked := app.deliverUIEventWithContextMode(context.Background(), eventcontract.Event{
		Kind:             eventcontract.KindBlockCommitted,
		GatewayID:        "app-1",
		SurfaceSessionID: remoteSurfaceID,
		Block: &render.Block{
			InstanceID: "inst-remote-prev",
			ThreadID:   "thr-1",
			ItemID:     "item-2",
			Kind:       render.BlockAssistantMarkdown,
			Text:       "See [report](docs/report.md)",
			Final:      true,
		},
	}, false); errRemoteUnlocked != nil {
		t.Fatalf("deliverUIEventWithContextMode(remote, unlocked): %v", errRemoteUnlocked)
	}
	if calls := previewer.snapshotCalls(); len(calls) != 2 || calls[0].NodeID != "win-01" || calls[1].NodeID != "win-01" {
		t.Fatalf("expected 2 finalBlockPreviewer calls with NodeID=win-01 for remote session, got %d (%+v)", len(calls), calls)
	}

	if errLocal := app.deliverUIEventWithContextMode(context.Background(), eventcontract.Event{
		Kind:             eventcontract.KindBlockCommitted,
		GatewayID:        "app-local",
		SurfaceSessionID: localSurfaceID,
		Block: &render.Block{
			InstanceID: "inst-local-prev",
			ThreadID:   "thr-loc",
			ItemID:     "item-loc",
			Kind:       render.BlockAssistantMarkdown,
			Text:       "See [local](docs/report.md)",
			Final:      true,
		},
	}, false); errLocal != nil {
		t.Fatalf("deliverUIEventWithContextMode(local): %v", errLocal)
	}
	if calls := previewer.snapshotCalls(); len(calls) != 3 || calls[2].SurfaceSessionID != localSurfaceID || calls[2].NodeID != "" {
		t.Fatalf("expected local session finalBlockPreviewer call with empty NodeID, got %+v", calls)
	}

	// 3. Hub CLI backend upgrade checks must ignore remote instances and remote-targeting surfaces.
	app.mu.Lock()
	remoteInst := app.service.Instance("inst-remote-prev")
	localInst := app.service.Instance("inst-local-prev")
	remoteSurf := app.service.Surface(remoteSurfaceID)
	localSurf := app.service.Surface(localSurfaceID)
	if backendAffectsInstance(agentproto.BackendCodex, remoteInst) {
		app.mu.Unlock()
		t.Fatal("expected backendAffectsInstance=false for remote node instance")
	}
	if !backendAffectsInstance(agentproto.BackendCodex, localInst) {
		app.mu.Unlock()
		t.Fatal("expected backendAffectsInstance=true for local headless codex instance")
	}
	if app.backendAffectsSurfaceLocked(agentproto.BackendCodex, remoteSurf) {
		app.mu.Unlock()
		t.Fatal("expected backendAffectsSurfaceLocked=false for remote-targeting surface")
	}
	if !app.backendAffectsSurfaceLocked(agentproto.BackendCodex, localSurf) {
		app.mu.Unlock()
		t.Fatal("expected backendAffectsSurfaceLocked=true for local codex surface")
	}
	app.mu.Unlock()
}

func TestRemoteCatalogPathPickerProtocolV2AndIncompatibleV1(t *testing.T) {
	app, gw, _, _, edgeWorkDir, _ := setupRemoteSingleChatIntegration(t)
	nh := app.activeNodeHub()
	if nh == nil {
		t.Fatal("expected active NodeHub")
	}
	surfaceID := "feishu:app-1:user:ou_catalog_picker"

	// 1. Protocol v2 /list shows remote catalog workspace & session immediately.
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_catalog_picker",
		ActorUserID:      "ou_catalog_picker",
		Text:             "/node win-01",
	})
	opBeforeList := len(gw.snapshotOps())
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionListInstances,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_catalog_picker",
		ActorUserID:      "ou_catalog_picker",
		Text:             "/list",
	})
	listOps := gw.snapshotOps()[opBeforeList:]
	var sawRemoteSession bool
	for _, op := range listOps {
		if remoteOpContains(op, "Remote Catalog Thread") && remoteOpContains(op, filepath.Base(edgeWorkDir)) {
			sawRemoteSession = true
			break
		}
	}
	if !sawRemoteSession {
		t.Fatalf("expected /list card to include remote catalog session & workspace, ops=%+v", listOps)
	}

	// 2. Protocol v2 node with empty DefaultWorkspaceRoot + non-existent WorkspaceRootDir still opens PathPicker under /workspace new dir.
	fakeHome := filepath.Join(t.TempDir(), "edge-home")
	if err := os.MkdirAll(filepath.Join(fakeHome, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", fakeHome)
	backendsDetail := []team.NodeBackendCapability{{Backend: "codex", Installed: true, Version: "0.99.0"}}
	emptySecret := pairTestEdgeNodeWithProtocol(t, nh, "linux-empty", "Linux Empty", "", nodehub.ProtocolVersion, backendsDetail)
	emptyEdgeCfg := node.NodeConfig{
		NodeID:           "linux-empty",
		DisplayName:      "Linux Empty",
		HubBaseURL:       nh.BaseURL(),
		NodeSecret:       emptySecret,
		StateDir:         filepath.Join(t.TempDir(), "empty-state"),
		WorkspaceRootDir: filepath.Join(t.TempDir(), "nonexistent-workspaces"),
	}.Normalized("")
	emptyPeer := &mockRemoteEdgePeer{
		t:          t,
		nodeID:     "linux-empty",
		baseURL:    nh.BaseURL(),
		nodeSecret: emptySecret,
		fsSvc:      node.NewFSService(emptyEdgeCfg),
		workRoot:   "",
	}
	emptyPeer.connectWithProtocol("boot-empty", "1.0.0", nodehub.ProtocolVersion, backendsDetail)
	waitUntilRemoteTest(t, 3*time.Second, "linux-empty online", func() bool {
		return nh.Registry().IsOnline("linux-empty")
	})

	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_catalog_picker",
		ActorUserID:      "ou_catalog_picker",
		Text:             "/node linux-empty",
	})
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionWorkspaceNewDir,
		GatewayID:        "app-1",
		SurfaceSessionID: surfaceID,
		ChatID:           "ou_catalog_picker",
		ActorUserID:      "ou_catalog_picker",
		Text:             "/workspace new dir",
	})
	app.mu.Lock()
	tpID := app.service.SurfaceUIRuntime(surfaceID).ActiveTargetPickerID
	app.mu.Unlock()
	if tpID == "" {
		t.Fatal("expected active TargetPicker after /workspace new dir on linux-empty")
	}

	opBeforePicker := len(gw.snapshotOps())
	app.HandleAction(context.Background(), control.Action{
		Kind:              control.ActionTargetPickerOpenPathPicker,
		GatewayID:         "app-1",
		SurfaceSessionID:  surfaceID,
		ChatID:            "ou_catalog_picker",
		ActorUserID:       "ou_catalog_picker",
		PickerID:          tpID,
		TargetPickerValue: control.FeishuTargetPickerPathFieldLocalDirectory,
	})
	app.mu.Lock()
	ctxInfo := app.service.InspectSurfaceRemoteActionContext(surfaceID, "app-1")
	app.mu.Unlock()
	if ctxInfo.PathPickerCurrentPath == "" {
		t.Fatalf("expected remote PathPicker to open cleanly without error, ctx=%+v ops=%+v", ctxInfo, gw.snapshotOps()[opBeforePicker:])
	}
	for _, op := range gw.snapshotOps()[opBeforePicker:] {
		if remoteOpContains(op, "远端目录暂未加载或节点离线") {
			t.Fatalf("unexpected opaque directory error card: %+v", op)
		}
	}

	// 3. Protocol v1 incompatible node: prewarm records ErrNodeIncompatible -> ListRemoteDirectory surfaces version mismatch,
	// and /node + /list + /workspace new dir warn or block clearly.
	legacySecret := pairTestEdgeNodeWithProtocol(t, nh, "edge-v1", "Legacy Edge", "", 1, backendsDetail)
	legacyPeer := &mockRemoteEdgePeer{
		t:          t,
		nodeID:     "edge-v1",
		baseURL:    nh.BaseURL(),
		nodeSecret: legacySecret,
		fsSvc:      node.NewFSService(emptyEdgeCfg),
		workRoot:   "",
	}
	legacyPeer.connectWithProtocol("boot-v1", "0.9.0", 1, backendsDetail)
	waitUntilRemoteTest(t, 3*time.Second, "edge-v1 online", func() bool {
		return nh.Registry().IsOnline("edge-v1")
	})

	app.prewarmRemoteDirectories(context.Background(), nh, "edge-v1", []string{"", "/"})
	_, _, _, fsErr := (daemonRemoteDirectoryLister{app: app}).ListRemoteDirectory("edge-v1", "/")
	if fsErr == nil || !bytes.Contains([]byte(fsErr.Error()), []byte("版本不兼容")) {
		t.Fatalf("expected ListRemoteDirectory to surface version incompatibility for protocol v1, got %v", fsErr)
	}

	legacySurfaceID := "feishu:app-1:user:ou_legacy"
	opBeforeLegacyNode := len(gw.snapshotOps())
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionNodeCommand,
		GatewayID:        "app-1",
		SurfaceSessionID: legacySurfaceID,
		ChatID:           "ou_legacy",
		ActorUserID:      "ou_legacy",
		Text:             "/node edge-v1",
	})
	var sawNodeWarn bool
	for _, op := range gw.snapshotOps()[opBeforeLegacyNode:] {
		if remoteOpContains(op, "版本与 Hub 不兼容") {
			sawNodeWarn = true
			break
		}
	}
	if !sawNodeWarn {
		t.Fatalf("expected /node edge-v1 warning about version incompatibility, ops=%+v", gw.snapshotOps()[opBeforeLegacyNode:])
	}

	opBeforeLegacyDir := len(gw.snapshotOps())
	app.HandleAction(context.Background(), control.Action{
		Kind:             control.ActionWorkspaceNewDir,
		GatewayID:        "app-1",
		SurfaceSessionID: legacySurfaceID,
		ChatID:           "ou_legacy",
		ActorUserID:      "ou_legacy",
		Text:             "/workspace new dir",
	})
	var sawBlocked bool
	for _, op := range gw.snapshotOps()[opBeforeLegacyDir:] {
		if remoteOpContains(op, "版本不兼容") {
			sawBlocked = true
			break
		}
	}
	if !sawBlocked {
		t.Fatalf("expected ActionWorkspaceNewDir blocked on protocol v1 node, ops=%+v", gw.snapshotOps()[opBeforeLegacyDir:])
	}
}

func remoteOpContains(op feishu.Operation, substr string) bool {
	if substr == "" {
		return false
	}
	needle := []byte(substr)
	if bytes.Contains([]byte(op.CardTitle+"\n"+op.CardBody+"\n"+op.Text), needle) {
		return true
	}
	if len(op.CardElements) > 0 {
		if encoded, err := json.Marshal(op.CardElements); err == nil && bytes.Contains(encoded, needle) {
			return true
		}
	}
	return false
}
