package install

import (
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/pathcompare"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type InstallSource string

const (
	InstallSourceRelease InstallSource = "release"
	InstallSourceRepo    InstallSource = "repo"
)

type ReleaseTrack string

const (
	ReleaseTrackProduction ReleaseTrack = "production"
	ReleaseTrackBeta       ReleaseTrack = "beta"
	ReleaseTrackAlpha      ReleaseTrack = "alpha"
)

type UpgradeSource string

const (
	UpgradeSourceRelease UpgradeSource = "release"
	UpgradeSourceDev     UpgradeSource = "dev"
	UpgradeSourceLocal   UpgradeSource = "local"
)

type RollbackCandidate struct {
	Version         string           `json:"version,omitempty"`
	BinaryPath      string           `json:"binaryPath,omitempty"`
	Source          InstallSource    `json:"source,omitempty"`
	Fingerprint     string           `json:"fingerprint,omitempty"`
	ConfigSnapshots []ConfigSnapshot `json:"configSnapshots,omitempty"`
}

type ConfigSnapshot struct {
	Path       string `json:"path,omitempty"`
	BackupPath string `json:"backupPath,omitempty"`
	Existed    bool   `json:"existed,omitempty"`
}

type PendingUpgrade struct {
	Phase                       string        `json:"phase,omitempty"`
	Source                      UpgradeSource `json:"source,omitempty"`
	TargetTrack                 ReleaseTrack  `json:"targetTrack,omitempty"`
	TargetVersion               string        `json:"targetVersion,omitempty"`
	TargetSlot                  string        `json:"targetSlot,omitempty"`
	TargetBinaryPath            string        `json:"targetBinaryPath,omitempty"`
	HelperUnitName              string        `json:"helperUnitName,omitempty"`
	GatewayID                   string        `json:"gatewayID,omitempty"`
	SurfaceSessionID            string        `json:"surfaceSessionID,omitempty"`
	ChatID                      string        `json:"chatID,omitempty"`
	ActorUserID                 string        `json:"actorUserID,omitempty"`
	SourceMessageID             string        `json:"sourceMessageID,omitempty"`
	RequestedAt                 *time.Time    `json:"requestedAt,omitempty"`
	ResultDeliveryAttempts      int           `json:"resultDeliveryAttempts,omitempty"`
	ResultDeliveryLastAttemptAt *time.Time    `json:"resultDeliveryLastAttemptAt,omitempty"`
	ResultDeliveryNextAttemptAt *time.Time    `json:"resultDeliveryNextAttemptAt,omitempty"`
	ResultDeliveryLastError     string        `json:"resultDeliveryLastError,omitempty"`
}

const (
	PendingUpgradePhaseAvailable  = "available"
	PendingUpgradePhasePrompted   = "prompted"
	PendingUpgradePhasePrepared   = "prepared"
	PendingUpgradePhaseSwitching  = "switching"
	PendingUpgradePhaseObserving  = "observing"
	PendingUpgradePhaseCommitted  = "committed"
	PendingUpgradePhaseRolledBack = "rolled_back"
	PendingUpgradePhaseFailed     = "failed"
)

type StateMetadataOptions struct {
	InstanceID      string
	StatePath       string
	SourceBinary    string
	InstalledBinary string
	CurrentVersion  string
	InstallSource   InstallSource
	CurrentTrack    ReleaseTrack
	VersionsRoot    string
	CurrentSlot     string
	BaseDir         string
	ServiceManager  ServiceManager
}

var releaseVersionPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:-(?:alpha|beta)\.[0-9]+)?$`)

func ApplyStateMetadata(state *InstallState, opts StateMetadataOptions) {
	if state == nil {
		return
	}

	if strings.TrimSpace(state.InstanceID) == "" {
		instanceID := inferInstanceID(strings.TrimSpace(state.ConfigPath), strings.TrimSpace(state.StatePath))
		if strings.TrimSpace(opts.InstanceID) != "" {
			instanceID = normalizeInstanceID(opts.InstanceID)
		}
		state.InstanceID = instanceID
	}
	state.InstanceID = normalizeInstanceID(state.InstanceID)

	if strings.TrimSpace(state.BaseDir) == "" {
		state.BaseDir = xutil.FirstNonEmpty(
			strings.TrimSpace(opts.BaseDir),
			inferBaseDir(strings.TrimSpace(state.ConfigPath), strings.TrimSpace(state.StatePath)),
			inferBaseDir(strings.TrimSpace(opts.StatePath), strings.TrimSpace(opts.StatePath)),
		)
	}

	if strings.TrimSpace(state.StatePath) == "" {
		state.StatePath = strings.TrimSpace(opts.StatePath)
	}

	if state.ServiceManager == "" {
		state.ServiceManager = effectiveServiceManager(InstallState{ServiceManager: opts.ServiceManager})
	}
	if state.ServiceManager == "" {
		state.ServiceManager = ServiceManagerDetached
	}
	if driver, ok := managedServiceDriverForManager(effectiveServiceManager(*state)); ok {
		state.ServiceUnitPath = driver.ServiceUnitPath(
			xutil.FirstNonEmpty(strings.TrimSpace(state.BaseDir), inferBaseDir(strings.TrimSpace(state.ConfigPath), strings.TrimSpace(state.StatePath))),
			state.InstanceID,
		)
	} else {
		state.ServiceUnitPath = ""
	}

	if strings.TrimSpace(state.CurrentBinaryPath) == "" {
		state.CurrentBinaryPath = xutil.FirstNonEmpty(
			strings.TrimSpace(opts.InstalledBinary),
			strings.TrimSpace(opts.SourceBinary),
		)
	}

	if strings.TrimSpace(state.VersionsRoot) == "" {
		state.VersionsRoot = xutil.FirstNonEmpty(
			strings.TrimSpace(opts.VersionsRoot),
			defaultVersionsRootForStatePath(state.StatePath),
		)
	}

	currentVersion := xutil.FirstNonEmpty(strings.TrimSpace(opts.CurrentVersion), strings.TrimSpace(state.CurrentVersion))
	source := normalizeInstallSource(opts.InstallSource)
	if source == "" {
		source = inferInstallSource(strings.TrimSpace(opts.SourceBinary), strings.TrimSpace(state.VersionsRoot), currentVersion)
	}
	if state.InstallSource == "" {
		state.InstallSource = source
	}

	slot := strings.TrimSpace(opts.CurrentSlot)
	if slot == "" {
		slot = inferCurrentSlot(strings.TrimSpace(opts.SourceBinary), strings.TrimSpace(state.VersionsRoot))
	}
	// LoadState does not know the install-time source binary, so also try the
	// live binary path: release installs place it under versionsRoot/<slot>.
	if slot == "" {
		slot = inferCurrentSlot(strings.TrimSpace(state.CurrentBinaryPath), strings.TrimSpace(state.VersionsRoot))
	}
	if strings.TrimSpace(state.CurrentSlot) == "" {
		state.CurrentSlot = slot
	}

	if strings.TrimSpace(state.CurrentVersion) == "" {
		state.CurrentVersion = xutil.FirstNonEmpty(currentVersion, slot)
	}

	track := normalizeReleaseTrack(opts.CurrentTrack)
	if track == "" {
		track = inferReleaseTrack(xutil.FirstNonEmpty(strings.TrimSpace(state.CurrentVersion), currentVersion), xutil.FirstNonEmpty(string(state.InstallSource), string(source)))
	}
	if state.CurrentTrack == "" {
		state.CurrentTrack = track
	}
}

func defaultVersionsRootForStatePath(statePath string) string {
	dir := strings.TrimSpace(filepath.Dir(statePath))
	if dir == "" || dir == "." {
		return ""
	}
	return filepath.Join(dir, "releases")
}

func inferInstallSource(sourceBinary, versionsRoot, currentVersion string) InstallSource {
	if binaryWithinVersionsRoot(sourceBinary, versionsRoot) {
		return InstallSourceRelease
	}
	if looksLikeReleaseVersion(currentVersion) {
		return InstallSourceRelease
	}
	return InstallSourceRepo
}

func inferReleaseTrack(currentVersion, installSource string) ReleaseTrack {
	switch trackFromVersion(currentVersion) {
	case string(ReleaseTrackProduction):
		return ReleaseTrackProduction
	case string(ReleaseTrackBeta):
		return ReleaseTrackBeta
	case string(ReleaseTrackAlpha):
		return ReleaseTrackAlpha
	}
	return DefaultTrackForInstallSource(normalizeInstallSource(InstallSource(installSource)))
}

func inferCurrentSlot(sourceBinary, versionsRoot string) string {
	sourceBinary = strings.TrimSpace(sourceBinary)
	versionsRoot = strings.TrimSpace(versionsRoot)
	if sourceBinary == "" || versionsRoot == "" {
		return ""
	}

	sourceBinary = filepath.Clean(sourceBinary)
	versionsRoot = filepath.Clean(versionsRoot)
	rel, err := filepath.Rel(versionsRoot, sourceBinary)
	if err != nil {
		return ""
	}
	rel = filepath.Clean(rel)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) == 0 {
		return ""
	}
	return strings.TrimSpace(parts[0])
}

func binaryWithinVersionsRoot(sourceBinary, versionsRoot string) bool {
	if strings.TrimSpace(sourceBinary) == "" || strings.TrimSpace(versionsRoot) == "" {
		return false
	}
	sourceBinary = filepath.Clean(sourceBinary)
	versionsRoot = filepath.Clean(versionsRoot)
	rel, err := filepath.Rel(versionsRoot, sourceBinary)
	if err != nil {
		return false
	}
	rel = filepath.Clean(rel)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// canonicalInstallBinDirForMigration checks whether the current live binary
// path is a version-scoped legacy slot under VersionsRoot. If so, it returns
// the canonical instance bin directory and true, indicating that upgrade/repair
// should migrate the live binary to the canonical path. Returns ("", false)
// when the current path is already canonical or is a user-specified custom
// directory outside VersionsRoot.
func canonicalInstallBinDirForMigration(goos string, state InstallState) (string, bool) {
	installedBinary := strings.TrimSpace(state.CurrentBinaryPath)
	if installedBinary == "" {
		return "", false
	}
	withinVersions := binaryWithinVersionsRoot(installedBinary, strings.TrimSpace(state.VersionsRoot))
	if !withinVersions && strings.TrimSpace(state.StatePath) != "" {
		// Recognize legacy macOS/XDG installs placed under <base>/releases/<ver>/
		// when state sits under <base>/state/install-state.json.
		legacySiblingReleases := filepath.Join(filepath.Dir(filepath.Dir(strings.TrimSpace(state.StatePath))), "releases")
		withinVersions = binaryWithinVersionsRoot(installedBinary, legacySiblingReleases)
	}
	if !withinVersions {
		return "", false
	}
	canonicalDir := defaultInstallBinDirForInstance(goos, state.BaseDir, state.InstanceID)
	if canonicalDir == "" {
		return "", false
	}
	installedDir := filepath.Dir(filepath.Clean(installedBinary))
	if pathcompare.SameCleanPlatformPath(installedDir, canonicalDir) {
		return "", false
	}
	return canonicalDir, true
}

func looksLikeReleaseVersion(version string) bool {
	return releaseVersionPattern.MatchString(strings.TrimSpace(version))
}

func trackFromVersion(version string) string {
	version = strings.TrimSpace(version)
	switch {
	case strings.Contains(version, "-alpha."):
		return string(ReleaseTrackAlpha)
	case strings.Contains(version, "-beta."):
		return string(ReleaseTrackBeta)
	case looksLikeReleaseVersion(version):
		return string(ReleaseTrackProduction)
	default:
		return ""
	}
}

func normalizeInstallSource(source InstallSource) InstallSource {
	switch strings.ToLower(strings.TrimSpace(string(source))) {
	case string(InstallSourceRelease):
		return InstallSourceRelease
	case string(InstallSourceRepo):
		return InstallSourceRepo
	default:
		return ""
	}
}

func normalizeReleaseTrack(track ReleaseTrack) ReleaseTrack {
	switch strings.ToLower(strings.TrimSpace(string(track))) {
	case string(ReleaseTrackProduction):
		return ReleaseTrackProduction
	case string(ReleaseTrackBeta):
		return ReleaseTrackBeta
	case string(ReleaseTrackAlpha):
		return ReleaseTrackAlpha
	default:
		return ""
	}
}

func ParseReleaseTrack(value string) ReleaseTrack {
	return normalizeReleaseTrack(ReleaseTrack(value))
}
