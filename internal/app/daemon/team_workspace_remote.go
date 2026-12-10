package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/node"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func (a *App) bindProjectWorkspace(ctx context.Context, projectID, rawSpec string) (team.Project, string, error) {
	unlockSource := a.lockProjectWorkspaceSource(projectID)
	defer unlockSource()
	return a.bindProjectWorkspaceLocked(ctx, projectID, rawSpec)
}

func (a *App) bindProjectWorkspaceLocked(ctx context.Context, projectID, rawSpec string) (team.Project, string, error) {
	tr := a.activeTeamRuntime()
	if tr == nil || tr.Store == nil {
		return team.Project{}, "", fmt.Errorf("team runtime unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	nodeID, rawPath := team.ParseNodeWorkspaceSpec(rawSpec)
	if strings.TrimSpace(rawPath) == "" {
		proj, err := tr.Store.UpdateProjectWorkspaceBinding(ctx, projectID, team.ProjectWorkspaceBinding{
			PrimaryWorkspaceNodeID: team.LocalNodeID,
			WorkspaceKind:          "none",
		})
		if err != nil {
			return team.Project{}, "", err
		}
		return proj, "已解除项目工作区绑定，将使用团队默认隔离目录。", nil
	}

	nh := a.activeNodeHub()
	if nodeID == team.LocalNodeID {
		cleanPath := filepath.Clean(rawPath)
		if vErr := team.ValidateWorkspacePath(ctx, cleanPath); vErr != nil {
			return team.Project{}, "", vErr
		}
		isGit := isLocalDirGitRepo(ctx, cleanPath)
		binding := team.ProjectWorkspaceBinding{
			WorkspaceRoot:          cleanPath,
			PrimaryWorkspaceNodeID: team.LocalNodeID,
			WorkspaceKind:          "non_git",
		}
		var detail string
		if isGit {
			binding.WorkspaceKind = "git"
			if nh != nil && nh.GitRelay() != nil {
				bareDir, bErr := nh.GitRelay().EnsureBareRepo(ctx, projectID)
				if bErr != nil {
					return team.Project{}, "", fmt.Errorf("初始化 Git 中继仓库失败: %w", bErr)
				}
				binding.GitRelayBareDir = bareDir
				proj, headSHA, sErr := a.publishGitWorkspaceBinding(ctx, projectID, binding, cleanPath, "HEAD")
				if sErr != nil {
					if proj.ID != "" {
						return proj, "绑定已保存，同步归档待恢复。", sErr
					}
					return team.Project{}, "", fmt.Errorf("同步本地 Git 仓库至中继失败: %w", sErr)
				}
				shortSHA := headSHA
				if len(shortSHA) > 8 {
					shortSHA = shortSHA[:8]
				}
				detail = fmt.Sprintf("（Git 仓库，已同步 `refs/team/base` `%s` 至跨机中继）", shortSHA)
				return proj, fmt.Sprintf("已更新项目工作区为：`%s` %s", cleanPath, detail), nil
			} else {
				detail = "（本机 Git 仓库）"
			}
		} else if tr.Exchange != nil {
			objID, seedErr := seedLocalNonGitToExchange(ctx, tr.Exchange, projectID, cleanPath)
			if seedErr != nil {
				return team.Project{}, "", fmt.Errorf("打包本机非 Git 工作区快照失败: %w", seedErr)
			}
			binding.SeedObjectID = objID
			detail = fmt.Sprintf("（非 Git 目录，已生成跨机 Seed 快照 `exchange://%s`）", objID)
		}
		proj, err := tr.Store.UpdateProjectWorkspaceBinding(ctx, projectID, binding)
		if err != nil {
			return team.Project{}, "", err
		}
		return proj, fmt.Sprintf("已更新项目工作区为：`%s` %s", cleanPath, detail), nil
	}

	if nh == nil {
		return team.Project{}, "", fmt.Errorf("未启用多机节点服务，无法绑定远端工作区 `%s:%s`", nodeID, rawPath)
	}
	if !nh.Registry().IsOnline(nodeID) {
		return team.Project{}, "", fmt.Errorf("目标节点 `%s` 当前离线，请先上线后重试", nodeID)
	}
	provider := nodehub.NewRemoteNodeProvider(nodeID, nh.Registry(), nh.BaseURL())
	probe, err := provider.ValidateWorkspace(ctx, rawPath)
	if err != nil {
		return team.Project{}, "", fmt.Errorf("校验远端工作区失败: %w", err)
	}
	if probe.Error != "" || !probe.Exists || !probe.IsDir {
		reason := probe.Error
		if reason == "" {
			reason = "目标路径不存在或不是目录"
		}
		return team.Project{}, "", fmt.Errorf("远端路径 `%s:%s` 不可用：%s", nodeID, rawPath, reason)
	}

	binding := team.ProjectWorkspaceBinding{
		WorkspaceRoot:          rawPath,
		PrimaryWorkspaceNodeID: nodeID,
		WorkspaceKind:          "non_git",
	}
	var detail string
	if probe.IsGit {
		if nh.GitRelay() == nil {
			return team.Project{}, "", fmt.Errorf("Hub Git 中继未初始化，无法引导纯远端 Git 仓库")
		}
		bareDir, bErr := nh.GitRelay().EnsureBareRepo(ctx, projectID)
		if bErr != nil {
			return team.Project{}, "", fmt.Errorf("初始化 Git 中继裸库失败: %w", bErr)
		}
		stagingDir, cleanupStaging, bootErr := bootstrapRemoteGitStaging(ctx, nh.GitRelay(), provider, rawPath)
		if bootErr != nil {
			return team.Project{}, "", fmt.Errorf("引导远端 Git 仓库至 Hub 中继失败: %w", bootErr)
		}
		defer cleanupStaging()
		binding.WorkspaceKind = "git"
		binding.GitRelayBareDir = bareDir
		proj, headSHA, publishErr := a.publishGitWorkspaceBinding(ctx, projectID, binding, stagingDir, "refs/team/base")
		if publishErr != nil {
			if proj.ID != "" {
				return proj, "绑定已保存，同步归档待恢复。", publishErr
			}
			return team.Project{}, "", fmt.Errorf("发布远端 Git 权威源失败: %w", publishErr)
		}
		shortSHA := headSHA
		if len(shortSHA) > 8 {
			shortSHA = shortSHA[:8]
		}
		detail = fmt.Sprintf("（纯远端 Git 权威源，已同步 `refs/team/base` `%s` 至 Hub 中继）", shortSHA)
		return proj, fmt.Sprintf("已更新项目权威工作区为：`%s:%s` %s", nodeID, rawPath, detail), nil
	} else {
		seedRes, seedErr := provider.PackageSeed(ctx, &team.SeedPackageRequest{
			ProjectID: projectID,
			LocalPath: rawPath,
		})
		if seedErr != nil {
			return team.Project{}, "", fmt.Errorf("上传远端非 Git Seed 快照失败: %w", seedErr)
		}
		binding.SeedObjectID = seedRes.ObjectID
		detail = fmt.Sprintf("（纯远端非 Git 权威源，Seed 快照 `exchange://%s`）", seedRes.ObjectID)
	}

	proj, err := tr.Store.UpdateProjectWorkspaceBinding(ctx, projectID, binding)
	if err != nil {
		return team.Project{}, "", err
	}
	return proj, fmt.Sprintf("已更新项目权威工作区为：`%s:%s` %s", nodeID, rawPath, detail), nil
}

func isLocalDirGitRepo(ctx context.Context, dir string) bool {
	cmd := execlaunch.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--is-inside-work-tree")
	out, err := cmd.CombinedOutput()
	return err == nil && strings.TrimSpace(execlaunch.DecodeConsoleOutput(out)) == "true"
}

func seedLocalNonGitToExchange(ctx context.Context, store *exchange.LocalCASStore, projectID, localDir string) (string, error) {
	if store == nil {
		return "", fmt.Errorf("exchange store unavailable")
	}
	tmpFile, err := os.CreateTemp("", "codex-hub-seed-*.tar.gz")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	if _, err := node.ArchiveDirTarGz(localDir, tmpPath, node.MaxSeedUploadBytes); err != nil {
		return "", err
	}
	f, err := os.Open(tmpPath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	stem := nodehub.SanitizeProjectRepoName(projectID)
	if stem == "" {
		stem = "project"
	}
	stored, err := store.Put(ctx, exchange.PutMeta{
		ProjectID:      projectID,
		UploaderNodeID: team.LocalNodeID,
		Filename:       "seed-" + stem + ".tar.gz",
		MimeType:       "application/gzip",
		Scope:          "seed",
	}, f)
	if err != nil {
		return "", err
	}
	return stored.ID, nil
}
