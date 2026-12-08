package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
)

const (
	defaultRoleDMRunTimeout      = 30 * time.Minute
	roleDMPhaseUpdateMinInterval = 1500 * time.Millisecond
	roleDMSessionsFilename       = "dm-sessions.json"
	roleDMProgressTitlePrefix    = "思考与执行中"
)

// RoleDMActionHandler intercepts inbound p2p actions bound to Role DM bots before
// they fall through to generic single-chat remote-control orchestration.
type RoleDMActionHandler interface {
	TryHandleDirectAction(ctx context.Context, action control.Action) (*feishu.ActionResult, bool)
}

func (a *App) SetRoleDMActionHandler(h RoleDMActionHandler) {
	if a == nil {
		return
	}
	a.roleDMHandlerMu.Lock()
	defer a.roleDMHandlerMu.Unlock()
	a.roleDMHandler = h
}

func (a *App) roleDMActionHandler() RoleDMActionHandler {
	if a == nil {
		return nil
	}
	a.roleDMHandlerMu.RLock()
	defer a.roleDMHandlerMu.RUnlock()
	return a.roleDMHandler
}

type roleDMQueuedItem struct {
	action          control.Action
	content         string
	attachmentsJSON string
	chatID          string
	actorOpenID     string
	surfaceID       string
	backend         agentproto.Backend
}

type roleDMActiveRun struct {
	instanceID string
	sessionID  string
	nodeID     string
	backend    agentproto.Backend
	cancel     context.CancelFunc
}

type roleDMChatQueue struct {
	pending    []roleDMQueuedItem
	running    bool
	active     *roleDMActiveRun
	sessionGen uint64
}

// RoleDMController handles dedicated 1-on-1 Feishu direct chats for specialist
// team roles whose `DirectChatEnabled` option is enabled.
type RoleDMController struct {
	app        *App
	store      *team.Store
	carrier    *TeamCarrierRuntime
	stateDir   string
	runTimeout time.Duration

	sessionMu sync.Mutex
	mu        sync.Mutex
	chats     map[string]*roleDMChatQueue
	stopped   bool
}

func NewRoleDMController(app *App, store *team.Store, carrier *TeamCarrierRuntime, stateDir string, runTimeout time.Duration) *RoleDMController {
	if runTimeout <= 0 {
		runTimeout = defaultRoleDMRunTimeout
	}
	return &RoleDMController{
		app:        app,
		store:      store,
		carrier:    carrier,
		stateDir:   strings.TrimSpace(stateDir),
		runTimeout: runTimeout,
		chats:      map[string]*roleDMChatQueue{},
	}
}

func roleDMQueueKey(roleID, chatID string) string {
	return strings.TrimSpace(roleID) + "::" + strings.TrimSpace(chatID)
}

func roleDMProjectKey(chatID string) string {
	return "dm:" + strings.TrimSpace(chatID)
}

func (c *RoleDMController) TryHandleDirectAction(ctx context.Context, action control.Action) (*feishu.ActionResult, bool) {
	if c == nil || c.store == nil || c.carrier == nil {
		return nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gatewayID := strings.TrimSpace(action.GatewayID)
	if gatewayID == "" {
		return nil, false
	}
	ref, ok := feishuidentity.ParseSurfaceRef(action.SurfaceSessionID)
	if !ok || ref.IsChat() {
		return nil, false
	}

	role, err := c.store.GetRoleByGatewayID(ctx, gatewayID)
	if err != nil {
		return nil, false
	}

	// Pass through admin, upgrade, and passive reaction/recall actions untouched.
	switch action.Kind {
	case control.ActionAdminRoot,
		control.ActionAdminCommand,
		control.ActionUpgradeCommand,
		control.ActionUpgradeOwnerFlow,
		control.ActionReactionCreated,
		control.ActionMessageRecalled:
		return nil, false
	}

	if action.Inbound != nil {
		senderType := strings.ToLower(strings.TrimSpace(action.Inbound.SenderType))
		if senderType == "app" || senderType == "bot" {
			return nil, true
		}
	}
	chatID := strings.TrimSpace(action.ChatID)
	actorOpenID := strings.TrimSpace(action.ActorUserID)
	if actorOpenID == "" {
		actorOpenID = ref.ScopeID
	}
	if c.app != nil {
		if c.app.shuttingDown {
			return nil, true
		}
		checked := c.app.classifyInboundAction(action)
		if verdict := inboundVerdict(checked); verdict != control.InboundLifecycleCurrent {
			log.Printf("role dm ignored stale inbound action: role=%s surface=%s verdict=%s reason=%s", role.ID, action.SurfaceSessionID, verdict, inboundReason(checked))
			if verdict == control.InboundLifecycleOldCard {
				c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID,
					fmt.Sprintf("ℹ️ %s · 卡片已过期", role.Name),
					fmt.Sprintf("这张历史交互卡片已过期。\n\n当前机器人已绑定团队角色「**%s**」，请直接发送新消息或使用 `/help` 查看当前可用操作。", role.Name),
					"info")
			}
			return nil, true
		}
	}

	sessionKey := chatID
	if sessionKey == "" {
		sessionKey = actorOpenID
	}

	// Bound role bots are strictly locked to their team persona: if direct chat is
	// turned off, never fall back to free single-chat orchestrator.
	if !role.DirectChatEnabled {
		c.replyDirectChatDisabledCard(ctx, role, chatID, actorOpenID, action)
		return nil, true
	}

	targetNodeID := team.NormalizeNodeID(role.NodeID)
	nodeOnline := c.isNodeOnline(ctx, targetNodeID)

	if isWS, arg := parseRoleDMWorkspaceCommand(action); isWS {
		if strings.TrimSpace(arg) != "" && !nodeOnline {
			c.replyNodeOfflineCard(ctx, role, targetNodeID, chatID, actorOpenID, action)
			return nil, true
		}
		c.handleWorkspaceCommand(ctx, role, sessionKey, chatID, actorOpenID, action, arg)
		return nil, true
	}

	switch action.Kind {
	case control.ActionNewThread:
		c.handleNewThreadCommand(ctx, role, sessionKey, chatID, actorOpenID, action)
		return nil, true
	case control.ActionStop:
		c.handleStopCommand(ctx, role, sessionKey, chatID, actorOpenID, action)
		return nil, true
	case control.ActionStatus:
		c.handleStatusCommand(ctx, role, sessionKey, chatID, actorOpenID, action)
		return nil, true
	case control.ActionShowCommandHelp, control.ActionShowCommandMenu:
		c.handleHelpCommand(ctx, role, chatID, actorOpenID, action)
		return nil, true
	case control.ActionTextMessage, control.ActionImageMessage, control.ActionFileMessage:
		if !nodeOnline {
			c.replyNodeOfflineCard(ctx, role, targetNodeID, chatID, actorOpenID, action)
			return nil, true
		}
		content, attachmentsJSON, extracted := team.ExtractInboundActionContent(action)
		if !extracted {
			return nil, true
		}
		c.enqueueTurn(role, sessionKey, roleDMQueuedItem{
			action:          action,
			content:         content,
			attachmentsJSON: attachmentsJSON,
			chatID:          chatID,
			actorOpenID:     actorOpenID,
			surfaceID:       action.SurfaceSessionID,
		})
		return nil, true
	default:
		msg := fmt.Sprintf("当前机器人正处于「**%s**」的**角色模式**。\n\n这里专门用于 1 对 1 养成该角色（调教指令、安装专属技能与工具、沉淀角色记忆，或让它单独处理任务），不支持通用单聊的切模型/切会话指令。\n\n如需调整后端、模型或关闭角色模式，请发 `/admin` 进入「AI 团队」；发送 `/help` 查看当前可用指令。", role.Name)
		c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("ℹ️ %s · 角色模式", role.Name), msg, "info")
		return nil, true
	}
}

func parseRoleDMWorkspaceCommand(action control.Action) (bool, string) {
	if action.Kind == control.ActionWorkspaceRoot {
		return true, ""
	}
	if action.Kind != control.ActionTextMessage {
		return false, ""
	}
	trimmed := strings.TrimSpace(action.Text)
	lower := strings.ToLower(trimmed)
	if lower == "/workspace" {
		return true, ""
	}
	if strings.HasPrefix(lower, "/workspace ") || strings.HasPrefix(lower, "/workspace\t") {
		return true, strings.TrimSpace(trimmed[len("/workspace"):])
	}
	return false, ""
}

func (c *RoleDMController) resolveStateDir() string {
	if c.stateDir != "" {
		return c.stateDir
	}
	if c.app != nil {
		if stateDir := strings.TrimSpace(c.app.snapshotHeadlessRuntime().Paths.StateDir); stateDir != "" {
			return stateDir
		}
	}
	return "."
}

func (c *RoleDMController) effectiveWorkDir(roleHome string, rec roleDMSessionRecord) string {
	if wd := strings.TrimSpace(rec.WorkDir); wd != "" {
		if info, err := os.Stat(wd); err == nil && info.IsDir() {
			return wd
		}
	}
	if roleHome != "" {
		return filepath.Join(roleHome, "workspace")
	}
	return c.resolveStateDir()
}

func (c *RoleDMController) cancelAndResetSession(ctx context.Context, roleID, sessionKey string) (stoppedActive bool, clearedQueued int) {
	qKey := roleDMQueueKey(roleID, sessionKey)
	var active *roleDMActiveRun
	c.mu.Lock()
	q := c.chats[qKey]
	if q == nil {
		q = &roleDMChatQueue{}
		c.chats[qKey] = q
	}
	q.sessionGen++
	clearedQueued = len(q.pending)
	q.pending = nil
	active = q.active
	c.mu.Unlock()
	if active != nil {
		stoppedActive = true
		if active.cancel != nil {
			active.cancel()
		}
		if active.instanceID != "" {
			_ = c.carrier.Interrupt(ctx, active.instanceID, active.sessionID, "")
		}
	}
	return stoppedActive, clearedQueued
}

func formatRoleDMCancelSuffix(stoppedActive bool, clearedQueued int) string {
	switch {
	case stoppedActive && clearedQueued > 0:
		return fmt.Sprintf("（已中止上一轮执行并取消 %d 条排队消息）", clearedQueued)
	case stoppedActive:
		return "（已中止上一轮执行）"
	case clearedQueued > 0:
		return fmt.Sprintf("（已取消 %d 条排队消息）", clearedQueued)
	default:
		return ""
	}
}

func (c *RoleDMController) handleNewThreadCommand(ctx context.Context, role team.Role, sessionKey, chatID, actorOpenID string, action control.Action) {
	stoppedActive, clearedQueued := c.cancelAndResetSession(ctx, role.ID, sessionKey)
	c.updateSessionRecord(role.ID, sessionKey, func(rec *roleDMSessionRecord) {
		rec.NativeSessionID = ""
	})
	c.carrier.ReleaseWarmRole(roleDMProjectKey(sessionKey), role.ID)
	body := fmt.Sprintf("已为「%s」开启全新私聊会话（已保留角色专属 Skill、工具与记忆）。%s", role.Name, formatRoleDMCancelSuffix(stoppedActive, clearedQueued))
	c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("✨ %s · 新对话已就绪", role.Name), body, "success")
}

func (c *RoleDMController) handleStopCommand(ctx context.Context, role team.Role, sessionKey, chatID, actorOpenID string, action control.Action) {
	qKey := roleDMQueueKey(role.ID, sessionKey)
	var active *roleDMActiveRun
	var clearedQueued int
	c.mu.Lock()
	if q := c.chats[qKey]; q != nil {
		clearedQueued = len(q.pending)
		q.pending = nil
		active = q.active
	}
	c.mu.Unlock()

	if active != nil {
		if active.cancel != nil {
			active.cancel()
		}
		if active.instanceID != "" {
			_ = c.carrier.Interrupt(ctx, active.instanceID, active.sessionID, "")
		}
		body := fmt.Sprintf("已向「%s」当前执行中的任务发送停止信号。", role.Name)
		if clearedQueued > 0 {
			body += fmt.Sprintf("（同时取消 %d 条排队消息）", clearedQueued)
		}
		c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("⏹ %s · 已请求停止", role.Name), body, "info")
		return
	}
	c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("ℹ️ %s · 当前空闲", role.Name), "当前没有正在执行中的私聊任务。", "info")
}

func (c *RoleDMController) handleWorkspaceCommand(ctx context.Context, role team.Role, sessionKey, chatID, actorOpenID string, action control.Action, arg string) {
	if team.NormalizeNodeID(role.NodeID) != team.LocalNodeID {
		c.handleRemoteWorkspaceCommand(ctx, role, sessionKey, chatID, actorOpenID, action, arg)
		return
	}
	stateDir := c.resolveStateDir()
	roleHome, _ := team.EnsureRoleKitDirs(stateDir, role.ID)
	rec := c.loadEffectiveSessionRecord(role, sessionKey)
	currentWD := c.effectiveWorkDir(roleHome, rec)

	arg = strings.TrimSpace(arg)
	if arg == "" {
		body := fmt.Sprintf("- 当前工作目录：`%s`\n- 默认角色工作区：`%s`\n\n用法：\n- `/workspace /path/to/dir` — 切换到指定本机目录（并开启新会话）\n- `/workspace reset` — 切回默认角色工作区", currentWD, filepath.Join(roleHome, "workspace"))
		c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("📁 %s · 私聊工作目录", role.Name), body, "info")
		return
	}

	if strings.EqualFold(arg, "reset") || strings.EqualFold(arg, "default") {
		stoppedActive, clearedQueued := c.cancelAndResetSession(ctx, role.ID, sessionKey)
		c.updateSessionRecord(role.ID, sessionKey, func(r *roleDMSessionRecord) {
			r.NodeID = team.NormalizeNodeID(role.NodeID)
			r.WorkDir = ""
			r.NativeSessionID = ""
		})
		c.carrier.ReleaseWarmRole(roleDMProjectKey(sessionKey), role.ID)
		defWD := filepath.Join(roleHome, "workspace")
		c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("📁 %s · 已切回默认工作区", role.Name), fmt.Sprintf("工作目录已重置为：`%s`\n已同步开启新会话。%s", defWD, formatRoleDMCancelSuffix(stoppedActive, clearedQueued)), "success")
		return
	}

	target := arg
	if !filepath.IsAbs(target) {
		target = filepath.Join(currentWD, target)
	}
	target = filepath.Clean(target)
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		detail := "路径不存在或不是目录。"
		if err != nil && !os.IsNotExist(err) {
			detail = err.Error()
		}
		c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, "无法切换工作目录", fmt.Sprintf("目录 `%s` 不可访问：%s", target, detail), "error")
		return
	}

	stoppedActive, clearedQueued := c.cancelAndResetSession(ctx, role.ID, sessionKey)
	c.updateSessionRecord(role.ID, sessionKey, func(r *roleDMSessionRecord) {
		r.NodeID = team.NormalizeNodeID(role.NodeID)
		r.WorkDir = target
		r.NativeSessionID = ""
	})
	c.carrier.ReleaseWarmRole(roleDMProjectKey(sessionKey), role.ID)
	c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("📁 %s · 已切换工作目录", role.Name), fmt.Sprintf("当前工作目录：`%s`\n已开启新会话以加载新目录上下文。%s", target, formatRoleDMCancelSuffix(stoppedActive, clearedQueued)), "success")
}

func (c *RoleDMController) handleStatusCommand(ctx context.Context, role team.Role, sessionKey, chatID, actorOpenID string, action control.Action) {
	isRemote := team.NormalizeNodeID(role.NodeID) != team.LocalNodeID
	stateDir := c.resolveStateDir()
	roleHome := ""
	var kit team.RoleKitSnapshot
	var kitErr error
	if isRemote && c.app != nil {
		kit, kitErr = c.app.inspectTeamRoleKit(ctx, role, stateDir)
	}
	if !isRemote {
		roleHome, _ = team.EnsureRoleKitDirs(stateDir, role.ID)
		if stateDir != "" {
			kit = team.InspectRoleKit(stateDir, role.ID)
		}
	}
	rec := c.loadEffectiveSessionRecord(role, sessionKey)
	workDir := c.effectiveWorkDirForRole(role, roleHome, rec)

	qKey := roleDMQueueKey(role.ID, sessionKey)
	c.mu.Lock()
	q := c.chats[qKey]
	busy := q != nil && q.running
	queued := 0
	if q != nil {
		queued = len(q.pending)
	}
	c.mu.Unlock()

	runState := "空闲"
	if busy {
		runState = "执行中"
		if queued > 0 {
			runState += fmt.Sprintf("（另有 %d 条排队）", queued)
		}
	}
	backendLabel := role.Backend
	if strings.TrimSpace(role.ModelProfile) != "" {
		backendLabel += "/" + strings.TrimSpace(role.ModelProfile)
	}

	nodeLabel := team.NormalizeNodeID(role.NodeID)
	nodeStateText := "离线"
	if c.isNodeOnline(ctx, nodeLabel) {
		nodeStateText = "在线"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- 角色：`%s`（%s）\n", role.Name, role.ID)
	fmt.Fprintf(&b, "- 当前模式：**角色模式**（1 对 1 角色养成 / 专属单聊）\n")
	fmt.Fprintf(&b, "- 运行节点：`%s`（%s）\n", nodeLabel, nodeStateText)
	fmt.Fprintf(&b, "- 模型后端：`%s`\n", backendLabel)
	fmt.Fprintf(&b, "- 运行状态：%s · 已累计对话 %d 轮\n", runState, rec.TurnCount)
	workDirLabel := workDir
	if isRemote && workDirLabel == "" {
		workDirLabel = "（远端节点默认角色工作区）"
	}
	fmt.Fprintf(&b, "- 当前工作目录：`%s`\n", workDirLabel)
	if isRemote {
		fmt.Fprintf(&b, "- 角色专属目录 (`CODEX_REMOTE_ROLE_HOME`)：位于远端节点 `%s`\n", nodeLabel)
		if kitErr != nil {
			fmt.Fprintf(&b, "- 角色技能与工具：当前无法读取执行节点（%s）", kitErr)
		} else {
			fmt.Fprintf(&b, "- 已安装专属 Skill：**%d** 个 · `bin/` 工具：**%d** 个", len(kit.Skills), len(kit.Tools))
		}
	} else {
		fmt.Fprintf(&b, "- 角色专属目录 (`CODEX_REMOTE_ROLE_HOME`)：`%s`\n", roleHome)
		fmt.Fprintf(&b, "- 已装专属 Skill：**%d** 个 · `bin/` 工具：**%d** 个", len(kit.Skills), len(kit.Tools))
	}
	if len(kit.Skills) > 0 {
		names := make([]string, 0, len(kit.Skills))
		for _, sk := range kit.Skills {
			names = append(names, "`"+sk.Name+"`")
		}
		fmt.Fprintf(&b, "\n  - Skills：%s", strings.Join(names, ", "))
	}
	if len(kit.Tools) > 0 {
		names := make([]string, 0, len(kit.Tools))
		for _, tool := range kit.Tools {
			names = append(names, "`"+tool.Name+"`")
		}
		fmt.Fprintf(&b, "\n  - 工具：%s", strings.Join(names, ", "))
	}
	if len(kit.SyncWarnings) > 0 {
		fmt.Fprintf(&b, "\n- 工具同步反馈：%s", team.FormatRoleKitSyncWarnings(kit.RoleHomeDir, kit.SyncWarnings))
	}
	c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("📊 %s · 角色模式状态", role.Name), b.String(), "info")
}

func (c *RoleDMController) handleHelpCommand(ctx context.Context, role team.Role, chatID, actorOpenID string, action control.Action) {
	body := fmt.Sprintf(
		"当前机器人处于团队角色「**%s**」的**角色模式**，专门用于 1 对 1 养成该角色（调教习惯、安装专属技能与工具、沉淀角色记忆，也可直接让它单兵处理任务）；不作为通用多项目编程助手使用。\n\n"+
			"- 直接发送文字、图片或文件，即可与该角色对话、让它编写 Skill 或安装专属工具（仅对该角色生效，不污染全局环境）。\n"+
			"- **/new**：开启新对话（保留已沉淀的 Skill、工具与角色记忆）。\n"+
			"- **/workspace `<目录路径|reset>`**：临时切换工作目录或重置回默认角色工作区。\n"+
			"- **/status**：查看当前模式、工作目录、模型后端与已安装的专属 Skill / 工具。\n"+
			"- **/stop**：停止当前执行中的任务。\n"+
			"- **/admin**：打开管理后台修改模型、系统提示词或管理专属技能与工具。",
		role.Name,
	)
	c.replyCard(ctx, role.GatewayID, action.SurfaceSessionID, chatID, actorOpenID, action.MessageID, fmt.Sprintf("📖 %s · 角色模式说明", role.Name), body, "info")
}

func (c *RoleDMController) HasActiveRunsForBackend(backend agentproto.Backend) bool {
	if c == nil {
		return false
	}
	target := normalizeTeamBackend(backend)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, q := range c.chats {
		if q == nil || q.active == nil || team.NormalizeNodeID(q.active.nodeID) != team.LocalNodeID {
			continue
		}
		if normalizeTeamBackend(q.active.backend) == target {
			return true
		}
	}
	return false
}

func (c *RoleDMController) enqueueTurn(role team.Role, sessionKey string, item roleDMQueuedItem) {
	backend, ok := agentproto.ParseBackend(agentproto.Backend(role.Backend))
	if !ok {
		backend = agentproto.BackendCodex
	}
	item.backend = backend
	qKey := roleDMQueueKey(role.ID, sessionKey)
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	q := c.chats[qKey]
	if q == nil {
		q = &roleDMChatQueue{}
		c.chats[qKey] = q
	}
	q.pending = append(q.pending, item)
	shouldStart := !q.running
	if shouldStart {
		q.running = true
	}
	c.mu.Unlock()

	if shouldStart {
		go c.drainQueue(role.ID, sessionKey)
	}
}

func (c *RoleDMController) drainQueue(roleID, sessionKey string) {
	qKey := roleDMQueueKey(roleID, sessionKey)
	for {
		c.mu.Lock()
		q := c.chats[qKey]
		if c.stopped || q == nil || len(q.pending) == 0 {
			if q != nil {
				q.running = false
				q.active = nil
			}
			c.mu.Unlock()
			return
		}
		item := q.pending[0]
		q.pending = q.pending[1:]
		c.mu.Unlock()

		role, err := c.store.GetRole(context.Background(), roleID)
		if err != nil {
			continue
		}
		backend, ok := agentproto.ParseBackend(agentproto.Backend(role.Backend))
		if !ok {
			backend = agentproto.BackendCodex
		}
		if team.NormalizeNodeID(role.NodeID) == team.LocalNodeID && c.app != nil && c.app.isBackendUpgradeActive(backend) {
			c.requeueDeferredItem(qKey, item)
			time.Sleep(500 * time.Millisecond)
			continue
		}
		if requeue := c.executeTurn(role, sessionKey, item); requeue {
			c.requeueDeferredItem(qKey, item)
			time.Sleep(500 * time.Millisecond)
		}
	}
}

func (c *RoleDMController) requeueDeferredItem(qKey string, item roleDMQueuedItem) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return
	}
	if q := c.chats[qKey]; q != nil {
		q.pending = append([]roleDMQueuedItem{item}, q.pending...)
	}
}

func (c *RoleDMController) executeTurn(role team.Role, sessionKey string, item roleDMQueuedItem) (requeueForUpgrade bool) {
	backend, ok := agentproto.ParseBackend(agentproto.Backend(role.Backend))
	if !ok {
		backend = agentproto.BackendCodex
	}
	isRemote := team.NormalizeNodeID(role.NodeID) != team.LocalNodeID
	if !isRemote && c.app != nil && c.app.isBackendUpgradeActive(backend) {
		return true
	}
	stateDir := c.resolveStateDir()
	roleHome := ""
	if !isRemote {
		var err error
		roleHome, err = team.EnsureRoleKitDirs(stateDir, role.ID)
		if err != nil {
			c.replyCard(context.Background(), role.GatewayID, item.surfaceID, item.chatID, item.actorOpenID, item.action.MessageID, fmt.Sprintf("❌ %s · 初始化失败", role.Name), err.Error(), "error")
			return false
		}
	}
	rec := c.loadEffectiveSessionRecord(role, sessionKey)
	workDir := c.effectiveWorkDirForRole(role, roleHome, rec)

	kitHome := roleHome
	if isRemote && stateDir != "" {
		kitHome = team.RoleHomeDir(stateDir, role.ID)
	}
	isFresh := strings.TrimSpace(rec.NativeSessionID) == ""
	standingPrompt := team.BuildRoleDMSystemPromptForNode(role, kitHome, workDir, isRemote)

	var promptBuf strings.Builder
	if isFresh {
		if backend == agentproto.BackendOpenCode && standingPrompt != "" {
			fmt.Fprintf(&promptBuf, "<standing-instructions>\n%s\n</standing-instructions>\n\n", standingPrompt)
		}
		if memBlock := c.buildRoleDMStartupMemoryBlock(role.ID, kitHome); memBlock != "" {
			promptBuf.WriteString(memBlock)
			promptBuf.WriteString("\n\n")
		}
	}
	if atts := team.FormatInboxAttachments(item.attachmentsJSON); len(atts) > 0 {
		promptBuf.WriteString("[随附图片/文件]\n")
		promptBuf.WriteString(strings.Join(atts, "\n"))
		promptBuf.WriteString("\n\n")
	}
	promptBuf.WriteString(strings.TrimSpace(item.content))
	fullPrompt := promptBuf.String()

	runID := team.NewID("dmrun")
	instanceID := fmt.Sprintf("team-dm-%s-%s", sanitizeDMToken(role.ID, "role"), sanitizeDMToken(runID, "r"))
	runCtx, cancelRun := context.WithTimeout(context.Background(), c.runTimeout)
	defer cancelRun()

	qKey := roleDMQueueKey(role.ID, sessionKey)
	var startGen uint64
	c.mu.Lock()
	if q := c.chats[qKey]; q != nil {
		startGen = q.sessionGen
		q.active = &roleDMActiveRun{
			instanceID: instanceID,
			sessionID:  rec.NativeSessionID,
			nodeID:     team.NormalizeNodeID(role.NodeID),
			backend:    backend,
			cancel:     cancelRun,
		}
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if q := c.chats[qKey]; q != nil {
			q.active = nil
		}
		c.mu.Unlock()
	}()

	cardTitle := fmt.Sprintf("%s · %s", roleDMProgressTitlePrefix, role.Name)
	progressMsgID := c.replyCard(context.Background(), role.GatewayID, item.surfaceID, item.chatID, item.actorOpenID, item.action.MessageID, cardTitle, "正在连接角色工作环境并处理请求…", "progress")

	var phaseMu sync.Mutex
	var lastPhase string
	var lastPhaseAt time.Time
	sink := newDMTurnSink(func(phase string) {
		if progressMsgID == "" || strings.TrimSpace(phase) == "" {
			return
		}
		now := time.Now()
		phaseMu.Lock()
		if phase == lastPhase || (!lastPhaseAt.IsZero() && now.Sub(lastPhaseAt) < roleDMPhaseUpdateMinInterval) {
			phaseMu.Unlock()
			return
		}
		lastPhase = phase
		lastPhaseAt = now
		phaseMu.Unlock()
		_ = c.updateCard(context.Background(), role.GatewayID, item.surfaceID, item.chatID, progressMsgID, cardTitle, fmt.Sprintf("当前阶段：**%s**…", phase), "progress")
	})

	launchReq := team.CarrierLaunchRequest{
		InstanceID:          instanceID,
		ProjectID:           roleDMProjectKey(sessionKey),
		RoleID:              role.ID,
		RunID:               runID,
		NodeID:              team.NormalizeNodeID(role.NodeID),
		ModelSource:         team.NormalizeModelSource(role.ModelSource),
		LocalProfileName:    role.LocalProfileName,
		HubProviderID:       role.HubProviderID,
		PreviousSessionNode: rec.NodeID,
		Backend:             backend,
		ModelProfile:        role.ModelProfile,
		WorktreePath:        workDir,
		SessionID:           rec.NativeSessionID,
		IsFreshSession:      isFresh,
		AttachmentsJSON:     item.attachmentsJSON,
		RoleHomeDir:         roleHome,
		IsDirectChat:        true,
		StandingPrompt:      standingPrompt,
		Prompt:              fullPrompt,
	}
	pid, err := c.carrier.LaunchWithSink(runCtx, launchReq, sink)
	if err != nil {
		if errors.Is(err, team.ErrBackendUpgradeInProgress) {
			_ = c.updateCard(context.Background(), role.GatewayID, item.surfaceID, item.chatID, progressMsgID, cardTitle, fmt.Sprintf("正在升级 %s，将在升级完成后自动继续处理…", backend), "info")
			return true
		}
		c.finishTurnCard(role, item, workDir, roleHome, runID, progressMsgID, team.RunFailed, err.Error(), "")
		return false
	}
	if remoteWD := c.carrier.SlotWorkDir(instanceID); remoteWD != "" {
		workDir = remoteWD
	}
	if _, err := c.carrier.SendPrompt(runCtx, instanceID, rec.NativeSessionID, workDir, fullPrompt); err != nil {
		_ = c.carrier.Stop(context.Background(), instanceID, pid, time.Second)
		if errors.Is(err, team.ErrBackendUpgradeInProgress) {
			_ = c.updateCard(context.Background(), role.GatewayID, item.surfaceID, item.chatID, progressMsgID, cardTitle, fmt.Sprintf("正在升级 %s，将在升级完成后自动继续处理…", backend), "info")
			return true
		}
		c.finishTurnCard(role, item, workDir, roleHome, runID, progressMsgID, team.RunFailed, err.Error(), "")
		return false
	}

	var result roleDMTurnResult
	select {
	case result = <-sink.doneCh:
	case <-runCtx.Done():
		_ = c.carrier.Stop(context.Background(), instanceID, pid, time.Second)
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			result = roleDMTurnResult{status: team.RunFailed, reason: "执行超时"}
		} else {
			result = roleDMTurnResult{status: team.RunCanceled, reason: "已停止"}
		}
	}

	if result.status == team.RunDone {
		c.mu.Lock()
		q := c.chats[qKey]
		sameSessionGen := q == nil || q.sessionGen == startGen
		if sameSessionGen {
			c.updateSessionRecord(role.ID, sessionKey, func(r *roleDMSessionRecord) {
				r.NodeID = team.NormalizeNodeID(role.NodeID)
				r.Backend = strings.ToLower(strings.TrimSpace(string(backend)))
				if result.sessionID != "" {
					r.NativeSessionID = result.sessionID
				}
				r.TurnCount++
			})
		}
		c.mu.Unlock()
	}
	c.finishTurnCard(role, item, workDir, roleHome, runID, progressMsgID, result.status, result.reason, sink.FinalText())
	return false
}

func (c *RoleDMController) finishTurnCard(role team.Role, item roleDMQueuedItem, workDir, roleHome, runID, progressMsgID string, status team.RunStatus, reason, replyText string) {
	replyText = strings.TrimSpace(replyText)
	title := role.Name
	theme := "final"
	switch status {
	case team.RunCanceled:
		theme = "info"
		if replyText == "" {
			replyText = "已停止本次对话任务。"
		} else {
			replyText += "\n\n*(已中止)*"
		}
	case team.RunFailed:
		theme = "error"
		if replyText == "" {
			if reason != "" {
				replyText = "执行失败：" + reason
			} else {
				replyText = "执行失败，请稍后重试。"
			}
		} else if reason != "" {
			replyText += "\n\n*(执行中断：" + reason + ")*"
		}
	default:
		if replyText == "" {
			replyText = "已完成处理。"
		}
	}

	replyText = c.rewriteRoleDMFinalBody(role, item, workDir, roleHome, runID, replyText)
	chunks := feishu.SplitFinalCardMarkdown(replyText, title, theme)
	if len(chunks) == 0 {
		chunks = []string{feishu.FormatFinalCardMarkdown(replyText)}
	}
	for i, chunk := range chunks {
		chunkTitle := title
		if len(chunks) > 1 {
			chunkTitle = fmt.Sprintf("%s（%d/%d）", title, i+1, len(chunks))
		}
		if i == 0 && progressMsgID != "" {
			if err := c.updateCard(context.Background(), role.GatewayID, item.surfaceID, item.chatID, progressMsgID, chunkTitle, chunk, theme); err == nil {
				continue
			}
		}
		c.replyCard(context.Background(), role.GatewayID, item.surfaceID, item.chatID, item.actorOpenID, item.action.MessageID, chunkTitle, chunk, theme)
	}
}

func (c *RoleDMController) rewriteRoleDMFinalBody(role team.Role, item roleDMQueuedItem, workDir, roleHome, runID, body string) string {
	if strings.TrimSpace(body) == "" {
		return body
	}
	if c != nil && c.app != nil {
		c.app.mu.Lock()
		previewer := c.app.finalBlockPreviewer
		shuttingDown := c.app.shuttingDown
		c.app.mu.Unlock()
		if !shuttingDown {
			previewCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			stagedDir, stagedBody, cleanup := c.stageRemotePreviewForDM(previewCtx, role, workDir, body)
			defer cleanup()
			body = stagedBody

			if previewer != nil {
				wsRoot := workDir
				threadCWD := workDir
				var extraRoots []string
				if stagedDir != "" {
					wsRoot = stagedDir
					threadCWD = stagedDir
					extraRoots = append(extraRoots, stagedDir)
				} else if strings.TrimSpace(roleHome) != "" {
					extraRoots = []string{roleHome}
				}
				result, err := previewer.RewriteFinalBlock(previewCtx, previewpkg.FinalBlockPreviewRequest{
					GatewayID:        strings.TrimSpace(role.GatewayID),
					SurfaceSessionID: strings.TrimSpace(item.surfaceID),
					ChatID:           strings.TrimSpace(item.chatID),
					ActorUserID:      strings.TrimSpace(item.actorOpenID),
					WorkspaceRoot:    wsRoot,
					ThreadCWD:        threadCWD,
					ExtraRoots:       extraRoots,
					PreviewGrantKey:  "team|dm|" + strings.TrimSpace(role.ID) + "|" + strings.TrimSpace(runID),
					Block: render.Block{
						Kind:  render.BlockAssistantMarkdown,
						Final: true,
						Text:  body,
					},
				})
				if strings.TrimSpace(result.Block.Text) != "" {
					body = result.Block.Text
				}
				if err != nil {
					log.Printf("role dm final block preview rewrite failed (continuing): role=%s chat=%s err=%v", role.ID, item.chatID, err)
				}
			}
		}
	}
	return body
}

func (c *RoleDMController) buildRoleDMStartupMemoryBlock(roleID, roleHome string) string {
	var sections []string
	if roleIdx := strings.TrimSpace(team.ReadRoleStartupMemoryIndex(roleHome)); roleIdx != "" {
		sections = append(sections, roleIdx)
	}
	ctx := context.Background()
	var lines []string
	for _, q := range []struct {
		label string
		scope team.MemoryScope
		id    string
	}{
		{"global", team.MemoryScopeGlobal, "global"},
		{"role", team.MemoryScopeRole, roleID},
	} {
		mems, err := c.store.ListActiveMemories(ctx, q.scope, q.id, "")
		if err != nil {
			continue
		}
		for _, m := range mems {
			lines = append(lines, fmt.Sprintf("- [%s] `%s` (v%d): %s", q.label, m.Key, m.Version, m.Content))
		}
	}
	if len(lines) > 0 {
		sections = append(sections, "## 生效角色与全局记忆\n"+strings.Join(lines, "\n"))
	}
	return strings.Join(sections, "\n\n")
}

func (c *RoleDMController) resolveReceiveTarget(chatID, actorOpenID string) (string, string) {
	if cid := strings.TrimSpace(chatID); cid != "" {
		return cid, "chat_id"
	}
	if oid := strings.TrimSpace(actorOpenID); oid != "" {
		return oid, "open_id"
	}
	return "", ""
}

func (c *RoleDMController) replyCard(ctx context.Context, gatewayID, surfaceID, chatID, actorOpenID, replyToMsgID, title, body, theme string) string {
	if c == nil || c.app == nil || c.app.gateway == nil {
		return ""
	}
	receiveID, receiveType := c.resolveReceiveTarget(chatID, actorOpenID)
	if receiveID == "" && strings.TrimSpace(replyToMsgID) == "" {
		return ""
	}
	ops := []feishu.Operation{{
		Kind:             feishu.OperationSendCard,
		GatewayID:        strings.TrimSpace(gatewayID),
		SurfaceSessionID: strings.TrimSpace(surfaceID),
		ReceiveID:        receiveID,
		ReceiveIDType:    receiveType,
		ChatID:           strings.TrimSpace(chatID),
		ReplyToMessageID: strings.TrimSpace(replyToMsgID),
		CardTitle:        title,
		CardBody:         body,
		CardThemeKey:     theme,
	}}
	if err := c.app.gateway.Apply(ctx, ops); err != nil {
		log.Printf("role dm send card failed (gateway=%s chat=%s): %v", gatewayID, chatID, err)
		return ""
	}
	return strings.TrimSpace(ops[0].MessageID)
}

func (c *RoleDMController) updateCard(ctx context.Context, gatewayID, surfaceID, chatID, msgID, title, body, theme string) error {
	if c == nil || c.app == nil || c.app.gateway == nil {
		return fmt.Errorf("gateway unavailable")
	}
	ops := []feishu.Operation{{
		Kind:             feishu.OperationUpdateCard,
		GatewayID:        strings.TrimSpace(gatewayID),
		SurfaceSessionID: strings.TrimSpace(surfaceID),
		ChatID:           strings.TrimSpace(chatID),
		MessageID:        strings.TrimSpace(msgID),
		CardTitle:        title,
		CardBody:         body,
		CardThemeKey:     theme,
	}}
	return c.app.gateway.Apply(ctx, ops)
}

func (c *RoleDMController) StopAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.stopped = true
	var activeList []*roleDMActiveRun
	for _, q := range c.chats {
		if q == nil {
			continue
		}
		q.pending = nil
		if q.active != nil {
			activeList = append(activeList, q.active)
		}
	}
	c.mu.Unlock()
	for _, a := range activeList {
		if a.cancel != nil {
			a.cancel()
		}
	}
}
