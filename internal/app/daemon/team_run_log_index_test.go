package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func newRunLogIndexTestRuntime(t *testing.T, paths relayruntime.Paths) (*App, *TeamCarrierRuntime, *int) {
	t.Helper()
	app := New(":0", ":0", nil, agentproto.ServerIdentity{})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{BinaryPath: "test-carrier", Paths: paths})
	runtime := NewTeamCarrierRuntime(app, nil)
	starts := 0
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		starts++
		if err := os.MkdirAll(opts.Paths.LogsDir, 0o755); err != nil {
			return 0, err
		}
		if err := os.WriteFile(relayruntime.HeadlessLogPath(opts.Paths, opts.InstanceID), []byte("PERSISTED_CARRIER_LOG\n"), 0o600); err != nil {
			return 0, err
		}
		runtime.mu.Lock()
		slot := runtime.slots[opts.InstanceID]
		runtime.mu.Unlock()
		slot.helloOnce.Do(func() { close(slot.helloCh) })
		return 42424242, nil
	}
	return app, runtime, &starts
}

func TestLocalRunLogIndexSurvivesWarmReuseRetirementAndRestart(t *testing.T) {
	paths := relayruntime.Paths{StateDir: t.TempDir(), LogsDir: t.TempDir()}
	_, runtime, starts := newRunLogIndexTestRuntime(t, paths)
	req := team.CarrierLaunchRequest{RunID: "dmrun-first", InstanceID: "team-physical-dm", ProjectID: "dm-scope", RoleID: "role", Backend: agentproto.BackendCodex, WorktreePath: t.TempDir(), RoleHomeDir: t.TempDir(), IsDirectChat: true}
	if _, err := runtime.Launch(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	runtime.mu.Lock()
	slot := runtime.slots[req.InstanceID]
	slot.connID = 7
	slot.idle = true
	delete(runtime.slots, req.InstanceID)
	runtime.idleSlots[warmSlotKey(req.ProjectID, req.RoleID, "", false)] = slot
	runtime.mu.Unlock()
	second := req
	second.RunID = "dmrun-second"
	second.InstanceID = "team-new-alias"
	if _, err := runtime.Launch(context.Background(), second); err != nil {
		t.Fatal(err)
	}
	if *starts != 1 {
		t.Fatalf("expected physical carrier reuse, started %d carriers", *starts)
	}
	// Retiring the physical carrier discards all transient slot/alias metadata.
	runtime.mu.Lock()
	runtime.slots = map[string]*teamCarrierSlot{}
	runtime.carrierSlots = map[string]*teamCarrierSlot{}
	runtime.idleSlots = map[string]*teamCarrierSlot{}
	runtime.mu.Unlock()
	restarted := New(":0", ":0", nil, agentproto.ServerIdentity{})
	restartedPaths := paths
	restartedPaths.LogsDir = t.TempDir()
	restarted.SetHeadlessRuntime(HeadlessRuntimeConfig{Paths: restartedPaths})
	physicalPath := relayruntime.HeadlessLogPath(paths, req.InstanceID)
	for _, runID := range []string{req.RunID, second.RunID} {
		path, exact := restarted.localNodeLogSource(context.Background(), runID)
		if !exact || path != physicalPath {
			t.Fatalf("persisted alias mapping for %s: path=%s exact=%v", runID, path, exact)
		}
		lines, err := restarted.localNodeLogs(context.Background(), team.LogTailRequest{RunID: runID})
		if err != nil || !strings.Contains(strings.Join(lines, "\n"), "PERSISTED_CARRIER_LOG") {
			t.Fatalf("historical DM log after restart: lines=%v err=%v", lines, err)
		}
	}
}

func TestLocalRunLogIndexFailureDoesNotBlockLaunchAndFallbackIsExplicit(t *testing.T) {
	root := t.TempDir()
	blockedIndexDir := filepath.Join(root, "diagnostics")
	if err := os.WriteFile(blockedIndexDir, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := relayruntime.Paths{StateDir: root, LogsDir: t.TempDir()}
	app, runtime, _ := newRunLogIndexTestRuntime(t, paths)
	req := team.CarrierLaunchRequest{RunID: "dmrun-index-failed", InstanceID: "team-live", RoleID: "role", Backend: agentproto.BackendCodex, WorktreePath: t.TempDir(), RoleHomeDir: t.TempDir(), IsDirectChat: true}
	if pid, err := runtime.Launch(context.Background(), req); err != nil || pid == 0 {
		t.Fatalf("diagnostic failure must not block a healthy task: pid=%d err=%v", pid, err)
	}
	if err := os.WriteFile(filepath.Join(paths.LogsDir, "codex-remote-relayd.log"), []byte("DAEMON_FALLBACK\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, err := app.localNodeLogs(context.Background(), team.LogTailRequest{RunID: "missing-run"})
	if err != nil || !strings.Contains(strings.Join(lines, "\n"), "已回退 daemon 日志") || !strings.Contains(strings.Join(lines, "\n"), "DAEMON_FALLBACK") {
		t.Fatalf("missing index should return explicit diagnostic fallback: lines=%v err=%v", lines, err)
	}
}

func TestLocalRunLogIndexRetentionFollowsLogsAndHasFixedBound(t *testing.T) {
	paths := relayruntime.Paths{StateDir: t.TempDir(), LogsDir: t.TempDir()}
	physical := relayruntime.HeadlessLogPath(paths, "physical")
	if err := os.WriteFile(physical, []byte("log"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries := make([]runLogIndexEntry, 0, maxRunLogIndexEntries+2)
	for i := 0; i < maxRunLogIndexEntries+1; i++ {
		entries = append(entries, runLogIndexEntry{RunID: fmt.Sprintf("old-%d", i), LogPath: physical, RecordedAt: time.Now().Add(-time.Duration(i+1) * time.Minute)})
	}
	entries = append([]runLogIndexEntry{{RunID: "deleted-log", LogPath: filepath.Join(paths.LogsDir, "removed.log")}}, entries...)
	data, _ := json.Marshal(entries)
	indexPath := runLogIndexPath(paths)
	if err := os.MkdirAll(filepath.Dir(indexPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeRunLogIndex(paths, "newest", "physical"); err != nil {
		t.Fatal(err)
	}
	retained, err := readRunLogIndex(indexPath)
	if err != nil || len(retained) != maxRunLogIndexEntries || retained[0].RunID != "newest" {
		t.Fatalf("bounded index: count=%d err=%v", len(retained), err)
	}
	for _, entry := range retained {
		if entry.RunID == "deleted-log" {
			t.Fatal("index retained a log already removed by log retention")
		}
	}
}

func TestLocalRunLogIndexConcurrentLaunchesRetainEveryMapping(t *testing.T) {
	paths := relayruntime.Paths{StateDir: t.TempDir(), LogsDir: t.TempDir()}
	if err := os.WriteFile(relayruntime.HeadlessLogPath(paths, "physical"), []byte("log"), 0o600); err != nil {
		t.Fatal(err)
	}
	const count = 12
	results := make(chan error, count)
	for i := 0; i < count; i++ {
		go func(i int) { results <- writeRunLogIndex(paths, fmt.Sprintf("parallel-run-%d", i), "physical") }(i)
	}
	for i := 0; i < count; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	entries, err := readRunLogIndex(runLogIndexPath(paths))
	if err != nil || len(entries) != count {
		t.Fatalf("concurrent registration lost history: count=%d err=%v", len(entries), err)
	}
}
