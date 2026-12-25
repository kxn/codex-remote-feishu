package daemon

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/pathcompare"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	inboundWorkspaceFileInboxDir = "inbox"
	inboundWorkspaceFileSource   = "feishu-files"
)

func (a *App) applyIngressActionLocked(action control.Action) []eventcontract.Event {
	switch action.Kind {
	case control.ActionFileMessage:
		return a.applyIngressFileActionLocked(action)
	case control.ActionTextMessage:
		prepared, err := a.prepareInboundTextFilesActionLocked(action)
		if err != nil {
			a.ensureSurfaceRouteForNotice(action)
			return []eventcontract.Event{{
				Kind:             eventcontract.KindNotice,
				GatewayID:        action.GatewayID,
				SurfaceSessionID: action.SurfaceSessionID,
				Notice: &control.Notice{
					Code:     "inbound_file_prepare_failed",
					Title:    "文件暂存失败",
					Text:     "文件已经收到，但暂存到当前工作区时失败了，请稍后重试。",
					ThemeKey: "error",
				},
			}}
		}
		return a.service.ApplySurfaceAction(prepared)
	default:
		return a.service.ApplySurfaceAction(action)
	}
}

func (a *App) applyIngressFileActionLocked(action control.Action) []eventcontract.Event {
	prepared, err := a.prepareInboundFileActionLocked(action, 0)
	if err != nil {
		a.ensureSurfaceRouteForNotice(action)
		return []eventcontract.Event{{
			Kind:             eventcontract.KindNotice,
			GatewayID:        action.GatewayID,
			SurfaceSessionID: action.SurfaceSessionID,
			Notice: &control.Notice{
				Code:     "inbound_file_prepare_failed",
				Title:    "文件暂存失败",
				Text:     "文件已经收到，但暂存到当前工作区时失败了，请稍后重试。",
				ThemeKey: "error",
			},
		}}
	}

	events := a.service.ApplySurfaceAction(prepared)
	surface := a.service.Surface(prepared.SurfaceSessionID)
	isRemote := a.isRemoteNodeIDValue(a.surfaceTargetNodeIDLocked(surface))
	if path := strings.TrimSpace(prepared.LocalPath); path != "" && !isRemote && !a.inboundFileRetainedLocked(prepared.SurfaceSessionID, prepared.MessageID, path) {
		if err := removeInboundWorkspaceFile(path); err != nil {
			a.debugf("cleanup unretained inbound file failed: surface=%s message=%s path=%s err=%v", prepared.SurfaceSessionID, prepared.MessageID, path, err)
		}
	}
	return events
}

func (a *App) prepareInboundFileActionLocked(action control.Action, slot int) (control.Action, error) {
	path := strings.TrimSpace(action.LocalPath)
	if action.Kind != control.ActionFileMessage || path == "" {
		return action, nil
	}
	surface := a.service.Surface(action.SurfaceSessionID)
	if surface == nil {
		return action, nil
	}
	if a.isRemoteNodeIDValue(a.surfaceTargetNodeIDLocked(surface)) {
		return action, nil
	}
	inst := a.service.Instance(strings.TrimSpace(surface.AttachedInstanceID))
	if inst == nil {
		return action, nil
	}
	workspaceRoot := state.NormalizeWorkspaceKey(inst.WorkspaceRoot)
	if workspaceRoot == "" {
		return action, fmt.Errorf("attached instance %s missing workspace root", strings.TrimSpace(inst.InstanceID))
	}
	finalPath, err := materializeInboundWorkspaceFile(workspaceRoot, action.MessageID, action.FileName, path, slot)
	if err != nil {
		_ = removeInboundWorkspaceFile(path)
		return action, err
	}
	if err := ensureWorkspaceContextGitExclude(workspaceRoot); err != nil {
		_ = removeInboundWorkspaceFile(finalPath)
		return action, err
	}
	action.LocalPath = finalPath
	if strings.TrimSpace(action.FileName) == "" {
		action.FileName = filepath.Base(finalPath)
	}
	return action, nil
}

func (a *App) prepareInboundTextFilesActionLocked(action control.Action) (control.Action, error) {
	if action.Kind != control.ActionTextMessage || len(action.Files) == 0 {
		return action, nil
	}
	// A quoted file belongs to the full prompt, but not to an inline reply
	// steering a running turn. Keep the current message's files in both.
	preparedFiles := make([]control.ActionFileAttachment, 0, len(action.Files))
	var currentFiles []control.ActionFileAttachment
	counts := make(map[string]int)
	for _, file := range action.Files {
		counts[xutil.FirstNonEmpty(file.SourceMessageID, action.MessageID)]++
	}
	for i, file := range action.Files {
		source := xutil.FirstNonEmpty(file.SourceMessageID, action.MessageID)
		if strings.TrimSpace(file.LocalPath) == "" {
			return action, fmt.Errorf("missing inbound file path")
		}
		// Multiple files in one post can have the same (or equivalent) name.
		slot := 0
		if counts[source] > 1 {
			slot = i + 1
		}
		prepared, err := a.prepareInboundFileActionLocked(control.Action{
			Kind:             control.ActionFileMessage,
			SurfaceSessionID: action.SurfaceSessionID,
			MessageID:        source,
			LocalPath:        file.LocalPath,
			FileName:         file.FileName,
		}, slot)
		if err != nil {
			return action, err
		}
		file.SourceMessageID = source
		file.LocalPath, file.FileName = prepared.LocalPath, prepared.FileName
		preparedFiles = append(preparedFiles, file)
		if source == action.MessageID {
			currentFiles = append(currentFiles, file)
		}
	}
	action.Inputs = append([]agentproto.Input{control.FileReferenceInput(preparedFiles)}, action.Inputs...)
	if action.TargetMessageID != "" && len(currentFiles) > 0 && len(action.SteerInputs) > 0 {
		action.SteerInputs = append([]agentproto.Input{control.FileReferenceInput(currentFiles)}, action.SteerInputs...)
	}
	return action, nil
}

func (a *App) inboundFileRetainedLocked(surfaceID, sourceMessageID, path string) bool {
	surface := a.service.Surface(surfaceID)
	if surface == nil {
		return false
	}
	for _, file := range surface.StagedFiles {
		if file == nil {
			continue
		}
		if strings.TrimSpace(file.SourceMessageID) == strings.TrimSpace(sourceMessageID) || sameCleanPath(file.LocalPath, path) {
			switch file.State {
			case state.FileStaged, state.FileBound:
				return true
			}
		}
	}
	return false
}

func materializeInboundWorkspaceFile(workspaceRoot, messageID, fileName, srcPath string, slot int) (string, error) {
	workspaceRoot = state.NormalizeWorkspaceKey(workspaceRoot)
	srcPath = strings.TrimSpace(srcPath)
	if workspaceRoot == "" || srcPath == "" {
		return "", fmt.Errorf("invalid inbound file materialization input")
	}
	messageSegment := sanitizeInboundWorkspacePathSegment(messageID)
	if messageSegment == "" {
		messageSegment = "unknown-message"
	}
	fileSegment := sanitizeInboundWorkspaceFileName(fileName)
	targetDir := filepath.Join(workspaceRoot, workspaceSurfaceContextDir, inboundWorkspaceFileInboxDir, inboundWorkspaceFileSource, messageSegment)
	if slot > 0 {
		targetDir = filepath.Join(targetDir, fmt.Sprint(slot))
	}
	targetPath := filepath.Join(targetDir, fileSegment)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", err
	}
	if sameCleanPath(srcPath, targetPath) {
		return targetPath, nil
	}
	if err := moveFileWithFallback(srcPath, targetPath); err != nil {
		return "", err
	}
	return targetPath, nil
}

func sanitizeInboundWorkspacePathSegment(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	value = windowsUnsafeFileReplacer.Replace(value)
	value = strings.Trim(value, ". ")
	if value == "" {
		return ""
	}
	return value
}

var windowsUnsafeFileReplacer = strings.NewReplacer(
	"\n", "-",
	"\r", "-",
	"\t", "-",
	"\\", "-",
	"/", "-",
	":", "-",
	"*", "-",
	"?", "-",
	"\"", "-",
	"<", "-",
	">", "-",
	"|", "-",
)

func sanitizeInboundWorkspaceFileName(name string) string {
	name = strings.TrimSpace(filepath.Base(strings.TrimSpace(name)))
	if name == "" || name == "." || name == ".." {
		return "attachment.bin"
	}
	name = windowsUnsafeFileReplacer.Replace(name)
	name = strings.Trim(name, ". ")
	if name == "" || name == "." || name == ".." {
		return "attachment.bin"
	}
	return name
}

func moveFileWithFallback(srcPath, dstPath string) error {
	if err := os.Rename(srcPath, dstPath); err == nil {
		return nil
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	copyErr := func() error {
		if _, err := io.Copy(dst, src); err != nil {
			_ = dst.Close()
			return err
		}
		return dst.Close()
	}()
	if copyErr != nil {
		return copyErr
	}
	return os.Remove(srcPath)
}

func removeInboundWorkspaceFile(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(path)
	for i := 0; i < 4; i++ {
		if parent == "" || parent == "." || parent == string(filepath.Separator) {
			break
		}
		if err := os.Remove(parent); err != nil {
			break
		}
		parent = filepath.Dir(parent)
	}
	return nil
}

func sameCleanPath(left, right string) bool {
	return pathcompare.SameCleanPlatformPath(left, right)
}
