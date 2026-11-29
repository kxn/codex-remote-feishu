package gitmeta

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

const defaultInspectTimeout = 2 * time.Second

// WorkspaceStatus is a UI-neutral summary of local git status output.
type WorkspaceStatus struct {
	Dirty          bool
	Files          []string
	ModifiedCount  int
	UntrackedCount int
}

// WorkspaceInfo is a shared read model for git-backed workspaces.
type WorkspaceInfo struct {
	ProbePath      string
	RepoRoot       string
	GitDir         string
	Branch         string
	Detached       bool
	LinkedWorktree bool
	Status         WorkspaceStatus
}

// InRepo reports whether the probed path resolved to a git-backed workspace.
func (info WorkspaceInfo) InRepo() bool {
	return strings.TrimSpace(info.RepoRoot) != "" && strings.TrimSpace(info.GitDir) != ""
}

// RepoFamilyKey returns a stable family key shared by a regular repo and its
// linked worktrees. Non-git workspaces return an empty key.
func (info WorkspaceInfo) RepoFamilyKey() string {
	gitDir := strings.TrimSpace(info.GitDir)
	if gitDir == "" {
		return ""
	}
	gitDir = canonicalFilesystemPath(gitDir)
	if !info.LinkedWorktree {
		return gitDir
	}
	worktreesDir := filepath.Dir(gitDir)
	if strings.EqualFold(filepath.Base(worktreesDir), "worktrees") {
		return canonicalFilesystemPath(filepath.Dir(worktreesDir))
	}
	return gitDir
}

type InspectOptions struct {
	IncludeStatus bool
	Timeout       time.Duration
}

// LocateWorkspace resolves the nearest git workspace for the given path
// without invoking the git binary.
func LocateWorkspace(path string) (WorkspaceInfo, error) {
	return locateWorkspace(path)
}

// InspectWorkspace resolves git workspace metadata and optionally reads status.
// Metadata-only inspection is file-system based and does not invoke git.
func InspectWorkspace(path string, opts InspectOptions) (WorkspaceInfo, error) {
	info, err := locateWorkspace(path)
	if err != nil || !info.InRepo() {
		return info, err
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultInspectTimeout
	}
	commandDir := strings.TrimSpace(info.ProbePath)
	if commandDir == "" {
		commandDir = info.RepoRoot
	}
	branch, detached, ok, err := inspectBranchFromHeadFile(info.GitDir)
	if err != nil {
		return info, err
	}
	if ok {
		info.Branch = branch
		info.Detached = detached
	}
	if !opts.IncludeStatus {
		return info, nil
	}
	output, err := runGitRaw(commandDir, timeout, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return info, err
	}
	info.Status = ParseStatusSummary(output)
	return info, nil
}

// ParseStatusPaths extracts normalized file paths from git porcelain output.
func ParseStatusPaths(output string) []string {
	return ParseStatusSummary(output).Files
}

// ParseStatusSummary parses git porcelain output into a neutral status summary.
func ParseStatusSummary(output string) WorkspaceStatus {
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	seen := map[string]bool{}
	files := make([]string, 0, len(lines))
	modifiedSeen := map[string]bool{}
	untrackedSeen := map[string]bool{}
	modifiedCount := 0
	untrackedCount := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		line = strings.TrimRight(line, "\r")
		if len(line) < 4 {
			continue
		}
		status := line[:2]
		path := strings.TrimSpace(line[3:])
		if idx := strings.LastIndex(path, " -> "); idx >= 0 {
			path = strings.TrimSpace(path[idx+4:])
		}
		path = normalizeStatusPath(parseStatusPath(path))
		if path == "" {
			continue
		}
		if status == "??" {
			if !untrackedSeen[path] {
				untrackedSeen[path] = true
				untrackedCount++
			}
		} else if !modifiedSeen[path] {
			modifiedSeen[path] = true
			modifiedCount++
		}
		if !seen[path] {
			seen[path] = true
			files = append(files, path)
		}
	}
	return WorkspaceStatus{
		Dirty:          len(files) > 0,
		Files:          files,
		ModifiedCount:  modifiedCount,
		UntrackedCount: untrackedCount,
	}
}

func locateWorkspace(path string) (WorkspaceInfo, error) {
	probePath := normalizeProbePath(path)
	info := WorkspaceInfo{ProbePath: probePath}
	if probePath == "" {
		return info, nil
	}
	current := probePath
	if stat, err := os.Stat(current); err == nil && !stat.IsDir() {
		current = filepath.Dir(current)
		info.ProbePath = current
	}
	for current != "" {
		gitPath := filepath.Join(current, ".git")
		stat, err := os.Stat(gitPath)
		if err == nil {
			if stat.IsDir() {
				info.RepoRoot = current
				info.GitDir = gitPath
				return info, nil
			}
			parsed, parseErr := ParseGitDirFile(gitPath)
			if parseErr != nil {
				return info, parseErr
			}
			if strings.TrimSpace(parsed) != "" {
				info.RepoRoot = current
				info.GitDir = ResolveGitDirPath(current, parsed)
				info.LinkedWorktree = true
				return info, nil
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	return info, nil
}

func inspectBranchFromHeadFile(gitDir string) (string, bool, bool, error) {
	gitDir = strings.TrimSpace(gitDir)
	if gitDir == "" {
		return "", false, false, nil
	}
	headPath := filepath.Join(gitDir, "HEAD")
	body, err := os.ReadFile(headPath)
	if err != nil {
		return "", false, false, err
	}
	line := strings.TrimSpace(string(body))
	if line == "" {
		return "", false, false, nil
	}
	if strings.HasPrefix(line, "ref:") {
		ref := strings.TrimSpace(strings.TrimPrefix(line, "ref:"))
		if ref == "" {
			return "", false, false, nil
		}
		ref = strings.TrimPrefix(ref, "refs/heads/")
		return ref, false, true, nil
	}
	shortHead := line
	if len(shortHead) > 7 {
		shortHead = shortHead[:7]
	}
	return shortHead, true, true, nil
}

func runGit(cwd string, timeout time.Duration, args ...string) (string, error) {
	out, err := runGitRaw(cwd, timeout, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func runGitRaw(cwd string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	gitArgs := append([]string{"-c", "core.quotepath=false"}, args...)
	cmd := execlaunch.CommandContext(ctx, "git", gitArgs...)
	cmd.Dir = cwd
	execlaunch.Prepare(cmd)
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(output), "\r\n"), nil
}

func normalizeProbePath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.Clean(path)
}

func parseStatusPath(path string) string {
	path = strings.TrimSpace(path)
	if len(path) >= 2 && strings.HasPrefix(path, "\"") && strings.HasSuffix(path, "\"") {
		if unquoted, err := strconv.Unquote(path); err == nil {
			return unquoted
		}
	}
	return path
}

func normalizeStatusPath(path string) string {
	path = strings.TrimSpace(path)
	path = strings.ReplaceAll(path, "\\", "/")
	path = strings.Trim(path, "/")
	return path
}
