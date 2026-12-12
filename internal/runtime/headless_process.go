package relayruntime

import (
	"path/filepath"
	"strings"
)

const (
	HeadlessLaunchModeAppServer       = "app-server"
	HeadlessLaunchModeCodexLive       = "codex-live"
	HeadlessLaunchModeClaudeAppServer = "claude-app-server"
	HeadlessLaunchModeOpenCodeACP     = "opencode-acp"
	HeadlessLaunchModeAntigravityACP  = "antigravity-acp"
	HeadlessLaunchModeDeepSeekACP     = "deepseek-acp"
)

type HeadlessLaunchOptions struct {
	BinaryPath string
	ConfigPath string
	Env        []string
	Paths      Paths
	WorkDir    string
	InstanceID string
	LaunchMode string
	Args       []string
}

func StartDetachedWrapper(opts HeadlessLaunchOptions) (int, error) {
	logPath := HeadlessLogPath(opts.Paths, opts.InstanceID)
	args := buildHeadlessWrapperArgs(opts)
	return startRuntimeDetachedProcess(runtimeDetachedLaunchOptions{
		BinaryPath: opts.BinaryPath,
		Args:       args,
		Env:        opts.Env,
		ConfigPath: opts.ConfigPath,
		WorkDir:    opts.WorkDir,
		LogPath:    logPath,
		Paths:      opts.Paths,
	})
}

// HeadlessLogPath is shared by process launch and registered-run diagnostics.
func HeadlessLogPath(paths Paths, instanceID string) string {
	return filepath.Join(paths.LogsDir, "codex-remote-headless-"+sanitizeFilename(instanceID)+".log")
}

func buildHeadlessWrapperArgs(opts HeadlessLaunchOptions) []string {
	args := []string{normalizeHeadlessLaunchMode(opts.LaunchMode)}
	return append(args, opts.Args...)
}

func normalizeHeadlessLaunchMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case HeadlessLaunchModeCodexLive:
		return HeadlessLaunchModeCodexLive
	case HeadlessLaunchModeClaudeAppServer:
		return HeadlessLaunchModeClaudeAppServer
	case HeadlessLaunchModeOpenCodeACP:
		return HeadlessLaunchModeOpenCodeACP
	case HeadlessLaunchModeAntigravityACP:
		return HeadlessLaunchModeAntigravityACP
	case HeadlessLaunchModeDeepSeekACP:
		return HeadlessLaunchModeDeepSeekACP
	default:
		return HeadlessLaunchModeAppServer
	}
}

func sanitizeFilename(value string) string {
	if value == "" {
		return "unknown"
	}
	out := make([]rune, 0, len(value))
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			out = append(out, r)
		case r >= 'A' && r <= 'Z':
			out = append(out, r)
		case r >= '0' && r <= '9':
			out = append(out, r)
		case r == '-', r == '_', r == '.':
			out = append(out, r)
		default:
			out = append(out, '_')
		}
	}
	return string(out)
}
