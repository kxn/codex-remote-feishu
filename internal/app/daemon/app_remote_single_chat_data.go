package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

const (
	remoteDataCacheTTL      = 30 * time.Second
	remotePrewarmTimeout    = 5 * time.Second
	remoteFileStageTimeout  = 90 * time.Second
	remoteCatalogFetchLimit = 200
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

type cachedRemoteError struct {
	err        error
	recordedAt time.Time
}

type remoteSingleChatDataCache struct {
	mu            sync.RWMutex
	fsLists       map[string]cachedFSListEntry
	workspaces    map[string]cachedWorkspacesEntry
	threads       map[string]cachedThreadsEntry
	fsErrors      map[string]cachedRemoteError
	catalogErrors map[string]cachedRemoteError
}

func newRemoteSingleChatDataCache() *remoteSingleChatDataCache {
	return &remoteSingleChatDataCache{
		fsLists:       map[string]cachedFSListEntry{},
		workspaces:    map[string]cachedWorkspacesEntry{},
		threads:       map[string]cachedThreadsEntry{},
		fsErrors:      map[string]cachedRemoteError{},
		catalogErrors: map[string]cachedRemoteError{},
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
	normNodeID := team.NormalizeNodeID(nodeID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fsErrors != nil {
		delete(c.fsErrors, normNodeID)
	}
	c.fsLists[remoteCacheFSKey(normNodeID, reqPath)] = entry
	if strings.TrimSpace(resp.Path) != "" {
		c.fsLists[remoteCacheFSKey(normNodeID, resp.Path)] = entry
	}
}

func (c *remoteSingleChatDataCache) putFSError(nodeID string, err error) {
	if c == nil || err == nil {
		return
	}
	normNodeID := team.NormalizeNodeID(nodeID)
	c.mu.Lock()
	if c.fsErrors == nil {
		c.fsErrors = map[string]cachedRemoteError{}
	}
	c.fsErrors[normNodeID] = cachedRemoteError{err: err, recordedAt: time.Now().UTC()}
	c.mu.Unlock()
}

func (c *remoteSingleChatDataCache) lastFSError(nodeID string) error {
	if c == nil {
		return nil
	}
	normNodeID := team.NormalizeNodeID(nodeID)
	now := time.Now().UTC()
	c.mu.RLock()
	entry, ok := c.fsErrors[normNodeID]
	c.mu.RUnlock()
	if !ok || entry.err == nil || now.Sub(entry.recordedAt) > remoteDataCacheTTL {
		return nil
	}
	return entry.err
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
	normNodeID := team.NormalizeNodeID(nodeID)
	c.mu.Lock()
	if c.catalogErrors != nil {
		delete(c.catalogErrors, normNodeID)
	}
	c.workspaces[remoteCacheCatalogKey(normNodeID, backend)] = cachedWorkspacesEntry{workspaces: copied, fetchedAt: time.Now().UTC()}
	c.mu.Unlock()
}

func (c *remoteSingleChatDataCache) putThreads(nodeID string, backend agentproto.Backend, threads []nodehub.CatalogThreadEntry) {
	if c == nil {
		return
	}
	copied := append([]nodehub.CatalogThreadEntry(nil), threads...)
	normNodeID := team.NormalizeNodeID(nodeID)
	c.mu.Lock()
	if c.catalogErrors != nil {
		delete(c.catalogErrors, normNodeID)
	}
	c.threads[remoteCacheCatalogKey(normNodeID, backend)] = cachedThreadsEntry{threads: copied, fetchedAt: time.Now().UTC()}
	c.mu.Unlock()
}

func (c *remoteSingleChatDataCache) putCatalogError(nodeID string, err error) {
	if c == nil || err == nil {
		return
	}
	normNodeID := team.NormalizeNodeID(nodeID)
	c.mu.Lock()
	if c.catalogErrors == nil {
		c.catalogErrors = map[string]cachedRemoteError{}
	}
	c.catalogErrors[normNodeID] = cachedRemoteError{err: err, recordedAt: time.Now().UTC()}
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
		if lastErr := l.app.remoteDataCache.lastFSError(normNodeID); lastErr != nil {
			errText := lastErr.Error()
			if errors.Is(lastErr, nodehub.ErrNodeIncompatible) ||
				strings.Contains(errText, "incompatible") ||
				strings.Contains(errText, "maintenance_upgrade_only") ||
				strings.Contains(errText, "NOT_IMPLEMENTED") {
				return "", "", nil, fmt.Errorf("远端节点 %s 版本不兼容，无法浏览目录（请先在管理页「执行节点」中升级该节点）", normNodeID)
			}
			if errors.Is(lastErr, nodehub.ErrNodeOffline) {
				return "", "", nil, fmt.Errorf("远端节点 %s 当前离线，无法浏览目录", normNodeID)
			}
			return "", "", nil, fmt.Errorf("读取远端目录 %s 失败：%v", dirPath, lastErr)
		}
		if nh := l.app.activeNodeHub(); nh == nil || !nh.Registry().IsOnline(normNodeID) {
			return "", "", nil, fmt.Errorf("远端节点 %s 当前离线，无法浏览目录", normNodeID)
		}
		return "", "", nil, fmt.Errorf("远端目录暂未加载或不可访问：%s", dirPath)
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
	now := time.Now().UTC()
	merged := map[string]time.Time{}
	p.app.remoteDataCache.mu.RLock()
	if strings.TrimSpace(string(backend)) == "" {
		prefix := normNodeID + "|"
		for k, entry := range p.app.remoteDataCache.workspaces {
			if !strings.HasPrefix(k, prefix) || now.Sub(entry.fetchedAt) > remoteDataCacheTTL {
				continue
			}
			for rawPath, ts := range entry.workspaces {
				if prev, exists := merged[rawPath]; !exists || ts.After(prev) {
					merged[rawPath] = ts
				}
			}
		}
	} else if entry, ok := p.app.remoteDataCache.workspaces[remoteCacheCatalogKey(normNodeID, backend)]; ok && now.Sub(entry.fetchedAt) <= remoteDataCacheTTL {
		for rawPath, ts := range entry.workspaces {
			merged[rawPath] = ts
		}
	}
	p.app.remoteDataCache.mu.RUnlock()
	if len(merged) == 0 {
		return nil
	}
	out := make([]orchestrator.RemoteWorkspaceInfo, 0, len(merged))
	for rawPath, ts := range merged {
		wk := strings.TrimSpace(rawPath)
		if wk == "" {
			continue
		}
		if wkNode, unwrapped, isRemote := state.ParseRemoteWorkspaceKey(wk); isRemote {
			wk = state.FormatRemoteWorkspaceKey(wkNode, unwrapped)
		} else {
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
	now := time.Now().UTC()
	type keyedThreads struct {
		backend agentproto.Backend
		threads []nodehub.CatalogThreadEntry
	}
	var batches []keyedThreads
	p.app.remoteDataCache.mu.RLock()
	if strings.TrimSpace(string(backend)) == "" {
		prefix := normNodeID + "|"
		for k, entry := range p.app.remoteDataCache.threads {
			if !strings.HasPrefix(k, prefix) || now.Sub(entry.fetchedAt) > remoteDataCacheTTL {
				continue
			}
			bName := strings.TrimPrefix(k, prefix)
			batches = append(batches, keyedThreads{
				backend: agentproto.NormalizeBackend(agentproto.Backend(bName)),
				threads: entry.threads,
			})
		}
	} else if entry, ok := p.app.remoteDataCache.threads[remoteCacheCatalogKey(normNodeID, backend)]; ok && now.Sub(entry.fetchedAt) <= remoteDataCacheTTL {
		batches = append(batches, keyedThreads{
			backend: agentproto.NormalizeBackend(backend),
			threads: entry.threads,
		})
	}
	p.app.remoteDataCache.mu.RUnlock()
	if len(batches) == 0 {
		return nil
	}
	out := make([]orchestrator.RemoteThreadEntry, 0)
	seen := map[string]struct{}{}
	for _, batch := range batches {
		for _, item := range batch.threads {
			tid := strings.TrimSpace(item.ThreadID)
			if tid == "" {
				continue
			}
			if _, dup := seen[tid]; dup {
				continue
			}
			seen[tid] = struct{}{}
			wk := strings.TrimSpace(item.WorkspaceKey)
			if wk == "" {
				wk = strings.TrimSpace(item.CWD)
			}
			if wk != "" {
				if wkNode, unwrapped, isRemote := state.ParseRemoteWorkspaceKey(wk); isRemote {
					wk = state.FormatRemoteWorkspaceKey(wkNode, unwrapped)
				} else {
					wk = state.FormatRemoteWorkspaceKey(normNodeID, wk)
				}
			}
			cwd := strings.TrimSpace(item.CWD)
			if cwd != "" {
				if cwdNode, unwrapped, isRemote := state.ParseRemoteWorkspaceKey(cwd); isRemote {
					cwd = state.FormatRemoteWorkspaceKey(cwdNode, unwrapped)
				} else {
					cwd = state.FormatRemoteWorkspaceKey(normNodeID, cwd)
				}
			}
			var runtimeStatus *agentproto.ThreadRuntimeStatus
			loaded := item.Loaded
			if statusType := agentproto.NormalizeThreadRuntimeStatusType(item.State); statusType != "" {
				runtimeStatus = &agentproto.ThreadRuntimeStatus{Type: statusType}
				loaded = loaded || runtimeStatus.IsLoaded()
			} else if loaded {
				runtimeStatus = &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeIdle}
			}
			out = append(out, orchestrator.RemoteThreadEntry{
				Backend: batch.backend,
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
					Loaded:                  loaded,
					RuntimeStatus:           runtimeStatus,
				},
			})
		}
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

	nodeInfo, _ := daemonNodeCatalogProvider{app: a}.GetNode(nodeID)

	switch action.Kind {
	case control.ActionListInstances, control.ActionUseThread, control.ActionNewThread,
		control.ActionWorkspaceList, control.ActionWorkspaceRoot,
		control.ActionTargetPickerPage, control.ActionTargetPickerBack,
		control.ActionShowAllWorkspaces, control.ActionShowRecentWorkspaces,
		control.ActionShowAllThreadWorkspaces, control.ActionShowRecentThreadWorkspaces,
		control.ActionShowThreads, control.ActionShowAllThreads,
		control.ActionShowScopedThreads, control.ActionShowWorkspaceThreads:
		a.prewarmRemoteCatalog(ctx, nh, nodeID, ctxInfo.Backend)

	case control.ActionSendFile:
		a.prewarmRemoteDirectories(ctx, nh, nodeID, collectRemotePrewarmPaths(ctxInfo, action, nodeID, nodeInfo.DefaultWorkspaceRoot, nodeInfo.OS))

	case control.ActionWorkspaceNew,
		control.ActionPathPickerEnter, control.ActionPathPickerUp, control.ActionPathPickerSelect,
		control.ActionPathPickerPage, control.ActionPathPickerConfirm, control.ActionPathPickerCancel,
		control.ActionTargetPickerOpenPathPicker, control.ActionTargetPickerSelectWorkspace,
		control.ActionTargetPickerSelectSession, control.ActionTargetPickerConfirm,
		control.ActionWorkspaceNewDir, control.ActionWorkspaceNewGit, control.ActionWorkspaceNewWorktree:
		a.prewarmRemoteCatalog(ctx, nh, nodeID, ctxInfo.Backend)
		a.prewarmRemoteDirectories(ctx, nh, nodeID, collectRemotePrewarmPaths(ctxInfo, action, nodeID, nodeInfo.DefaultWorkspaceRoot, nodeInfo.OS))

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
		resp, err := nh.Registry().CatalogWorkspaces(rpcCtx, nodeID, nodehub.CatalogWorkspacesRequest{
			Backend: backendName,
			Limit:   remoteCatalogFetchLimit,
		})
		if err != nil {
			log.Printf("daemon: remote catalog workspaces failed node=%s backend=%s err=%v", nodeID, backendName, err)
			a.remoteDataCache.putCatalogError(nodeID, err)
			return
		}
		a.remoteDataCache.putWorkspaces(nodeID, backend, resp.Workspaces)
	}()
	go func() {
		defer wg.Done()
		resp, err := nh.Registry().CatalogThreads(rpcCtx, nodeID, nodehub.CatalogThreadsRequest{
			Backend: backendName,
			Limit:   remoteCatalogFetchLimit,
		})
		if err != nil {
			log.Printf("daemon: remote catalog threads failed node=%s backend=%s err=%v", nodeID, backendName, err)
			a.remoteDataCache.putCatalogError(nodeID, err)
			return
		}
		a.remoteDataCache.putThreads(nodeID, backend, resp.Threads)
	}()
	wg.Wait()
}

func collectRemotePrewarmPaths(ctxInfo orchestrator.SurfaceRemoteActionContext, action control.Action, nodeID, defaultWorkspaceRoot, nodeOS string) []string {
	normNodeID := team.NormalizeNodeID(nodeID)
	seen := map[string]struct{}{}
	paths := []string{""}
	add := func(p string) {
		trimmed := strings.TrimSpace(p)
		if wkNode, unwrapped, ok := state.ParseRemoteWorkspaceKey(trimmed); ok {
			if team.NormalizeNodeID(wkNode) != normNodeID {
				return
			}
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

	if wk := strings.TrimSpace(ctxInfo.WorkspaceKey); wk != "" {
		if wkNode, unwrapped, ok := state.ParseRemoteWorkspaceKey(wk); ok && team.NormalizeNodeID(wkNode) == normNodeID {
			add(unwrapped)
			add(remotePathParentSimple(unwrapped))
		}
	}
	if defRoot := strings.TrimSpace(defaultWorkspaceRoot); defRoot != "" {
		add(defRoot)
		add(remotePathParentSimple(defRoot))
	}
	if !strings.EqualFold(strings.TrimSpace(nodeOS), "windows") {
		add("/")
	}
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
	var firstErr error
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
				return
			}
			log.Printf("daemon: remote fs list failed node=%s path=%q err=%v", nodeID, d, err)
			mu.Lock()
			if firstErr == nil {
				firstErr = err
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(fetched) == 0 && firstErr != nil {
		a.remoteDataCache.putFSError(nodeID, firstErr)
		return
	}

	// Ensure resolved home, parent, and platform root paths from initial queries are also cached.
	var extra []string
	seen := map[string]struct{}{}
	enqueue := func(cand string) {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			return
		}
		norm := normalizeRemoteFSCachePath(cand)
		if _, ok := seen[norm]; ok {
			return
		}
		seen[norm] = struct{}{}
		if _, cached := a.remoteDataCache.getFSList(nodeID, cand); !cached {
			extra = append(extra, cand)
		}
	}
	for _, r := range fetched {
		enqueue(r.HomePath)
		enqueue(remotePathParentSimple(r.HomePath))
		enqueue(r.ParentPath)
		if strings.EqualFold(strings.TrimSpace(r.OS), "windows") || len(r.Roots) > 0 {
			for i, root := range r.Roots {
				if i >= 4 {
					break
				}
				enqueue(root.Path)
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
