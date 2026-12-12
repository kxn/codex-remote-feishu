package nodehub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func openTestWSRegistryPair(t *testing.T, r *Registry, nodeID string) (*websocket.Conn, func()) {
	t.Helper()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(done)
		conn, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		r.ServeWSConn(ctx, nodeID, conn)
	}))
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		cancel()
		srv.Close()
		t.Fatalf("ws dial %s: %v", nodeID, err)
	}
	cleanup := func() {
		_ = client.Close()
		cancel()
		srv.Close()
		// WebSockets are hijacked connections. Wait for storage cleanup before
		// the caller closes the test database.
		<-done
	}
	return client, cleanup
}

func waitRegistryOnline(t *testing.T, r *Registry, nodeID string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if r.IsOnline(nodeID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("node %s did not become online in time", nodeID)
}

func TestRegisteredNodeCompatibilityMatchesStoredRecord(t *testing.T) {
	for _, tt := range []struct {
		name              string
		protocol          int
		version, arch, fp string
		want              team.NodeCompatibilityStatus
	}{
		{"legacy", 1, "v1.0.0", runtime.GOARCH, "fp-old", team.NodeCompatibilityIncompatible},
		{"new protocol", ProtocolVersion + 1, "v2.1.0", runtime.GOARCH, "fp", team.NodeCompatibilityUpdateRecommended},
		{"version mismatch", ProtocolVersion, "v2.0.5", runtime.GOARCH, "fp", team.NodeCompatibilityUpdateRecommended},
		{"equivalent version", ProtocolVersion, "2.1.0", runtime.GOARCH, "fp", team.NodeCompatibilityCompatible},
		{"same platform", ProtocolVersion, "v2.1.0", runtime.GOARCH, "fp-node", team.NodeCompatibilityUpdateRecommended},
		{"other platform", ProtocolVersion, "v2.1.0", "other", "fp-node", team.NodeCompatibilityCompatible},
		{"partial re-registration", ProtocolVersion, "", "", "", team.NodeCompatibilityCompatible},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store, err := team.OpenStore(filepath.Join(t.TempDir(), "team.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if tt.version == "" {
				_, err = store.UpsertNode(context.Background(), team.NodeRecord{
					ID: "edge", OS: runtime.GOOS, Arch: runtime.GOARCH, AgentVersion: "v2.1.0", ProtocolVersion: ProtocolVersion, BuildFingerprint: "fp",
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			registry := NewRegistry(store)
			registry.SetHubIdentity("v2.1.0", "fp")
			client, cleanup := openTestWSRegistryPair(t, registry, "edge")
			defer cleanup()
			waitRegistryOnline(t, registry, "edge")
			env, err := NewEnvelope(EnvelopeReq, "reg", MethodNodeRegister, "edge", RegisterPayload{OS: runtime.GOOS, Arch: tt.arch, AgentVersion: tt.version, ProtocolVersion: tt.protocol, BuildFingerprint: tt.fp}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := client.WriteJSON(env); err != nil {
				t.Fatal(err)
			}
			var reply Envelope
			if err := client.ReadJSON(&reply); err != nil {
				t.Fatal(err)
			}
			var ack struct {
				Compatibility team.NodeCompatibilityStatus `json:"compatibility"`
			}
			if err := json.Unmarshal(reply.Payload, &ack); err != nil {
				t.Fatal(err)
			}
			rec, err := store.GetNode(context.Background(), "edge")
			if err != nil {
				t.Fatal(err)
			}
			current := registry.Compatibility("edge")
			stored := ComputeNodeCompatibility("v2.1.0", "fp", rec)
			if ack.Compatibility != tt.want || current.Status != tt.want || current != stored {
				t.Fatalf("want %s, ack=%s live=%+v stored=%+v", tt.want, ack.Compatibility, current, stored)
			}
			blocked := tt.want == team.NodeCompatibilityIncompatible
			if err := registry.CheckCompatibility("edge"); current.MaintenanceUpgradeOnly != blocked || errors.Is(err, ErrNodeIncompatible) != blocked || (!blocked && err != nil) {
				t.Fatalf("unexpected compatibility gate: %v", err)
			}
		})
	}
	localReport := ComputeNodeCompatibility("v2.1.0", "fp-a", team.NodeRecord{
		ID:              team.LocalNodeID,
		ProtocolVersion: 1,
		AgentVersion:    "old",
	})
	if localReport.Status != team.NodeCompatibilityCompatible {
		t.Fatalf("local node must always be compatible, got %+v", localReport)
	}
}

func TestIncompatibleLegacyV1NodeBlocksRunsAndSessionsButAllowsDiagnosticsAndOTA(t *testing.T) {
	store, err := team.OpenStore(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	r := NewRegistry(store)
	r.SetHubIdentity("v2.2.0", "hub-fp")
	client, cleanup := openTestWSRegistryPair(t, r, "legacy-v1")
	defer cleanup()
	waitRegistryOnline(t, r, "legacy-v1")

	// Simulate a legacy v1 frame where ProtocolVersion inside payload is omitted (0)
	// and Envelope.V == 1.
	regEnv, err := NewEnvelope(EnvelopeReq, "reg-v1", MethodNodeRegister, "legacy-v1", RegisterPayload{
		OS: "linux", Arch: "amd64", Hostname: "oldbox", AgentVersion: "v1.4.0", BootID: "boot-old",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	regEnv.V = 1
	if err := client.WriteJSON(regEnv); err != nil {
		t.Fatal(err)
	}
	var regAck Envelope
	if err := client.ReadJSON(&regAck); err != nil {
		t.Fatal(err)
	}
	if regAck.Error != nil {
		t.Fatalf("register ack error: %v", regAck.Error)
	}

	compat := r.Compatibility("legacy-v1")
	if compat.Status != team.NodeCompatibilityIncompatible || compat.ProtocolVersion != 1 || !compat.MaintenanceUpgradeOnly {
		t.Fatalf("unexpected compat report: %+v", compat)
	}
	if err := r.CheckCompatibility("legacy-v1"); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("expected ErrNodeIncompatible, got %v", err)
	}

	// Serve allowed maintenance/diagnostic RPCs on the node side.
	var mu sync.Mutex
	var seenMethods []string
	go func() {
		for {
			var in Envelope
			if err := client.ReadJSON(&in); err != nil {
				return
			}
			mu.Lock()
			seenMethods = append(seenMethods, in.Method)
			mu.Unlock()
			var payload any
			switch in.Method {
			case MethodNodeDoctor:
				payload = team.NodeDoctorReport{NodeID: "legacy-v1", StateWritable: true}
			case MethodLogsTail:
				payload = map[string]any{"lines": []string{"line-1"}}
			case MethodNodeSelfUpgrade:
				payload = NodeSelfUpgradeResponse{Accepted: true, TargetVersion: "v2.2.0"}
			}
			resp, _ := NewEnvelope(EnvelopeResp, in.ID, in.Method, "legacy-v1", payload, nil)
			_ = client.WriteJSON(resp)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Blocked calls must fail fast with ErrNodeIncompatible without reaching WS wire.
	prov := NewRemoteNodeProvider("legacy-v1", r, "http://127.0.0.1")
	if _, err := prov.EnsureSlotAndRun(ctx, &team.RunDispatchRequest{RunID: "r1"}, nil); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("StartRun should return ErrNodeIncompatible, got %v", err)
	}
	if _, err := prov.PrepareRunContext(ctx, &team.PrepareRunRequest{ProjectID: "p1", RoleID: "dev"}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("PrepareRunContext should return ErrNodeIncompatible, got %v", err)
	}
	if _, err := r.StartSession(ctx, "legacy-v1", SessionStartRequest{InstanceID: "s1", Backend: "codex", WorkDir: "/tmp"}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("StartSession should return ErrNodeIncompatible, got %v", err)
	}
	if err := r.KillSession(ctx, "legacy-v1", SessionKillRequest{InstanceID: "s1"}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("KillSession should return ErrNodeIncompatible, got %v", err)
	}
	if err := r.SendSessionCommand(ctx, "legacy-v1", SessionCommandEnvelope{InstanceID: "s1", Command: agentproto.Command{Kind: agentproto.CommandPromptSend}}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("SendSessionCommand should return ErrNodeIncompatible, got %v", err)
	}
	if _, err := r.CatalogWorkspaces(ctx, "legacy-v1", CatalogWorkspacesRequest{Backend: "codex"}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("CatalogWorkspaces should return ErrNodeIncompatible, got %v", err)
	}
	if _, err := r.CatalogThreads(ctx, "legacy-v1", CatalogThreadsRequest{Backend: "codex"}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("CatalogThreads should return ErrNodeIncompatible, got %v", err)
	}
	if _, err := r.FSList(ctx, "legacy-v1", FSListRequest{}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("FSList should return ErrNodeIncompatible, got %v", err)
	}
	if _, err := r.GitImport(ctx, "legacy-v1", GitImportRequest{RepoURL: "https://x/y.git", TargetDir: "/tmp/y"}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("GitImport should return ErrNodeIncompatible, got %v", err)
	}
	if _, err := r.GitWorktreeCreate(ctx, "legacy-v1", GitWorktreeCreateRequest{RepoDir: "/tmp/y", WorktreeDir: "/tmp/w", Branch: "feat"}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("GitWorktreeCreate should return ErrNodeIncompatible, got %v", err)
	}
	if _, err := r.FileStage(ctx, "legacy-v1", FileStageRequest{ExchangeID: "ex-1"}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("FileStage should return ErrNodeIncompatible, got %v", err)
	}
	if _, err := r.FileExport(ctx, "legacy-v1", FileExportRequest{Path: "/tmp/a.txt"}); !errors.Is(err, ErrNodeIncompatible) {
		t.Fatalf("FileExport should return ErrNodeIncompatible, got %v", err)
	}

	// Doctor, Logs, and SelfUpgrade must still succeed!
	if doc, err := prov.Doctor(ctx); err != nil || !doc.StateWritable {
		t.Fatalf("Doctor should succeed on incompatible node, doc=%+v err=%v", doc, err)
	}
	if lines, err := prov.TailLogs(ctx, &team.LogTailRequest{MaxLines: 10}); err != nil || len(lines) != 1 {
		t.Fatalf("TailLogs should succeed on incompatible node, lines=%v err=%v", lines, err)
	}
	var upgResp NodeSelfUpgradeResponse
	if err := r.Call(ctx, "legacy-v1", MethodNodeSelfUpgrade, NodeSelfUpgradeRequest{
		TargetVersion: "v2.2.0", DownloadURL: "http://127.0.0.1/bin", SHA256: "abc",
	}, &upgResp); err != nil || !upgResp.Accepted {
		t.Fatalf("MethodNodeSelfUpgrade should succeed on incompatible node, resp=%+v err=%v", upgResp, err)
	}

	mu.Lock()
	gotMethods := append([]string(nil), seenMethods...)
	mu.Unlock()
	expected := []string{MethodNodeDoctor, MethodLogsTail, MethodNodeSelfUpgrade}
	if !reflect.DeepEqual(gotMethods, expected) {
		t.Fatalf("blocked methods leaked onto WS wire: got=%v want=%v", gotMethods, expected)
	}
}

func TestBootIDRestartDetectionAcrossReconnectAndHubRestart(t *testing.T) {
	store, err := team.OpenStore(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	sendRegister := func(client *websocket.Conn, id string, p RegisterPayload) {
		t.Helper()
		env, err := NewEnvelope(EnvelopeReq, id, MethodNodeRegister, "node-a", p, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.WriteJSON(env); err != nil {
			t.Fatal(err)
		}
		var ack Envelope
		if err := client.ReadJSON(&ack); err != nil {
			t.Fatal(err)
		}
		if ack.Error != nil {
			t.Fatalf("register %s error: %v", id, ack.Error)
		}
	}

	r1 := NewRegistry(store)
	r1.SetHubIdentity("v2.0.0", "fp-hub")
	restarts := make(chan NodeRestartEvent, 4)
	r1.SetRestartHandler(func(ev NodeRestartEvent) {
		// Re-entering Registry must never deadlock (must run outside Registry.mu).
		_ = r1.IsOnline(ev.NodeID)
		_ = r1.Compatibility(ev.NodeID)
		restarts <- ev
	})

	// 1. First boot ("boot-1", "v2.0.0") -> persists details, NO restart event.
	c1, clean1 := openTestWSRegistryPair(t, r1, "node-a")
	waitRegistryOnline(t, r1, "node-a")
	sendRegister(c1, "reg-1", RegisterPayload{
		DisplayName:          "Linux Worker",
		OS:                   "linux",
		Arch:                 "amd64",
		Hostname:             "wk-01",
		AgentVersion:         "v2.0.0",
		BootID:               "boot-1",
		BuildFingerprint:     "fp-1",
		ProtocolVersion:      ProtocolVersion,
		DefaultWorkspaceRoot: "/srv/workspaces",
		InstallMode:          "systemd",
		ExecutablePath:       "/usr/local/bin/codex-remote",
		Backends:             []string{"codex"},
		BackendsDetail: []team.NodeBackendCapability{
			{Backend: "codex", Installed: true, Version: "0.42.0", BinaryPath: "/usr/bin/codex"},
		},
		LocalProfilesDetail: map[string][]team.NodeLocalProfileSummary{
			"codex": {{ID: "work", Name: "work", Model: "gpt-5.4", Available: true}},
		},
	})
	clean1()

	// Verify DB persistence of extended discovery fields.
	rec, err := store.GetNode(context.Background(), "node-a")
	if err != nil {
		t.Fatal(err)
	}
	if rec.BootID != "boot-1" || rec.ProtocolVersion != 2 || rec.DefaultWorkspaceRoot != "/srv/workspaces" ||
		rec.InstallMode != "systemd" || rec.ExecutablePath != "/usr/local/bin/codex-remote" ||
		!strings.Contains(rec.BackendsDetailJSON, `"0.42.0"`) || !strings.Contains(rec.LocalProfilesDetailJSON, `"gpt-5.4"`) {
		t.Fatalf("unexpected persisted node record after register: %+v", rec)
	}

	// 2. Network reconnect with SAME boot_id ("boot-1") -> NO restart event!
	c2, clean2 := openTestWSRegistryPair(t, r1, "node-a")
	waitRegistryOnline(t, r1, "node-a")
	sendRegister(c2, "reg-2", RegisterPayload{
		OS: "linux", Arch: "amd64", Hostname: "wk-01", AgentVersion: "v2.0.0", BootID: "boot-1", ProtocolVersion: ProtocolVersion,
	})
	// Also test Heartbeat updating extended details cleanly.
	hbEnv, _ := NewEnvelope(EnvelopeReq, "hb-1", MethodNodeHeartbeat, "node-a", HeartbeatPayload{
		AgentVersion:         "v2.0.0",
		BootID:               "boot-1",
		DefaultWorkspaceRoot: "/srv/workspaces-v2",
	}, nil)
	if err := c2.WriteJSON(hbEnv); err != nil {
		t.Fatal(err)
	}
	var hbAck Envelope
	if err := c2.ReadJSON(&hbAck); err != nil {
		t.Fatal(err)
	}
	if hbAck.Error != nil {
		t.Fatalf("heartbeat error: %v", hbAck.Error)
	}
	recHB, err := store.GetNode(context.Background(), "node-a")
	if err != nil || recHB.DefaultWorkspaceRoot != "/srv/workspaces-v2" {
		t.Fatalf("expected heartbeat details persisted, got %+v err=%v", recHB, err)
	}
	select {
	case ev := <-restarts:
		t.Fatalf("transient reconnect with same boot_id must not emit restart event, got %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}
	clean2()

	// 3. Process restart with NEW boot_id ("boot-2") and same version ("v2.0.0").
	c3, clean3 := openTestWSRegistryPair(t, r1, "node-a")
	waitRegistryOnline(t, r1, "node-a")
	sendRegister(c3, "reg-3", RegisterPayload{
		OS: "linux", Arch: "amd64", Hostname: "wk-01", AgentVersion: "v2.0.0", BootID: "boot-2", ProtocolVersion: ProtocolVersion,
	})
	select {
	case ev := <-restarts:
		if ev.NodeID != "node-a" || ev.PreviousBootID != "boot-1" || ev.CurrentBootID != "boot-2" || ev.VersionChanged || ev.PreviousVersion != "v2.0.0" || ev.CurrentVersion != "v2.0.0" {
			t.Fatalf("unexpected process restart event: %+v", ev)
		}
		if ev.DisplayName != "Linux Worker" {
			t.Fatalf("expected retained DisplayName 'Linux Worker', got %q", ev.DisplayName)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected NodeRestartEvent on boot_id change")
	}
	clean3()
	r1.CloseAll()

	// 4. Hub restarts (new Registry with empty in-memory nodeMeta) + node connects with OTA upgrade ("boot-3", "v2.1.0").
	r2 := NewRegistry(store)
	r2.SetHubIdentity("v2.1.0", "fp-hub-2")
	restarts2 := make(chan NodeRestartEvent, 2)
	r2.SetRestartHandler(func(ev NodeRestartEvent) {
		_ = r2.Compatibility(ev.NodeID)
		restarts2 <- ev
	})
	c4, clean4 := openTestWSRegistryPair(t, r2, "node-a")
	defer clean4()
	waitRegistryOnline(t, r2, "node-a")
	sendRegister(c4, "reg-4", RegisterPayload{
		OS: "linux", Arch: "amd64", Hostname: "wk-01", AgentVersion: "v2.1.0", BootID: "boot-3", ProtocolVersion: ProtocolVersion,
	})
	select {
	case ev := <-restarts2:
		if !ev.VersionChanged || ev.PreviousVersion != "v2.0.0" || ev.CurrentVersion != "v2.1.0" || ev.PreviousBootID != "boot-2" || ev.CurrentBootID != "boot-3" {
			t.Fatalf("unexpected OTA restart event across hub restart: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected NodeRestartEvent across hub restart from persisted store.GetNode boot_id")
	}
}

func TestSessionsRPCsAndConnectionFencing(t *testing.T) {
	r := NewRegistry(nil)
	r.SetHubIdentity("v2.0.0", "")

	events := make(chan string, 16)
	disconnects := make(chan string, 8)
	r.SetSessionEventHandler(func(nodeID, sessionID string, evt agentproto.Event) {
		// Verify callback can re-enter Registry without deadlock.
		_ = r.IsOnline(nodeID)
		events <- nodeID + ":" + sessionID + ":" + string(evt.Kind) + ":" + evt.Delta
	})
	r.SetSessionDisconnectHandler(func(nodeID, sessionID, reason string) {
		_ = r.IsOnline(nodeID)
		disconnects <- nodeID + ":" + sessionID + ":" + reason
	})

	c1, clean1 := openTestWSRegistryPair(t, r, "edge-1")
	defer clean1()
	waitRegistryOnline(t, r, "edge-1")

	var c1WriteMu sync.Mutex
	writeC1 := func(v any) error {
		c1WriteMu.Lock()
		defer c1WriteMu.Unlock()
		return c1.WriteJSON(v)
	}

	// Register node as v2.
	regEnv, _ := NewEnvelope(EnvelopeReq, "reg-s", MethodNodeRegister, "edge-1", RegisterPayload{
		OS: "windows", Arch: "amd64", Hostname: "WIN", AgentVersion: "v2.0.0", BootID: "b1", ProtocolVersion: ProtocolVersion,
	}, nil)
	if err := writeC1(regEnv); err != nil {
		t.Fatal(err)
	}
	var regAck Envelope
	if err := c1.ReadJSON(&regAck); err != nil {
		t.Fatal(err)
	}

	// Node RPC responder for session & data-plane methods.
	go func() {
		for {
			var in Envelope
			if err := c1.ReadJSON(&in); err != nil {
				return
			}
			var payload any
			switch in.Method {
			case MethodSessionStartHeadless:
				var req SessionStartRequest
				_ = json.Unmarshal(in.Payload, &req)
				payload = SessionStartResponse{Accepted: true, InstanceID: req.InstanceID, WorkDir: req.WorkDir}
			case MethodSessionKillHeadless, MethodSessionCommand:
				payload = map[string]any{"status": "ok"}
			case MethodCatalogWorkspaces:
				payload = CatalogWorkspacesResponse{Workspaces: map[string]time.Time{"/repo/app": time.Unix(1700000000, 0).UTC()}}
			case MethodCatalogThreads:
				payload = CatalogThreadsResponse{Threads: []CatalogThreadEntry{{ThreadID: "thr-1", Name: "First"}}}
			case MethodFSList:
				payload = FSListResponse{OS: "windows", Path: `C:\`, Roots: []FSEntry{{Name: `C:\`, Path: `C:\`, IsDir: true}}}
			case MethodGitImport:
				payload = GitImportResponse{WorkspacePath: `C:\ws\app`, Branch: "main"}
			case MethodGitWorktreeCreate:
				payload = GitWorktreeCreateResponse{WorktreePath: `C:\ws\app-wt`, Branch: "feat/x"}
			case MethodFileStage:
				payload = FileStageResponse{LocalPath: `C:\stage\spec.md`, SizeBytes: 42}
			case MethodFileExport:
				payload = FileExportResponse{ExchangeID: "ex-9", URI: "exchange://ex-9", Filename: "out.txt", SizeBytes: 99}
			}
			ack, _ := NewEnvelope(EnvelopeResp, in.ID, in.Method, "edge-1", payload, nil)
			_ = writeC1(ack)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Exercise all 10 outbound RPC helpers.
	if res, err := r.StartSession(ctx, "edge-1", SessionStartRequest{InstanceID: "sess-1", Backend: "codex", WorkDir: `C:\repo`}); err != nil || !res.Accepted {
		t.Fatalf("StartSession: res=%+v err=%v", res, err)
	}
	if err := r.SendSessionCommand(ctx, "edge-1", SessionCommandEnvelope{InstanceID: "sess-1", Command: agentproto.Command{Kind: agentproto.CommandPromptSend}}); err != nil {
		t.Fatalf("SendSessionCommand: %v", err)
	}
	if ws, err := r.CatalogWorkspaces(ctx, "edge-1", CatalogWorkspacesRequest{Backend: "codex"}); err != nil || len(ws.Workspaces) != 1 {
		t.Fatalf("CatalogWorkspaces: %+v err=%v", ws, err)
	}
	if th, err := r.CatalogThreads(ctx, "edge-1", CatalogThreadsRequest{Backend: "codex"}); err != nil || len(th.Threads) != 1 || th.Threads[0].ThreadID != "thr-1" {
		t.Fatalf("CatalogThreads: %+v err=%v", th, err)
	}
	if fs, err := r.FSList(ctx, "edge-1", FSListRequest{}); err != nil || fs.OS != "windows" || len(fs.Roots) != 1 {
		t.Fatalf("FSList: %+v err=%v", fs, err)
	}
	if gi, err := r.GitImport(ctx, "edge-1", GitImportRequest{RepoURL: "https://example.com/a.git", TargetDir: "app"}); err != nil || gi.Branch != "main" {
		t.Fatalf("GitImport: %+v err=%v", gi, err)
	}
	if gw, err := r.GitWorktreeCreate(ctx, "edge-1", GitWorktreeCreateRequest{RepoDir: `C:\ws\app`, WorktreeDir: `C:\ws\app-wt`, Branch: "feat/x"}); err != nil || gw.WorktreePath == "" {
		t.Fatalf("GitWorktreeCreate: %+v err=%v", gw, err)
	}
	if st, err := r.FileStage(ctx, "edge-1", FileStageRequest{ExchangeID: "ex-1", Filename: "spec.md"}); err != nil || st.SizeBytes != 42 {
		t.Fatalf("FileStage: %+v err=%v", st, err)
	}
	if ex, err := r.FileExport(ctx, "edge-1", FileExportRequest{Path: `C:\ws\out.txt`}); err != nil || ex.ExchangeID != "ex-9" {
		t.Fatalf("FileExport: %+v err=%v", ex, err)
	}

	// Stream an event batch from active connection c1 -> arrives at handler.
	evEnv, _ := NewEnvelope(EnvelopeEvent, "", MethodSessionEvents, "edge-1", agentproto.EventBatch{
		InstanceID: "sess-1",
		Events:     []agentproto.Event{{Kind: agentproto.EventItemDelta, Delta: "hello"}},
	}, nil)
	if err := writeC1(evEnv); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-events:
		if got != "edge-1:sess-1:item.delta:hello" {
			t.Fatalf("unexpected session event: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fenced session event")
	}

	// Fencing check: events for an unknown/unfenced session or via a stale conn must be dropped.
	staleConn := &nodeConn{id: 999999, nodeID: "edge-1", disconnected: make(chan struct{})}
	r.HandleSessionEvent(staleConn, evEnv)
	r.HandleSessionDisconnect(staleConn, Envelope{Payload: []byte(`{"instance_id":"sess-1","reason":"stale"}`)})
	unfencedEnv, _ := NewEnvelope(EnvelopeEvent, "", MethodSessionEvents, "edge-1", agentproto.EventBatch{
		InstanceID: "sess-unknown",
		Events:     []agentproto.Event{{Kind: agentproto.EventItemDelta, Delta: "rogue"}},
	}, nil)
	if err := writeC1(unfencedEnv); err != nil {
		t.Fatal(err)
	}
	select {
	case unexpected := <-events:
		t.Fatalf("expected stale/unfenced event to be dropped, got %q", unexpected)
	case unexpected := <-disconnects:
		t.Fatalf("expected stale disconnect to be dropped, got %q", unexpected)
	case <-time.After(150 * time.Millisecond):
	}

	// Explicit KillSession works, and closing WS drops bound session via node_disconnected.
	if err := r.KillSession(ctx, "edge-1", SessionKillRequest{InstanceID: "sess-1", Reason: "done"}); err != nil {
		t.Fatalf("KillSession: %v", err)
	}
	clean1()
	select {
	case got := <-disconnects:
		if got != "edge-1:sess-1:node_disconnected" {
			t.Fatalf("unexpected disconnect notification: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected disconnect notification when WS connection drops")
	}
}
