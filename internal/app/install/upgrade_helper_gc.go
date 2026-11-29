package install

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	retainedReleaseSlots   = 2
	retainedBackupDirs     = 2
	retainedUpgradeShims   = 2
	windowsCopyMaxAttempts = 12
	windowsCopyRetryDelay  = 150 * time.Millisecond
)

func copyFileWithRetry(sourcePath, targetPath string) error {
	var err error
	attempts := 1
	if runtime.GOOS == "windows" {
		attempts = windowsCopyMaxAttempts
	}
	for i := 0; i < attempts; i++ {
		err = copyFile(sourcePath, targetPath)
		if err == nil {
			return nil
		}
		if i+1 < attempts {
			upgradeHelperSleepFunc(windowsCopyRetryDelay)
		}
	}
	return err
}

func pruneUpgradeArtifacts(stateValue InstallState) {
	pruneOldReleaseVersions(stateValue)
	pruneOldUpgradeBackups(stateValue)
	pruneOldUpgradeShims(stateValue)
}

func pruneOldReleaseVersions(stateValue InstallState) {
	versionsRoot := strings.TrimSpace(stateValue.VersionsRoot)
	if versionsRoot == "" {
		return
	}
	entries, err := os.ReadDir(versionsRoot)
	if err != nil {
		return
	}
	keep := map[string]bool{
		"current": true,
	}
	for _, slot := range []string{stateValue.CurrentSlot, stateValue.CurrentVersion} {
		if trimmed := strings.TrimSpace(slot); trimmed != "" {
			keep[trimmed] = true
		}
	}
	if stateValue.RollbackCandidate != nil {
		if v := strings.TrimSpace(stateValue.RollbackCandidate.Version); v != "" {
			keep[v] = true
		}
	}
	if target, err := os.Readlink(filepath.Join(versionsRoot, "current")); err == nil && strings.TrimSpace(target) != "" {
		keep[filepath.Base(filepath.Clean(target))] = true
	}

	type dirEntry struct {
		name    string
		modTime time.Time
	}
	var dirs []dirEntry
	for _, entry := range entries {
		name := entry.Name()
		if keep[name] || !entry.IsDir() {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		dirs = append(dirs, dirEntry{name: name, modTime: info.ModTime()})
	}
	sort.Slice(dirs, func(i, j int) bool {
		return dirs[i].modTime.After(dirs[j].modTime)
	})
	for idx, d := range dirs {
		if idx < retainedReleaseSlots {
			continue
		}
		_ = os.RemoveAll(filepath.Join(versionsRoot, d.name))
	}
}

func pruneOldUpgradeBackups(stateValue InstallState) {
	statePath := strings.TrimSpace(stateValue.StatePath)
	if statePath == "" {
		return
	}
	backupsRoot := filepath.Join(filepath.Dir(statePath), "upgrade-backups")
	entries, err := os.ReadDir(backupsRoot)
	if err != nil {
		return
	}
	keep := map[string]bool{}
	if stateValue.RollbackCandidate != nil {
		if binPath := strings.TrimSpace(stateValue.RollbackCandidate.BinaryPath); binPath != "" {
			keep[filepath.Base(filepath.Dir(binPath))] = true
		}
	}
	type dirEntry struct {
		name    string
		modTime time.Time
	}
	var dirs []dirEntry
	for _, entry := range entries {
		if !entry.IsDir() || keep[entry.Name()] {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		dirs = append(dirs, dirEntry{name: entry.Name(), modTime: info.ModTime()})
	}
	sort.Slice(dirs, func(i, j int) bool {
		return dirs[i].modTime.After(dirs[j].modTime)
	})
	for idx, d := range dirs {
		if idx < retainedBackupDirs {
			continue
		}
		_ = os.RemoveAll(filepath.Join(backupsRoot, d.name))
	}
}

func pruneOldUpgradeShims(stateValue InstallState) {
	statePath := strings.TrimSpace(stateValue.StatePath)
	if statePath == "" {
		return
	}
	shimDir := filepath.Join(filepath.Dir(statePath), "upgrade-helper")
	entries, err := os.ReadDir(shimDir)
	if err != nil {
		return
	}
	selfPath, _ := executablePath()
	selfBase := filepath.Base(strings.TrimSpace(selfPath))

	type shimEntry struct {
		name    string
		modTime time.Time
	}
	var shims []shimEntry
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".remote.json") || strings.EqualFold(name, selfBase) {
			continue
		}
		if !strings.HasPrefix(name, "codex-remote-upgrade-") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		shims = append(shims, shimEntry{name: name, modTime: info.ModTime()})
	}
	sort.Slice(shims, func(i, j int) bool {
		return shims[i].modTime.After(shims[j].modTime)
	})
	for idx, s := range shims {
		if idx < retainedUpgradeShims {
			continue
		}
		fullPath := filepath.Join(shimDir, s.name)
		_ = os.Remove(fullPath)
		sidecar := strings.TrimSuffix(fullPath, ".exe") + ".remote.json"
		_ = os.Remove(sidecar)
		_ = os.Remove(fullPath + ".remote.json")
	}
}
