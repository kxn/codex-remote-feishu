package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/install"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	maxNodeBinaryDownloadBytes = 512 << 20 // 512 MiB sanity cap
	defaultExitDelay           = 250 * time.Millisecond
)

var (
	selfUpgradeExecutableFn        = defaultSelfExecutablePath
	selfUpgradeInspectServiceFn    = install.InspectNodeService
	selfUpgradeStopServiceFn       = install.StopNodeService
	selfUpgradeStartServiceFn      = install.StartNodeService
	selfUpgradeLaunchHelperFn      = install.StartNodeUpgradeHelperProcess
	selfUpgradeLaunchDetachedFn    = relayruntime.StartDetachedCommand
	selfUpgradeProcessAliveFn      = defaultNodeProcessAlive
	selfUpgradeExitFn              = os.Exit
	selfUpgradeExitDelay           = defaultExitDelay
	selfUpgradeSleepFn             = time.Sleep
	selfUpgradeVerifyHealthTimeout = defaultVerifyHealthTimeout()
	selfUpgradeTargetRunningFn     = defaultNodeTargetProcessRunning

	selfUpgradeMu     sync.Mutex
	selfUpgradeActive bool
)

type SelfUpgradeOptions struct {
	Config         NodeConfig
	ConfigPath     string
	AgentVersion   string
	RunMgr         *RunManager
	ActiveSessions int
	HTTPClient     *http.Client
	OnBeforeExit   func()
	OnExit         func(int)
}

type ApplyUpgradeOptions struct {
	TargetPath      string
	BackupPath      string
	ServiceManaged  bool
	OldPID          int
	StagedPath      string
	ConfigPath      string
	CleanupTaskName string
}

// handleSelfUpgradeRPC adapts nodehub.MethodNodeSelfUpgrade envelopes for Agent.handleRPCRequest.
func (a *Agent) handleSelfUpgradeRPC(ctx context.Context, raw json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.NodeSelfUpgradeRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	return a.HandleSelfUpgrade(ctx, req)
}

// HandleSelfUpgrade validates busy runs/sessions, downloads & verifies the new binary,
// runs a `--version` smoke check, spawns `node apply-upgrade`, and schedules clean exit.
func (a *Agent) HandleSelfUpgrade(ctx context.Context, req nodehub.NodeSelfUpgradeRequest) (*nodehub.NodeSelfUpgradeResponse, *nodehub.RPCError) {
	if a == nil {
		return nil, &nodehub.RPCError{Code: "INTERNAL_ERROR", Message: "node agent is nil"}
	}
	activeSessions := 0
	if provider, ok := any(a).(interface{ ActiveSessionCount() int }); ok {
		activeSessions = provider.ActiveSessionCount()
	}
	var onBeforeExit func()
	if a.sessionMgr != nil {
		onBeforeExit = func() {
			a.sessionMgr.SetCallbacks(SessionCallbacks{})
			a.sessionMgr.CloseAllWithReason("node_self_upgrade")
		}
	}
	return RunSelfUpgrade(ctx, SelfUpgradeOptions{
		Config:         a.cfg,
		AgentVersion:   a.agentVersion,
		RunMgr:         a.runMgr,
		ActiveSessions: activeSessions,
		OnBeforeExit:   onBeforeExit,
	}, req)
}

func RunSelfUpgrade(ctx context.Context, opts SelfUpgradeOptions, req nodehub.NodeSelfUpgradeRequest) (*nodehub.NodeSelfUpgradeResponse, *nodehub.RPCError) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := opts.Config.Normalized(opts.ConfigPath)

	activeRuns := 0
	if opts.RunMgr != nil {
		activeRuns = opts.RunMgr.ActiveCount()
	}
	activeSessions := opts.ActiveSessions
	if !req.Force && (activeRuns > 0 || activeSessions > 0) {
		return nil, &nodehub.RPCError{
			Code:    "node_busy",
			Message: fmt.Sprintf("node_busy: %d active run(s) and %d active session(s); pass force=true to override", activeRuns, activeSessions),
		}
	}

	selfUpgradeMu.Lock()
	if selfUpgradeActive {
		selfUpgradeMu.Unlock()
		return nil, &nodehub.RPCError{
			Code:    "node_busy",
			Message: "node_busy: node self-upgrade is already in progress",
		}
	}
	selfUpgradeActive = true
	selfUpgradeMu.Unlock()

	releaseActive := func() {
		selfUpgradeMu.Lock()
		selfUpgradeActive = false
		selfUpgradeMu.Unlock()
	}

	downloadURL, err := resolveNodeDownloadURL(cfg.HubBaseURL, req.DownloadURL)
	if err != nil {
		releaseActive()
		return nil, &nodehub.RPCError{Code: "INVALID_REQUEST", Message: err.Error()}
	}

	client := opts.HTTPClient
	if client == nil {
		client = newHTTPClient(cfg.TLSInsecureSkipVerify, 2*time.Minute)
	}

	stagedDir := filepath.Join(cfg.StateDir, "upgrades", fmt.Sprintf("stage-%d", time.Now().UTC().UnixNano()))
	if err := os.MkdirAll(stagedDir, 0o755); err != nil {
		releaseActive()
		return nil, &nodehub.RPCError{Code: "STAGE_FAILED", Message: err.Error()}
	}
	stagedPath := filepath.Join(stagedDir, xutil.ExecutableName(runtime.GOOS))

	if rpcErr := downloadAndVerifyNodeBinary(ctx, client, cfg, downloadURL, req.SHA256, stagedPath); rpcErr != nil {
		_ = os.RemoveAll(stagedDir)
		releaseActive()
		return nil, rpcErr
	}

	// Smoke check `<staged> --version` via internal/execlaunch before scheduling replacement.
	smokeCtx, cancelSmoke := context.WithTimeout(ctx, 10*time.Second)
	smokeCmd := execlaunch.CommandContext(smokeCtx, stagedPath, "--version")
	smokeOut, smokeErr := smokeCmd.CombinedOutput()
	cancelSmoke()
	if smokeErr != nil {
		_ = os.RemoveAll(stagedDir)
		releaseActive()
		return nil, &nodehub.RPCError{
			Code:    "SMOKE_CHECK_FAILED",
			Message: fmt.Sprintf("staged binary --version smoke check failed: %v (%s)", smokeErr, strings.TrimSpace(string(smokeOut))),
		}
	}
	if strings.TrimSpace(string(smokeOut)) == "" {
		_ = os.RemoveAll(stagedDir)
		releaseActive()
		return nil, &nodehub.RPCError{
			Code:    "SMOKE_CHECK_FAILED",
			Message: "staged binary --version produced empty output",
		}
	}

	targetExe, err := selfUpgradeExecutableFn()
	if err != nil || strings.TrimSpace(targetExe) == "" {
		_ = os.RemoveAll(stagedDir)
		releaseActive()
		return nil, &nodehub.RPCError{Code: "EXECUTABLE_RESOLVE_FAILED", Message: fmt.Sprintf("resolve current executable: %v", err)}
	}
	backupPath := targetExe + ".bak"

	serviceManaged := false
	var svcStatus install.NodeServiceStatus
	if inspected, inspectErr := selfUpgradeInspectServiceFn(ctx); inspectErr == nil && inspected.Installed {
		serviceManaged = true
		svcStatus = inspected
	}

	configPath := strings.TrimSpace(opts.ConfigPath)
	if configPath == "" {
		candidate := filepath.Join(cfg.StateDir, NodeConfigFileName)
		if _, statErr := os.Stat(candidate); statErr == nil {
			configPath = candidate
		} else {
			configPath = DefaultNodeConfigPath()
		}
	}

	applyArgs := []string{
		"node", "apply-upgrade",
		"--target", targetExe,
		"--backup", backupPath,
		fmt.Sprintf("--service-managed=%t", serviceManaged),
		"--pid", strconv.Itoa(os.Getpid()),
		"--staged", stagedPath,
	}
	if configPath != "" {
		applyArgs = append(applyArgs, "--config", configPath)
	}
	cleanupTaskName := ""
	if runtime.GOOS == "windows" && serviceManaged && strings.Contains(strings.ToLower(svcStatus.Detail), "scheduled task") {
		cleanupTaskName = install.UniqueWindowsNodeUpgradeHelperTaskName()
		applyArgs = append(applyArgs, "--cleanup-task", cleanupTaskName)
	}
	upgradeLogPath := filepath.Join(cfg.StateDir, "logs", "node-upgrade.log")
	var launchErr error
	if shouldUseSupervisorUpgradeHelper(svcStatus) {
		_, launchErr = selfUpgradeLaunchHelperFn(ctx, install.NodeUpgradeHelperLaunchOptions{
			BinaryPath:    stagedPath,
			Args:          applyArgs,
			Env:           os.Environ(),
			WorkDir:       filepath.Dir(targetExe),
			LogPath:       upgradeLogPath,
			ServiceStatus: svcStatus,
			TaskName:      cleanupTaskName,
		})
	} else {
		_, launchErr = selfUpgradeLaunchDetachedFn(relayruntime.DetachedCommandOptions{
			BinaryPath: stagedPath,
			Args:       applyArgs,
			Env:        os.Environ(),
			WorkDir:    filepath.Dir(targetExe),
			StdoutPath: upgradeLogPath,
			StderrPath: upgradeLogPath,
		})
	}
	if launchErr != nil {
		_ = os.RemoveAll(stagedDir)
		releaseActive()
		return nil, &nodehub.RPCError{
			Code:    "SPAWN_APPLY_FAILED",
			Message: fmt.Sprintf("spawn detached apply-upgrade helper: %v", launchErr),
		}
	}

	exitFn := opts.OnExit
	if exitFn == nil {
		exitFn = selfUpgradeExitFn
	}
	time.AfterFunc(selfUpgradeExitDelay, func() {
		releaseActive()
		if opts.OnBeforeExit != nil {
			opts.OnBeforeExit()
		}
		if exitFn != nil {
			exitFn(0)
		}
	})

	targetVersion := strings.TrimSpace(req.TargetVersion)
	return &nodehub.NodeSelfUpgradeResponse{
		Accepted:      true,
		TargetVersion: targetVersion,
		Message:       fmt.Sprintf("node self-upgrade staged (%s); applying replacement and restarting", xutil.FirstNonEmpty(targetVersion, "latest")),
	}, nil
}

func resolveNodeDownloadURL(hubBaseURL, rawDownloadURL string) (string, error) {
	trimmed := strings.TrimSpace(rawDownloadURL)
	if trimmed == "" {
		return "", fmt.Errorf("download_url is required")
	}
	if strings.HasPrefix(trimmed, "/") {
		base := strings.TrimRight(strings.TrimSpace(hubBaseURL), "/")
		if base == "" {
			return "", fmt.Errorf("hubBaseURL is required for relative download_url %q", trimmed)
		}
		trimmed = base + trimmed
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid download_url: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("unsupported download_url scheme %q", parsed.Scheme)
	}
	return parsed.String(), nil
}

func downloadAndVerifyNodeBinary(ctx context.Context, client *http.Client, cfg NodeConfig, downloadURL, expectedReqSHA, stagedPath string) *nodehub.RPCError {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return &nodehub.RPCError{Code: "INVALID_REQUEST", Message: err.Error()}
	}
	if cfg.NodeID != "" {
		httpReq.Header.Set(nodehub.HeaderNodeID, cfg.NodeID)
	}
	if cfg.NodeSecret != "" {
		httpReq.Header.Set(nodehub.HeaderNodeSecret, cfg.NodeSecret)
		httpReq.Header.Set(nodehub.HeaderAuthorization, "Bearer "+cfg.NodeSecret)
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return &nodehub.RPCError{Code: "DOWNLOAD_FAILED", Message: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		bodySnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &nodehub.RPCError{
			Code:    "DOWNLOAD_FAILED",
			Message: fmt.Sprintf("download returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(bodySnippet))),
		}
	}

	headerSHA := strings.ToLower(strings.TrimSpace(resp.Header.Get(nodehub.HeaderBinarySHA256)))
	reqSHA := strings.ToLower(strings.TrimSpace(expectedReqSHA))
	if reqSHA != "" && headerSHA != "" && reqSHA != headerSHA {
		return &nodehub.RPCError{
			Code:    "SHA256_MISMATCH",
			Message: fmt.Sprintf("request sha256 (%s) disagrees with %s header (%s)", reqSHA, nodehub.HeaderBinarySHA256, headerSHA),
		}
	}
	expectedSHA := xutil.FirstNonEmpty(reqSHA, headerSHA)
	if !isValidHexSHA256(expectedSHA) {
		return &nodehub.RPCError{
			Code:    "MISSING_SHA256",
			Message: "valid SHA256 digest is required via request payload or X-Binary-SHA256 header",
		}
	}

	f, err := os.OpenFile(stagedPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return &nodehub.RPCError{Code: "STAGE_FAILED", Message: err.Error()}
	}
	h := sha256.New()
	limited := io.LimitReader(resp.Body, maxNodeBinaryDownloadBytes+1)
	n, copyErr := io.Copy(io.MultiWriter(f, h), limited)
	closeErr := f.Close()
	if copyErr != nil {
		return &nodehub.RPCError{Code: "DOWNLOAD_FAILED", Message: copyErr.Error()}
	}
	if closeErr != nil {
		return &nodehub.RPCError{Code: "STAGE_FAILED", Message: closeErr.Error()}
	}
	if n > maxNodeBinaryDownloadBytes {
		return &nodehub.RPCError{Code: "DOWNLOAD_TOO_LARGE", Message: "downloaded binary exceeds max size limit"}
	}

	actualSHA := hex.EncodeToString(h.Sum(nil))
	if actualSHA != expectedSHA {
		return &nodehub.RPCError{
			Code:    "SHA256_MISMATCH",
			Message: fmt.Sprintf("downloaded binary sha256 mismatch: want %s, got %s", expectedSHA, actualSHA),
		}
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(stagedPath, 0o755)
	}
	return nil
}

// ApplyUpgrade executes the out-of-process binary swap with automatic rollback on restart failure.
func ApplyUpgrade(ctx context.Context, opts ApplyUpgradeOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if taskName := strings.TrimSpace(opts.CleanupTaskName); taskName != "" {
		defer func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = install.DeleteWindowsNodeUpgradeHelperTask(cleanCtx, taskName)
		}()
	}
	targetPath := strings.TrimSpace(opts.TargetPath)
	if targetPath == "" {
		return fmt.Errorf("--target is required")
	}
	backupPath := strings.TrimSpace(opts.BackupPath)
	if backupPath == "" {
		backupPath = targetPath + ".bak"
	}
	stagedPath := strings.TrimSpace(opts.StagedPath)
	if stagedPath == "" {
		exe, err := selfUpgradeExecutableFn()
		if err != nil {
			return fmt.Errorf("resolve staged executable: %w", err)
		}
		stagedPath = exe
	}
	info, err := os.Stat(stagedPath)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("staged binary %q unavailable: %v", stagedPath, err)
	}

	appendApplyUpgradeLog(opts.ConfigPath, "start target=%s staged=%s serviceManaged=%t oldPID=%d cleanupTask=%q", targetPath, stagedPath, opts.ServiceManaged, opts.OldPID, opts.CleanupTaskName)

	if runtime.GOOS == "windows" && opts.ServiceManaged && strings.TrimSpace(opts.CleanupTaskName) == "" {
		if svcStatus, inspectErr := selfUpgradeInspectServiceFn(ctx); inspectErr == nil && shouldUseSupervisorUpgradeHelper(svcStatus) {
			cleanupTask := install.UniqueWindowsNodeUpgradeHelperTaskName()
			applyArgs := []string{
				"node", "apply-upgrade",
				"--target", targetPath,
				"--backup", backupPath,
				"--service-managed=true",
				"--pid", strconv.Itoa(opts.OldPID),
				"--staged", stagedPath,
			}
			if trimmedCfg := strings.TrimSpace(opts.ConfigPath); trimmedCfg != "" {
				applyArgs = append(applyArgs, "--config", trimmedCfg)
			}
			applyArgs = append(applyArgs, "--cleanup-task", cleanupTask)
			upgradeLogPath := applyUpgradeLogPath(opts.ConfigPath)
			if _, launchErr := selfUpgradeLaunchHelperFn(ctx, install.NodeUpgradeHelperLaunchOptions{
				BinaryPath:    stagedPath,
				Args:          applyArgs,
				Env:           os.Environ(),
				WorkDir:       filepath.Dir(targetPath),
				LogPath:       upgradeLogPath,
				ServiceStatus: svcStatus,
				TaskName:      cleanupTask,
			}); launchErr == nil {
				appendApplyUpgradeLog(opts.ConfigPath, "relaunch-isolated cleanupTask=%s", cleanupTask)
				return nil
			}
		}
	}

	if opts.OldPID > 0 && opts.OldPID != os.Getpid() {
		waitGrace := 10 * time.Second
		if opts.ServiceManaged {
			waitGrace = 15 * time.Second
		}
		waitForProcessExit(opts.OldPID, waitGrace)
		appendApplyUpgradeLog(opts.ConfigPath, "old-pid-exited pid=%d", opts.OldPID)
	}

	if opts.ServiceManaged {
		if err := selfUpgradeStopServiceFn(ctx); err != nil {
			appendApplyUpgradeLog(opts.ConfigPath, "error stop-service: %v", err)
			return fmt.Errorf("stop node service before upgrade: %w", err)
		}
		appendApplyUpgradeLog(opts.ConfigPath, "stopped service")
	}

	hasBackup := false
	if _, statErr := os.Stat(targetPath); statErr == nil {
		if err := backupTargetBinaryWithRetry(targetPath, backupPath); err != nil {
			appendApplyUpgradeLog(opts.ConfigPath, "error backup: %v", err)
			if opts.ServiceManaged {
				_ = selfUpgradeStartServiceFn(ctx)
			}
			return fmt.Errorf("backup target binary %s -> %s: %w", targetPath, backupPath, err)
		}
		hasBackup = true
	}

	if err := copyBinaryAtomically(stagedPath, targetPath); err != nil {
		appendApplyUpgradeLog(opts.ConfigPath, "error swap: %v", err)
		if hasBackup {
			_ = restoreTargetBinary(backupPath, targetPath)
		}
		if opts.ServiceManaged {
			_ = selfUpgradeStartServiceFn(ctx)
		}
		return fmt.Errorf("install staged binary %s -> %s: %w", stagedPath, targetPath, err)
	}
	appendApplyUpgradeLog(opts.ConfigPath, "swapped target=%s", targetPath)

	rollbackAndRestart := func(cause error) error {
		appendApplyUpgradeLog(opts.ConfigPath, "rollback reason=%v", cause)
		if hasBackup {
			if rErr := restoreTargetBinary(backupPath, targetPath); rErr != nil {
				appendApplyUpgradeLog(opts.ConfigPath, "error rollback-restore: %v", rErr)
				return fmt.Errorf("%w (rollback failed: %v)", cause, rErr)
			}
		}
		if opts.ServiceManaged {
			_ = selfUpgradeStartServiceFn(ctx)
		} else {
			_, _ = launchDetachedNodeAgent(targetPath, opts.ConfigPath)
		}
		return cause
	}

	if opts.ServiceManaged {
		if err := selfUpgradeStartServiceFn(ctx); err != nil {
			return rollbackAndRestart(fmt.Errorf("start upgraded node service: %w", err))
		}
		appendApplyUpgradeLog(opts.ConfigPath, "started service")
		if err := verifyNodeServiceHealthy(ctx, targetPath, opts.OldPID); err != nil {
			_ = selfUpgradeStopServiceFn(ctx)
			return rollbackAndRestart(fmt.Errorf("upgraded node service failed health verification: %w", err))
		}
		appendApplyUpgradeLog(opts.ConfigPath, "healthy")
		return nil
	}

	pid, err := launchDetachedNodeAgent(targetPath, opts.ConfigPath)
	if err != nil {
		return rollbackAndRestart(fmt.Errorf("re-exec upgraded node agent: %w", err))
	}
	selfUpgradeSleepFn(300 * time.Millisecond)
	if pid > 0 && !selfUpgradeProcessAliveFn(pid) {
		return rollbackAndRestart(fmt.Errorf("upgraded node agent pid %d exited immediately after launch", pid))
	}
	appendApplyUpgradeLog(opts.ConfigPath, "healthy detached pid=%d", pid)
	return nil
}

func launchDetachedNodeAgent(targetPath, configPath string) (int, error) {
	args := []string{"node", "run"}
	trimmedCfg := strings.TrimSpace(configPath)
	if trimmedCfg != "" {
		args = append(args, "--config", trimmedCfg)
	}
	var stateDir string
	if trimmedCfg != "" {
		stateDir = filepath.Dir(trimmedCfg)
	} else {
		stateDir = DefaultNodeStateDir()
	}
	logPath := filepath.Join(stateDir, "logs", "node.log")
	return selfUpgradeLaunchDetachedFn(relayruntime.DetachedCommandOptions{
		BinaryPath: targetPath,
		Args:       args,
		Env:        os.Environ(),
		WorkDir:    filepath.Dir(targetPath),
		StdoutPath: logPath,
		StderrPath: logPath,
	})
}

func defaultVerifyHealthTimeout() time.Duration {
	if runtime.GOOS == "windows" {
		return 12 * time.Second
	}
	return 5 * time.Second
}

func applyUpgradeLogPath(configPath string) string {
	stateDir := DefaultNodeStateDir()
	if trimmedCfg := strings.TrimSpace(configPath); trimmedCfg != "" {
		stateDir = filepath.Dir(trimmedCfg)
	}
	return filepath.Join(stateDir, "logs", "node-upgrade.log")
}

func appendApplyUpgradeLog(configPath, format string, args ...any) {
	logPath := applyUpgradeLogPath(configPath)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	line := fmt.Sprintf("[%s] apply-upgrade: %s\n", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), fmt.Sprintf(format, args...))
	_, _ = f.WriteString(line)
}

func defaultNodeTargetProcessRunning(targetPath string, excludePIDs ...int) bool {
	cleanedTarget := filepath.Clean(strings.TrimSpace(targetPath))
	if cleanedTarget == "" || cleanedTarget == "." {
		return false
	}
	excluded := make(map[int]struct{}, len(excludePIDs))
	for _, pid := range excludePIDs {
		if pid > 0 {
			excluded[pid] = struct{}{}
		}
	}
	procs, err := relayruntime.ListCurrentUserProcesses()
	if err != nil {
		return false
	}
	matchesTarget := func(candidate string) bool {
		cleaned := filepath.Clean(strings.TrimSpace(candidate))
		if cleaned == "" || cleaned == "." {
			return false
		}
		if runtime.GOOS == "windows" {
			return strings.EqualFold(cleaned, cleanedTarget)
		}
		return cleaned == cleanedTarget
	}
	for _, p := range procs {
		if p.PID <= 0 {
			continue
		}
		if _, skip := excluded[p.PID]; skip {
			continue
		}
		if matchesTarget(p.ExePath) || matchesTarget(p.RealExe) {
			return true
		}
	}
	return false
}

func verifyNodeServiceHealthy(ctx context.Context, targetPath string, oldPID int) error {
	timeout := selfUpgradeVerifyHealthTimeout
	if timeout <= 0 {
		timeout = defaultVerifyHealthTimeout()
	}
	deadline := time.Now().Add(timeout)
	var lastStatus install.NodeServiceStatus
	var lastErr error
	for {
		lastStatus, lastErr = selfUpgradeInspectServiceFn(ctx)
		if lastErr == nil && lastStatus.Running {
			return nil
		}
		if targetPath != "" && selfUpgradeTargetRunningFn != nil && selfUpgradeTargetRunningFn(targetPath, oldPID, os.Getpid()) {
			selfUpgradeSleepFn(600 * time.Millisecond)
			if selfUpgradeTargetRunningFn(targetPath, oldPID, os.Getpid()) {
				return nil
			}
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return lastErr
			}
			return fmt.Errorf("service %s not running (detail: %s)", lastStatus.ServiceName, lastStatus.Detail)
		}
		selfUpgradeSleepFn(200 * time.Millisecond)
	}
}

func waitForProcessExit(pid int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !selfUpgradeProcessAliveFn(pid) {
			return
		}
		selfUpgradeSleepFn(100 * time.Millisecond)
	}
}

func backupTargetBinaryWithRetry(targetPath, backupPath string) error {
	_ = os.Remove(backupPath)
	if err := os.MkdirAll(filepath.Dir(backupPath), 0o755); err != nil {
		return err
	}
	attempts := 1
	if runtime.GOOS == "windows" {
		attempts = 12
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		if err := os.Rename(targetPath, backupPath); err == nil {
			return nil
		} else {
			lastErr = err
			// Cross-device rename fallback (copy then remove).
			if errors.Is(err, syscall.EXDEV) {
				if cErr := copyBinaryAtomically(targetPath, backupPath); cErr != nil {
					return cErr
				}
				_ = os.Remove(targetPath)
				return nil
			}
		}
		if i+1 < attempts {
			selfUpgradeSleepFn(150 * time.Millisecond)
		}
	}
	return lastErr
}

func restoreTargetBinary(backupPath, targetPath string) error {
	if _, err := os.Stat(backupPath); err != nil {
		return err
	}
	// On Windows, a failing new binary cannot be overwritten if locked, so move aside first.
	aside := targetPath + ".failed"
	_ = os.Remove(aside)
	_ = os.Rename(targetPath, aside)
	if err := os.Rename(backupPath, targetPath); err != nil {
		if errors.Is(err, syscall.EXDEV) {
			return copyBinaryAtomically(backupPath, targetPath)
		}
		return err
	}
	_ = os.Remove(aside)
	return nil
}

func copyBinaryAtomically(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), "."+filepath.Base(dstPath)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := io.Copy(tmp, src); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o755); err != nil {
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func defaultSelfExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && strings.TrimSpace(resolved) != "" {
		return resolved, nil
	}
	return exe, nil
}

func defaultNodeProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	procs, err := relayruntime.ListCurrentUserProcesses()
	if err == nil {
		for _, p := range procs {
			if p.PID == pid {
				return true
			}
		}
		return false
	}
	proc, fErr := os.FindProcess(pid)
	if fErr != nil {
		return false
	}
	sigErr := proc.Signal(syscall.Signal(0))
	return sigErr == nil || errors.Is(sigErr, syscall.EPERM)
}

func shouldUseSupervisorUpgradeHelper(svc install.NodeServiceStatus) bool {
	if !svc.Installed {
		return false
	}
	detail := strings.ToLower(strings.TrimSpace(svc.Detail))
	switch runtime.GOOS {
	case "linux":
		return strings.Contains(detail, "systemd user") || strings.Contains(detail, "systemd system")
	case "windows":
		return strings.Contains(detail, "scheduled task")
	default:
		return false
	}
}

func isValidHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, ch := range s {
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}
