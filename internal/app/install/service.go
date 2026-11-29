package install

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/pathcompare"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type Options struct {
	InstanceID         string
	BaseDir            string
	InstallBinDir      string
	BinaryPath         string
	ServiceManager     ServiceManager
	CurrentVersion     string
	InstallSource      InstallSource
	CurrentTrack       ReleaseTrack
	VersionsRoot       string
	CurrentSlot        string
	WrapperBinary      string
	RelaydBinary       string
	RelayServerURL     string
	CodexRealBinary    string
	VSCodeSettingsPath string
	FeishuGatewayID    string
	FeishuAppID        string
	FeishuAppSecret    string
	UseSystemProxy     bool
	UseSystemProxySet  bool
}

type InstallState struct {
	InstanceID             string                   `json:"instanceId,omitempty"`
	BaseDir                string                   `json:"baseDir,omitempty"`
	ConfigPath             string                   `json:"configPath,omitempty"`
	StatePath              string                   `json:"statePath,omitempty"`
	ServiceManager         ServiceManager           `json:"serviceManager,omitempty"`
	ServiceUnitPath        string                   `json:"serviceUnitPath,omitempty"`
	InstallSource          InstallSource            `json:"installSource,omitempty"`
	CurrentTrack           ReleaseTrack             `json:"currentTrack,omitempty"`
	CurrentVersion         string                   `json:"currentVersion,omitempty"`
	CurrentBinaryPath      string                   `json:"currentBinaryPath,omitempty"`
	VersionsRoot           string                   `json:"versionsRoot,omitempty"`
	CurrentSlot            string                   `json:"currentSlot,omitempty"`
	RollbackCandidate      *RollbackCandidate       `json:"rollbackCandidate,omitempty"`
	LastCheckAt            *time.Time               `json:"lastCheckAt,omitempty"`
	LastKnownLatestVersion string                   `json:"lastKnownLatestVersion,omitempty"`
	PendingUpgrade         *PendingUpgrade          `json:"pendingUpgrade,omitempty"`
	Integrations           []WrapperIntegrationMode `json:"integrations,omitempty"`
	VSCodeSettingsPath     string                   `json:"vscodeSettingsPath,omitempty"`
	BundleEntrypoint       string                   `json:"bundleEntrypoint,omitempty"`
}

type Service struct{}

func NewService() *Service {
	return &Service{}
}

func (s *Service) Bootstrap(opts Options) (InstallState, error) {
	instanceID, err := parseInstanceID(opts.InstanceID)
	if err != nil {
		return InstallState{}, err
	}
	layout := installLayoutForInstance(opts.BaseDir, instanceID)
	previousState, err := LoadState(layout.StatePath)
	if err != nil && !os.IsNotExist(err) {
		return InstallState{}, fmt.Errorf("read existing install state: %w", err)
	}
	configDir := layout.ConfigDir
	stateDir := layout.StateDir
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return InstallState{}, err
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return InstallState{}, err
	}
	sourceBinary, err := resolveBinaryPath(opts)
	if err != nil {
		return InstallState{}, err
	}
	if err := stopLiveWindowsInstallBeforeCopy(previousState, sourceBinary, opts.InstallBinDir); err != nil {
		return InstallState{}, err
	}
	installedBinary, err := installBinary(sourceBinary, opts.InstallBinDir)
	if err != nil {
		return InstallState{}, err
	}

	configPath := filepath.Join(configDir, "config.json")
	configExists := false
	if info, statErr := os.Stat(configPath); statErr == nil && !info.IsDir() {
		configExists = true
	}
	existing, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		return InstallState{}, err
	}
	cfg := existing.Config

	codexRealBinary := opts.CodexRealBinary
	if installedBinary == "" {
		installedBinary = sourceBinary
	}

	if err := applyInstanceConfigDefaults(&cfg, instanceID, !configExists); err != nil {
		return InstallState{}, err
	}
	cfg.Relay.ServerURL = xutil.FirstNonEmpty(opts.RelayServerURL, cfg.Relay.ServerURL)
	cfg.Wrapper.CodexRealBinary = choosePreservedValue(codexRealBinary, cfg.Wrapper.CodexRealBinary)
	cfg.Wrapper.NameMode = xutil.FirstNonEmpty(cfg.Wrapper.NameMode, "workspace_basename")
	if !configExists || opts.UseSystemProxySet || opts.UseSystemProxy {
		cfg.Feishu.UseSystemProxy = opts.UseSystemProxy
	}
	cfg.Feishu.Apps, err = mergePrimaryFeishuApp(cfg.Feishu.Apps, opts.FeishuGatewayID, opts.FeishuAppID, opts.FeishuAppSecret)
	if err != nil {
		return InstallState{}, err
	}

	if err := config.WriteAppConfig(configPath, cfg); err != nil {
		return InstallState{}, err
	}

	state := InstallState{
		InstanceID:         instanceID,
		BaseDir:            opts.BaseDir,
		ConfigPath:         configPath,
		StatePath:          layout.StatePath,
		ServiceManager:     opts.ServiceManager,
		CurrentBinaryPath:  installedBinary,
		Integrations:       previousState.Integrations,
		VSCodeSettingsPath: choosePreservedValue(opts.VSCodeSettingsPath, previousState.VSCodeSettingsPath),
		BundleEntrypoint:   previousState.BundleEntrypoint,
	}
	ApplyStateMetadata(&state, StateMetadataOptions{
		InstanceID:      instanceID,
		StatePath:       layout.StatePath,
		SourceBinary:    sourceBinary,
		InstalledBinary: installedBinary,
		CurrentVersion:  opts.CurrentVersion,
		InstallSource:   opts.InstallSource,
		CurrentTrack:    opts.CurrentTrack,
		VersionsRoot:    opts.VersionsRoot,
		CurrentSlot:     opts.CurrentSlot,
		ServiceManager:  opts.ServiceManager,
	})
	if err := WriteState(layout.StatePath, state); err != nil {
		return InstallState{}, err
	}

	return state, nil
}

func choosePreservedValue(incoming, existing string) string {
	if strings.TrimSpace(incoming) != "" {
		return incoming
	}
	return existing
}

func stopLiveWindowsInstallBeforeCopy(previousState InstallState, sourceBinary, installDir string) error {
	if serviceRuntimeGOOS != "windows" && runtime.GOOS != "windows" {
		return nil
	}
	if strings.TrimSpace(sourceBinary) == "" || strings.TrimSpace(installDir) == "" {
		return nil
	}
	targetPath := filepath.Join(installDir, filepath.Base(sourceBinary))
	if samePath(sourceBinary, targetPath) {
		return nil
	}
	if _, err := os.Stat(targetPath); err != nil {
		return nil
	}
	if strings.TrimSpace(previousState.CurrentBinaryPath) == "" {
		return nil
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	repairCurrentPlatformManagedServiceState(&previousState)
	return stopInstallStateProcess(stopCtx, previousState, RuntimePathsForState(previousState), stopInstallStateOptions{
		StopGrace:    10 * time.Second,
		PollInterval: 200 * time.Millisecond,
	}, defaultRuntimeControlHooks())
}

func installBinary(sourcePath, installDir string) (string, error) {
	if strings.TrimSpace(sourcePath) == "" {
		return "", nil
	}
	if strings.TrimSpace(installDir) == "" {
		return sourcePath, nil
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return "", err
	}
	targetPath := filepath.Join(installDir, filepath.Base(sourcePath))
	if samePath(sourcePath, targetPath) {
		return targetPath, nil
	}
	if err := copyFileWithRetry(sourcePath, targetPath); err != nil {
		return "", err
	}
	return targetPath, nil
}

func samePath(left, right string) bool {
	return pathcompare.SameCleanPlatformPath(left, right)
}

func copyFile(sourcePath, targetPath string) error {
	sourceFile, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer sourceFile.Close()

	info, err := sourceFile.Stat()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return err
	}
	targetFile, err := os.CreateTemp(filepath.Dir(targetPath), "."+filepath.Base(targetPath)+".tmp-*")
	if err != nil {
		return err
	}
	tempPath := targetFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempPath)
		}
	}()

	if _, err := io.Copy(targetFile, sourceFile); err != nil {
		_ = targetFile.Close()
		return err
	}
	if err := targetFile.Chmod(info.Mode().Perm()); err != nil {
		_ = targetFile.Close()
		return err
	}
	if err := targetFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func resolveBinaryPath(opts Options) (string, error) {
	binaryPath := strings.TrimSpace(opts.BinaryPath)
	wrapperBinary := strings.TrimSpace(opts.WrapperBinary)
	relaydBinary := strings.TrimSpace(opts.RelaydBinary)

	if binaryPath != "" {
		return binaryPath, nil
	}
	if wrapperBinary != "" && relaydBinary != "" && !samePath(wrapperBinary, relaydBinary) {
		return "", fmt.Errorf("single-binary install requires -binary, or matching deprecated -wrapper-binary and -relayd-binary")
	}
	if wrapperBinary != "" {
		return wrapperBinary, nil
	}
	if relaydBinary != "" {
		return relaydBinary, nil
	}
	return "", fmt.Errorf("binary path is required")
}

func mergePrimaryFeishuApp(apps []config.FeishuAppConfig, incomingGatewayID, incomingAppID, incomingSecret string) ([]config.FeishuAppConfig, error) {
	if len(apps) == 0 && strings.TrimSpace(incomingAppID) == "" && strings.TrimSpace(incomingSecret) == "" {
		return nil, nil
	}

	merged := append([]config.FeishuAppConfig(nil), apps...)
	if strings.TrimSpace(incomingAppID) == "" && strings.TrimSpace(incomingSecret) == "" {
		return merged, nil
	}

	gatewayID := strings.TrimSpace(incomingGatewayID)
	index := -1
	if gatewayID != "" {
		for i, app := range merged {
			if strings.TrimSpace(app.ID) == gatewayID {
				index = i
				break
			}
		}
	} else {
		for i, app := range merged {
			if strings.TrimSpace(app.ID) == "" {
				continue
			}
			if app.Enabled == nil || *app.Enabled {
				index = i
				gatewayID = strings.TrimSpace(app.ID)
				break
			}
		}
	}

	if gatewayID == "" {
		return nil, fmt.Errorf("feishu gateway id is required when bootstrapping credentials without an existing explicit app")
	}

	if index < 0 {
		merged = append(merged, config.FeishuAppConfig{
			ID:      gatewayID,
			Name:    gatewayID,
			Enabled: xutil.BoolPtr(true),
		})
		index = len(merged) - 1
	}

	app := merged[index]
	app.ID = gatewayID
	if strings.TrimSpace(app.Name) == "" {
		app.Name = gatewayID
	}
	if app.Enabled == nil {
		app.Enabled = xutil.BoolPtr(true)
	}
	app.AppID = choosePreservedValue(incomingAppID, app.AppID)
	app.AppSecret = choosePreservedValue(incomingSecret, app.AppSecret)
	merged[index] = app
	return merged, nil
}
