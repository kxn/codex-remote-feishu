package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/install"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestSelfUpgradeBusyAdmissionAndChecksums(t *testing.T) {
	stateDir := t.TempDir()
	cfg := NodeConfig{
		NodeID:     "edge-ota-1",
		HubBaseURL: "http://127.0.0.1:9580",
		NodeSecret: "secret-123",
		StateDir:   stateDir,
	}.Normalized("")

	// Busy via active run.
	runMgr := NewRunManager(cfg, func(ctx context.Context, _ NodeConfig, req team.RunDispatchRequest, _ *MaterializedBackendEnv, _ func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		<-ctx.Done()
		return &team.RunDispatchResult{RunID: req.RunID, Status: string(team.RunCanceled)}, ctx.Err()
	})
	roleHome := t.TempDir()
	_, _, err := runMgr.StartRun(context.Background(), team.RunDispatchRequest{
		RunID:      "run-busy-1",
		ProjectID:  "proj-1",
		RoleID:     "role-1",
		Backend:    "codex",
		WorkDir:    roleHome,
		RoleHome:   roleHome,
		RuntimeDir: filepath.Join(roleHome, "runtime"),
	}, nil)
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	t.Cleanup(func() {
		runMgr.CancelAll()
		runMgr.WaitAll()
	})

	_, rpcErr := RunSelfUpgrade(context.Background(), SelfUpgradeOptions{
		Config: cfg,
		RunMgr: runMgr,
	}, nodehub.NodeSelfUpgradeRequest{
		TargetVersion: "v2.0.0",
		DownloadURL:   "/api/node/v1/binary/linux/amd64",
		SHA256:        strings.Repeat("a", 64),
	})
	if rpcErr == nil || rpcErr.Code != "node_busy" {
		t.Fatalf("expected node_busy when run active, got %+v", rpcErr)
	}

	// Busy via active interactive session.
	_, rpcErr = RunSelfUpgrade(context.Background(), SelfUpgradeOptions{
		Config:         cfg,
		ActiveSessions: 1,
	}, nodehub.NodeSelfUpgradeRequest{
		TargetVersion: "v2.0.0",
		DownloadURL:   "/api/node/v1/binary/linux/amd64",
		SHA256:        strings.Repeat("a", 64),
	})
	if rpcErr == nil || rpcErr.Code != "node_busy" {
		t.Fatalf("expected node_busy when session active, got %+v", rpcErr)
	}

	// SHA256 mismatch fails closed even with Force=true.
	payload := []byte("#!/bin/sh\necho v2.0.0\n")
	sum := sha256.Sum256(payload)
	goodSHA := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(nodehub.HeaderBinarySHA256, goodSHA)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	_, rpcErr = RunSelfUpgrade(context.Background(), SelfUpgradeOptions{
		Config:         cfg,
		ActiveSessions: 1,
		HTTPClient:     srv.Client(),
	}, nodehub.NodeSelfUpgradeRequest{
		TargetVersion: "v2.0.0",
		DownloadURL:   srv.URL + "/api/node/v1/binary/linux/amd64",
		SHA256:        strings.Repeat("b", 64),
		Force:         true,
	})
	if rpcErr == nil || rpcErr.Code != "SHA256_MISMATCH" {
		t.Fatalf("expected SHA256_MISMATCH, got %+v", rpcErr)
	}
}

func TestSelfUpgradeSmokeCheckAndDetachedSpawn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script smoke check fixture runs on Unix")
	}

	origExeFn := selfUpgradeExecutableFn
	origInspectFn := selfUpgradeInspectServiceFn
	origLaunchFn := selfUpgradeLaunchDetachedFn
	origDelay := selfUpgradeExitDelay
	t.Cleanup(func() {
		selfUpgradeExecutableFn = origExeFn
		selfUpgradeInspectServiceFn = origInspectFn
		selfUpgradeLaunchDetachedFn = origLaunchFn
		selfUpgradeExitDelay = origDelay
	})
	selfUpgradeExitDelay = 10 * time.Millisecond

	stateDir := t.TempDir()
	targetExe := filepath.Join(t.TempDir(), "codex-remote")
	if err := os.WriteFile(targetExe, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	selfUpgradeExecutableFn = func() (string, error) { return targetExe, nil }
	selfUpgradeInspectServiceFn = func(context.Context) (install.NodeServiceStatus, error) {
		return install.NodeServiceStatus{Installed: true, Running: true, ServiceName: install.NodeLinuxSystemdUnitName, Platform: "linux"}, nil
	}

	var serveBadExit bool
	goodBin := []byte("#!/bin/sh\necho v2.0.0\n")
	badBin := []byte("#!/bin/sh\nexit 1\n")

	var gotNodeID, gotNodeSecret, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotNodeID = r.Header.Get(nodehub.HeaderNodeID)
		gotNodeSecret = r.Header.Get(nodehub.HeaderNodeSecret)
		gotAuth = r.Header.Get(nodehub.HeaderAuthorization)
		body := goodBin
		if serveBadExit {
			body = badBin
		}
		sum := sha256.Sum256(body)
		w.Header().Set(nodehub.HeaderBinarySHA256, hex.EncodeToString(sum[:]))
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	cfg := NodeConfig{
		NodeID:     "edge-smoke-1",
		HubBaseURL: srv.URL,
		NodeSecret: "node-secret-xyz",
		StateDir:   stateDir,
	}.Normalized("")

	// 1. Failing smoke check aborts before spawn.
	serveBadExit = true
	spawned := false
	selfUpgradeLaunchDetachedFn = func(opts relayruntime.DetachedCommandOptions) (int, error) {
		spawned = true
		return 1001, nil
	}
	_, rpcErr := RunSelfUpgrade(context.Background(), SelfUpgradeOptions{Config: cfg}, nodehub.NodeSelfUpgradeRequest{
		TargetVersion: "v2.0.0",
		DownloadURL:   "/api/node/v1/binary/linux/amd64",
	})
	if rpcErr == nil || rpcErr.Code != "SMOKE_CHECK_FAILED" || spawned {
		t.Fatalf("expected SMOKE_CHECK_FAILED without spawn, got rpcErr=%+v spawned=%v", rpcErr, spawned)
	}

	// 2. Passing smoke check spawns detached apply-upgrade and triggers exit hook.
	serveBadExit = false
	var launchedOpts relayruntime.DetachedCommandOptions
	selfUpgradeLaunchDetachedFn = func(opts relayruntime.DetachedCommandOptions) (int, error) {
		launchedOpts = opts
		return 2026, nil
	}
	exited := make(chan int, 1)
	resp, rpcErr := RunSelfUpgrade(context.Background(), SelfUpgradeOptions{
		Config: cfg,
		OnExit: func(code int) { exited <- code },
	}, nodehub.NodeSelfUpgradeRequest{
		TargetVersion: "v2.0.0",
		DownloadURL:   "/api/node/v1/binary/linux/amd64",
	})
	if rpcErr != nil {
		t.Fatalf("RunSelfUpgrade failed: %+v", rpcErr)
	}
	if !resp.Accepted || resp.TargetVersion != "v2.0.0" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if gotNodeID != "edge-smoke-1" || gotNodeSecret != "node-secret-xyz" || gotAuth != "Bearer node-secret-xyz" {
		t.Fatalf("missing auth headers: id=%q secret=%q auth=%q", gotNodeID, gotNodeSecret, gotAuth)
	}
	joinedArgs := strings.Join(launchedOpts.Args, " ")
	for _, want := range []string{
		"node apply-upgrade",
		"--target " + targetExe,
		"--backup " + targetExe + ".bak",
		"--service-managed=true",
		"--staged ",
	} {
		if !strings.Contains(joinedArgs, want) {
			t.Fatalf("apply-upgrade args %q missing %q", joinedArgs, want)
		}
	}
	select {
	case code := <-exited:
		if code != 0 {
			t.Fatalf("expected exit code 0, got %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for scheduled exit callback")
	}
}

func TestApplyUpgradeSwapAndRollbackOnServiceFailure(t *testing.T) {
	origStopFn := selfUpgradeStopServiceFn
	origStartFn := selfUpgradeStartServiceFn
	origInspectFn := selfUpgradeInspectServiceFn
	origLaunchFn := selfUpgradeLaunchDetachedFn
	origAliveFn := selfUpgradeProcessAliveFn
	origSleepFn := selfUpgradeSleepFn
	t.Cleanup(func() {
		selfUpgradeStopServiceFn = origStopFn
		selfUpgradeStartServiceFn = origStartFn
		selfUpgradeInspectServiceFn = origInspectFn
		selfUpgradeLaunchDetachedFn = origLaunchFn
		selfUpgradeProcessAliveFn = origAliveFn
		selfUpgradeSleepFn = origSleepFn
	})
	selfUpgradeSleepFn = func(time.Duration) {}
	selfUpgradeProcessAliveFn = func(int) bool { return false }

	dir := t.TempDir()
	target := filepath.Join(dir, "codex-remote")
	backup := filepath.Join(dir, "codex-remote.bak")
	staged := filepath.Join(dir, "staged-codex-remote")

	if err := os.WriteFile(target, []byte("v1-old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("v2-new"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Service-managed happy path via CLI entrypoint.
	var stopCalls, startCalls int32
	selfUpgradeStopServiceFn = func(context.Context) error {
		atomic.AddInt32(&stopCalls, 1)
		return nil
	}
	selfUpgradeStartServiceFn = func(context.Context) error {
		atomic.AddInt32(&startCalls, 1)
		return nil
	}
	selfUpgradeInspectServiceFn = func(context.Context) (install.NodeServiceStatus, error) {
		return install.NodeServiceStatus{Installed: true, Running: true}, nil
	}

	var stdout bytes.Buffer
	if err := RunMain(context.Background(), []string{
		"apply-upgrade",
		"--target", target,
		"--backup", backup,
		"--service-managed=true",
		"--staged", staged,
	}, nil, &stdout, &stdout, "v2.0.0"); err != nil {
		t.Fatalf("node apply-upgrade failed: %v", err)
	}
	gotTarget, _ := os.ReadFile(target)
	gotBackup, _ := os.ReadFile(backup)
	if string(gotTarget) != "v2-new" || string(gotBackup) != "v1-old" {
		t.Fatalf("unexpected swap contents: target=%q backup=%q", gotTarget, gotBackup)
	}
	if atomic.LoadInt32(&stopCalls) != 1 || atomic.LoadInt32(&startCalls) != 1 {
		t.Fatalf("expected 1 stop and 1 start, got stop=%d start=%d", stopCalls, startCalls)
	}

	// 2. Service-managed start failure triggers automatic rollback + restart.
	stagedV3 := filepath.Join(dir, "staged-v3-broken")
	if err := os.WriteFile(stagedV3, []byte("v3-broken"), 0o755); err != nil {
		t.Fatal(err)
	}
	startAttempt := 0
	selfUpgradeStartServiceFn = func(context.Context) error {
		startAttempt++
		if startAttempt == 1 {
			return errors.New("start failed for v3")
		}
		return nil
	}
	err := ApplyUpgrade(context.Background(), ApplyUpgradeOptions{
		TargetPath:     target,
		BackupPath:     backup,
		ServiceManaged: true,
		StagedPath:     stagedV3,
	})
	if err == nil {
		t.Fatal("expected ApplyUpgrade to return error on failed start")
	}
	restored, _ := os.ReadFile(target)
	if string(restored) != "v2-new" {
		t.Fatalf("expected rollback to restore v2-new, got %q", restored)
	}
	if startAttempt != 2 {
		t.Fatalf("expected rollback to restart service (startAttempt=%d)", startAttempt)
	}

	// 3. Non-service-managed detached re-exec path.
	stagedV4 := filepath.Join(dir, "staged-v4-detached")
	if err := os.WriteFile(stagedV4, []byte("v4-detached"), 0o755); err != nil {
		t.Fatal(err)
	}
	var relaunched relayruntime.DetachedCommandOptions
	selfUpgradeLaunchDetachedFn = func(opts relayruntime.DetachedCommandOptions) (int, error) {
		relaunched = opts
		return 7777, nil
	}
	selfUpgradeProcessAliveFn = func(pid int) bool { return pid == 7777 }
	if err := ApplyUpgrade(context.Background(), ApplyUpgradeOptions{
		TargetPath:     target,
		BackupPath:     backup,
		ServiceManaged: false,
		StagedPath:     stagedV4,
		ConfigPath:     filepath.Join(dir, "node-config.json"),
	}); err != nil {
		t.Fatalf("ApplyUpgrade detached: %v", err)
	}
	if relaunched.BinaryPath != target || !strings.Contains(strings.Join(relaunched.Args, " "), "node run --config") {
		t.Fatalf("unexpected detached relaunch opts: %+v", relaunched)
	}
}

func TestRunSelfUpgradeRoutesThroughSupervisorHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script smoke check fixture runs on Unix")
	}

	origExeFn := selfUpgradeExecutableFn
	origInspectFn := selfUpgradeInspectServiceFn
	origHelperFn := selfUpgradeLaunchHelperFn
	origDetachedFn := selfUpgradeLaunchDetachedFn
	origDelay := selfUpgradeExitDelay
	t.Cleanup(func() {
		selfUpgradeExecutableFn = origExeFn
		selfUpgradeInspectServiceFn = origInspectFn
		selfUpgradeLaunchHelperFn = origHelperFn
		selfUpgradeLaunchDetachedFn = origDetachedFn
		selfUpgradeExitDelay = origDelay
	})
	selfUpgradeExitDelay = 10 * time.Millisecond

	stateDir := t.TempDir()
	targetExe := filepath.Join(t.TempDir(), "codex-remote")
	if err := os.WriteFile(targetExe, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	selfUpgradeExecutableFn = func() (string, error) { return targetExe, nil }
	selfUpgradeInspectServiceFn = func(context.Context) (install.NodeServiceStatus, error) {
		return install.NodeServiceStatus{
			Installed:   true,
			Running:     true,
			ServiceName: install.NodeLinuxSystemdUnitName,
			Platform:    "linux",
			Detail:      "systemd user (active=active mainPID=1234)",
		}, nil
	}

	goodBin := []byte("#!/bin/sh\necho v2.0.0\n")
	sum := sha256.Sum256(goodBin)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(nodehub.HeaderBinarySHA256, hex.EncodeToString(sum[:]))
		_, _ = w.Write(goodBin)
	}))
	defer srv.Close()

	var helperOpts install.NodeUpgradeHelperLaunchOptions
	selfUpgradeLaunchHelperFn = func(_ context.Context, opts install.NodeUpgradeHelperLaunchOptions) (install.NodeUpgradeHelperLaunchResult, error) {
		helperOpts = opts
		return install.NodeUpgradeHelperLaunchResult{UnitName: "codex-remote-node-upgrade-helper-test.service"}, nil
	}
	selfUpgradeLaunchDetachedFn = func(relayruntime.DetachedCommandOptions) (int, error) {
		t.Fatal("expected supervisor helper launcher instead of raw detached spawn")
		return 0, nil
	}

	cfg := NodeConfig{
		NodeID:     "edge-supervisor-1",
		HubBaseURL: srv.URL,
		NodeSecret: "node-secret-xyz",
		StateDir:   stateDir,
	}.Normalized("")

	exited := make(chan int, 1)
	resp, rpcErr := RunSelfUpgrade(context.Background(), SelfUpgradeOptions{
		Config: cfg,
		OnExit: func(code int) { exited <- code },
	}, nodehub.NodeSelfUpgradeRequest{
		TargetVersion: "v2.0.0",
		DownloadURL:   "/api/node/v1/binary/linux/amd64",
	})
	if rpcErr != nil {
		t.Fatalf("RunSelfUpgrade failed: %+v", rpcErr)
	}
	if !resp.Accepted {
		t.Fatalf("expected Accepted=true, got %+v", resp)
	}
	if !helperOpts.ServiceStatus.Installed || !strings.Contains(helperOpts.ServiceStatus.Detail, "systemd user") {
		t.Fatalf("expected ServiceStatus passed to helper launcher, got %+v", helperOpts.ServiceStatus)
	}
	if !strings.Contains(strings.Join(helperOpts.Args, " "), "--service-managed=true") {
		t.Fatalf("expected --service-managed=true in args: %#v", helperOpts.Args)
	}
	select {
	case code := <-exited:
		if code != 0 {
			t.Fatalf("expected exit code 0, got %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for scheduled exit callback")
	}
}

func TestApplyUpgradeHealthyViaTargetProcessWhenServiceInspectLags(t *testing.T) {
	origStopFn := selfUpgradeStopServiceFn
	origStartFn := selfUpgradeStartServiceFn
	origInspectFn := selfUpgradeInspectServiceFn
	origSleepFn := selfUpgradeSleepFn
	origTimeout := selfUpgradeVerifyHealthTimeout
	origTargetRunningFn := selfUpgradeTargetRunningFn
	t.Cleanup(func() {
		selfUpgradeStopServiceFn = origStopFn
		selfUpgradeStartServiceFn = origStartFn
		selfUpgradeInspectServiceFn = origInspectFn
		selfUpgradeSleepFn = origSleepFn
		selfUpgradeVerifyHealthTimeout = origTimeout
		selfUpgradeTargetRunningFn = origTargetRunningFn
	})

	selfUpgradeSleepFn = func(time.Duration) {}
	selfUpgradeVerifyHealthTimeout = 100 * time.Millisecond

	dir := t.TempDir()
	target := filepath.Join(dir, "codex-remote.exe")
	backup := filepath.Join(dir, "codex-remote.exe.bak")
	staged := filepath.Join(dir, "staged-codex-remote.exe")
	if err := os.WriteFile(target, []byte("v1-old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("v2-new"), 0o755); err != nil {
		t.Fatal(err)
	}

	var stopCalls, startCalls int32
	selfUpgradeStopServiceFn = func(context.Context) error {
		atomic.AddInt32(&stopCalls, 1)
		return nil
	}
	selfUpgradeStartServiceFn = func(context.Context) error {
		atomic.AddInt32(&startCalls, 1)
		return nil
	}
	selfUpgradeInspectServiceFn = func(context.Context) (install.NodeServiceStatus, error) {
		return install.NodeServiceStatus{Installed: true, Running: false, ServiceName: install.NodeWindowsTaskName, Detail: "windows scheduled task"}, nil
	}
	var targetChecks int32
	selfUpgradeTargetRunningFn = func(path string, excludePIDs ...int) bool {
		atomic.AddInt32(&targetChecks, 1)
		return path == target && len(excludePIDs) >= 2 && excludePIDs[0] == 4321
	}

	if err := ApplyUpgrade(context.Background(), ApplyUpgradeOptions{
		TargetPath:     target,
		BackupPath:     backup,
		ServiceManaged: true,
		OldPID:         4321,
		StagedPath:     staged,
		ConfigPath:     filepath.Join(dir, "node-config.json"),
	}); err != nil {
		t.Fatalf("expected ApplyUpgrade to succeed via stable target process check, got: %v", err)
	}
	gotTarget, _ := os.ReadFile(target)
	if string(gotTarget) != "v2-new" {
		t.Fatalf("expected v2-new preserved without rollback, got %q", gotTarget)
	}
	if atomic.LoadInt32(&stopCalls) != 1 || atomic.LoadInt32(&startCalls) != 1 {
		t.Fatalf("expected 1 stop and 1 start (no rollback), got stop=%d start=%d", stopCalls, startCalls)
	}
	if atomic.LoadInt32(&targetChecks) < 2 {
		t.Fatalf("expected stability re-check on target process, got %d call(s)", targetChecks)
	}
}

func TestApplyUpgradeRollsBackWhenServiceAndTargetProcessBothAbsent(t *testing.T) {
	origStopFn := selfUpgradeStopServiceFn
	origStartFn := selfUpgradeStartServiceFn
	origInspectFn := selfUpgradeInspectServiceFn
	origSleepFn := selfUpgradeSleepFn
	origTimeout := selfUpgradeVerifyHealthTimeout
	origTargetRunningFn := selfUpgradeTargetRunningFn
	t.Cleanup(func() {
		selfUpgradeStopServiceFn = origStopFn
		selfUpgradeStartServiceFn = origStartFn
		selfUpgradeInspectServiceFn = origInspectFn
		selfUpgradeSleepFn = origSleepFn
		selfUpgradeVerifyHealthTimeout = origTimeout
		selfUpgradeTargetRunningFn = origTargetRunningFn
	})

	selfUpgradeSleepFn = func(time.Duration) {}
	selfUpgradeVerifyHealthTimeout = 30 * time.Millisecond

	dir := t.TempDir()
	target := filepath.Join(dir, "codex-remote.exe")
	backup := filepath.Join(dir, "codex-remote.exe.bak")
	staged := filepath.Join(dir, "staged-codex-remote.exe")
	if err := os.WriteFile(target, []byte("v1-old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("v2-broken"), 0o755); err != nil {
		t.Fatal(err)
	}

	var stopCalls, startCalls int32
	selfUpgradeStopServiceFn = func(context.Context) error {
		atomic.AddInt32(&stopCalls, 1)
		return nil
	}
	selfUpgradeStartServiceFn = func(context.Context) error {
		atomic.AddInt32(&startCalls, 1)
		return nil
	}
	selfUpgradeInspectServiceFn = func(context.Context) (install.NodeServiceStatus, error) {
		return install.NodeServiceStatus{Installed: true, Running: false, ServiceName: install.NodeWindowsTaskName, Detail: "windows scheduled task"}, nil
	}
	selfUpgradeTargetRunningFn = func(string, ...int) bool {
		return false
	}

	err := ApplyUpgrade(context.Background(), ApplyUpgradeOptions{
		TargetPath:     target,
		BackupPath:     backup,
		ServiceManaged: true,
		OldPID:         4321,
		StagedPath:     staged,
		ConfigPath:     filepath.Join(dir, "node-config.json"),
	})
	if err == nil {
		t.Fatal("expected rollback error when both service inspection and target process report not running")
	}
	restored, _ := os.ReadFile(target)
	if string(restored) != "v1-old" {
		t.Fatalf("expected rollback to restore v1-old, got %q", restored)
	}
	if atomic.LoadInt32(&stopCalls) != 2 || atomic.LoadInt32(&startCalls) != 2 {
		t.Fatalf("expected stop+start before health fail AND stop+start rollback, got stop=%d start=%d", stopCalls, startCalls)
	}
}
