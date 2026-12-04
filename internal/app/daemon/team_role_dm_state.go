package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type roleDMSessionRecord struct {
	ChatID          string    `json:"chatId"`
	NodeID          string    `json:"nodeId,omitempty"`
	Backend         string    `json:"backend,omitempty"`
	NativeSessionID string    `json:"nativeSessionId,omitempty"`
	WorkDir         string    `json:"workDir,omitempty"`
	TurnCount       int       `json:"turnCount,omitempty"`
	UpdatedAt       time.Time `json:"updatedAt,omitempty"`
}

type roleDMTurnResult struct {
	sessionID string
	status    team.RunStatus
	reason    string
}

type dmTurnSink struct {
	mu           sync.Mutex
	onPhase      func(phase string)
	itemOrder    []string
	seenItems    map[string]bool
	streamedBufs map[string]*strings.Builder
	finalTexts   map[string]string
	anonSeq      int
	activeAnonID string
	doneOnce     sync.Once
	doneCh       chan roleDMTurnResult
}

func newDMTurnSink(onPhase func(phase string)) *dmTurnSink {
	return &dmTurnSink{
		onPhase:      onPhase,
		seenItems:    map[string]bool{},
		streamedBufs: map[string]*strings.Builder{},
		finalTexts:   map[string]string{},
		doneCh:       make(chan roleDMTurnResult, 1),
	}
}

func (s *dmTurnSink) ensureItemLocked(itemID string, startAnon bool) string {
	key := strings.TrimSpace(itemID)
	if key == "" {
		if !startAnon && s.activeAnonID != "" {
			key = s.activeAnonID
			s.activeAnonID = ""
		} else {
			if s.activeAnonID == "" {
				s.anonSeq++
				s.activeAnonID = fmt.Sprintf("anon-%d", s.anonSeq)
			}
			key = s.activeAnonID
			if !startAnon {
				s.activeAnonID = ""
			}
		}
	}
	if !s.seenItems[key] {
		s.seenItems[key] = true
		s.itemOrder = append(s.itemOrder, key)
	}
	return key
}

func (s *dmTurnSink) OnPhase(phase string) {
	if s != nil && s.onPhase != nil {
		s.onPhase(phase)
	}
}

func (s *dmTurnSink) OnAssistantDelta(itemID, delta string) {
	if s == nil || delta == "" {
		return
	}
	s.mu.Lock()
	key := s.ensureItemLocked(itemID, true)
	buf := s.streamedBufs[key]
	if buf == nil {
		buf = &strings.Builder{}
		s.streamedBufs[key] = buf
	}
	buf.WriteString(delta)
	s.mu.Unlock()
}

func (s *dmTurnSink) OnAssistantItemCompleted(itemID, text string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	key := s.ensureItemLocked(itemID, false)
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		s.finalTexts[key] = trimmed
	}
	s.mu.Unlock()
}

func (s *dmTurnSink) OnCompleted(_ context.Context, sessionID string, status team.RunStatus, reason string) {
	if s == nil {
		return
	}
	s.doneOnce.Do(func() {
		s.doneCh <- roleDMTurnResult{
			sessionID: strings.TrimSpace(sessionID),
			status:    status,
			reason:    strings.TrimSpace(reason),
		}
	})
}

func (s *dmTurnSink) FinalText() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	parts := make([]string, 0, len(s.itemOrder))
	for _, key := range s.itemOrder {
		part := strings.TrimSpace(s.finalTexts[key])
		if part == "" && s.streamedBufs[key] != nil {
			part = strings.TrimSpace(s.streamedBufs[key].String())
		}
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (c *RoleDMController) sessionsFilePath(roleID string) string {
	roleHome := team.RoleHomeDir(c.resolveStateDir(), roleID)
	if roleHome == "" {
		return ""
	}
	return filepath.Join(roleHome, roleDMSessionsFilename)
}

func (c *RoleDMController) loadSessionRecord(roleID, sessionKey string) roleDMSessionRecord {
	path := c.sessionsFilePath(roleID)
	if path == "" || sessionKey == "" {
		return roleDMSessionRecord{ChatID: sessionKey}
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	records := readDMSessionRecords(path)
	if rec, ok := records[sessionKey]; ok {
		if rec.ChatID == "" {
			rec.ChatID = sessionKey
		}
		return rec
	}
	return roleDMSessionRecord{ChatID: sessionKey}
}

func (c *RoleDMController) updateSessionRecord(roleID, sessionKey string, mutate func(*roleDMSessionRecord)) {
	path := c.sessionsFilePath(roleID)
	if path == "" || sessionKey == "" || mutate == nil {
		return
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	records := readDMSessionRecords(path)
	rec := records[sessionKey]
	if rec.ChatID == "" {
		rec.ChatID = sessionKey
	}
	mutate(&rec)
	rec.UpdatedAt = time.Now().UTC()
	records[sessionKey] = rec
	_ = writeDMSessionRecordsAtomic(path, records)
}

func readDMSessionRecords(path string) map[string]roleDMSessionRecord {
	out := map[string]roleDMSessionRecord{}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return out
	}
	var parsed map[string]roleDMSessionRecord
	if err := json.Unmarshal(raw, &parsed); err == nil && parsed != nil {
		return parsed
	}
	return out
}

func writeDMSessionRecordsAtomic(path string, records map[string]roleDMSessionRecord) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, ".dm-sessions-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

func splitRoleDMCardChunks(text string, maxRunes int) []string {
	text = strings.TrimSpace(text)
	if text == "" || maxRunes <= 0 {
		return []string{text}
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return []string{text}
	}
	var chunks []string
	for len(runes) > maxRunes {
		cut := maxRunes
		for i := maxRunes; i > maxRunes*3/4; i-- {
			if runes[i-1] == '\n' {
				cut = i
				break
			}
		}
		part := strings.TrimSpace(string(runes[:cut]))
		if part != "" {
			chunks = append(chunks, part)
		}
		runes = []rune(strings.TrimLeft(string(runes[cut:]), "\n"))
	}
	if tail := strings.TrimSpace(string(runes)); tail != "" {
		chunks = append(chunks, tail)
	}
	if len(chunks) == 0 {
		return []string{text}
	}
	return chunks
}

func sanitizeDMToken(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return fallback
	}
	return out
}

func (c *RoleDMController) isNodeOnline(ctx context.Context, nodeID string) bool {
	targetID := team.NormalizeNodeID(nodeID)
	if targetID == team.LocalNodeID {
		return true
	}
	if c != nil && c.app != nil {
		if nh := c.app.activeNodeHub(); nh != nil {
			return nh.Registry().IsOnline(targetID)
		}
	}
	if c == nil || c.store == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	n, err := c.store.GetNode(ctx, targetID)
	return err == nil && n.Status == team.NodeOnline
}

func (c *RoleDMController) loadEffectiveSessionRecord(role team.Role, sessionKey string) roleDMSessionRecord {
	rec := c.loadSessionRecord(role.ID, sessionKey)
	targetNode := team.NormalizeNodeID(role.NodeID)
	targetBackend := strings.ToLower(strings.TrimSpace(role.Backend))
	prevNode := strings.TrimSpace(rec.NodeID)
	prevBackend := strings.ToLower(strings.TrimSpace(rec.Backend))

	nodeChanged := prevNode != "" && prevNode != targetNode
	backendChanged := prevBackend != "" && targetBackend != "" && prevBackend != targetBackend

	if nodeChanged || backendChanged {
		rec.NativeSessionID = ""
		if nodeChanged {
			rec.WorkDir = ""
		}
		rec.NodeID = targetNode
		if targetBackend != "" {
			rec.Backend = targetBackend
		}
		c.updateSessionRecord(role.ID, sessionKey, func(r *roleDMSessionRecord) {
			r.NodeID = targetNode
			if targetBackend != "" {
				r.Backend = targetBackend
			}
			r.NativeSessionID = ""
			if nodeChanged {
				r.WorkDir = ""
			}
		})
	} else {
		if prevNode == "" {
			rec.NodeID = targetNode
		}
		if prevBackend == "" && targetBackend != "" {
			rec.Backend = targetBackend
		}
	}
	return rec
}

// InvalidateRoleSessions clears stored native session IDs (and optionally workdirs)
// for all DM chats belonging to a role when its backend or node binding changes.
func (c *RoleDMController) InvalidateRoleSessions(roleID string, clearWorkDir bool) {
	if c == nil || strings.TrimSpace(roleID) == "" {
		return
	}
	c.mu.Lock()
	for key, queue := range c.chats {
		if queue != nil && strings.HasPrefix(key, strings.TrimSpace(roleID)+"::") {
			queue.sessionGen++
		}
	}
	c.mu.Unlock()
	path := c.sessionsFilePath(roleID)
	if path == "" {
		return
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	records := readDMSessionRecords(path)
	if len(records) == 0 {
		return
	}
	now := time.Now().UTC()
	changed := false
	for k, rec := range records {
		if rec.NativeSessionID != "" || (clearWorkDir && rec.WorkDir != "") {
			rec.NativeSessionID = ""
			if clearWorkDir {
				rec.WorkDir = ""
			}
			rec.UpdatedAt = now
			records[k] = rec
			changed = true
		}
	}
	if changed {
		_ = writeDMSessionRecordsAtomic(path, records)
	}
}

func (c *RoleDMController) replyDirectChatDisabledCard(ctx context.Context, role team.Role, chatID, actorOpenID string, action control.Action) {
	msg := fmt.Sprintf("该机器人已绑定团队角色「**%s**」，当前未开启 1 对 1 私聊模式（不再回退自由单聊）。\n\n请在团队群聊中 `@` 该角色协同工作，或发送 `/admin` 进入「AI 团队」开启角色私聊开关。", role.Name)
	c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("ℹ️ %s · 角色未开启私聊", role.Name), msg, "info")
}

func (c *RoleDMController) replyNodeOfflineCard(ctx context.Context, role team.Role, nodeID, chatID, actorOpenID string, action control.Action) {
	targetNode := team.NormalizeNodeID(nodeID)
	msg := fmt.Sprintf("该角色绑定的执行节点 `%s` 当前处于**离线**状态。\n\n本次私聊消息**未执行且未入队**（不会在节点重新上线后自动触发补跑）。请先启动或恢复该节点在线后，再重新发送消息。", targetNode)
	c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("⚠️ %s · 节点离线", role.Name), msg, "error")
}

func (c *RoleDMController) effectiveWorkDirForRole(role team.Role, roleHome string, rec roleDMSessionRecord) string {
	if team.NormalizeNodeID(role.NodeID) != team.LocalNodeID {
		return strings.TrimSpace(rec.WorkDir)
	}
	return c.effectiveWorkDir(roleHome, rec)
}

func (c *RoleDMController) handleRemoteWorkspaceCommand(ctx context.Context, role team.Role, sessionKey, chatID, actorOpenID string, action control.Action, arg string) {
	targetNode := team.NormalizeNodeID(role.NodeID)
	rec := c.loadEffectiveSessionRecord(role, sessionKey)
	currentWD := strings.TrimSpace(rec.WorkDir)
	displayWD := currentWD
	if displayWD == "" {
		displayWD = "（远端节点默认角色工作区）"
	}

	arg = strings.TrimSpace(arg)
	if arg == "" {
		body := fmt.Sprintf("- 运行节点：`%s`\n- 当前工作目录：`%s`\n\n用法：\n- `/workspace <远端节点目录路径>` — 校验并切换到节点 `%s` 上的指定目录（并开启新会话）\n- `/workspace reset` — 切回节点默认角色工作区", targetNode, displayWD, targetNode)
		c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("📁 %s · 私聊工作目录", role.Name), body, "info")
		return
	}

	if strings.EqualFold(arg, "reset") || strings.EqualFold(arg, "default") {
		stoppedActive, clearedQueued := c.cancelAndResetSession(ctx, role.ID, sessionKey)
		c.updateSessionRecord(role.ID, sessionKey, func(r *roleDMSessionRecord) {
			r.NodeID = targetNode
			r.WorkDir = ""
			r.NativeSessionID = ""
		})
		if c.carrier != nil {
			c.carrier.ReleaseWarmRole(roleDMProjectKey(sessionKey), role.ID)
		}
		c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("📁 %s · 已切回默认工作区", role.Name), fmt.Sprintf("已重置为节点 `%s` 上的默认角色工作区。\n已同步开启新会话。%s", targetNode, formatRoleDMCancelSuffix(stoppedActive, clearedQueued)), "success")
		return
	}

	var nh *nodehub.Server
	if c.app != nil {
		nh = c.app.activeNodeHub()
	}
	if nh == nil {
		c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, "无法切换远端工作目录", fmt.Sprintf("NodeHub 未启动，无法校验节点 `%s` 上的目录 `%s`。", targetNode, arg), "error")
		return
	}
	if !nh.Registry().IsOnline(targetNode) {
		c.replyNodeOfflineCard(ctx, role, targetNode, chatID, actorOpenID, action)
		return
	}
	provider := nodehub.NewRemoteNodeProvider(targetNode, nh.Registry(), nh.BaseURL())
	probe, err := provider.ValidateWorkspace(ctx, arg)
	if err != nil {
		c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, "无法切换远端工作目录", fmt.Sprintf("校验节点 `%s` 目录 `%s` 失败：%s", targetNode, arg, err.Error()), "error")
		return
	}
	if probe.Error != "" || !probe.Exists || !probe.IsDir {
		reason := strings.TrimSpace(probe.Error)
		if reason == "" {
			reason = "目标路径不存在或不是目录"
		}
		c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, "无法切换远端工作目录", fmt.Sprintf("节点 `%s` 上的路径 `%s` 不可用：%s", targetNode, arg, reason), "error")
		return
	}
	target := strings.TrimSpace(probe.Path)
	if target == "" {
		target = arg
	}

	stoppedActive, clearedQueued := c.cancelAndResetSession(ctx, role.ID, sessionKey)
	c.updateSessionRecord(role.ID, sessionKey, func(r *roleDMSessionRecord) {
		r.NodeID = targetNode
		r.WorkDir = target
		r.NativeSessionID = ""
	})
	if c.carrier != nil {
		c.carrier.ReleaseWarmRole(roleDMProjectKey(sessionKey), role.ID)
	}
	c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("📁 %s · 已切换远端工作目录", role.Name), fmt.Sprintf("节点 `%s` 当前工作目录：`%s`\n已开启新会话以加载新目录上下文。%s", targetNode, target, formatRoleDMCancelSuffix(stoppedActive, clearedQueued)), "success")
}

func (c *RoleDMController) stageRemotePreviewForDM(ctx context.Context, role team.Role, workDir, body string) (stagedDir, stagedBody string, cleanup func()) {
	cleanup = func() {}
	nodeID := team.NormalizeNodeID(role.NodeID)
	if nodeID == team.LocalNodeID || c == nil || c.app == nil {
		return "", body, cleanup
	}
	nh := c.app.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(nodeID) {
		return "", body, cleanup
	}
	provider := nodehub.NewRemoteNodeProvider(nodeID, nh.Registry(), nh.BaseURL())
	sDir, sBody, cl, err := StageRemotePreview(ctx, nodeID, workDir, body, nil, provider)
	if err != nil {
		return "", body, cl
	}
	return sDir, sBody, cl
}
