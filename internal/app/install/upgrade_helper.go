package install

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/netutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	upgradeHelperStopDelay      = 1200 * time.Millisecond
	upgradeHelperStopGrace      = 15 * time.Second
	upgradeHelperStartupTimeout = 45 * time.Second
	upgradeHelperPollInterval   = 500 * time.Millisecond
	upgradeGatewayGraceWindow   = 10 * time.Second
)

var (
	upgradeHelperObserveFunc             = observeUpgrade
	upgradeHelperSleepFunc               = time.Sleep
	upgradeHelperStartDetachedDaemonFunc = relayruntime.StartDetachedDaemon
	upgradeHelperReadPIDFunc             = relayruntime.ReadPID
	upgradeHelperTerminateProcessFunc    = relayruntime.TerminateProcess
	upgradeHelperRemoveFileFunc          = os.Remove
)

func RunUpgradeHelper(args []string, _ io.Reader, stdout, _ io.Writer, _ string) error {
	flagSet := flag.NewFlagSet("upgrade-helper", flag.ContinueOnError)
	flagSet.SetOutput(stdout)
	statePath := flagSet.String("state-path", "", "path to install-state.json")
	if err := flagSet.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if strings.TrimSpace(*statePath) == "" {
		return errors.New("-state-path is required")
	}
	return RunUpgradeHelperWithStatePath(context.Background(), *statePath)
}

func RunUpgradeHelperWithStatePath(ctx context.Context, statePath string) error {
	stateValue, err := LoadState(statePath)
	if err != nil {
		return err
	}
	applyMissingRuntimeEnv(stateValue)
	if stateValue.PendingUpgrade == nil {
		return errors.New("pending upgrade is missing")
	}
	if stateValue.PendingUpgrade.Phase != PendingUpgradePhasePrepared {
		return fmt.Errorf("pending upgrade phase %q is not prepared", stateValue.PendingUpgrade.Phase)
	}
	if stateValue.RollbackCandidate == nil || strings.TrimSpace(stateValue.RollbackCandidate.BinaryPath) == "" {
		return errors.New("rollback candidate is missing")
	}

	cfg, err := loadUpgradeHelperConfig(stateValue)
	if err != nil {
		return err
	}
	paths := RuntimePathsForState(stateValue)

	stateValue.PendingUpgrade.Phase = PendingUpgradePhaseSwitching
	if err := WriteState(statePath, stateValue); err != nil {
		return err
	}
	defer cleanupWindowsUpgradeHelperTask(stateValue)

	if err := stopCurrentDaemon(ctx, stateValue, paths); err != nil {
		return rollbackUpgradeState(ctx, statePath, stateValue, cfg, paths, fmt.Errorf("stop current service: %w", err))
	}
	if err := switchUpgradeBinary(&stateValue); err != nil {
		return rollbackUpgradeState(ctx, statePath, stateValue, cfg, paths, fmt.Errorf("switch target binary: %w", err))
	}

	stateValue.PendingUpgrade.Phase = PendingUpgradePhaseObserving
	if err := WriteState(statePath, stateValue); err != nil {
		return err
	}

	if _, err := startUpgradeDaemon(ctx, cfg, &stateValue, paths, true); err != nil {
		return rollbackUpgradeState(ctx, statePath, stateValue, cfg, paths, fmt.Errorf("start upgraded service: %w", err))
	}
	if err := observeUpgradeEntry(ctx, cfg, stateValue); err != nil {
		return rollbackUpgradeState(ctx, statePath, stateValue, cfg, paths, err)
	}

	stateValue.CurrentVersion = stateValue.PendingUpgrade.TargetVersion
	stateValue.CurrentSlot = xutil.FirstNonEmpty(strings.TrimSpace(stateValue.PendingUpgrade.TargetSlot), strings.TrimSpace(stateValue.PendingUpgrade.TargetVersion))
	if stateValue.PendingUpgrade.Source == UpgradeSourceRelease || stateValue.PendingUpgrade.Source == "" {
		stateValue.InstallSource = InstallSourceRelease
	}
	stateValue.LastKnownLatestVersion = stateValue.PendingUpgrade.TargetVersion
	stateValue.PendingUpgrade.Phase = PendingUpgradePhaseCommitted
	if err := WriteState(statePath, stateValue); err != nil {
		return err
	}
	pruneUpgradeArtifacts(stateValue)
	return nil
}

type upgradeHelperBootstrapState struct {
	SetupRequired bool `json:"setupRequired"`
	Product       struct {
		Version          string `json:"version"`
		BuildFingerprint string `json:"buildFingerprint"`
	} `json:"product"`
	Gateways []struct {
		State string `json:"state"`
	} `json:"gateways"`
}

type permanentObserveError struct {
	err error
}

func (e *permanentObserveError) Error() string { return e.err.Error() }
func (e *permanentObserveError) Unwrap() error { return e.err }

func observeUpgradeEntry(ctx context.Context, cfg config.LoadedAppConfig, stateValue InstallState) error {
	if upgradeHelperObserveFunc == nil {
		return nil
	}
	if reflect.ValueOf(upgradeHelperObserveFunc).Pointer() != reflect.ValueOf(observeUpgrade).Pointer() {
		return upgradeHelperObserveFunc(ctx, cfg)
	}
	return observeUpgradeForState(ctx, cfg, stateValue)
}

func observeUpgrade(ctx context.Context, cfg config.LoadedAppConfig) error {
	return observeUpgradeForState(ctx, cfg, InstallState{})
}

func observeUpgradeForState(ctx context.Context, cfg config.LoadedAppConfig, stateValue InstallState) error {
	baseURL := fallbackAdminBaseURL(cfg.Config)
	healthURL := baseURL + "/healthz"
	bootstrapURL := baseURL + "/api/admin/bootstrap-state"
	runtimeStatusURL := baseURL + "/api/admin/runtime-status"
	statusURL := baseURL + "/v1/status"

	expectedVersion := ""
	expectedFingerprint := ""
	checkVersion := false
	if stateValue.PendingUpgrade != nil && stateValue.PendingUpgrade.Source != UpgradeSourceLocal {
		checkVersion = true
		expectedVersion = strings.TrimSpace(stateValue.PendingUpgrade.TargetVersion)
	}
	if strings.TrimSpace(stateValue.CurrentBinaryPath) != "" {
		verHint := expectedVersion
		if id, err := relayruntime.BinaryIdentityForPath(stateValue.CurrentBinaryPath, verHint); err == nil {
			expectedFingerprint = strings.TrimSpace(id.BuildFingerprint)
		}
	}

	deadline := time.Now().Add(upgradeHelperStartupTimeout)
	var coreHealthyAt time.Time
	for time.Now().Before(deadline) {
		coreHealthy, gatewayReady, err := probeUpgradeHealthForState(ctx, healthURL, bootstrapURL, runtimeStatusURL, statusURL, cfg.Config.Admin.ListenHost, expectedVersion, expectedFingerprint, checkVersion)
		if err != nil {
			var permErr *permanentObserveError
			if errors.As(err, &permErr) {
				return permErr.err
			}
		}
		if err == nil && coreHealthy {
			if coreHealthyAt.IsZero() {
				coreHealthyAt = time.Now()
			}
			if gatewayReady {
				return nil
			}
			if time.Since(coreHealthyAt) >= upgradeGatewayGraceWindow {
				return errors.New("feishu gateway did not recover within 10s after core health was restored")
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(upgradeHelperPollInterval):
		}
	}
	return errors.New("timed out waiting for upgraded service to become healthy")
}

func isExplicitNonLoopbackListenHost(host string) bool {
	trimmed := strings.TrimSpace(strings.Trim(host, "[]"))
	return trimmed != "" && trimmed != "0.0.0.0" && trimmed != "::" && !netutil.IsLoopbackHost(trimmed)
}

func sameNormalizedUpgradeVersion(left, right string) bool {
	l := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(left)), "v")
	r := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(right)), "v")
	return l != "" && r != "" && l == r
}

func probeUpgradeHealthForState(ctx context.Context, healthURL, bootstrapURL, runtimeStatusURL, statusURL, listenHost, expectedVersion, expectedFingerprint string, checkVersion bool) (bool, bool, error) {
	if err := expectHTTPStatus(ctx, healthURL, 200); err != nil {
		return false, false, err
	}
	status, body, err := probeHTTPGet(ctx, bootstrapURL)
	if err != nil {
		return false, false, err
	}
	if status == http.StatusUnauthorized && isExplicitNonLoopbackListenHost(listenHost) {
		return true, true, nil
	}
	if status != http.StatusOK {
		return false, false, fmt.Errorf("%s returned http %d", bootstrapURL, status)
	}
	var bootstrapState upgradeHelperBootstrapState
	if err := decodeJSONBytes(body, &bootstrapState); err != nil {
		return false, false, fmt.Errorf("decode %s: %w", bootstrapURL, err)
	}
	if bootstrapState.SetupRequired {
		return false, false, &permanentObserveError{err: errors.New("upgraded service unexpectedly returned to setup-required state")}
	}
	if checkVersion && expectedVersion != "" && strings.TrimSpace(bootstrapState.Product.Version) != "" &&
		!sameNormalizedUpgradeVersion(bootstrapState.Product.Version, expectedVersion) {
		return false, false, &permanentObserveError{err: fmt.Errorf("upgraded daemon reported version %s, expected %s", strings.TrimSpace(bootstrapState.Product.Version), expectedVersion)}
	}
	if expectedFingerprint != "" && strings.TrimSpace(bootstrapState.Product.BuildFingerprint) != "" &&
		strings.TrimSpace(bootstrapState.Product.BuildFingerprint) != expectedFingerprint {
		return false, false, &permanentObserveError{err: fmt.Errorf("upgraded daemon reported build fingerprint %s, expected %s", strings.TrimSpace(bootstrapState.Product.BuildFingerprint), expectedFingerprint)}
	}
	if err := expectHTTPStatus(ctx, runtimeStatusURL, 200); err != nil {
		return false, false, err
	}
	if err := expectHTTPStatus(ctx, statusURL, 200); err != nil {
		return false, false, err
	}
	return true, gatewayRecovered(bootstrapState), nil
}

func gatewayRecovered(state upgradeHelperBootstrapState) bool {
	if len(state.Gateways) == 0 {
		return true
	}
	hasConnected := false
	for _, gateway := range state.Gateways {
		switch strings.TrimSpace(strings.ToLower(gateway.State)) {
		case "connected":
			hasConnected = true
		case "disabled":
		default:
			return false
		}
	}
	return hasConnected
}

func switchUpgradeBinary(stateValue *InstallState) error {
	if stateValue == nil || stateValue.PendingUpgrade == nil {
		return errors.New("pending upgrade is missing")
	}
	targetBinary := strings.TrimSpace(stateValue.PendingUpgrade.TargetBinaryPath)
	if targetBinary == "" {
		targetSlot := xutil.FirstNonEmpty(strings.TrimSpace(stateValue.PendingUpgrade.TargetSlot), strings.TrimSpace(stateValue.PendingUpgrade.TargetVersion))
		targetBinary = filepath.Join(strings.TrimSpace(stateValue.VersionsRoot), targetSlot, xutil.ExecutableName(runtime.GOOS))
	}
	if _, err := os.Stat(targetBinary); err != nil {
		return err
	}
	// Migrate version-scoped legacy live binary to canonical instance bin dir.
	if canonicalDir, needsMigration := canonicalInstallBinDirForMigration(runtime.GOOS, *stateValue); needsMigration {
		stateValue.CurrentBinaryPath = filepath.Join(canonicalDir, filepath.Base(stateValue.CurrentBinaryPath))
	}
	if err := copyFileWithRetry(targetBinary, stateValue.CurrentBinaryPath); err != nil {
		return fmt.Errorf("copy upgrade binary %s -> %s: %w", targetBinary, stateValue.CurrentBinaryPath, err)
	}
	if stateValue.PendingUpgrade.Source != UpgradeSourceLocal {
		_ = updateCurrentReleaseLink(stateValue.VersionsRoot, xutil.FirstNonEmpty(strings.TrimSpace(stateValue.PendingUpgrade.TargetSlot), strings.TrimSpace(stateValue.PendingUpgrade.TargetVersion)))
	}
	return nil
}

func stopCurrentDaemon(ctx context.Context, stateValue InstallState, paths relayruntime.Paths) error {
	return stopInstallStateProcess(ctx, stateValue, paths, stopInstallStateOptions{
		StopDelay:    upgradeHelperStopDelay,
		StopGrace:    upgradeHelperStopGrace,
		PollInterval: upgradeHelperPollInterval,
	}, runtimeControlHooks{
		Sleep:            upgradeHelperSleepFunc,
		ReadPID:          upgradeHelperReadPIDFunc,
		TerminateProcess: upgradeHelperTerminateProcessFunc,
		RemoveFile:       upgradeHelperRemoveFileFunc,
	})
}

func startUpgradeDaemon(ctx context.Context, cfg config.LoadedAppConfig, stateValue *InstallState, paths relayruntime.Paths, reinstallUnit bool) (int, error) {
	if stateValue == nil {
		return 0, errors.New("install state is required")
	}
	if isManagedServiceManager(*stateValue) {
		driver, ok := managedServiceDriverForManager(effectiveServiceManager(*stateValue))
		if !ok {
			return 0, fmt.Errorf("unsupported managed service manager %q", effectiveServiceManager(*stateValue))
		}
		if reinstallUnit && driver.InstallBeforeUpgradeRun {
			updated, err := driver.Install(ctx, *stateValue)
			if err != nil {
				return 0, err
			}
			*stateValue = updated
		}
		return 0, driver.Start(ctx, *stateValue)
	}
	env := execlaunch.StripHeadlessProcessTreeEnv(config.FilterEnvWithoutProxy(os.Environ()))
	if cfg.Config.Feishu.UseSystemProxy {
		env = append(env, config.CaptureProxyEnv()...)
	}
	env = config.SupplementDetachedPATH(env)
	return upgradeHelperStartDetachedDaemonFunc(relayruntime.LaunchOptions{
		BinaryPath: stateValue.CurrentBinaryPath,
		ConfigPath: xutil.FirstNonEmpty(strings.TrimSpace(stateValue.ConfigPath), cfg.Path),
		Env:        env,
		Paths:      paths,
	})
}

func rollbackUpgradeState(ctx context.Context, statePath string, stateValue InstallState, cfg config.LoadedAppConfig, paths relayruntime.Paths, cause error) error {
	stopErr := stopCurrentDaemon(ctx, stateValue, paths)
	if stopErr != nil {
		stateValue.PendingUpgrade.Phase = PendingUpgradePhaseFailed
		_ = WriteState(statePath, stateValue)
		return fmt.Errorf("rollback stop failed after %v: %w", cause, stopErr)
	}
	if stateValue.RollbackCandidate != nil {
		if err := restoreConfigSnapshots(stateValue.RollbackCandidate.ConfigSnapshots); err != nil {
			stateValue.PendingUpgrade.Phase = PendingUpgradePhaseFailed
			_ = WriteState(statePath, stateValue)
			return fmt.Errorf("rollback config restore failed after %v: %w", cause, err)
		}
	}
	if stateValue.RollbackCandidate != nil && strings.TrimSpace(stateValue.RollbackCandidate.BinaryPath) != "" {
		if err := copyFileWithRetry(stateValue.RollbackCandidate.BinaryPath, stateValue.CurrentBinaryPath); err != nil {
			stateValue.PendingUpgrade.Phase = PendingUpgradePhaseFailed
			_ = WriteState(statePath, stateValue)
			return fmt.Errorf("rollback copy %s -> %s failed after %v: %w", stateValue.RollbackCandidate.BinaryPath, stateValue.CurrentBinaryPath, cause, err)
		}
	}
	if stateValue.RollbackCandidate != nil {
		stateValue.CurrentVersion = stateValue.RollbackCandidate.Version
		stateValue.CurrentSlot = stateValue.RollbackCandidate.Version
	}
	if err := reloadRestoredServiceUnit(ctx, stateValue); err != nil {
		stateValue.PendingUpgrade.Phase = PendingUpgradePhaseFailed
		_ = WriteState(statePath, stateValue)
		return fmt.Errorf("rollback unit reload failed after %v: %w", cause, err)
	}
	stateValue.PendingUpgrade.Phase = PendingUpgradePhaseRolledBack
	if err := WriteState(statePath, stateValue); err != nil {
		return err
	}
	if _, err := startUpgradeDaemon(ctx, cfg, &stateValue, paths, false); err != nil {
		stateValue.PendingUpgrade.Phase = PendingUpgradePhaseFailed
		_ = WriteState(statePath, stateValue)
		return fmt.Errorf("restart rollback service failed after %v: %w", cause, err)
	}
	return cause
}

func reloadRestoredServiceUnit(ctx context.Context, stateValue InstallState) error {
	switch effectiveServiceManager(stateValue) {
	case ServiceManagerSystemdUser:
		if serviceRuntimeGOOS == "linux" {
			_, err := systemctlUserRunner(ctx, "daemon-reload")
			return err
		}
	case ServiceManagerTaskSchedulerLogon:
		if serviceRuntimeGOOS == "windows" {
			if script, sErr := buildTaskSchedulerRegisterScript(stateValue); sErr == nil {
				if _, psErr := taskSchedulerPowerShellRunner(ctx, script); psErr == nil {
					return nil
				} else {
					xmlPath := strings.TrimSpace(stateValue.ServiceUnitPath)
					if xmlPath != "" {
						if info, err := os.Stat(xmlPath); err == nil && !info.IsDir() {
							if _, schErr := taskSchedulerRunner(ctx, "/Create", "/TN", taskSchedulerTaskNameForInstance(stateValue.InstanceID), "/XML", xmlPath, "/F"); schErr == nil {
								return nil
							}
						}
					}
					return psErr
				}
			}
		}
	}
	return nil
}

func applyMissingRuntimeEnv(stateValue InstallState) {
	for _, entry := range RuntimeEnvForState(stateValue) {
		key, val, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(key) == "" {
			continue
		}
		if strings.TrimSpace(os.Getenv(key)) == "" {
			_ = os.Setenv(key, val)
		}
	}
}

func loadUpgradeHelperConfig(stateValue InstallState) (config.LoadedAppConfig, error) {
	if strings.TrimSpace(stateValue.ConfigPath) != "" {
		return config.LoadAppConfigAtPath(stateValue.ConfigPath)
	}
	return config.LoadAppConfig()
}
