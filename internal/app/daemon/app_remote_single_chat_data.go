package daemon

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/core/workspaceimport"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	remoteDataCacheTTL     = 15 * time.Second
	remotePrewarmTimeout   = 5 * time.Second
	remoteFileStageTimeout = 90 * time.Second
)

type cachedFSListEntry struct {
	resp      nodehub.FSListResponse
	fetchedAt time.Time
}

type cachedWorkspacesEntry struct {
	workspaces map[string]time.Time
	fetchedAt  time.Time
}

type cachedThreadsEntry struct {
	threads   []nodehub.CatalogThreadEntry
	fetchedAt time.Time
}

type remoteSingleChatDataCache struct {
	mu         sync.RWMutex
	fsLists    map[string]cachedFSListEntry
	workspaces map[string]cachedWorkspacesEntry
	threads    map[string]cachedThreadsEntry
}

func newRemoteSingleChatDataCache() *remoteSingleChatDataCache {
	return &remoteSingleChatDataCache{
		fsLists:    map[string]cachedFSListEntry{},
		workspaces: map[string]cachedWorkspacesEntry{},
		threads:    map[string]cachedThreadsEntry{},
	}
}

func remoteCacheFSKey(nodeID, dirPath string) string {
	return team.NormalizeNodeID(nodeID) + "|" + normalizeRemoteFSCachePath(dirPath)
}

func remoteCacheCatalogKey(nodeID string, backend agentproto.Backend) string {
	return team.NormalizeNodeID(nodeID) + "|" + strings.ToLower(strings.TrimSpace(string(agentproto.NormalizeBackend(backend))))
}

func normalizeRemoteFSCachePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(trimmed); ok {
		trimmed = unwrapped
	}
	if trimmed == "" {
		return ""
	}
	replaced := strings.ReplaceAll(trimmed, `\`, "/")
	if len(replaced) >= 2 && isASCIIAlphaByte(replaced[0]) && replaced[1] == ':' {
		cleaned := path.Clean(replaced)
		if len(cleaned) == 2 && cleaned[1] == ':' {
			cleaned += "/"
		}
		return strings.ToLower(cleaned[:1]) + cleaned[1:]
	}
	return path.Clean(replaced)
}

func isASCIIAlphaByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func remotePathJoinSimple(base, elem string) string {
	base = strings.TrimSpace(base)
	elem = strings.TrimSpace(elem)
	if elem == "" {
		return base
	}
	if base == "" {
		return elem
	}
	if strings.Contains(base, `\`) || (len(base) >= 2 && isASCIIAlphaByte(base[0]) && base[1] == ':') {
		b := strings.TrimRight(strings.ReplaceAll(base, `\`, "/"), "/")
		if len(b) == 2 && b[1] == ':' {
			b += "/"
		}
		e := strings.TrimLeft(strings.ReplaceAll(elem, `\`, "/"), "/")
		joined := strings.TrimRight(b, "/") + "/" + e
		if len(b) == 3 && b[1] == ':' && b[2] == '/' {
			joined = b + e
		}
		return strings.ReplaceAll(joined, "/", `\`)
	}
	return path.Clean(path.Join(strings.ReplaceAll(base, `\`, "/"), strings.ReplaceAll(elem, `\`, "/")))
}

func remotePathParentSimple(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	isWin := strings.Contains(trimmed, `\`) || (len(trimmed) >= 2 && isASCIIAlphaByte(trimmed[0]) && trimmed[1] == ':')
	slashed := strings.ReplaceAll(trimmed, `\`, "/")
	clean := path.Clean(slashed)
	if clean == "/" || clean == "." {
		return clean
	}
	if isWin && len(clean) == 2 && clean[1] == ':' {
		return strings.ToUpper(clean[:1]) + `:\`
	}
	if isWin && len(clean) == 3 && clean[1] == ':' && clean[2] == '/' {
		return strings.ToUpper(clean[:1]) + `:\`
	}
	parent := path.Dir(clean)
	if isWin {
		if len(parent) == 2 && parent[1] == ':' {
			parent += "/"
		}
		return strings.ReplaceAll(parent, "/", `\`)
	}
	return parent
}

func (c *remoteSingleChatDataCache) putFSList(nodeID, reqPath string, resp nodehub.FSListResponse) {
	if c == nil {
		return
	}
	now := time.Now().UTC()
	entry := cachedFSListEntry{resp: resp, fetchedAt: now}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fsLists[remoteCacheFSKey(nodeID, reqPath)] = entry
	if strings.TrimSpace(resp.Path) != "" {
		c.fsLists[remoteCacheFSKey(nodeID, resp.Path)] = entry
	}
}

func (c *remoteSingleChatDataCache) getFSList(nodeID, dirPath string) (nodehub.FSListResponse, bool) {
	if c == nil {
		return nodehub.FSListResponse{}, false
	}
	now := time.Now().UTC()
	c.mu.RLock()
	entry, ok := c.fsLists[remoteCacheFSKey(nodeID, dirPath)]
	c.mu.RUnlock()
	if !ok || now.Sub(entry.fetchedAt) > remoteDataCacheTTL {
		return nodehub.FSListResponse{}, false
	}
	return entry.resp, true
}

func (c *remoteSingleChatDataCache) putWorkspaces(nodeID string, backend agentproto.Backend, items map[string]time.Time) {
	if c == nil {
		return
	}
	copied := make(map[string]time.Time, len(items))
	for k, v := range items {
		copied[k] = v
	}
	c.mu.Lock()
	c.workspaces[remoteCacheCatalogKey(nodeID, backend)] = cachedWorkspacesEntry{workspaces: copied, fetchedAt: time.Now().UTC()}
	c.mu.Unlock()
}

func (c *remoteSingleChatDataCache) putThreads(nodeID string, backend agentproto.Backend, threads []nodehub.CatalogThreadEntry) {
	if c == nil {
		return
	}
	copied := append([]nodehub.CatalogThreadEntry(nil), threads...)
	c.mu.Lock()
	c.threads[remoteCacheCatalogKey(nodeID, backend)] = cachedThreadsEntry{threads: copied, fetchedAt: time.Now().UTC()}
	c.mu.Unlock()
}

type daemonRemoteDirectoryLister struct {
	app *App
}

// ListRemoteDirectory reads exclusively from the pre-warmed cache so a.mu is never blocked on network RPCs.
func (l daemonRemoteDirectoryLister) ListRemoteDirectory(nodeID, dirPath string) (string, string, []orchestrator.RemoteDirectoryEntry, error) {
	if l.app == nil || l.app.remoteDataCache == nil {
		return "", "", nil, fmt.Errorf("远端目录缓存尚未准备就绪")
	}
	normNodeID := team.NormalizeNodeID(nodeID)
	resp, ok := l.app.remoteDataCache.getFSList(normNodeID, dirPath)
	if !ok && strings.TrimSpace(dirPath) != "" {
		// Fall back cleanly if the initial browse mapped a platform root ("/" or `C:\`) from empty path.
		if rootResp, hasRoot := l.app.remoteDataCache.getFSList(normNodeID, ""); hasRoot && normalizeRemoteFSCachePath(rootResp.Path) == normalizeRemoteFSCachePath(dirPath) {
			resp = rootResp
			ok = true
		}
	}
	if !ok {
		return "", "", nil, fmt.Errorf("远端目录暂未加载或节点离线：%s", dirPath)
	}
	entries := make([]orchestrator.RemoteDirectoryEntry, 0, len(resp.Entries))
	for _, e := range resp.Entries {
		entries = append(entries, orchestrator.RemoteDirectoryEntry{
			Name:  e.Name,
			Path:  e.Path,
			IsDir: e.IsDir,
		})
	}
	return resp.Path, resp.ParentPath, entries, nil
}

type daemonRemoteWorkspaceCatalogProvider struct {
	app *App
}

func (p daemonRemoteWorkspaceCatalogProvider) ListRemoteWorkspaces(nodeID string, backend agentproto.Backend) []orchestrator.RemoteWorkspaceInfo {
	if p.app == nil || p.app.remoteDataCache == nil {
		return nil
	}
	normNodeID := team.NormalizeNodeID(nodeID)
	key := remoteCacheCatalogKey(normNodeID, backend)
	now := time.Now().UTC()
	p.app.remoteDataCache.mu.RLock()
	entry, ok := p.app.remoteDataCache.workspaces[key]
	if !ok && backend != "" {
		entry, ok = p.app.remoteDataCache.workspaces[remoteCacheCatalogKey(normNodeID, "")]
	}
	p.app.remoteDataCache.mu.RUnlock()
	if !ok || now.Sub(entry.fetchedAt) > remoteDataCacheTTL {
		return nil
	}
	out := make([]orchestrator.RemoteWorkspaceInfo, 0, len(entry.workspaces))
	for rawPath, ts := range entry.workspaces {
		wk := strings.TrimSpace(rawPath)
		if wk == "" {
			continue
		}
		if _, _, isRemote := state.ParseRemoteWorkspaceKey(wk); !isRemote {
			wk = state.FormatRemoteWorkspaceKey(normNodeID, wk)
		}
		if wk != "" {
			out = append(out, orchestrator.RemoteWorkspaceInfo{
				WorkspaceKey: wk,
				LastUsedAt:   ts,
			})
		}
	}
	return out
}

func (p daemonRemoteWorkspaceCatalogProvider) ListRemoteThreads(nodeID string, backend agentproto.Backend) []orchestrator.RemoteThreadEntry {
	if p.app == nil || p.app.remoteDataCache == nil {
		return nil
	}
	normNodeID := team.NormalizeNodeID(nodeID)
	key := remoteCacheCatalogKey(normNodeID, backend)
	now := time.Now().UTC()
	p.app.remoteDataCache.mu.RLock()
	entry, ok := p.app.remoteDataCache.threads[key]
	if !ok && backend != "" {
		entry, ok = p.app.remoteDataCache.threads[remoteCacheCatalogKey(normNodeID, "")]
	}
	p.app.remoteDataCache.mu.RUnlock()
	if !ok || now.Sub(entry.fetchedAt) > remoteDataCacheTTL {
		return nil
	}
	out := make([]orchestrator.RemoteThreadEntry, 0, len(entry.threads))
	for _, item := range entry.threads {
		tid := strings.TrimSpace(item.ThreadID)
		if tid == "" {
			continue
		}
		wk := strings.TrimSpace(item.WorkspaceKey)
		if wk == "" {
			wk = strings.TrimSpace(item.CWD)
		}
		if wk != "" {
			if _, _, isRemote := state.ParseRemoteWorkspaceKey(wk); !isRemote {
				wk = state.FormatRemoteWorkspaceKey(normNodeID, wk)
			}
		}
		cwd := strings.TrimSpace(item.CWD)
		if cwd != "" {
			if _, _, isRemote := state.ParseRemoteWorkspaceKey(cwd); !isRemote {
				cwd = state.FormatRemoteWorkspaceKey(normNodeID, cwd)
			}
		}
		out = append(out, orchestrator.RemoteThreadEntry{
			Backend: agentproto.NormalizeBackend(backend),
			Thread: state.ThreadRecord{
				ThreadID:                tid,
				Name:                    item.Name,
				Preview:                 item.Preview,
				FirstUserMessage:        item.FirstUserMessage,
				LastUserMessage:         item.LastUserMessage,
				LastAssistantMessage:    item.LastAssistantMessage,
				WorkspaceKey:            wk,
				CWD:                     cwd,
				State:                   item.State,
				ExplicitModel:           item.ExplicitModel,
				ExplicitReasoningEffort: item.ExplicitReasoning,
				LastUsedAt:              item.LastUsedAt,
			},
		})
	}
	return out
}

func (a *App) prepareRemoteSingleChatActionBeforeLock(ctx context.Context, action control.Action) (control.Action, error) {
	if a == nil || a.service == nil {
		return action, nil
	}
	a.mu.Lock()
	ctxInfo := a.service.InspectSurfaceRemoteActionContext(action.SurfaceSessionID, action.GatewayID)
	a.mu.Unlock()

	switch action.Kind {
	case control.ActionNodeCommand, control.ActionModeCommand:
		a.refreshLocalNodeCapabilitiesCache(ctx, false)
	}

	nodeID := team.NormalizeNodeID(ctxInfo.NodeID)
	if nodeID == "" || nodeID == team.LocalNodeID {
		return action, nil
	}
	nh := a.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(nodeID) {
		return action, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	switch action.Kind {
	case control.ActionListInstances, control.ActionUseThread, control.ActionNewThread,
		control.ActionWorkspaceList, control.ActionWorkspaceNew,
		control.ActionShowAllWorkspaces, control.ActionShowRecentWorkspaces,
		control.ActionShowAllThreadWorkspaces, control.ActionShowRecentThreadWorkspaces,
		control.ActionShowThreads, control.ActionShowAllThreads,
		control.ActionShowScopedThreads, control.ActionShowWorkspaceThreads:
		a.prewarmRemoteCatalog(ctx, nh, nodeID, ctxInfo.Backend)

	case control.ActionSendFile:
		a.prewarmRemoteDirectories(ctx, nh, nodeID, collectRemotePrewarmPaths(ctxInfo, action))

	case control.ActionPathPickerEnter, control.ActionPathPickerUp, control.ActionPathPickerSelect,
		control.ActionPathPickerPage, control.ActionPathPickerConfirm,
		control.ActionTargetPickerOpenPathPicker, control.ActionTargetPickerSelectWorkspace,
		control.ActionTargetPickerSelectSession, control.ActionTargetPickerConfirm,
		control.ActionWorkspaceNewDir, control.ActionWorkspaceNewGit, control.ActionWorkspaceNewWorktree:
		a.prewarmRemoteCatalog(ctx, nh, nodeID, ctxInfo.Backend)
		a.prewarmRemoteDirectories(ctx, nh, nodeID, collectRemotePrewarmPaths(ctxInfo, action))

	case control.ActionFileMessage, control.ActionImageMessage, control.ActionTextMessage:
		return a.stageInboundActionFilesToRemoteNode(ctx, nh, nodeID, action)
	}
	return action, nil
}

func (a *App) prewarmRemoteCatalog(ctx context.Context, nh *nodehub.Server, nodeID string, backend agentproto.Backend) {
	if nh == nil || a.remoteDataCache == nil {
		return
	}
	rpcCtx, cancel := context.WithTimeout(ctx, remotePrewarmTimeout)
	defer cancel()
	backendName := strings.TrimSpace(string(agentproto.NormalizeBackend(backend)))
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if resp, err := nh.Registry().CatalogWorkspaces(rpcCtx, nodeID, nodehub.CatalogWorkspacesRequest{
			Backend: backendName,
		}); err == nil {
			a.remoteDataCache.putWorkspaces(nodeID, backend, resp.Workspaces)
		}
	}()
	go func() {
		defer wg.Done()
		if resp, err := nh.Registry().CatalogThreads(rpcCtx, nodeID, nodehub.CatalogThreadsRequest{
			Backend: backendName,
		}); err == nil {
			a.remoteDataCache.putThreads(nodeID, backend, resp.Threads)
		}
	}()
	wg.Wait()
}

func collectRemotePrewarmPaths(ctxInfo orchestrator.SurfaceRemoteActionContext, action control.Action) []string {
	seen := map[string]struct{}{}
	paths := []string{""}
	add := func(p string) {
		trimmed := strings.TrimSpace(p)
		if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(trimmed); ok {
			trimmed = unwrapped
		}
		if trimmed == "" {
			return
		}
		key := normalizeRemoteFSCachePath(trimmed)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		paths = append(paths, trimmed)
	}

	add(ctxInfo.WorkspaceKey)
	add(remotePathParentSimple(ctxInfo.WorkspaceKey))
	add(ctxInfo.PathPickerRootPath)
	add(ctxInfo.PathPickerCurrentPath)
	add(remotePathParentSimple(ctxInfo.PathPickerCurrentPath))
	add(ctxInfo.PathPickerSelectedPath)
	add(ctxInfo.TargetPickerLocalDirPath)
	add(ctxInfo.TargetPickerGitParentDir)
	add(action.LocalPath)
	add(remotePathParentSimple(action.LocalPath))
	if entry := strings.TrimSpace(action.PickerEntry); entry != "" && ctxInfo.PathPickerCurrentPath != "" {
		add(remotePathJoinSimple(ctxInfo.PathPickerCurrentPath, entry))
	}
	return paths
}

func (a *App) prewarmRemoteDirectories(ctx context.Context, nh *nodehub.Server, nodeID string, dirs []string) {
	if nh == nil || a.remoteDataCache == nil || len(dirs) == 0 {
		return
	}
	rpcCtx, cancel := context.WithTimeout(ctx, remotePrewarmTimeout)
	defer cancel()

	var wg sync.WaitGroup
	var mu sync.Mutex
	fetched := make([]nodehub.FSListResponse, 0, len(dirs))
	for _, dir := range dirs {
		d := dir
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := nh.Registry().FSList(rpcCtx, nodeID, nodehub.FSListRequest{Path: d})
			if err == nil {
				a.remoteDataCache.putFSList(nodeID, d, resp)
				mu.Lock()
				fetched = append(fetched, resp)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	// Ensure resolved parent and home paths returned from root/empty queries are also pre-populated.
	var extra []string
	seen := map[string]struct{}{}
	for _, r := range fetched {
		for _, cand := range []string{r.HomePath, r.ParentPath} {
			cand = strings.TrimSpace(cand)
			if cand == "" {
				continue
			}
			norm := normalizeRemoteFSCachePath(cand)
			if _, ok := seen[norm]; ok {
				continue
			}
			seen[norm] = struct{}{}
			if _, cached := a.remoteDataCache.getFSList(nodeID, cand); !cached {
				extra = append(extra, cand)
			}
		}
	}
	if len(extra) > 0 {
		var wgExtra sync.WaitGroup
		for _, dir := range extra {
			d := dir
			wgExtra.Add(1)
			go func() {
				defer wgExtra.Done()
				if resp, err := nh.Registry().FSList(rpcCtx, nodeID, nodehub.FSListRequest{Path: d}); err == nil {
					a.remoteDataCache.putFSList(nodeID, d, resp)
				}
			}()
		}
		wgExtra.Wait()
	}
}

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
