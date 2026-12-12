package daemon

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

const (
	localCapCacheTTL            = 60 * time.Second
	remoteSessionStartTimeout   = 30 * time.Second
	remoteSessionCommandTimeout = 30 * time.Second
	remoteSessionKillTimeout    = 5 * time.Second
	remoteSessionShutdownGrace  = 6 * time.Second
)

type remoteSingleChatSession struct {
	InstanceID       string
	NodeID           string
	SurfaceSessionID string
	Backend          agentproto.Backend
	WorkDir          string
	DisplayName      string
	OS               string
}

type remoteSessionIngress struct {
	app    *App
	mu     sync.Mutex
	cond   *sync.Cond
	queue  []func()
	closed bool
	wg     sync.WaitGroup
}

func newRemoteSessionIngress(app *App) *remoteSessionIngress {
	q := &remoteSessionIngress{app: app}
	q.cond = sync.NewCond(&q.mu)
	q.wg.Add(1)
	go q.run()
	return q
}

func (q *remoteSessionIngress) enqueue(fn func()) bool {
	if q == nil || fn == nil {
		return false
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	q.queue = append(q.queue, fn)
	q.cond.Signal()
	q.mu.Unlock()
	return true
}

func (q *remoteSessionIngress) run() {
	defer q.wg.Done()
	for {
		q.mu.Lock()
		for len(q.queue) == 0 && !q.closed {
			q.cond.Wait()
		}
		if len(q.queue) == 0 && q.closed {
			q.mu.Unlock()
			return
		}
		fn := q.queue[0]
		copy(q.queue, q.queue[1:])
		q.queue[len(q.queue)-1] = nil
		q.queue = q.queue[:len(q.queue)-1]
		q.mu.Unlock()
		fn()
	}
}

func (q *remoteSessionIngress) close() {
	if q == nil {
		return
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		q.wg.Wait()
		return
	}
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
	q.wg.Wait()
}

func (a *App) ensureRemoteSessionIngress() *remoteSessionIngress {
	if a == nil {
		return nil
	}
	a.remoteSessionsMu.Lock()
	defer a.remoteSessionsMu.Unlock()
	if a.remoteIngress == nil || a.remoteIngress.closed {
		a.remoteIngress = newRemoteSessionIngress(a)
	}
	return a.remoteIngress
}

func (a *App) stopRemoteSessionIngress() {
	if a == nil {
		return
	}
	a.remoteSessionsMu.Lock()
	ingress := a.remoteIngress
	a.remoteIngress = nil
	a.remoteSessionsMu.Unlock()
	if ingress != nil {
		ingress.close()
	}
}

func (a *App) isRemoteNodeIDValue(nodeID string) bool {
	norm := team.NormalizeNodeID(nodeID)
	return norm != "" && norm != team.LocalNodeID
}

func (a *App) isRemoteSession(instanceID string) bool {
	_, ok := a.lookupRemoteSession(instanceID)
	return ok
}

func (a *App) lookupRemoteSession(instanceID string) (remoteSingleChatSession, bool) {
	if a == nil {
		return remoteSingleChatSession{}, false
	}
	id := strings.TrimSpace(instanceID)
	if id == "" {
		return remoteSingleChatSession{}, false
	}
	a.remoteSessionsMu.RLock()
	defer a.remoteSessionsMu.RUnlock()
	sess := a.remoteSessions[id]
	if sess == nil {
		return remoteSingleChatSession{}, false
	}
	return *sess, true
}

func (a *App) remoteSessionNodeID(instanceID string) string {
	if sess, ok := a.lookupRemoteSession(instanceID); ok {
		return team.NormalizeNodeID(sess.NodeID)
	}
	return ""
}

func (a *App) activeRemoteSessionCountByNode() map[string]int {
	if a == nil {
		return nil
	}
	a.remoteSessionsMu.RLock()
	defer a.remoteSessionsMu.RUnlock()
	if len(a.remoteSessions) == 0 {
		return nil
	}
	counts := make(map[string]int, len(a.remoteSessions))
	for _, sess := range a.remoteSessions {
		if sess == nil {
			continue
		}
		nid := team.NormalizeNodeID(sess.NodeID)
		if nid != "" && nid != team.LocalNodeID {
			counts[nid]++
		}
	}
	return counts
}

func (a *App) attachNodeHubRemoteSingleChat(srv *nodehub.Server) {
	if a == nil || srv == nil {
		return
	}
	ingress := a.ensureRemoteSessionIngress()
	reg := srv.Registry()

	reg.SetSessionHelloHandler(func(nodeID string, hello agentproto.Hello) {
		normNodeID := team.NormalizeNodeID(nodeID)
		ingress.enqueue(func() {
			a.handleRemoteSessionHello(normNodeID, hello)
		})
	})
	reg.SetSessionEventHandler(func(nodeID, sessionID string, evt agentproto.Event) {
		normNodeID := team.NormalizeNodeID(nodeID)
		sid := strings.TrimSpace(sessionID)
		ev := wrapRemoteAgentEvent(normNodeID, evt)
		ingress.enqueue(func() {
			if sid == "" {
				return
			}
			a.debugf("remote session event: node=%s session=%s kind=%s", normNodeID, sid, ev.Kind)
			a.onEvents(context.Background(), sid, []agentproto.Event{ev})
		})
	})
	reg.SetSessionCommandAckHandler(func(nodeID string, ack agentproto.CommandAck) {
		_ = nodeID
		copyAck := ack
		ingress.enqueue(func() {
			sid := strings.TrimSpace(copyAck.InstanceID)
			if sid == "" {
				return
			}
			a.onCommandAck(context.Background(), sid, copyAck)
		})
	})
	reg.SetSessionDisconnectHandler(func(nodeID, sessionID, reason string) {
		normNodeID := team.NormalizeNodeID(nodeID)
		sid := strings.TrimSpace(sessionID)
		discReason := strings.TrimSpace(reason)
		ingress.enqueue(func() {
			a.handleRemoteSessionDisconnect(normNodeID, sid, discReason)
		})
	})
}

func (a *App) handleRemoteSessionHello(nodeID string, hello agentproto.Hello) {
	if a == nil {
		return
	}
	sessionID := strings.TrimSpace(hello.Instance.InstanceID)
	if sessionID == "" {
		return
	}
	normNodeID := team.NormalizeNodeID(nodeID)
	if normNodeID == "" || normNodeID == team.LocalNodeID {
		return
	}

	rawWorkDir := strings.TrimSpace(hello.Instance.WorkspaceRoot)
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(rawWorkDir); ok {
		rawWorkDir = unwrapped
	}
	if rawWorkDir == "" {
		rawWorkspaceKey := strings.TrimSpace(hello.Instance.WorkspaceKey)
		if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(rawWorkspaceKey); ok {
			rawWorkDir = unwrapped
		} else if rawWorkspaceKey != "" {
			rawWorkDir = rawWorkspaceKey
		}
	}
	sess, ok := a.lookupRemoteSession(sessionID)
	if rawWorkDir == "" && ok {
		rawWorkDir = sess.WorkDir
	}
	displayName := strings.TrimSpace(hello.Instance.NodeDisplayName)
	nodeOS := strings.TrimSpace(hello.Instance.NodeOS)
	if (displayName == "" || nodeOS == "") && ok {
		if displayName == "" {
			displayName = sess.DisplayName
		}
		if nodeOS == "" {
			nodeOS = sess.OS
		}
	}
	if (displayName == "" || nodeOS == "") && a.existingNodeStoreNoAppLock() != nil {
		if rec, err := a.existingNodeStoreNoAppLock().GetNode(context.Background(), normNodeID); err == nil {
			if displayName == "" {
				displayName = strings.TrimSpace(rec.DisplayName)
			}
			if nodeOS == "" {
				nodeOS = strings.TrimSpace(rec.OS)
			}
		}
	}

	hello.Instance.NodeID = normNodeID
	hello.Instance.NodeDisplayName = displayName
	hello.Instance.NodeOS = nodeOS
	hello.Instance.Managed = true
	hello.Instance.PID = 0
	hello.Instance.Source = string(state.InstanceSourceHeadless)
	if rawWorkDir != "" {
		hello.Instance.WorkspaceRoot = rawWorkDir
		hello.Instance.WorkspaceKey = state.FormatRemoteWorkspaceKey(normNodeID, rawWorkDir)
	}
	// Remote single-chat sessions intentionally stay out of relayConnections so Hub shutdown never tries to kill local PIDs.
	a.onHello(context.Background(), hello)
}

func (a *App) handleRemoteSessionDisconnect(nodeID, sessionID, reason string) {
	if a == nil || sessionID == "" {
		return
	}
	normNodeID := team.NormalizeNodeID(nodeID)

	a.remoteSessionsMu.Lock()
	sess := a.remoteSessions[sessionID]
	delete(a.remoteSessions, sessionID)
	a.remoteSessionsMu.Unlock()

	nodeLabel := normNodeID
	if sess != nil && strings.TrimSpace(sess.DisplayName) != "" {
		nodeLabel = strings.TrimSpace(sess.DisplayName)
	} else if store := a.existingNodeStoreNoAppLock(); store != nil {
		if rec, err := store.GetNode(context.Background(), normNodeID); err == nil && strings.TrimSpace(rec.DisplayName) != "" {
			nodeLabel = strings.TrimSpace(rec.DisplayName)
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	inst := a.service.Instance(sessionID)
	if inst == nil {
		return
	}

	hadActiveTurn := strings.TrimSpace(inst.ActiveTurnID) != ""
	var affectedSurfaces []*state.SurfaceConsoleRecord
	for _, surface := range a.service.Surfaces() {
		if surface == nil {
			continue
		}
		matchesAttached := strings.TrimSpace(surface.AttachedInstanceID) == sessionID
		matchesPending := surface.PendingHeadless != nil && strings.TrimSpace(surface.PendingHeadless.InstanceID) == sessionID
		if !matchesAttached && !matchesPending {
			continue
		}
		affectedSurfaces = append(affectedSurfaces, surface)
		if surface.ActiveQueueItemID != "" {
			if item := surface.QueueItems[surface.ActiveQueueItemID]; item != nil && (item.Status == state.QueueItemDispatching || item.Status == state.QueueItemRunning) {
				hadActiveTurn = true
			}
		}
		if matchesPending && surface.PendingHeadless.Purpose == state.HeadlessLaunchPurposePromptDispatchRestart {
			hadActiveTurn = true
		}
	}

	uiEvents := a.service.ApplyInstanceDisconnectedWithOptions(sessionID, orchestrator.InstanceDisconnectOptions{
		SuppressOfflineNotice: true,
	})
	if hadActiveTurn {
		for _, surface := range affectedSurfaces {
			if surface == nil || !surfaceAllowsDaemonLifecycleNotice(surface) {
				continue
			}
			var buttons []control.CommandCatalogButton
			noticeText := fmt.Sprintf("执行节点 %s (%s) 连接已断开，当前正在执行的任务已中断。", nodeLabel, normNodeID)
			locked := false
			if gw := canonicalGatewayID(surface.GatewayID); gw != "" {
				rec := a.lookupBotCapabilitySettingsLocked(gw)
				locked = state.EffectiveBotNodeLockMode(rec) == state.BotNodeLockModePinned
			}
			if !locked && !surfaceIsFeishuGroup(surface.SurfaceSessionID) {
				noticeText += "\n可等待节点恢复在线后继续，或点击下方按钮切回本机节点。"
				buttons = []control.CommandCatalogButton{{
					Label:       "切回本机节点",
					Kind:        control.CommandCatalogButtonAction,
					CommandText: "/node local",
					Style:       "primary",
				}}
			}
			uiEvents = append(uiEvents, eventcontract.Event{
				Kind:             eventcontract.KindNotice,
				GatewayID:        surface.GatewayID,
				SurfaceSessionID: surface.SurfaceSessionID,
				Notice: &control.Notice{
					Code:          "remote_node_disconnected_during_turn",
					Title:         "远端节点连接中断",
					Text:          noticeText,
					ThemeKey:      "error",
					ActionButtons: buttons,
				},
			})
		}
	}
	a.debugf("remote session disconnected: node=%s session=%s active=%t reason=%s", normNodeID, sessionID, hadActiveTurn, reason)
	a.handleUIEventsLocked(context.Background(), uiEvents)
	a.syncSurfaceResumeStateLocked(nil)
}

func (a *App) resolveRemoteNodeForCommandLocked(command control.DaemonCommand) string {
	if nid := team.NormalizeNodeID(command.NodeID); a.isRemoteNodeIDValue(nid) {
		return nid
	}
	if wkNode, _, ok := state.ParseRemoteWorkspaceKey(command.WorkspaceKey); ok && a.isRemoteNodeIDValue(wkNode) {
		return team.NormalizeNodeID(wkNode)
	}
	if cwdNode, _, ok := state.ParseRemoteWorkspaceKey(command.ThreadCWD); ok && a.isRemoteNodeIDValue(cwdNode) {
		return team.NormalizeNodeID(cwdNode)
	}
	if pathNode, _, ok := state.ParseRemoteWorkspaceKey(command.LocalPath); ok && a.isRemoteNodeIDValue(pathNode) {
		return team.NormalizeNodeID(pathNode)
	}
	if nid := a.remoteSessionNodeID(command.InstanceID); a.isRemoteNodeIDValue(nid) {
		return nid
	}
	if surface := a.service.Surface(command.SurfaceSessionID); surface != nil {
		if nid := a.surfaceTargetNodeIDLocked(surface); a.isRemoteNodeIDValue(nid) {
			return nid
		}
	}
	return ""
}

func (a *App) startRemoteSingleChatSessionLocked(command control.DaemonCommand, nodeID string) []eventcontract.Event {
	now := time.Now().UTC()
	normNodeID := team.NormalizeNodeID(nodeID)
	backend, ok := agentproto.ParseBackend(command.Backend)
	if !ok {
		return a.handleManagedHeadlessLaunchFailure(command, agentproto.ErrorInfo{
			Code:             "headless_backend_unsupported",
			Layer:            "daemon",
			Stage:            "headless_start",
			Operation:        "start_headless",
			Message:          fmt.Sprintf("不支持的远端对话后端：%s。", strings.TrimSpace(string(command.Backend))),
			SurfaceSessionID: command.SurfaceSessionID,
			ThreadID:         command.ThreadID,
		}, now)
	}
	modelSource := team.NormalizeModelSource(command.RemoteModelSource)
	if backend == agentproto.BackendCodexLive {
		modelSource = team.ModelSourceNodeLocal
	}
	launchAuthorization := a.captureHeadlessLaunchAuthorizationLocked(command)
	if !a.headlessLaunchStillAuthorizedLocked(launchAuthorization) {
		return nil
	}

	workDir := headlessCommandWorkspaceKey(command)
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(workDir); ok {
		workDir = unwrapped
	}
	var nodeInfo orchestrator.NodeOptionInfo
	if info, found := (daemonNodeCatalogProvider{app: a}).GetNode(normNodeID); found {
		nodeInfo = info
		if workDir == "" {
			workDir = strings.TrimSpace(info.DefaultWorkspaceRoot)
		}
	}

	selection := nodeInfo.ModelSelection(modelSource, command.RemoteLocalProfileName, command.RemoteHubProviderID, daemonNodeCatalogProvider{app: a}.HubProvider)
	if code, msg := selection.Validate(backend); code != "" {
		return a.handleManagedHeadlessLaunchFailure(command, agentproto.ErrorInfo{
			Code:             code,
			Layer:            "daemon",
			Stage:            "headless_start",
			Operation:        "start_headless",
			Message:          msg,
			SurfaceSessionID: command.SurfaceSessionID,
			ThreadID:         command.ThreadID,
		}, now)
	}

	planModeStr := ""
	if command.EffectivePlanMode {
		planModeStr = "on"
	}

	a.remoteSessionsMu.Lock()
	if a.remoteSessions == nil {
		a.remoteSessions = map[string]*remoteSingleChatSession{}
	}
	a.remoteSessions[command.InstanceID] = &remoteSingleChatSession{
		InstanceID:       command.InstanceID,
		NodeID:           normNodeID,
		SurfaceSessionID: command.SurfaceSessionID,
		Backend:          backend,
		WorkDir:          workDir,
		DisplayName:      nodeInfo.DisplayName,
		OS:               nodeInfo.OS,
	}
	a.remoteSessionsMu.Unlock()

	req := nodehub.SessionStartRequest{
		InstanceID:       command.InstanceID,
		SurfaceSessionID: command.SurfaceSessionID,
		Backend:          string(backend),
		WorkDir:          workDir,
		ThreadID:         strings.TrimSpace(command.ThreadID),
		ModelSource:      modelSource,
		AccessMode:       strings.TrimSpace(command.EffectiveAccessMode),
		ReasoningEffort:  strings.TrimSpace(command.EffectiveReasoningEffort),
		PlanMode:         planModeStr,
	}

	if modelSource == team.ModelSourceHubDispatch {
		req.Model = strings.TrimSpace(command.RemoteHubModel)
	} else if backend != agentproto.BackendCodexLive {
		req.LocalProfileName = strings.TrimSpace(command.RemoteLocalProfileName)
	}
	log.Printf(
		"remote single-chat start requested: node=%s surface=%s instance=%s backend=%s thread=%s workdir=%s",
		normNodeID,
		command.SurfaceSessionID,
		command.InstanceID,
		backend,
		command.ThreadID,
		workDir,
	)

	go a.launchRemoteSingleChatSessionAsync(command, normNodeID, backend, modelSource, req)
	return a.service.HandleHeadlessLaunchStarted(command.SurfaceSessionID, command.InstanceID, 0)
}

func (a *App) launchRemoteSingleChatSessionAsync(
	command control.DaemonCommand,
	nodeID string,
	backend agentproto.Backend,
	modelSource string,
	req nodehub.SessionStartRequest,
) {
	failLaunch := func(code, message string, err error) {
		a.remoteSessionsMu.Lock()
		delete(a.remoteSessions, command.InstanceID)
		a.remoteSessionsMu.Unlock()

		info := agentproto.ErrorInfo{
			Code:             code,
			Layer:            "daemon",
			Stage:            "headless_start",
			Operation:        "start_headless",
			Message:          message,
			SurfaceSessionID: command.SurfaceSessionID,
			ThreadID:         command.ThreadID,
			Retryable:        code != "ERR_OAUTH_DISPATCH_FORBIDDEN",
		}
		if err != nil {
			info = agentproto.ErrorInfoFromError(err, info)
			if info.Message == "" {
				info.Message = message
			}
		}
		a.enqueueDaemonAsyncResult(daemonAsyncResult{
			Apply: func(ctx context.Context, app *App) {
				events := app.handleManagedHeadlessLaunchFailure(command, info, time.Now().UTC())
				app.handleUIEventsLocked(ctx, events)
			},
		})
	}

	nh := a.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(nodeID) {
		failLaunch("remote_node_offline", fmt.Sprintf("远端执行节点 %s 当前离线，无法启动会话。", nodeID), nodehub.ErrNodeOffline)
		return
	}
	if modelSource == team.ModelSourceHubDispatch {
		hubModel, err := resolveRemoteHubModel(a, backend, modelSource, command.RemoteHubModel, command.RemoteHubProviderID)
		if err != nil {
			failLaunch("ERR_OAUTH_DISPATCH_FORBIDDEN", err.Error(), err)
			return
		}
		req.HubProvider = hubModel
	}
	if strings.TrimSpace(req.WorkDir) == "" {
		failLaunch("headless_workspace_missing", fmt.Sprintf("远端节点 %s 缺少可用工作目录。", nodeID), nil)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), remoteSessionStartTimeout)
	defer cancel()
	a.waitRemotePendingKills(ctx, nodeID)
	if _, err := nh.Registry().StartSession(ctx, nodeID, req); err != nil {
		code := "remote_session_start_failed"
		if strings.Contains(err.Error(), "maintenance_upgrade_only") || strings.Contains(err.Error(), nodehub.ErrNodeIncompatible.Error()) {
			code = "remote_node_incompatible"
		}
		failLaunch(code, fmt.Sprintf("远端节点 %s 启动 %s 会话失败：%v", nodeID, backend, err), err)
	}
}

func (a *App) registerRemotePendingKill(nodeID string) func() {
	if a == nil {
		return func() {}
	}
	normNodeID := team.NormalizeNodeID(nodeID)
	if normNodeID == "" || normNodeID == team.LocalNodeID {
		return func() {}
	}
	done := make(chan struct{})
	a.remoteSessionsMu.Lock()
	if a.remotePendingKills == nil {
		a.remotePendingKills = map[string][]chan struct{}{}
	}
	a.remotePendingKills[normNodeID] = append(a.remotePendingKills[normNodeID], done)
	a.remoteSessionsMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			a.remoteSessionsMu.Lock()
			list := a.remotePendingKills[normNodeID]
			for i, ch := range list {
				if ch == done {
					list = append(list[:i], list[i+1:]...)
					break
				}
			}
			if len(list) == 0 {
				delete(a.remotePendingKills, normNodeID)
			} else {
				a.remotePendingKills[normNodeID] = list
			}
			a.remoteSessionsMu.Unlock()
			close(done)
		})
	}
}

func (a *App) waitRemotePendingKills(ctx context.Context, nodeID string) {
	if a == nil {
		return
	}
	normNodeID := team.NormalizeNodeID(nodeID)
	if normNodeID == "" || normNodeID == team.LocalNodeID {
		return
	}
	a.remoteSessionsMu.RLock()
	pending := append([]chan struct{}(nil), a.remotePendingKills[normNodeID]...)
	a.remoteSessionsMu.RUnlock()
	for _, ch := range pending {
		if ctx == nil {
			<-ch
			continue
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return
		}
	}
}

func (a *App) killRemoteSingleChatSession(instanceID, reason string) {
	if a == nil {
		return
	}
	id := strings.TrimSpace(instanceID)
	if id == "" {
		return
	}
	a.remoteSessionsMu.Lock()
	sess := a.remoteSessions[id]
	delete(a.remoteSessions, id)
	a.remoteSessionsMu.Unlock()
	if sess == nil {
		return
	}
	nodeID := team.NormalizeNodeID(sess.NodeID)
	nh := a.activeNodeHub()
	if nh == nil || !nh.Registry().IsOnline(nodeID) {
		return
	}
	done := a.registerRemotePendingKill(nodeID)
	go func() {
		defer done()
		ctx, cancel := context.WithTimeout(context.Background(), remoteSessionKillTimeout)
		defer cancel()
		if err := nh.Registry().KillSession(ctx, nodeID, nodehub.SessionKillRequest{
			InstanceID: id,
			Reason:     strings.TrimSpace(reason),
		}); err != nil {
			a.debugf("remote kill session failed: node=%s session=%s err=%v", nodeID, id, err)
		}
	}()
}

func wrapRemoteWorkspaceField(nodeID, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if wkNode, unwrapped, ok := state.ParseRemoteWorkspaceKey(trimmed); ok {
		return state.FormatRemoteWorkspaceKey(wkNode, unwrapped)
	}
	return state.FormatRemoteWorkspaceKey(nodeID, trimmed)
}

func wrapRemoteAgentEvent(nodeID string, ev agentproto.Event) agentproto.Event {
	normNodeID := team.NormalizeNodeID(nodeID)
	if normNodeID == "" || normNodeID == team.LocalNodeID {
		return ev
	}
	ev.CWD = wrapRemoteWorkspaceField(normNodeID, ev.CWD)
	if len(ev.Threads) > 0 {
		threads := append([]agentproto.ThreadSnapshotRecord(nil), ev.Threads...)
		for i := range threads {
			threads[i].CWD = wrapRemoteWorkspaceField(normNodeID, threads[i].CWD)
			threads[i].WorkspaceKey = wrapRemoteWorkspaceField(normNodeID, threads[i].WorkspaceKey)
		}
		ev.Threads = threads
	}
	if ev.ThreadHistory != nil {
		historyCopy := *ev.ThreadHistory
		historyCopy.Thread.CWD = wrapRemoteWorkspaceField(normNodeID, historyCopy.Thread.CWD)
		historyCopy.Thread.WorkspaceKey = wrapRemoteWorkspaceField(normNodeID, historyCopy.Thread.WorkspaceKey)
		ev.ThreadHistory = &historyCopy
	}
	return ev
}

func unwrapRemoteAgentCommand(command agentproto.Command) agentproto.Command {
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(command.Target.CWD); ok {
		command.Target.CWD = unwrapped
	}
	if len(command.Prompt.Inputs) > 0 {
		var copied []agentproto.Input
		for i, in := range command.Prompt.Inputs {
			if in.Type != agentproto.InputLocalImage {
				continue
			}
			if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(in.Path); ok {
				if copied == nil {
					copied = append([]agentproto.Input(nil), command.Prompt.Inputs...)
				}
				copied[i].Path = unwrapped
			}
		}
		if copied != nil {
			command.Prompt.Inputs = copied
		}
	}
	return command
}

func (a *App) dispatchAgentCommand(instanceID string, command agentproto.Command) error {
	if a == nil {
		return fmt.Errorf("daemon app is nil")
	}
	if sess, ok := a.lookupRemoteSession(instanceID); ok {
		nh := a.activeNodeHub()
		if nh == nil {
			return nodehub.ErrNodeOffline
		}
		ctx, cancel := context.WithTimeout(context.Background(), remoteSessionCommandTimeout)
		defer cancel()
		return nh.Registry().SendSessionCommand(ctx, sess.NodeID, nodehub.SessionCommandEnvelope{
			InstanceID: strings.TrimSpace(instanceID),
			Command:    unwrapRemoteAgentCommand(command),
		})
	}
	if a.relay == nil {
		return fmt.Errorf("relay server is nil")
	}
	return a.relay.SendCommand(instanceID, command)
}

func (a *App) shutdownRemoteSingleChatSessions() {
	if a == nil {
		return
	}
	a.remoteSessionsMu.Lock()
	snapshot := make([]remoteSingleChatSession, 0, len(a.remoteSessions))
	for id, sess := range a.remoteSessions {
		if sess != nil {
			snapshot = append(snapshot, *sess)
		}
		delete(a.remoteSessions, id)
	}
	a.remoteSessionsMu.Unlock()
	if len(snapshot) == 0 {
		return
	}

	nh := a.activeNodeHub()
	if nh != nil {
		ctx, cancel := context.WithTimeout(context.Background(), remoteSessionShutdownGrace)
		var wg sync.WaitGroup
		for _, sess := range snapshot {
			s := sess
			if !nh.Registry().IsOnline(s.NodeID) {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := nh.Registry().KillSession(ctx, s.NodeID, nodehub.SessionKillRequest{
					InstanceID: s.InstanceID,
					Reason:     "hub_shutdown",
				}); err != nil {
					log.Printf("daemon shutdown: remote kill session failed: node=%s session=%s err=%v", s.NodeID, s.InstanceID, err)
				}
			}()
		}
		wg.Wait()
		cancel()
	}

	a.mu.Lock()
	for _, sess := range snapshot {
		a.service.RemoveInstance(sess.InstanceID)
	}
	a.mu.Unlock()
}

func (a *App) syncSingleChatDefaultsFromConfig() {
	if a == nil || a.service == nil {
		return
	}
	loaded := a.loadAdminConfigOrDefault()
	defaults := normalizeSingleChatDefaultsSettings(loaded.Config.SingleChatDefaults)
	a.mu.Lock()
	if !a.shuttingDown {
		a.service.SetSingleChatDefaults(defaults.DefaultAccessMode, defaults.DefaultReasoningEffort)
	}
	a.mu.Unlock()
}

func (a *App) applySingleChatDefaultsLockedOrSafe(defaults config.SingleChatDefaultsSettings) {
	if a == nil || a.service == nil {
		return
	}
	norm := normalizeSingleChatDefaultsSettings(defaults)
	a.mu.Lock()
	if !a.shuttingDown {
		a.service.SetSingleChatDefaults(norm.DefaultAccessMode, norm.DefaultReasoningEffort)
	}
	a.mu.Unlock()
}

func (a *App) handleRemotePrepareActionError(ctx context.Context, action control.Action, err error) {
	if a == nil || err == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	a.ensureSurfaceRouteForNotice(action)
	a.handleUIEventsLocked(ctx, []eventcontract.Event{{
		Kind:             eventcontract.KindNotice,
		GatewayID:        action.GatewayID,
		SurfaceSessionID: action.SurfaceSessionID,
		Notice: &control.Notice{
			Code:     "remote_file_stage_failed",
			Title:    "远端文件暂存失败",
			Text:     fmt.Sprintf("文件已收到，但发送到远端节点失败：%v", err),
			ThemeKey: "error",
		},
	}})
}

func (a *App) collectExclusiveRemoteSingleChatForGatewayLocked(gatewayID string) []string {
	if a == nil || a.service == nil || gatewayID == "" {
		return nil
	}
	surfaces := a.service.Surfaces()
	var gatewaySurfaces []*state.SurfaceConsoleRecord
	otherInstances := make(map[string]bool)
	for _, surface := range surfaces {
		if surface == nil {
			continue
		}
		if matchSurfaceGateway(surface.GatewayID, surface.SurfaceSessionID, gatewayID) {
			gatewaySurfaces = append(gatewaySurfaces, surface)
			continue
		}
		if instID := strings.TrimSpace(surface.AttachedInstanceID); instID != "" {
			otherInstances[instID] = true
		}
		if surface.PendingHeadless != nil {
			if instID := strings.TrimSpace(surface.PendingHeadless.InstanceID); instID != "" {
				otherInstances[instID] = true
			}
		}
	}
	seen := make(map[string]bool)
	var ids []string
	add := func(instID string) {
		instID = strings.TrimSpace(instID)
		if instID == "" || seen[instID] || otherInstances[instID] {
			return
		}
		if a.isRemoteSession(instID) {
			seen[instID] = true
			ids = append(ids, instID)
		}
	}
	for _, surface := range gatewaySurfaces {
		add(surface.AttachedInstanceID)
		if surface.PendingHeadless != nil {
			add(surface.PendingHeadless.InstanceID)
		}
	}
	return ids
}
