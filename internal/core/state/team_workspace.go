package state

import "strings"

// IsInternalTeamWorkspacePath reports whether raw points inside an internal
// AI Team workspace or worktree directory (`team-workspaces` / `team-worktrees`).
// Persisted backend catalogs use this predicate to hide internal team runs from
// single-chat thread and workspace pickers.
func IsInternalTeamWorkspacePath(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	normalized := strings.ToLower(strings.ReplaceAll(trimmed, `\`, "/"))
	for _, marker := range []string{"/team-workspaces", "/team-worktrees"} {
		if strings.Contains(normalized, marker+"/") || strings.HasSuffix(normalized, marker) {
			return true
		}
	}
	return false
}
