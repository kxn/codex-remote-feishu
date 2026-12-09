package daemon

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/core/workspaceimport"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (a *App) stageLocalFileToRemoteNode(ctx context.Context, nh *nodehub.Server, nodeID, localPath, fileName string) (string, error) {
	localPath = strings.TrimSpace(localPath)
	if localPath == "" {
		return "", nil
	}
	exch := a.ensureSingleChatExchange()
	if exch == nil {
		return "", fmt.Errorf("Hub Exchange 存储未就绪，无法转发文件到远端节点")
	}
	f, err := os.Open(localPath)
	if err != nil {
		return "", fmt.Errorf("打开本地文件失败：%w", err)
	}
	defer f.Close()

	baseName := strings.TrimSpace(fileName)
	if baseName == "" {
		baseName = filepath.Base(localPath)
	}
	stageCtx, cancel := context.WithTimeout(ctx, remoteFileStageTimeout)
	defer cancel()

	meta, err := exch.Put(stageCtx, exchange.PutMeta{
		UploaderNodeID: team.LocalNodeID,
		UploaderRoleID: "single-chat:" + team.NormalizeNodeID(nodeID),
		Filename:       baseName,
		Scope:          "session",
		SourcePath:     localPath,
	}, f)
	if err != nil {
		return "", fmt.Errorf("写入 Hub Exchange 失败：%w", err)
	}
	resp, err := nh.Registry().FileStage(stageCtx, nodeID, nodehub.FileStageRequest{
		ExchangeID: meta.ID,
		Filename:   baseName,
	})
	if err != nil {
		return "", fmt.Errorf("远端节点 %s 下载暂存文件失败：%w", nodeID, err)
	}
	return resp.LocalPath, nil
}

func (a *App) stageInboundActionFilesToRemoteNode(ctx context.Context, nh *nodehub.Server, nodeID string, action control.Action) (control.Action, error) {
	stagedCache := map[string]string{}
	stageOnce := func(srcPath, name string) (string, error) {
		trimmed := strings.TrimSpace(srcPath)
		if trimmed == "" {
			return "", nil
		}
		if cached, ok := stagedCache[trimmed]; ok {
			return cached, nil
		}
		remotePath, err := a.stageLocalFileToRemoteNode(ctx, nh, nodeID, trimmed, name)
		if err != nil {
			return "", err
		}
		stagedCache[trimmed] = remotePath
		_ = removeInboundWorkspaceFile(trimmed)
		return remotePath, nil
	}

	if strings.TrimSpace(action.LocalPath) != "" {
		remotePath, err := stageOnce(action.LocalPath, action.FileName)
		if err != nil {
			return action, err
		}
		action.LocalPath = remotePath
	}
	if len(action.Files) > 0 {
		copiedFiles := append([]control.ActionFileAttachment(nil), action.Files...)
		for i := range copiedFiles {
			if strings.TrimSpace(copiedFiles[i].LocalPath) == "" {
				continue
			}
			remotePath, err := stageOnce(copiedFiles[i].LocalPath, copiedFiles[i].FileName)
			if err != nil {
				return action, err
			}
			copiedFiles[i].LocalPath = remotePath
		}
		action.Files = copiedFiles
	}
	rewriteInputs := func(inputs []agentproto.Input) ([]agentproto.Input, error) {
		if len(inputs) == 0 {
			return inputs, nil
		}
		out := append([]agentproto.Input(nil), inputs...)
		for i := range out {
			if out[i].Type != agentproto.InputLocalImage || strings.TrimSpace(out[i].Path) == "" {
				continue
			}
			remotePath, err := stageOnce(out[i].Path, filepath.Base(out[i].Path))
			if err != nil {
				return inputs, err
			}
			out[i].Path = remotePath
		}
		return out, nil
	}
	var err error
	if action.Inputs, err = rewriteInputs(action.Inputs); err != nil {
		return action, err
	}
	if action.SteerInputs, err = rewriteInputs(action.SteerInputs); err != nil {
		return action, err
	}
	return action, nil
}

func (a *App) handleRemoteSendIMFileCommandLocked(command control.DaemonCommand, nodeID string) []eventcontract.Event {
	remotePath := strings.TrimSpace(command.LocalPath)
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(remotePath); ok {
		remotePath = unwrapped
	}
	if remotePath == "" {
		return a.sendFilePreflightFailureLocked(command, "send_file_invalid", "远端文件路径无效，请重新选择后再试。")
	}
	resolved, toolErr := a.resolveToolSurfaceContextLocked(command.SurfaceSessionID)
	if toolErr != nil {
		return a.sendFilePreflightFailureLocked(command, "send_file_unavailable", sendFileToolErrorText(toolErr))
	}
	sender, ok := a.gateway.(feishu.IMFileSender)
	if !ok {
		return a.sendFilePreflightFailureLocked(command, "send_file_unavailable", "当前运行环境暂不支持发送飞书文件消息。")
	}
	nh := a.activeNodeHub()
	normNodeID := team.NormalizeNodeID(nodeID)
	if nh == nil || !nh.Registry().IsOnline(normNodeID) {
		return a.sendFilePreflightFailureLocked(command, "remote_node_offline", fmt.Sprintf("远端节点 %s 当前离线，无法导出文件。", normNodeID))
	}
	exch := a.ensureSingleChatExchange()
	if exch == nil {
		return a.sendFilePreflightFailureLocked(command, "send_file_unavailable", "Hub Exchange 存储未就绪，无法导出远端文件。")
	}

	req := feishu.IMFileSendRequest{
		GatewayID:        resolved.GatewayID,
		SurfaceSessionID: resolved.SurfaceSessionID,
		ChatID:           resolved.ChatID,
		ActorUserID:      resolved.ActorUserID,
	}
	fileName := remotePathBaseSimple(remotePath)

	if strings.TrimSpace(command.PickerID) != "" {
		startEvents, started := a.service.HandleSendFileStarted(command.SurfaceSessionID, command.PickerID, remotePath, 0)
		if !started {
			return startEvents
		}
		go a.runRemoteSendIMFileAsync(command, normNodeID, nh, exch, sender, req, remotePath, fileName)
		return startEvents
	}

	a.mu.Unlock()
	sentName, err := a.exportAndSendRemoteIMFile(normNodeID, nh, exch, sender, req, remotePath, fileName)
	a.mu.Lock()
	if err != nil {
		_ = a.observeFeishuPermissionError(req.GatewayID, err)
		return sendFileFailureEvents(command.SurfaceSessionID, err)
	}
	return []eventcontract.Event{{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: command.SurfaceSessionID,
		Notice: &control.Notice{
			Code:  "send_file_sent",
			Title: "文件已发送",
			Text:  fmt.Sprintf("已把 `%s` 发送到当前聊天。", xutil.FirstNonEmpty(sentName, fileName)),
		},
	}}
}

func (a *App) runRemoteSendIMFileAsync(
	command control.DaemonCommand,
	nodeID string,
	nh *nodehub.Server,
	exch *exchange.LocalCASStore,
	sender feishu.IMFileSender,
	req feishu.IMFileSendRequest,
	remotePath string,
	fileName string,
) {
	sentName, err := a.exportAndSendRemoteIMFile(nodeID, nh, exch, sender, req, remotePath, fileName)
	if err != nil {
		a.enqueueDaemonAsyncResult(daemonAsyncResult{
			Apply: func(ctx context.Context, app *App) {
				_ = app.observeFeishuPermissionError(req.GatewayID, err)
				app.handleUIEventsLocked(ctx, sendFileFailureEvents(command.SurfaceSessionID, err))
			},
		})
		return
	}
	a.debugf("remote send file background success: node=%s surface=%s file=%s", nodeID, command.SurfaceSessionID, sentName)
}

func (a *App) exportAndSendRemoteIMFile(
	nodeID string,
	nh *nodehub.Server,
	exch *exchange.LocalCASStore,
	sender feishu.IMFileSender,
	req feishu.IMFileSendRequest,
	remotePath string,
	fileName string,
) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sendIMFileCommandTimeout)
	defer cancel()

	expResp, err := nh.Registry().FileExport(ctx, nodeID, nodehub.FileExportRequest{
		Path: remotePath,
	})
	if err != nil {
		return "", err
	}
	rc, meta, err := exch.Open(ctx, expResp.ExchangeID)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	baseName := xutil.FirstNonEmpty(strings.TrimSpace(expResp.Filename), meta.Filename, fileName, "file")
	baseName = filepath.Base(strings.ReplaceAll(baseName, `\`, "/"))
	tmpDir, err := os.MkdirTemp("", "cr-remote-sendfile-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	localTmp := filepath.Join(tmpDir, baseName)
	outFile, err := os.Create(localTmp)
	if err != nil {
		return "", err
	}
	if _, copyErr := io.Copy(outFile, rc); copyErr != nil {
		_ = outFile.Close()
		return "", copyErr
	}
	if closeErr := outFile.Close(); closeErr != nil {
		return "", closeErr
	}

	req.Path = localTmp
	result, err := sender.SendIMFile(ctx, req)
	if err != nil {
		return "", err
	}
	return xutil.FirstNonEmpty(strings.TrimSpace(result.FileName), baseName), nil
}

func remotePathBaseSimple(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	return path.Base(strings.ReplaceAll(trimmed, `\`, "/"))
}

func (a *App) handleRemoteGitWorkspaceImportCommandLocked(command control.DaemonCommand, nodeID string) []eventcontract.Event {
	normNodeID := team.NormalizeNodeID(nodeID)
	repoURL := strings.TrimSpace(command.RepoURL)
	parentDir := strings.TrimSpace(command.LocalPath)
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(parentDir); ok {
		parentDir = unwrapped
	}
	if repoURL == "" {
		return a.failGitWorkspaceImportCommandLocked(command, &workspaceimport.ImportError{
			Code:    workspaceimport.ImportErrorInvalidURL,
			Message: "Git 仓库地址无效，请重新开始导入流程。",
			RepoURL: repoURL,
		}, "git_import_invalid_url", "Git 仓库地址无效，请重新开始导入流程。")
	}
	if parentDir == "" {
		return a.failGitWorkspaceImportCommandLocked(command, &workspaceimport.ImportError{
			Code:      workspaceimport.ImportErrorCloneFailed,
			Message:   "目标父目录无效，请重新选择远端落地位置。",
			RepoURL:   repoURL,
			ParentDir: parentDir,
		}, "git_import_clone_failed", "目标父目录无效，请重新选择远端落地位置。")
	}
	dirName := strings.TrimSpace(command.DirectoryName)
	if dirName == "" {
		dirName = strings.TrimSuffix(remotePathBaseSimple(strings.TrimRight(repoURL, "/")), ".git")
		if dirName == "" || dirName == "." || dirName == "/" {
			dirName = "repo"
		}
	}
	targetDir := remotePathJoinSimple(parentDir, dirName)

	nh := a.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(normNodeID) {
		return a.failGitWorkspaceImportCommandLocked(command, &workspaceimport.ImportError{
			Code:      workspaceimport.ImportErrorCloneFailed,
			Message:   fmt.Sprintf("远端节点 %s 当前离线，无法导入 Git 仓库。", normNodeID),
			RepoURL:   repoURL,
			ParentDir: parentDir,
		}, "remote_node_offline", fmt.Sprintf("远端节点 %s 当前离线，无法导入 Git 仓库。", normNodeID))
	}

	importCtx, cancel := context.WithTimeout(context.Background(), gitWorkspaceImportCommandTimeout)
	runtimeKey := a.beginGitWorkspaceImportRuntimeLocked(command.SurfaceSessionID, command.PickerID, cancel)
	defer cancel()

	a.mu.Unlock()
	resp, err := nh.Registry().GitImport(importCtx, normNodeID, nodehub.GitImportRequest{
		RepoURL:   repoURL,
		TargetDir: targetDir,
	})
	a.mu.Lock()
	if a.finishGitWorkspaceImportRuntimeLocked(runtimeKey) {
		return nil
	}
	if err != nil {
		return a.failGitWorkspaceImportCommandLocked(command, &workspaceimport.ImportError{
			Code:            workspaceimport.ImportErrorCloneFailed,
			Message:         fmt.Sprintf("远端节点 %s 导入仓库失败：%v", normNodeID, err),
			RepoURL:         repoURL,
			ParentDir:       parentDir,
			DestinationPath: targetDir,
			Err:             err,
		}, "git_import_clone_failed", fmt.Sprintf("远端节点 %s 导入仓库失败：%v", normNodeID, err))
	}

	remoteKey := state.FormatRemoteWorkspaceKey(normNodeID, resp.WorkspacePath)
	events := a.service.CompleteTargetPickerGitImport(command.SurfaceSessionID, command.PickerID, remoteKey)
	if len(events) != 0 {
		return events
	}
	return gitWorkspaceImportNotice(command.SurfaceSessionID, "git_import_completed", fmt.Sprintf("仓库已拉取到远端节点 `%s`。", remoteKey))
}

func (a *App) handleRemoteGitWorkspaceWorktreeCreateCommandLocked(command control.DaemonCommand, nodeID string) []eventcontract.Event {
	normNodeID := team.NormalizeNodeID(nodeID)
	repoDir := strings.TrimSpace(command.WorkspaceKey)
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(repoDir); ok {
		repoDir = unwrapped
	}
	branch := strings.TrimSpace(command.BranchName)
	dirName := strings.TrimSpace(command.DirectoryName)

	nh := a.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(normNodeID) {
		return a.failGitWorkspaceWorktreeCreateCommandLocked(command, nil, "remote_node_offline", fmt.Sprintf("远端节点 %s 当前离线，无法创建 worktree。", normNodeID))
	}

	createCtx, cancel := context.WithTimeout(context.Background(), gitWorkspaceWorktreeCommandTimeout)
	runtimeKey := a.beginGitWorkspaceWorktreeRuntimeLocked(command.SurfaceSessionID, command.PickerID, cancel)
	defer cancel()

	a.mu.Unlock()
	resp, err := nh.Registry().GitWorktreeCreate(createCtx, normNodeID, nodehub.GitWorktreeCreateRequest{
		RepoDir:     repoDir,
		WorktreeDir: dirName,
		Branch:      branch,
	})
	a.mu.Lock()
	if a.finishGitWorkspaceWorktreeRuntimeLocked(runtimeKey) {
		return nil
	}
	if err != nil {
		return a.failGitWorkspaceWorktreeCreateCommandLocked(command, nil, "worktree_create_failed", fmt.Sprintf("远端节点 %s 创建 worktree 失败：%v", normNodeID, err))
	}

	remoteKey := state.FormatRemoteWorkspaceKey(normNodeID, resp.WorktreePath)
	events := a.service.CompleteTargetPickerWorktreeCreate(command.SurfaceSessionID, command.PickerID, remoteKey)
	if len(events) != 0 {
		return events
	}
	return gitWorkspaceWorktreeNotice(command.SurfaceSessionID, "worktree_created", fmt.Sprintf("已创建并切换到 worktree `%s`。", remoteKey))
}
