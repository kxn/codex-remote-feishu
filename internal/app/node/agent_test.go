package node

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

func TestNodePairConnectDoctorAndWorkspaceValidate(t *testing.T) {
	store, err := team.OpenStore(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfg := config.DefaultNodeHubSettings()
	cfg.Enabled = true
	cfg.BindHost = "127.0.0.1"
	cfg.Port = 0

	srv, err := nodehub.NewServer(cfg, store, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Bind(); err != nil {
		t.Fatal(err)
	}
	hubCtx, hubCancel := context.WithCancel(context.Background())
	defer func() {
		hubCancel()
		_ = srv.Shutdown(context.Background())
	}()
	go func() { _ = srv.Serve(hubCtx) }()

	tok, err := srv.Pairing().Issue(time.Minute, "edge-box-1", "Edge Box")
	if err != nil {
		t.Fatal(err)
	}

	nodeCfgPath := filepath.Join(t.TempDir(), "node-config.json")
	nodeCfg, err := Pair(context.Background(), PairOptions{
		HubBaseURL:   srv.BaseURL(),
		PairingToken: tok.Token,
		ConfigPath:   nodeCfgPath,
		AgentVersion: "0.9.9-test",
	})
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if nodeCfg.NodeID != "edge-box-1" || nodeCfg.NodeSecret == "" {
		t.Fatalf("unexpected paired config: %+v", nodeCfg)
	}

	agentCtx, agentCancel := context.WithCancel(context.Background())
	agent := NewAgent(nodeCfg, "0.9.9-test")
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.Run(agentCtx)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if srv.Registry().IsOnline("edge-box-1") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !srv.Registry().IsOnline("edge-box-1") {
		t.Fatal("timed out waiting for edge-box-1 to register online")
	}

	// Verify Hub -> Node doctor RPC.
	var docRep team.NodeDoctorReport
	if err := srv.Registry().Call(context.Background(), "edge-box-1", nodehub.MethodNodeDoctor, map[string]any{}, &docRep); err != nil {
		t.Fatalf("Call node.doctor: %v", err)
	}
	if docRep.NodeID != "edge-box-1" || !docRep.StateWritable {
		t.Fatalf("unexpected doctor report: %+v", docRep)
	}

	// Verify Hub -> Node workspace.validate RPC.
	wsDir := t.TempDir()
	var probe team.WorkspaceProbeResult
	if err := srv.Registry().Call(context.Background(), "edge-box-1", nodehub.MethodWorkspaceValidate, map[string]string{"path": wsDir}, &probe); err != nil {
		t.Fatalf("Call workspace.validate: %v", err)
	}
	if !probe.Exists || !probe.IsDir {
		t.Fatalf("expected existing dir probe, got %+v", probe)
	}

	// Shut down agent and verify node goes offline.
	agentCancel()
	<-agentDone

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !srv.Registry().IsOnline("edge-box-1") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if srv.Registry().IsOnline("edge-box-1") {
		t.Fatal("expected edge-box-1 offline after agent stopped")
	}
}
