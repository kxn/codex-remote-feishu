package orchestrator

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/core/workspaceimport"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func isRemotePathPickerNode(nodeID string) bool {
	norm := state.NormalizeBotNodeID(nodeID)
	return norm != "" && norm != "node:local"
}

func (s *Service) remoteNodeWorkspacePickerPaths(nodeID, initialPath string) (string, string) {
	rawInitial := strings.TrimSpace(initialPath)
	if wkNode, unwrapped, ok := state.ParseRemoteWorkspaceKey(rawInitial); ok {
		if state.NormalizeBotNodeID(wkNode) == state.NormalizeBotNodeID(nodeID) {
			rawInitial = unwrapped
		} else {
			rawInitial = ""
		}
	} else {
		// Unprefixed paths belong to another/local surface and must not seed a remote node picker.
		rawInitial = ""
	}
	var info NodeOptionInfo
	if s != nil && s.nodeCatalog != nil {
		if got, ok := s.nodeCatalog.GetNode(nodeID); ok {
			info = got
		}
	}
	if rawInitial == "" {
		rawInitial = strings.TrimSpace(info.DefaultWorkspaceRoot)
	}
	root := "/"
	if strings.EqualFold(strings.TrimSpace(info.OS), "windows") || remotePathIsWindows(rawInitial) {
		root = ""
		if vol := windowsVolumeRoot(strings.ReplaceAll(rawInitial, `\`, "/")); vol != "" {
			root = strings.ReplaceAll(vol, "/", `\`)
		} else if defRoot := strings.TrimSpace(info.DefaultWorkspaceRoot); remotePathIsWindows(defRoot) {
			if vol := windowsVolumeRoot(strings.ReplaceAll(defRoot, `\`, "/")); vol != "" {
				root = strings.ReplaceAll(vol, "/", `\`)
			}
		} else if s != nil && s.remoteDirectoryLister != nil {
			if cur, _, entries, err := s.remoteDirectoryLister.ListRemoteDirectory(nodeID, ""); err == nil {
				if vol := windowsVolumeRoot(strings.ReplaceAll(strings.TrimSpace(cur), `\`, "/")); vol != "" {
					root = strings.ReplaceAll(vol, "/", `\`)
				} else {
					for _, e := range entries {
						if !e.IsDir {
							continue
						}
						if vol := windowsVolumeRoot(strings.ReplaceAll(strings.TrimSpace(e.Path), `\`, "/")); vol != "" {
							root = strings.ReplaceAll(vol, "/", `\`)
							break
						}
					}
				}
			}
		}
		if root == "" {
			root = `C:\`
		}
		if rawInitial == "" {
			rawInitial = root
		}
	} else if rawInitial == "" {
		rawInitial = "/"
	}
	return remotePathNormalize(root), remotePathNormalize(rawInitial)
}

func (s *Service) resolvePathPickerRootForNode(nodeID, rootPath string) (string, error) {
	if !isRemotePathPickerNode(nodeID) {
		return resolvePathPickerRoot(rootPath)
	}
	if wkNode, unwrapped, ok := state.ParseRemoteWorkspaceKey(rootPath); ok {
		if wkNode != "node:local" {
			rootPath = unwrapped
		}
	}
	trimmed := strings.TrimSpace(rootPath)
	if trimmed == "" {
		root, _ := s.remoteNodeWorkspacePickerPaths(nodeID, "")
		return root, nil
	}
	return remotePathNormalize(trimmed), nil
}

func (s *Service) resolvePathPickerInitialStateForNode(nodeID, rootPath string, mode pathPickerMode, initialPath string) (string, string, error) {
	if !isRemotePathPickerNode(nodeID) {
		return resolvePathPickerInitialState(rootPath, mode, initialPath)
	}
	if s == nil || s.remoteDirectoryLister == nil {
		return "", "", fmt.Errorf("远端节点目录浏览不可用，请确认节点在线后重试")
	}
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(initialPath); ok {
		initialPath = unwrapped
	}
	candidate := strings.TrimSpace(initialPath)
	if candidate == "" {
		candidate = rootPath
	}
	candidate = remotePathNormalize(candidate)
	if !remotePathWithinRoot(rootPath, candidate) {
		candidate = rootPath
	}
	for {
		cur, _, _, err := s.remoteDirectoryLister.ListRemoteDirectory(nodeID, candidate)
		if err == nil {
			resolved := remotePathNormalize(xutil.FirstNonEmpty(strings.TrimSpace(cur), candidate))
			if mode == pathPickerModeFile {
				return resolved, "", nil
			}
			return resolved, resolved, nil
		}
		if remoteSamePath(candidate, rootPath) {
			if resolved, found := s.fallbackRemoteBrowseDirectory(nodeID, rootPath); found {
				if mode == pathPickerModeFile {
					return resolved, "", nil
				}
				return resolved, resolved, nil
			}
			return "", "", err
		}
		parent := remotePathParent(candidate)
		if parent == "" || remoteSamePath(parent, candidate) || !remotePathWithinRoot(rootPath, parent) {
			candidate = rootPath
			continue
		}
		candidate = parent
	}
}

func (s *Service) fallbackRemoteBrowseDirectory(nodeID, rootPath string) (string, bool) {
	if s == nil || s.remoteDirectoryLister == nil {
		return "", false
	}
	cur, _, entries, err := s.remoteDirectoryLister.ListRemoteDirectory(nodeID, "")
	if err != nil {
		return "", false
	}
	if trimmedCur := remotePathNormalize(cur); trimmedCur != "" && remotePathWithinRoot(rootPath, trimmedCur) {
		return trimmedCur, true
	}
	for _, entry := range entries {
		if !entry.IsDir {
			continue
		}
		entryPath := remotePathNormalize(entry.Path)
		if entryPath == "" || !remotePathWithinRoot(rootPath, entryPath) {
			continue
		}
		if listedCur, _, _, subErr := s.remoteDirectoryLister.ListRemoteDirectory(nodeID, entryPath); subErr == nil {
			resolved := remotePathNormalize(xutil.FirstNonEmpty(strings.TrimSpace(listedCur), entryPath))
			if resolved != "" {
				return resolved, true
			}
		}
	}
	return "", false
}

func (s *Service) resolvePathPickerExistingTargetForRecord(record *activePathPickerRecord, targetPath string) (resolvedPathPickerTarget, error) {
	if record == nil || !isRemotePathPickerNode(record.NodeID) {
		rootPath := ""
		if record != nil {
			rootPath = record.RootPath
		}
		return resolvePathPickerExistingTarget(rootPath, targetPath)
	}
	if s == nil || s.remoteDirectoryLister == nil {
		return resolvedPathPickerTarget{}, fmt.Errorf("远端节点目录浏览不可用")
	}
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(targetPath); ok {
		targetPath = unwrapped
	}
	norm := remotePathNormalize(targetPath)
	if norm == "" {
		return resolvedPathPickerTarget{}, fmt.Errorf("缺少目标路径")
	}
	if !remotePathWithinRoot(record.RootPath, norm) {
		return resolvedPathPickerTarget{}, fmt.Errorf("超出允许范围")
	}
	if remoteSamePath(norm, record.RootPath) || remoteSamePath(norm, record.CurrentPath) {
		if _, _, _, err := s.remoteDirectoryLister.ListRemoteDirectory(record.NodeID, norm); err != nil {
			return resolvedPathPickerTarget{}, err
		}
		return resolvedPathPickerTarget{path: norm, kind: pathPickerModeDirectory}, nil
	}
	parent := remotePathParent(norm)
	if parent != "" && !remoteSamePath(parent, norm) && remotePathWithinRoot(record.RootPath, parent) {
		_, _, entries, err := s.remoteDirectoryLister.ListRemoteDirectory(record.NodeID, parent)
		if err == nil {
			baseName := remotePathBase(norm)
			for _, e := range entries {
				entryPath := remotePathNormalize(xutil.FirstNonEmpty(strings.TrimSpace(e.Path), remotePathJoin(parent, e.Name)))
				if remoteSamePath(entryPath, norm) || strings.EqualFold(strings.TrimSpace(e.Name), baseName) {
					kind := pathPickerModeFile
					if e.IsDir {
						kind = pathPickerModeDirectory
					}
					return resolvedPathPickerTarget{path: entryPath, kind: kind}, nil
				}
			}
		}
	}
	if cur, _, _, err := s.remoteDirectoryLister.ListRemoteDirectory(record.NodeID, norm); err == nil {
		return resolvedPathPickerTarget{
			path: remotePathNormalize(xutil.FirstNonEmpty(strings.TrimSpace(cur), norm)),
			kind: pathPickerModeDirectory,
		}, nil
	}
	return resolvedPathPickerTarget{}, fmt.Errorf("目标路径不存在或不可访问：%s", norm)
}

func (s *Service) resolvePathPickerEntryForRecord(record *activePathPickerRecord, entryName string) (resolvedPathPickerTarget, error) {
	if record == nil || !isRemotePathPickerNode(record.NodeID) {
		rootPath, currentPath := "", ""
		if record != nil {
			rootPath = record.RootPath
			currentPath = record.CurrentPath
		}
		return resolvePathPickerEntry(rootPath, currentPath, entryName)
	}
	entryName = strings.TrimSpace(entryName)
	if entryName == "" {
		return resolvedPathPickerTarget{}, fmt.Errorf("缺少路径条目")
	}
	return s.resolvePathPickerExistingTargetForRecord(record, remotePathJoin(record.CurrentPath, entryName))
}

func pathPickerParentForRecord(record *activePathPickerRecord) string {
	if record == nil || !isRemotePathPickerNode(record.NodeID) {
		return ""
	}
	return remotePathParent(record.CurrentPath)
}

func pathPickerSameForRecord(record *activePathPickerRecord, left, right string) bool {
	if record != nil && isRemotePathPickerNode(record.NodeID) {
		return remoteSamePath(left, right)
	}
	return samePath(left, right)
}

func (s *Service) buildRemotePathPickerEntries(surface *state.SurfaceConsoleRecord, record *activePathPickerRecord) ([]control.FeishuPathPickerEntry, error) {
	if s == nil || s.remoteDirectoryLister == nil {
		return nil, fmt.Errorf("远端节点目录浏览不可用")
	}
	_, _, dirEntries, err := s.remoteDirectoryLister.ListRemoteDirectory(record.NodeID, record.CurrentPath)
	if err != nil {
		return nil, err
	}
	items := make([]control.FeishuPathPickerEntry, 0, len(dirEntries))
	for _, entry := range dirEntries {
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			continue
		}
		fullPath := remotePathNormalize(xutil.FirstNonEmpty(strings.TrimSpace(entry.Path), remotePathJoin(record.CurrentPath, name)))
		kind := pathPickerModeFile
		if entry.IsDir {
			kind = pathPickerModeDirectory
		}
		resolved := resolvedPathPickerTarget{path: fullPath, kind: kind}
		item := pathPickerEntryViewItem(record, name, resolved)
		if kind == pathPickerModeDirectory {
			item.Selected = remoteSamePath(currentSelectedPath(record), resolved.path)
		} else if record != nil && record.Mode == pathPickerModeFile {
			item.Selected = remoteSamePath(strings.TrimSpace(record.SelectedPath), resolved.path)
		}
		filtered, allowed := s.filterPathPickerResolvedEntry(surface, record, item, resolved.path)
		if !allowed {
			continue
		}
		items = append(items, filtered)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind == control.PathPickerEntryDirectory
		}
		if items[i].Kind == control.PathPickerEntryDirectory {
			leftBucket := pathPickerDirectorySortBucket(items[i])
			rightBucket := pathPickerDirectorySortBucket(items[j])
			if leftBucket != rightBucket {
				return leftBucket < rightBucket
			}
		}
		leftLabel := strings.ToLower(strings.TrimSpace(xutil.FirstNonEmpty(items[i].Label, items[i].Name)))
		rightLabel := strings.ToLower(strings.TrimSpace(xutil.FirstNonEmpty(items[j].Label, items[j].Name)))
		if leftLabel != rightLabel {
			return leftLabel < rightLabel
		}
		return strings.TrimSpace(items[i].Name) < strings.TrimSpace(items[j].Name)
	})
	return items, nil
}

func (s *Service) buildRemoteTargetPickerLocalDirectoryState(surface *state.SurfaceConsoleRecord, record *activeTargetPickerRecord, nodeID string) targetPickerLocalDirectoryState {
	localState := targetPickerLocalDirectoryState{}
	selectedRaw := strings.TrimSpace(record.LocalDirectoryPath)
	if selectedRaw == "" {
		return localState
	}
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(selectedRaw); ok {
		selectedRaw = unwrapped
	}
	resolvedRemote := remotePathNormalize(selectedRaw)
	if resolvedRemote == "" {
		localState.Messages = append(localState.Messages, control.FeishuTargetPickerMessage{
			Level: control.FeishuTargetPickerMessageDanger,
			Text:  "远端目录路径无效，请重新选择。",
		})
		return localState
	}
	if s == nil || s.remoteDirectoryLister == nil {
		localState.Messages = append(localState.Messages, control.FeishuTargetPickerMessage{
			Level: control.FeishuTargetPickerMessageDanger,
			Text:  "远端节点目录检查服务当前不可用，请稍后重试。",
		})
		return localState
	}
	if directoryName := strings.TrimSpace(record.LocalDirectoryName); directoryName != "" {
		localState.Messages = append(localState.Messages, control.FeishuTargetPickerMessage{
			Level: control.FeishuTargetPickerMessageDanger,
			Text:  "远端执行节点暂只支持直接接入已存在的目录（请清空“本地目录名”或改用 Git URL 导入）。",
		})
		return localState
	}
	if _, _, _, err := s.remoteDirectoryLister.ListRemoteDirectory(nodeID, resolvedRemote); err != nil {
		localState.Messages = append(localState.Messages, control.FeishuTargetPickerMessage{
			Level: control.FeishuTargetPickerMessageDanger,
			Text:  fmt.Sprintf("远端目录不可访问：%v", err),
		})
		return localState
	}
	finalWorkspaceKey := state.FormatRemoteWorkspaceKey(nodeID, resolvedRemote)
	localState.ResolvedPath = finalWorkspaceKey
	localState.FinalPath = finalWorkspaceKey
	localState.DraftKey = finalWorkspaceKey + "\x00"
	localState.Checked = targetPickerLocalDirectoryValidationMatches(record, localState.DraftKey, finalWorkspaceKey)
	if !localState.Checked {
		return localState
	}
	if owner := s.workspaceBusyOwnerForSurface(surface, finalWorkspaceKey); owner != nil {
		localState.Messages = append(localState.Messages, control.FeishuTargetPickerMessage{
			Level: control.FeishuTargetPickerMessageDanger,
			Text:  "该远端目录对应的工作区当前正被其他飞书会话接管，暂时不能继续。",
		})
		return localState
	}
	localState.CanConfirm = true
	if s.targetPickerDirectoryIsKnownWorkspace(surface, finalWorkspaceKey) {
		localState.Messages = append(localState.Messages, control.FeishuTargetPickerMessage{
			Level: control.FeishuTargetPickerMessageInfo,
			Text:  "该远端目录已经是已有工作区；继续后会直接切到该工作区，并进入新会话待命。",
		})
		return localState
	}
	localState.Messages = append(localState.Messages, control.FeishuTargetPickerMessage{
		Level: control.FeishuTargetPickerMessageInfo,
		Text:  "将以这个远端目录接入工作区，并进入新会话。",
	})
	return localState
}

func (s *Service) buildRemoteTargetPickerGitImportState(record *activeTargetPickerRecord, nodeID string) targetPickerGitImportState {
	gitState := targetPickerGitImportState{}
	if record == nil {
		return gitState
	}
	parentDir := strings.TrimSpace(record.GitParentDir)
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(parentDir); ok {
		parentDir = unwrapped
	}
	parentDir = remotePathNormalize(parentDir)
	repoURL := strings.TrimSpace(record.GitRepoURL)
	directoryName := strings.TrimSpace(record.GitDirectoryName)
	if parentDir == "" {
		return gitState
	}
	if s == nil || s.remoteDirectoryLister == nil {
		gitState.Messages = append(gitState.Messages, control.FeishuTargetPickerMessage{
			Level: control.FeishuTargetPickerMessageDanger,
			Text:  "远端节点目录检查服务当前不可用，请确认节点在线后重试。",
		})
		return gitState
	}
	entries, listErr := func() ([]RemoteDirectoryEntry, error) {
		_, _, items, err := s.remoteDirectoryLister.ListRemoteDirectory(nodeID, parentDir)
		return items, err
	}()
	if listErr != nil {
		gitState.Messages = append(gitState.Messages, control.FeishuTargetPickerMessage{
			Level: control.FeishuTargetPickerMessageDanger,
			Text:  "远端落地目录当前不可访问，请重新选择。",
		})
		return gitState
	}
	gitState.ParentDir = state.FormatRemoteWorkspaceKey(nodeID, parentDir)
	if len(entries) != 0 {
		gitState.Messages = append(gitState.Messages, control.FeishuTargetPickerMessage{
			Level: control.FeishuTargetPickerMessageWarning,
			Text:  "该远端目录下已有其他内容；导入时会在其中创建新的子目录。",
		})
	}
	if repoURL == "" && directoryName == "" {
		return gitState
	}
	derivedDir := directoryName
	if derivedDir != "" {
		if err := workspaceimport.ValidateDirectoryName(derivedDir); err != nil {
			gitState.Messages = append(gitState.Messages, control.FeishuTargetPickerMessage{
				Level: control.FeishuTargetPickerMessageDanger,
				Text:  "本地目录名无效，请改成不含路径分隔符的普通目录名。",
			})
			return gitState
		}
	} else {
		derivedDir = strings.TrimSuffix(remotePathBase(strings.TrimRight(repoURL, "/")), ".git")
		if derivedDir == "" || derivedDir == "." || derivedDir == "/" {
			derivedDir = "repo"
		}
	}
	destRemotePath := remotePathJoin(parentDir, derivedDir)
	for _, entry := range entries {
		if strings.EqualFold(strings.TrimSpace(entry.Name), derivedDir) {
			gitState.FinalPath = state.FormatRemoteWorkspaceKey(nodeID, destRemotePath)
			gitState.Messages = append(gitState.Messages, control.FeishuTargetPickerMessage{
				Level: control.FeishuTargetPickerMessageDanger,
				Text:  fmt.Sprintf("目标目录已存在：%s。请更换落地目录或目录名。", gitState.FinalPath),
			})
			return gitState
		}
	}
	gitState.FinalPath = state.FormatRemoteWorkspaceKey(nodeID, destRemotePath)
	gitState.CanConfirm = repoURL != ""
	return gitState
}

func buildRemoteTargetPickerWorktreeState(record *activeTargetPickerRecord, nodeID, rawBasePath string) targetPickerWorktreeState {
	worktreeState := targetPickerWorktreeState{}
	branchName := strings.TrimSpace(record.WorktreeBranchName)
	if branchName == "" {
		return worktreeState
	}
	if strings.ContainsAny(branchName, " \t\n\r") || strings.Contains(branchName, "..") {
		worktreeState.Messages = append(worktreeState.Messages, control.FeishuTargetPickerMessage{
			Level: control.FeishuTargetPickerMessageDanger,
			Text:  "分支名无效，请检查后重试。",
		})
		return worktreeState
	}
	dirName := strings.TrimSpace(record.WorktreeDirectoryName)
	if dirName != "" {
		if err := workspaceimport.ValidateDirectoryName(dirName); err != nil {
			worktreeState.Messages = append(worktreeState.Messages, control.FeishuTargetPickerMessage{
				Level: control.FeishuTargetPickerMessageDanger,
				Text:  "目标目录名无效，请改成不含路径分隔符的普通目录名。",
			})
			return worktreeState
		}
	} else {
		sanitized := strings.NewReplacer("/", "-", "\\", "-", " ", "-").Replace(branchName)
		dirName = remotePathBase(rawBasePath) + "-" + sanitized
	}
	destRemote := remotePathJoin(remotePathParent(rawBasePath), dirName)
	worktreeState.FinalPath = state.FormatRemoteWorkspaceKey(nodeID, destRemote)
	worktreeState.CanConfirm = true
	return worktreeState
}

func (s *Service) mergeRemoteWorkspacesForTargetNode(
	surface *state.SurfaceConsoleRecord,
	targetNodeID string,
	targetBackend agentproto.Backend,
	filterByBackend bool,
	recoverableWorkspaces map[string]time.Time,
	recoverableWorkspaceSeen map[string]bool,
	visibleWorkspaces map[string]struct{},
) {
	if s == nil || s.remoteWorkspaceCatalog == nil || !isRemotePathPickerNode(targetNodeID) {
		return
	}
	backendFilter := targetBackend
	if !filterByBackend {
		backendFilter = ""
	}
	for _, ws := range s.remoteWorkspaceCatalog.ListRemoteWorkspaces(targetNodeID, backendFilter) {
		wk := strings.TrimSpace(ws.WorkspaceKey)
		if wk == "" {
			continue
		}
		if _, _, ok := state.ParseRemoteWorkspaceKey(wk); !ok {
			wk = state.FormatRemoteWorkspaceKey(targetNodeID, wk)
		}
		wk = normalizeWorkspaceClaimKey(wk)
		if wk == "" {
			continue
		}
		recoverableWorkspaceSeen[wk] = true
		if visibleWorkspaces != nil {
			visibleWorkspaces[wk] = struct{}{}
		}
		if cur, ok := recoverableWorkspaces[wk]; !ok || ws.LastUsedAt.After(cur) {
			recoverableWorkspaces[wk] = ws.LastUsedAt
		}
	}
	if cur := strings.TrimSpace(s.surfaceCurrentWorkspaceKey(surface)); cur != "" {
		if curNode, _, ok := state.ParseRemoteWorkspaceKey(cur); ok && state.NormalizeBotNodeID(curNode) == state.NormalizeBotNodeID(targetNodeID) && visibleWorkspaces != nil {
			visibleWorkspaces[normalizeWorkspaceClaimKey(cur)] = struct{}{}
		}
	}
}

func (s *Service) mergeRemoteThreadsForTargetNode(
	viewsByID map[string]*mergedThreadView,
	targetNodeID string,
	backend agentproto.Backend,
	filterByBackend bool,
) {
	if s == nil || s.remoteWorkspaceCatalog == nil || !isRemotePathPickerNode(targetNodeID) {
		return
	}
	backendFilter := backend
	if !filterByBackend {
		backendFilter = ""
	}
	threads := s.remoteWorkspaceCatalog.ListRemoteThreads(targetNodeID, backendFilter)
	for i := range threads {
		item := threads[i]
		thread := item.Thread
		if strings.TrimSpace(thread.ThreadID) == "" {
			continue
		}
		if strings.TrimSpace(thread.WorkspaceKey) != "" {
			if _, _, ok := state.ParseRemoteWorkspaceKey(thread.WorkspaceKey); !ok {
				thread.WorkspaceKey = state.FormatRemoteWorkspaceKey(targetNodeID, thread.WorkspaceKey)
			}
			thread.WorkspaceKey = normalizeWorkspaceClaimKey(thread.WorkspaceKey)
		} else if strings.TrimSpace(thread.CWD) != "" {
			if _, _, ok := state.ParseRemoteWorkspaceKey(thread.CWD); !ok {
				thread.WorkspaceKey = state.FormatRemoteWorkspaceKey(targetNodeID, thread.CWD)
			} else {
				thread.WorkspaceKey = strings.TrimSpace(thread.CWD)
			}
			thread.WorkspaceKey = normalizeWorkspaceClaimKey(thread.WorkspaceKey)
		}
		if strings.TrimSpace(thread.CWD) != "" {
			if _, _, ok := state.ParseRemoteWorkspaceKey(thread.CWD); !ok {
				thread.CWD = state.FormatRemoteWorkspaceKey(targetNodeID, thread.CWD)
			}
		}
		effBackend := agentproto.NormalizeBackend(item.Backend)
		if effBackend == "" {
			effBackend = backend
		}
		view := viewsByID[thread.ThreadID]
		if view == nil {
			copyThread := thread
			viewsByID[thread.ThreadID] = &mergedThreadView{
				ThreadID: thread.ThreadID,
				Backend:  effBackend,
				Inst:     syntheticPersistedThreadInstance(&copyThread, effBackend),
				Thread:   &copyThread,
			}
			continue
		}
		view.Thread = s.mergePersistedThreadMetadata(view.Thread, &thread, view.Backend)
	}
}

// ResetGatewaySingleChatSurfacesForNodeSwitch detaches and clears stale workspace bindings on
// single-chat surfaces when a bot's execution node is changed outside the Feishu /node flow (e.g. Admin Web).
func (s *Service) ResetGatewaySingleChatSurfacesForNodeSwitch(gatewayID string) []string {
	if s == nil || s.root == nil {
		return nil
	}
	targetKey := state.BotCapabilitySettingsKey(gatewayID)
	if targetKey == "" {
		return nil
	}
	var cleared []string
	for _, surface := range s.Surfaces() {
		if surface == nil || !state.SurfaceUsesBotCapabilitySettings(surface) || surfaceFeishuRoomID(surface) != "" {
			continue
		}
		gwKey := state.BotCapabilitySettingsKey(surface.GatewayID)
		if gwKey == "" {
			if ref, ok := feishuidentity.ParseSurfaceRef(surface.SurfaceSessionID); ok {
				gwKey = state.BotCapabilitySettingsKey(ref.GatewayID)
			}
		}
		if gwKey != targetKey {
			continue
		}
		_ = s.discardDrafts(surface)
		_ = s.finalizeDetachedSurface(surface)
		surface.ClaimedWorkspaceKey = ""
		surface.PreparedThreadCWD = ""
		if surface.RouteMode != "" {
			surface.RouteMode = state.RouteModeUnbound
		}
		cleared = append(cleared, surface.SurfaceSessionID)
	}
	return cleared
}

func (s *Service) remoteTargetPickerNodeWarning(surface *state.SurfaceConsoleRecord) string {
	if s == nil || surface == nil || s.nodeCatalog == nil {
		return ""
	}
	targetNodeID := s.surfaceTargetNodeID(surface)
	if !isRemotePathPickerNode(targetNodeID) {
		return ""
	}
	info, ok := s.nodeCatalog.GetNode(targetNodeID)
	if !ok {
		return ""
	}
	nodeLabel := xutil.FirstNonEmpty(strings.TrimSpace(info.DisplayName), targetNodeID)
	if isNodeIncompatibleStatus(info.CompatibilityStatus) {
		reason := xutil.FirstNonEmpty(strings.TrimSpace(info.CompatibilityReason), "协议版本不兼容")
		return fmt.Sprintf("远端节点 %s (%s) 版本不兼容（%s），无法读取工作区或会话列表。请先在管理页「执行节点」中升级该节点后再试。", nodeLabel, targetNodeID, reason)
	}
	if !info.Online {
		return fmt.Sprintf("远端节点 %s (%s) 当前处于离线状态，暂时无法读取该节点上的工作区或会话列表。", nodeLabel, targetNodeID)
	}
	return ""
}

func (s *Service) handleNodeUpgradeSubcommand(surface *state.SurfaceConsoleRecord, action control.Action, args []string) []eventcontract.Event {
	var rawTarget string
	force := false
	for _, arg := range args {
		trimmed := strings.TrimSpace(arg)
		if trimmed == "" {
			continue
		}
		if strings.EqualFold(trimmed, "--force") || strings.EqualFold(trimmed, "-f") || strings.EqualFold(trimmed, "force") {
			force = true
			continue
		}
		if rawTarget == "" {
			rawTarget = trimmed
		}
	}
	if rawTarget == "" {
		rawTarget = s.surfaceTargetNodeID(surface)
	}
	targetNodeID := state.NormalizeBotNodeID(rawTarget)
	if s.nodeCatalog != nil {
		if info, ok := s.resolveTargetNodeForCommand(rawTarget); ok {
			targetNodeID = state.NormalizeBotNodeID(info.ID)
		} else if targetNodeID != "node:local" {
			return notice(surface, "node_not_found", fmt.Sprintf("找不到执行节点「%s」。请发送 `/node` 查看可用节点列表。", rawTarget))
		}
	}
	if targetNodeID == "" || targetNodeID == "node:local" {
		return notice(surface, "node_upgrade_local_unsupported", "本机节点请使用 `/upgrade` 执行升级；远端节点请指定节点 ID，例如 `/node upgrade linux-deepl2`。")
	}
	return []eventcontract.Event{{
		Kind:             eventcontract.KindDaemonCommand,
		GatewayID:        surface.GatewayID,
		SurfaceSessionID: surface.SurfaceSessionID,
		SourceMessageID:  action.MessageID,
		DaemonCommand: &control.DaemonCommand{
			Kind:             control.DaemonCommandNodeSelfUpgrade,
			GatewayID:        surface.GatewayID,
			SurfaceSessionID: surface.SurfaceSessionID,
			ActorUserID:      action.ActorUserID,
			SourceMessageID:  action.MessageID,
			NodeID:           targetNodeID,
			Force:            force,
		},
	}}
}
