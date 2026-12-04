package node

import (
	"os"
	"path/filepath"
	"strings"
)

// Only the exact run directory owned by this node may be removed. Requests from
// older peers and arbitrary caller paths never authorize filesystem deletion.
func cleanupNodeRunContext(cfg NodeConfig, runID, runtimeDir string) {
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(runtimeDir) == "" || strings.TrimSpace(cfg.StateDir) == "" {
		return
	}
	expected, err := filepath.Abs(filepath.Join(cfg.StateDir, "runs", sanitizeNodeToken(runID, "run")))
	if err != nil {
		return
	}
	actual, err := filepath.Abs(runtimeDir)
	if err != nil {
		return
	}
	if filepath.Clean(actual) != filepath.Clean(expected) && !preparedContextOwnedByRun(cfg, actual, runID) {
		return
	}
	if _, exists, err := readPreparedRunContext(actual); err != nil || (exists && !preparedContextOwnedByRun(cfg, actual, runID)) {
		return
	}
	if err := os.RemoveAll(actual); err != nil {
		appendNodeRunLog(cfg.StateDir, runID, "[cleanup] run context removal failed: "+err.Error())
	}
}
