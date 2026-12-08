package execlaunch

import "strings"

// HeadlessProcTreeEnvKey marks processes spawned inside a managed headless
// process tree so wrapper shutdown cleanup can reap escaped descendants.
// Detached system services (such as upgrade helpers) must strip it.
const HeadlessProcTreeEnvKey = "CODEX_REMOTE_PROC_TREE"

// StripHeadlessProcessTreeEnv returns a copy of env without any
// CODEX_REMOTE_PROC_TREE entries (matched case-insensitively). A nil input
// returns nil; a non-nil input always returns a non-nil slice so Go's exec.Cmd
// never falls back to inheriting os.Environ().
func StripHeadlessProcessTreeEnv(env []string) []string {
	if env == nil {
		return nil
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, hasEq := strings.Cut(entry, "=")
		if hasEq && strings.EqualFold(strings.TrimSpace(key), HeadlessProcTreeEnvKey) {
			continue
		}
		out = append(out, entry)
	}
	return out
}
