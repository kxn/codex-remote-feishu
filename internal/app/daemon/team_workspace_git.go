package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func (a *App) enableProjectGitWorkspace(ctx context.Context, projectID, rawPath string) (team.Project, string, error) {
	unlockSource := a.lockProjectWorkspaceSource(projectID)
	defer unlockSource()

	tr := a.activeTeamRuntime()
	if tr == nil || tr.Store == nil {
		return team.Project{}, "", fmt.Errorf("team runtime unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	project, err := tr.Store.GetProject(ctx, projectID)
	if err != nil {
		return team.Project{}, "", err
	}
	if strings.TrimSpace(project.GitRelayBareDir) != "" && strings.TrimSpace(rawPath) == "" {
		return project, fmt.Sprintf("当前项目已启用 Git 中继（`%s`），无需重复开启。", firstNonEmptyNonBlank(project.WorkspaceRoot, project.GitRelayBareDir)), nil
	}

	targetSpec := strings.TrimSpace(rawPath)
	if targetSpec == "" {
		targetSpec = team.FormatNodeWorkspaceSpec(project.PrimaryWorkspaceNodeID, project.WorkspaceRoot)
	}
	usedDefaultDir := false
	if strings.TrimSpace(targetSpec) == "" {
		stateDir := ""
		if tr.Coordinator != nil && tr.Coordinator.Workspaces() != nil {
			stateDir = strings.TrimSpace(tr.Coordinator.Workspaces().StateDir())
		}
		if stateDir == "" {
			return team.Project{}, "", fmt.Errorf("未绑定工作目录且无法定位团队默认工作区目录，请传入 --path <绝对目录>")
		}
		targetSpec = filepath.Join(stateDir, "team-workspaces", team.SanitizePathToken(projectID, "project"), "repo")
		usedDefaultDir = true
	}

	nodeID, resolvedPath := team.ParseNodeWorkspaceSpec(targetSpec)
	if nodeID != team.LocalNodeID {
		nh := a.activeNodeHub()
		if nh == nil {
			return team.Project{}, "", fmt.Errorf("未启用多机节点服务，无法操作远端目录 `%s:%s`", nodeID, resolvedPath)
		}
		if !nh.Registry().IsOnline(nodeID) {
			return team.Project{}, "", fmt.Errorf("远端节点 `%s` 离线，无法检查或启用 Git", nodeID)
		}
		provider := nodehub.NewRemoteNodeProvider(nodeID, nh.Registry(), nh.BaseURL())
		probe, pErr := provider.ValidateWorkspace(ctx, resolvedPath)
		if pErr != nil {
			return team.Project{}, "", fmt.Errorf("检查远端工作区失败: %w", pErr)
		}
		if !probe.IsGit {
			return team.Project{}, "", fmt.Errorf("远端目录 `%s:%s` 尚不是 Git 仓库；Hub 不自动在远端初始化仓库，请先在该节点 `git init` 后重试", nodeID, resolvedPath)
		}
		return a.bindProjectWorkspaceLocked(ctx, projectID, targetSpec)
	}

	cleanDir := filepath.Clean(resolvedPath)
	if usedDefaultDir {
		if mkErr := os.MkdirAll(cleanDir, 0o755); mkErr != nil {
			return team.Project{}, "", fmt.Errorf("创建项目工作目录失败: %w", mkErr)
		}
	} else {
		if vErr := team.ValidateWorkspacePath(ctx, cleanDir); vErr != nil {
			return team.Project{}, "", vErr
		}
	}

	if err := ensureLocalDirGitInitialized(ctx, cleanDir); err != nil {
		return team.Project{}, "", err
	}
	return a.bindProjectWorkspaceLocked(ctx, projectID, cleanDir)
}

func firstNonEmptyNonBlank(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func ensureLocalDirGitInitialized(ctx context.Context, dir string) error {
	if !isLocalDirGitRepo(ctx, dir) {
		initCmd := execlaunch.CommandContext(ctx, "git", "-C", dir, "init")
		if out, err := initCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git init failed: %w: %s", err, strings.TrimSpace(execlaunch.DecodeConsoleOutput(out)))
		}
	}
	headCmd := execlaunch.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--verify", "HEAD")
	if err := headCmd.Run(); err == nil {
		return nil
	}
	if err := ensureLocalRepoGitIdentity(ctx, dir); err != nil {
		return err
	}
	addCmd := execlaunch.CommandContext(ctx, "git", "-C", dir, "add", "-A")
	if out, err := addCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git add failed: %w: %s", err, strings.TrimSpace(execlaunch.DecodeConsoleOutput(out)))
	}
	commitCmd := execlaunch.CommandContext(ctx, "git", "-C", dir, "commit", "--allow-empty", "-m", "chore: initialize project git workspace")
	if out, err := commitCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git initial commit failed: %w: %s", err, strings.TrimSpace(execlaunch.DecodeConsoleOutput(out)))
	}
	return nil
}

func ensureLocalRepoGitIdentity(ctx context.Context, dir string) error {
	nameOut, _ := execlaunch.CommandContext(ctx, "git", "-C", dir, "config", "user.name").Output()
	if strings.TrimSpace(execlaunch.DecodeConsoleOutput(nameOut)) == "" {
		if out, err := execlaunch.CommandContext(ctx, "git", "-C", dir, "config", "user.name", "Team Workspace").CombinedOutput(); err != nil {
			return fmt.Errorf("git config user.name failed: %w: %s", err, strings.TrimSpace(execlaunch.DecodeConsoleOutput(out)))
		}
	}
	emailOut, _ := execlaunch.CommandContext(ctx, "git", "-C", dir, "config", "user.email").Output()
	if strings.TrimSpace(execlaunch.DecodeConsoleOutput(emailOut)) == "" {
		if out, err := execlaunch.CommandContext(ctx, "git", "-C", dir, "config", "user.email", "team@local").CombinedOutput(); err != nil {
			return fmt.Errorf("git config user.email failed: %w: %s", err, strings.TrimSpace(execlaunch.DecodeConsoleOutput(out)))
		}
	}
	return nil
}
