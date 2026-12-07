package state

import (
	"os"
	"path/filepath"
	"strings"
)

const InternalCatalogProbeDirName = "codex-remote-catalog-probe"

// InternalCatalogProbeWorkspaceDir returns the dedicated scratch directory used
// when probing backend runtime catalogs (for example ACP session/new probes)
// so probe sessions never pollute user workspace or session pickers.
func InternalCatalogProbeWorkspaceDir() string {
	return filepath.Join(os.TempDir(), InternalCatalogProbeDirName)
}

// IsInternalProbeWorkspacePath reports whether raw points inside an internal
// catalog or runtime probe directory.
func IsInternalProbeWorkspacePath(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	normalized := strings.ToLower(strings.ReplaceAll(trimmed, `\`, "/"))
	normalized = strings.TrimRight(normalized, "/")
	if normalized == "" {
		return false
	}
	for _, seg := range strings.Split(normalized, "/") {
		if seg == InternalCatalogProbeDirName {
			return true
		}
	}
	base := normalized
	if idx := strings.LastIndexByte(normalized, '/'); idx >= 0 {
		base = normalized[idx+1:]
	}
	return strings.HasPrefix(base, "codex-remote-probe-")
}
