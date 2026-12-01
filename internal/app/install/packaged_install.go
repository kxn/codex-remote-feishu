package install

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	packagedInstallStopGrace    = 15 * time.Second
	packagedInstallPollInterval = 500 * time.Millisecond
)

var packagedInstallEnsureReadyFunc = EnsureDaemonReadyFromStatePath
var packagedInstallCopyFileFunc = copyFile

type packagedInstallMode string

const (
	packagedInstallModeFirstInstall packagedInstallMode = "first_install"
	packagedInstallModeRepair       packagedInstallMode = "repair"
)

type PackagedInstallResult struct {
	OK              bool   `json:"ok"`
	Mode            string `json:"mode"`
	StatePath       string `json:"statePath,omitempty"`
	ConfigPath      string `json:"configPath,omitempty"`
	InstalledBinary string `json:"installedBinary,omitempty"`
	ServiceManager  string `json:"serviceManager,omitempty"`
	StartupMode     string `json:"startupMode,omitempty"`
	CurrentVersion  string `json:"currentVersion,omitempty"`
	CurrentTrack    string `json:"currentTrack,omitempty"`
	CurrentSlot     string `json:"currentSlot,omitempty"`
	AdminURL        string `json:"adminURL,omitempty"`
	SetupURL        string `json:"setupURL,omitempty"`
	SetupRequired   bool   `json:"setupRequired,omitempty"`
	LogPath         string `json:"logPath,omitempty"`
	Error           string `json:"error,omitempty"`
}

type packagedInstallOptions struct {
	Selection      *installInstanceSelection
	StatePath      string
	InstallBinDir  string
	SourceBinary   string
	CurrentVersion string
	InstallSource  InstallSource
	CurrentTrack   ReleaseTrack
	VersionsRoot   string
	CurrentSlot    string
	ServiceManager ServiceManager
	OutputFormat   string
	ResultFilePath string
	GOOS           string
	Force          bool
}

func RunPackagedInstall(args []string, _ io.Reader, stdout, _ io.Writer, version string) error {
	defaults, err := DetectPlatformDefaults()
	if err != nil {
		return err
	}

	defaultBinary := defaultBinaryPath(runtime.GOOS)
	flagSet := flag.NewFlagSet("packaged-install", flag.ContinueOnError)
	flagSet.SetOutput(stdout)

	baseDir := flagSet.String("base-dir", "", "base directory for config and install state; empty auto-resolves to workspace binding or platform default")
	instanceIDFlag := flagSet.String("instance", "", "install instance id; empty auto-resolves to workspace binding or stable")
	statePath := flagSet.String("state-path", "", "path to install-state.json; empty derives from -base-dir and -instance")
	installBinDir := flagSet.String("install-bin-dir", "", "target directory for installed binary on first install; ignored for existing installs")
	binaryPath := flagSet.String("binary", defaultBinary, "packaged installer binary source path")
	installSource := flagSet.String("install-source", string(InstallSourceRelease), "install source metadata: release or repo")
	currentTrack := flagSet.String("current-track", "", "current release track metadata: production, beta, or alpha")
	currentVersion := flagSet.String("current-version", version, "current binary version metadata")
	versionsRoot := flagSet.String("versions-root", "", "version cache root metadata")
	currentSlot := flagSet.String("current-slot", "", "current version slot metadata; defaults to -current-version when set")
	serviceManagerFlag := flagSet.String("service-manager", "", "optional service manager override: detached, systemd_user, launchd_user, or task_scheduler_logon")
	forceFlag := flagSet.Bool("force", false, "override active recent pending-upgrade guard during repair")
	format := flagSet.String("format", "text", "output format: text or json")
	jsonOutput := flagSet.Bool("json", false, "deprecated alias for -format json")
	resultFile := flagSet.String("result-file", "", "optional machine-readable result file path for installer wrappers")

	if err := flagSet.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	if *jsonOutput {
		*format = "json"
	}
	outputFormat := strings.ToLower(strings.TrimSpace(*format))
	if outputFormat == "" {
		outputFormat = "text"
	}
	if outputFormat != "text" && outputFormat != "json" {
		return fmt.Errorf("unsupported output format %q", *format)
	}

	sourceBinary := strings.TrimSpace(*binaryPath)
	if sourceBinary == "" {
		return fmt.Errorf("binary path is required")
	}
	if err := sourceBinaryValidator(sourceBinary); err != nil {
		return fmt.Errorf("validate binary source %q: %w", sourceBinary, err)
	}

	resolvedStatePath := strings.TrimSpace(*statePath)
	var selection *installInstanceSelection
	if resolvedStatePath == "" {
		resolvedSelection, err := resolveInstallInstanceSelection(*instanceIDFlag, *baseDir, defaults.BaseDir, defaults.GOOS)
		if err != nil {
			return err
		}
		selection = &resolvedSelection
		resolvedStatePath = resolvedSelection.StatePath
	}

	requestedSlot, err := resolvePackagedInstallSlot(strings.TrimSpace(*currentSlot), strings.TrimSpace(*currentVersion), sourceBinary)
	if err != nil {
		return err
	}
	var requestedManager ServiceManager
	if strings.TrimSpace(*serviceManagerFlag) != "" {
		parsedManager, parseErr := ParseServiceManager(*serviceManagerFlag, defaults.GOOS)
		if parseErr != nil {
			return parseErr
		}
		requestedManager = parsedManager
	}
	opts := packagedInstallOptions{
		Selection:      selection,
		StatePath:      resolvedStatePath,
		InstallBinDir:  strings.TrimSpace(*installBinDir),
		SourceBinary:   sourceBinary,
		CurrentVersion: strings.TrimSpace(*currentVersion),
		InstallSource:  normalizeInstallSource(InstallSource(*installSource)),
		CurrentTrack:   ParseReleaseTrack(*currentTrack),
		VersionsRoot:   strings.TrimSpace(*versionsRoot),
		CurrentSlot:    requestedSlot,
		ServiceManager: requestedManager,
		OutputFormat:   outputFormat,
		ResultFilePath: strings.TrimSpace(*resultFile),
		GOOS:           defaults.GOOS,
		Force:          *forceFlag,
	}
	if opts.InstallSource == "" {
		opts.InstallSource = InstallSourceRelease
	}

	result, runErr := runPackagedInstall(context.Background(), flagSet, opts)
	if resultFileErr := writePackagedInstallResultFile(opts.ResultFilePath, result); resultFileErr != nil {
		if runErr != nil {
			return errors.Join(runErr, resultFileErr)
		}
		return resultFileErr
	}
	if outputErr := writePackagedInstallResult(stdout, outputFormat, result); outputErr != nil {
		return outputErr
	}
	return runErr
}

func runPackagedInstall(ctx context.Context, flagSet *flag.FlagSet, opts packagedInstallOptions) (PackagedInstallResult, error) {
	if opts.StatePath == "" {
		return PackagedInstallResult{}, fmt.Errorf("state path is required")
	}
	if _, err := os.Stat(opts.StatePath); err != nil {
		if os.IsNotExist(err) {
			return runPackagedFirstInstall(ctx, opts)
		}
		return PackagedInstallResult{StatePath: opts.StatePath}, err
	}
	return runPackagedRepair(ctx, flagSet, opts)
}

func runPackagedFirstInstall(ctx context.Context, opts packagedInstallOptions) (PackagedInstallResult, error) {
	if opts.Selection == nil {
		return PackagedInstallResult{StatePath: opts.StatePath}, fmt.Errorf("install selection is required for first install")
	}
	resolvedInstallBinDir := resolveTargetInstallBinDir(*opts.Selection, opts.InstallBinDir)
	versionsRoot := xutil.FirstNonEmpty(strings.TrimSpace(opts.VersionsRoot), defaultVersionsRootForStatePath(opts.Selection.StatePath))
	stageState := InstallState{
		InstanceID:   opts.Selection.InstanceID,
		BaseDir:      opts.Selection.BaseDir,
		StatePath:    opts.Selection.StatePath,
		VersionsRoot: versionsRoot,
	}
	targetSlot, err := importLocalBinaryForUpgrade(stageState, opts.SourceBinary, opts.CurrentSlot)
	if err != nil {
		return PackagedInstallResult{
			Mode:      string(packagedInstallModeFirstInstall),
			StatePath: opts.Selection.StatePath,
			Error:     err.Error(),
		}, err
	}
	stagedBinary := filepath.Join(versionsRoot, targetSlot, xutil.ExecutableName(runtime.GOOS))
	serviceManager := opts.ServiceManager
	if serviceManager == "" {
		serviceManager = packagedInstallFirstInstallServiceManager(opts.GOOS)
	}
	service := NewService()
	state, err := service.Bootstrap(Options{
		InstanceID:     opts.Selection.InstanceID,
		BaseDir:        opts.Selection.BaseDir,
		InstallBinDir:  resolvedInstallBinDir,
		BinaryPath:     stagedBinary,
		ServiceManager: serviceManager,
		CurrentVersion: opts.CurrentVersion,
		InstallSource:  opts.InstallSource,
		CurrentTrack:   opts.CurrentTrack,
		VersionsRoot:   versionsRoot,
		CurrentSlot:    targetSlot,
	})
	result := packagedInstallResultForState(packagedInstallModeFirstInstall, state)
	if err != nil {
		result.Error = err.Error()
		return result, err
	}
	if state.InstallSource == InstallSourceRelease {
		_ = updateCurrentReleaseLink(state.VersionsRoot, state.CurrentSlot)
	}
	if err := persistInstallInstanceSelection(*opts.Selection); err != nil {
		result.Error = err.Error()
		return result, err
	}
	// First install must create the managed service unit explicitly before
	// readiness: ensureDaemonReady is probe-first (#808-D) and would treat an
	// absent unit as detached, which is correct for an existing install but
	// would skip managed-service creation on a fresh install. Installing the
	// unit here also gives the readiness probe the on-disk state it expects.
	if driver, ok := managedServiceDriverForManager(serviceManager); ok {
		updated, installErr := driver.Install(ctx, state)
		if installErr != nil {
			result.Error = installErr.Error()
			return result, installErr
		}
		state = updated
		if err := WriteState(state.StatePath, state); err != nil {
			result.Error = err.Error()
			return result, err
		}
	}
	status, readyErr := packagedInstallEnsureReadyFunc(ctx, state.StatePath, state.CurrentVersion)
	result.applyDaemonReadyStatus(status)
	if readyErr != nil {
		result.Error = readyErr.Error()
		return result, readyErr
	}
	result.OK = true
	return result, nil
}

const packagedRepairActiveUpgradeWindow = 5 * time.Minute

func isActiveRecentPendingUpgrade(pending *PendingUpgrade, now time.Time) bool {
	if !localPendingUpgradeBusy(pending) || pending.RequestedAt == nil || pending.RequestedAt.IsZero() {
		return false
	}
	age := now.Sub(*pending.RequestedAt)
	return age >= -time.Minute && age < packagedRepairActiveUpgradeWindow
}

func runPackagedRepair(ctx context.Context, flagSet *flag.FlagSet, opts packagedInstallOptions) (PackagedInstallResult, error) {
	targetGOOS := xutil.FirstNonEmpty(strings.TrimSpace(opts.GOOS), serviceRuntimeGOOS)
	state, loadErr := loadServiceState(opts.StatePath)
	stateLoadedCleanly := loadErr == nil
	if stateLoadedCleanly && !opts.Force && isActiveRecentPendingUpgrade(state.PendingUpgrade, time.Now().UTC()) {
		result := packagedInstallResultForState(packagedInstallModeRepair, state)
		err := fmt.Errorf("an upgrade transaction is already in progress (%s); wait for it to finish before repairing, or pass -force to override", state.PendingUpgrade.Phase)
		result.Error = err.Error()
		return result, err
	}
	if loadErr != nil {
		baseDir, ok := baseDirFromInstallStatePath(opts.StatePath)
		if !ok && opts.Selection != nil {
			baseDir = opts.Selection.BaseDir
		}
		instanceID := inferInstanceID("", opts.StatePath)
		if opts.Selection != nil && strings.TrimSpace(opts.Selection.InstanceID) != "" {
			instanceID = opts.Selection.InstanceID
		}
		reconstructedManager := opts.ServiceManager
		if reconstructedManager == "" {
			reconstructedManager = packagedInstallFirstInstallServiceManager(targetGOOS)
		}
		state = InstallState{
			InstanceID:     instanceID,
			BaseDir:        baseDir,
			ConfigPath:     defaultConfigPathForInstance(baseDir, instanceID),
			StatePath:      opts.StatePath,
			ServiceManager: reconstructedManager,
		}
		ApplyStateMetadata(&state, StateMetadataOptions{
			InstanceID:     state.InstanceID,
			StatePath:      state.StatePath,
			BaseDir:        state.BaseDir,
			ServiceManager: state.ServiceManager,
		})
	}
	if opts.ServiceManager != "" {
		state.ServiceManager = opts.ServiceManager
	}
	if flagSet != nil && stateLoadedCleanly && strings.TrimSpace(state.CurrentBinaryPath) != "" {
		if flagWasProvided(flagSet, "install-bin-dir") {
			result := packagedInstallResultForState(packagedInstallModeRepair, state)
			err := fmt.Errorf("-install-bin-dir cannot be used for existing installs; packaged repair keeps the current live binary path")
			result.Error = err.Error()
			return result, err
		}
	}

	liveBinaryPath := strings.TrimSpace(state.CurrentBinaryPath)
	if liveBinaryPath == "" {
		var fallbackBinDir string
		if opts.Selection != nil {
			fallbackBinDir = resolveTargetInstallBinDir(*opts.Selection, "")
		} else {
			fallbackBinDir = defaultInstallBinDirForInstance(targetGOOS, state.BaseDir, state.InstanceID)
		}
		if fallbackBinDir == "" {
			result := packagedInstallResultForState(packagedInstallModeRepair, state)
			err := fmt.Errorf("current binary path is missing from install state")
			result.Error = err.Error()
			return result, err
		}
		liveBinaryPath = filepath.Join(fallbackBinDir, xutil.ExecutableName(targetGOOS))
		state.CurrentBinaryPath = liveBinaryPath
	}
	result := packagedInstallResultForState(packagedInstallModeRepair, state)
	state.CurrentBinaryPath = liveBinaryPath
	state.VersionsRoot = xutil.FirstNonEmpty(strings.TrimSpace(opts.VersionsRoot), strings.TrimSpace(state.VersionsRoot), defaultVersionsRootForStatePath(state.StatePath))

	// Migrate version-scoped legacy live binary to canonical instance bin dir.
	if canonicalDir, needsMigration := canonicalInstallBinDirForMigration(targetGOOS, state); needsMigration {
		liveBinaryPath = filepath.Join(canonicalDir, filepath.Base(liveBinaryPath))
		state.CurrentBinaryPath = liveBinaryPath
	}

	targetSlot, err := importLocalBinaryForUpgrade(state, opts.SourceBinary, opts.CurrentSlot)
	if err != nil {
		result.Error = err.Error()
		return result, err
	}
	stagedBinary := filepath.Join(state.VersionsRoot, targetSlot, xutil.ExecutableName(runtime.GOOS))

	if stateLoadedCleanly && strings.TrimSpace(state.ConfigPath) != "" {
		if stopErr := stopInstallStateProcess(ctx, state, RuntimePathsForState(state), stopInstallStateOptions{
			StopGrace:    packagedInstallStopGrace,
			PollInterval: packagedInstallPollInterval,
		}, defaultRuntimeControlHooks()); stopErr != nil {
			result.Error = stopErr.Error()
			return result, stopErr
		}
	}
	if err := copyPackagedRepairLiveBinary(ctx, targetGOOS, stagedBinary, liveBinaryPath, packagedInstallStopGrace, packagedInstallPollInterval, packagedInstallCopyFileFunc); err != nil {
		result.Error = err.Error()
		return result, err
	}

	state.PendingUpgrade = nil
	state.RollbackCandidate = nil
	state.LastKnownLatestVersion = xutil.FirstNonEmpty(strings.TrimSpace(opts.CurrentVersion), strings.TrimSpace(state.LastKnownLatestVersion))
	state.CurrentVersion = xutil.FirstNonEmpty(strings.TrimSpace(opts.CurrentVersion), strings.TrimSpace(state.CurrentVersion), targetSlot)
	state.CurrentSlot = targetSlot
	state.InstallSource = opts.InstallSource
	if opts.CurrentTrack != "" {
		state.CurrentTrack = opts.CurrentTrack
	} else {
		state.CurrentTrack = inferReleaseTrack(state.CurrentVersion, string(state.InstallSource))
	}
	state.CurrentBinaryPath = liveBinaryPath
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:      state.InstanceID,
		StatePath:       state.StatePath,
		BaseDir:         state.BaseDir,
		InstalledBinary: liveBinaryPath,
		CurrentVersion:  state.CurrentVersion,
		InstallSource:   state.InstallSource,
		CurrentTrack:    state.CurrentTrack,
		VersionsRoot:    state.VersionsRoot,
		CurrentSlot:     state.CurrentSlot,
		ServiceManager:  state.ServiceManager,
	})
	if err := WriteState(state.StatePath, state); err != nil {
		result.Error = err.Error()
		return result, err
	}
	if driver, ok := managedServiceDriverForManager(effectiveServiceManager(state)); ok {
		wasConfigured, wasEnabled, _, _ := driver.AutostartProbe(ctx, state)
		updated, installErr := driver.Install(ctx, state)
		if installErr != nil {
			result.Error = installErr.Error()
			return result, installErr
		}
		state = updated
		if driver.EnableBeforeEnsureReady && (!stateLoadedCleanly || !wasConfigured || wasEnabled) {
			if enableErr := driver.Enable(ctx, state); enableErr != nil {
				result.Error = enableErr.Error()
				return result, enableErr
			}
		}
		if writeErr := WriteState(state.StatePath, state); writeErr != nil {
			result.Error = writeErr.Error()
			return result, writeErr
		}
	}
	if state.InstallSource == InstallSourceRelease {
		_ = updateCurrentReleaseLink(state.VersionsRoot, state.CurrentSlot)
	}
	if opts.Selection != nil {
		updatedSelection := *opts.Selection
		updatedSelection.StatePath = state.StatePath
		updatedSelection.ConfigPath = state.ConfigPath
		updatedSelection.InstallBinDir = filepath.Dir(liveBinaryPath)
		updatedSelection.LogPath = filepath.Join(filepath.Dir(state.StatePath), "logs", "codex-remote-relayd.log")
		if err := persistInstallInstanceSelection(updatedSelection); err != nil {
			result.Error = err.Error()
			return result, err
		}
	}

	status, readyErr := packagedInstallEnsureReadyFunc(ctx, state.StatePath, state.CurrentVersion)
	result = packagedInstallResultForState(packagedInstallModeRepair, state)
	result.applyDaemonReadyStatus(status)
	if readyErr != nil {
		result.Error = readyErr.Error()
		return result, readyErr
	}
	result.OK = true
	return result, nil
}

func copyPackagedRepairLiveBinary(ctx context.Context, goos, sourcePath, targetPath string, timeout, poll time.Duration, copyFileFunc func(string, string) error) error {
	if copyFileFunc == nil {
		copyFileFunc = copyFile
	}
	if goos != "windows" {
		return copyFileFunc(sourcePath, targetPath)
	}
	if poll <= 0 {
		poll = 100 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		if err := copyFileFunc(sourcePath, targetPath); err != nil {
			lastErr = err
		} else {
			return nil
		}
		if timeout <= 0 || time.Now().After(deadline) {
			return lastErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

func resolvePackagedInstallSlot(requestedSlot, currentVersion, sourceBinary string) (string, error) {
	if strings.TrimSpace(requestedSlot) != "" {
		return validateUpgradeSlot(requestedSlot)
	}
	if strings.TrimSpace(currentVersion) != "" {
		return validateUpgradeSlot(currentVersion)
	}
	return deriveLocalUpgradeSlot(sourceBinary)
}

func writePackagedInstallResult(stdout io.Writer, format string, result PackagedInstallResult) error {
	if stdout == nil {
		return nil
	}
	switch format {
	case "json":
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(result)
	default:
		if _, err := fmt.Fprintf(stdout, "mode: %s\nstate: %s\nbinary: %s\nservice manager: %s\n", result.Mode, result.StatePath, result.InstalledBinary, result.ServiceManager); err != nil {
			return err
		}
		if result.StartupMode != "" {
			if _, err := fmt.Fprintf(stdout, "startup mode: %s\n", result.StartupMode); err != nil {
				return err
			}
		}
		if result.CurrentVersion != "" {
			if _, err := fmt.Fprintf(stdout, "version: %s\n", result.CurrentVersion); err != nil {
				return err
			}
		}
		if result.CurrentSlot != "" {
			if _, err := fmt.Fprintf(stdout, "slot: %s\n", result.CurrentSlot); err != nil {
				return err
			}
		}
		if result.AdminURL != "" {
			if _, err := fmt.Fprintf(stdout, "web admin: %s\n", result.AdminURL); err != nil {
				return err
			}
		}
		if result.SetupRequired && result.SetupURL != "" {
			if _, err := fmt.Fprintf(stdout, "web setup: %s\n", result.SetupURL); err != nil {
				return err
			}
		}
		if result.LogPath != "" {
			if _, err := fmt.Fprintf(stdout, "logs: %s\n", result.LogPath); err != nil {
				return err
			}
		}
		if result.Error != "" {
			_, err := fmt.Fprintf(stdout, "error: %s\n", result.Error)
			return err
		}
		return nil
	}
}

func packagedInstallResultForState(mode packagedInstallMode, state InstallState) PackagedInstallResult {
	logPath := ""
	if strings.TrimSpace(state.StatePath) != "" {
		logPath = RuntimePathsForState(state).DaemonLogFile
	}
	return PackagedInstallResult{
		Mode:            string(mode),
		StatePath:       state.StatePath,
		ConfigPath:      state.ConfigPath,
		InstalledBinary: strings.TrimSpace(state.CurrentBinaryPath),
		ServiceManager:  string(effectiveServiceManager(state)),
		StartupMode:     string(packagedInstallStartupModeForManager(effectiveServiceManager(state))),
		CurrentVersion:  state.CurrentVersion,
		CurrentTrack:    string(state.CurrentTrack),
		CurrentSlot:     state.CurrentSlot,
		LogPath:         logPath,
	}
}

type PackagedInstallStartupMode string

const (
	PackagedInstallStartupModeManual         PackagedInstallStartupMode = "manual"
	PackagedInstallStartupModeLoginAutostart PackagedInstallStartupMode = "login_autostart"
)

func packagedInstallStartupModeForManager(manager ServiceManager) PackagedInstallStartupMode {
	if normalizeServiceManager(manager) == ServiceManagerDetached {
		return PackagedInstallStartupModeManual
	}
	return PackagedInstallStartupModeLoginAutostart
}

func packagedInstallFirstInstallServiceManager(goos string) ServiceManager {
	if manager, ok := managedServiceManagerForGOOS(strings.TrimSpace(goos)); ok {
		return manager
	}
	return ServiceManagerDetached
}

func (r *PackagedInstallResult) applyDaemonReadyStatus(status DaemonReadyStatus) {
	if r == nil {
		return
	}
	if strings.TrimSpace(status.AdminURL) != "" {
		r.AdminURL = status.AdminURL
	}
	if strings.TrimSpace(status.SetupURL) != "" {
		r.SetupURL = status.SetupURL
	}
	r.SetupRequired = status.SetupRequired
	if strings.TrimSpace(status.LogPath) != "" {
		r.LogPath = status.LogPath
	}
}
