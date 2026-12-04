package daemon

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestLocalNodeDiagnosticsUseRegisteredCarrierAndHubLogLayout(t *testing.T) {
	app, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "node-local-diag", nil)
	ctx := context.Background()
	cfg := app.snapshotHeadlessRuntime()
	cfg.Paths.LogsDir = t.TempDir()
	cfg.Paths.DaemonLogFile = filepath.Join(cfg.Paths.LogsDir, "configured-daemon.log")
	app.SetHeadlessRuntime(cfg)
	if err := os.WriteFile(cfg.Paths.DaemonLogFile, []byte("HUB_ACTIVITY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const carrierID = "team-physical-carrier"
	const runID = "dmrun-diagnostic"
	const pid = 42424242
	if err := os.WriteFile(relayruntime.HeadlessLogPath(cfg.Paths, carrierID), []byte("RUN_ACTIVITY Authorization: Bearer private-diagnostic-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	slot := &teamCarrierSlot{runID: runID, carrierInstanceID: carrierID, roleID: "role-dm", backend: agentproto.BackendClaude, pid: pid, worktreePath: "/registered/cwd", isDirectChat: true}
	tr.Carrier.mu.Lock()
	tr.Carrier.slots["team-alias"] = slot
	tr.Carrier.carrierSlots[carrierID] = slot
	tr.Carrier.slots["remote"] = &teamCarrierSlot{runID: "remote-run", remoteBacked: true, pid: pid + 1}
	tr.Carrier.mu.Unlock()
	t.Cleanup(func() {
		tr.Carrier.mu.Lock()
		delete(tr.Carrier.slots, "team-alias")
		delete(tr.Carrier.slots, "remote")
		delete(tr.Carrier.carrierSlots, carrierID)
		tr.Carrier.mu.Unlock()
	})
	logs := doAdminTeamRequest(app, http.MethodGet, "/api/admin/nodes/node:local/logs", "")
	if logs.Code != http.StatusOK || !strings.Contains(logs.Body.String(), "HUB_ACTIVITY") {
		t.Fatalf("daemon log not read from configured paths: code=%d body=%s", logs.Code, logs.Body.String())
	}
	runLogs := doAdminTeamRequest(app, http.MethodGet, "/api/admin/nodes/node:local/logs?run_id="+runID, "")
	if runLogs.Code != http.StatusOK || !strings.Contains(runLogs.Body.String(), "RUN_ACTIVITY") || strings.Contains(runLogs.Body.String(), "private-diagnostic-token") {
		t.Fatalf("registered carrier log/redaction failed: code=%d body=%s", runLogs.Code, runLogs.Body.String())
	}
	procs := doAdminTeamRequest(app, http.MethodGet, "/api/admin/nodes/node:local/procs", "")
	var procResponse struct {
		Procs []team.ManagedProcInfo `json:"procs"`
	}
	if err := json.Unmarshal(procs.Body.Bytes(), &procResponse); err != nil {
		t.Fatal(err)
	}
	if procs.Code != http.StatusOK || len(procResponse.Procs) != 1 || procResponse.Procs[0].PID != pid || procResponse.Procs[0].Backend != "claude" || procResponse.Procs[0].RunID != runID {
		t.Fatalf("expected one real registered local DM carrier, got code=%d %+v", procs.Code, procResponse.Procs)
	}
	bundle := doAdminTeamRequest(app, http.MethodPost, "/api/admin/nodes/node:local/bundle", `{"runId":"`+runID+`"}`)
	var bundleResponse struct {
		Bundle team.ExchangeUploadRef `json:"bundle"`
	}
	if err := json.Unmarshal(bundle.Body.Bytes(), &bundleResponse); err != nil || bundle.Code != http.StatusOK {
		t.Fatalf("bundle failed: err=%v code=%d body=%s", err, bundle.Code, bundle.Body.String())
	}
	rc, _, err := tr.Exchange.Open(ctx, bundleResponse.Bundle.ObjectID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]string{}
	for _, entry := range zr.File {
		r, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil {
			t.Fatal(err)
		}
		entries[entry.Name] = string(content)
	}
	if !strings.Contains(entries["logs.txt"], "RUN_ACTIVITY") || strings.Contains(entries["logs.txt"], "private-diagnostic-token") || !strings.Contains(entries["procs.json"], "42424242") || !strings.Contains(entries["procs.json"], runID) {
		t.Fatalf("bundle must contain the same registered procs and redacted run log as endpoints: %+v", entries)
	}
}
