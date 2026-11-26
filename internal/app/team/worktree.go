package team

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/gitworkspace"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

type WorkspaceManager struct {
	stateDir string
}

func NewWorkspaceManager(stateDir string) *WorkspaceManager {
	return &WorkspaceManager{stateDir: filepath.Clean(strings.TrimSpace(stateDir))}
}

// StateDir returns the base runtime state directory configured on the workspace manager.
func (m *WorkspaceManager) StateDir() string {
	if m == nil {
		return ""
	}
	return m.stateDir
}

func (m *WorkspaceManager) EnsureMemberWorkspace(ctx context.Context, project Project, roleID string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	projToken := sanitizePathToken(project.ID, "project")
	roleToken := sanitizePathToken(roleID, "role")
	root := strings.TrimSpace(project.WorkspaceRoot)
	if root == "" {
		dir := filepath.Join(m.stateDir, "team-workspaces", projToken, roleToken)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("create member workspace: %w", err)
		}
		return dir, nil
	}

	root = filepath.Clean(root)
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("project workspace %q is not an accessible directory: %w", root, err)
	}
	if !isGitWorkTree(ctx, root) {
		return root, nil
	}

	dest := filepath.Join(m.stateDir, "team-worktrees", projToken, roleToken)
	if isGitWorkTree(ctx, dest) {
		return dest, nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", fmt.Errorf("create worktree parent: %w", err)
	}
	_, _, _ = runGit(ctx, root, "worktree", "prune")
	if _, stderr, err := runGit(ctx, root, "rev-parse", "--verify", "HEAD"); err != nil {
		return "", fmt.Errorf("git repository %q needs an initial commit before creating worktrees: %s (%w)", root, stderr, err)
	}
	branch := fmt.Sprintf("team/%s/%s", projToken, roleToken)
	if _, stderr, err := runGit(ctx, root, "worktree", "add", "-B", branch, dest, "HEAD"); err != nil {
		return "", fmt.Errorf("create member worktree: %s (%w)", stderr, err)
	}
	return dest, nil
}

func (m *WorkspaceManager) RemoveMemberWorktree(ctx context.Context, project Project, worktreePath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	worktreePath = strings.TrimSpace(worktreePath)
	if worktreePath == "" {
		return nil
	}
	cleanTarget := filepath.Clean(worktreePath)
	managedBase := filepath.Clean(filepath.Join(m.stateDir, "team-worktrees"))
	rel, err := filepath.Rel(managedBase, cleanTarget)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return nil
	}
	if root := strings.TrimSpace(project.WorkspaceRoot); root != "" && isGitWorkTree(ctx, root) {
		_, _, _ = runGit(ctx, filepath.Clean(root), "worktree", "remove", "--force", cleanTarget)
		_, _, _ = runGit(ctx, filepath.Clean(root), "worktree", "prune")
	}
	return os.RemoveAll(cleanTarget)
}

func ValidateWorkspacePath(ctx context.Context, rawPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cleanPath := filepath.Clean(strings.TrimSpace(rawPath))
	if cleanPath == "" || cleanPath == "." {
		return fmt.Errorf("工作目录不能为空")
	}
	info, err := os.Stat(cleanPath)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("目录不存在或不可访问：%s", cleanPath)
	}
	if isGitWorkTree(ctx, cleanPath) {
		if _, stderr, err := runGit(ctx, cleanPath, "rev-parse", "--verify", "HEAD"); err != nil {
			return fmt.Errorf("Git 仓库尚无初始提交（HEAD），无法创建成员隔离 worktree；请先至少提交一次 commit 后再绑定：%s", stderr)
		}
	}
	return nil
}

func isGitWorkTree(ctx context.Context, dir string) bool {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return false
	}
	stdout, _, err := runGit(ctx, dir, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(stdout) == "true"
}

func runGit(ctx context.Context, dir string, args ...string) (string, string, error) {
	cmdArgs := append([]string{"-C", dir}, args...)
	cmd := execlaunch.CommandContext(ctx, "git", cmdArgs...)
	gitworkspace.PrepareCommand(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), strings.TrimSpace(stderr.String()), err
}

func sanitizePathToken(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	cleaned := strings.Trim(b.String(), ".")
	if cleaned == "" {
		return fallback
	}
	return cleaned
}
