package team

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func (c *Coordinator) Guards() *GuardTracker {
	if c == nil {
		return nil
	}
	return c.guards
}

func (c *Coordinator) LiveStall() *LiveStallTracker {
	if c == nil {
		return nil
	}
	return c.liveStall
}

func (c *Coordinator) Reminders() *ReminderStore {
	if c == nil {
		return nil
	}
	return c.reminders
}

func (c *Coordinator) Cleaner() *MemoryCleaner {
	if c == nil {
		return nil
	}
	return c.cleaner
}

func (c *Coordinator) CrashBreaker() *WakeCrashLoopBreaker {
	if c == nil {
		return nil
	}
	return c.crashBreaker
}

func (c *Coordinator) ReactToMessage(ctx context.Context, gatewayID, chatID, messageID, emojiType string, remove bool) (bool, error) {
	if c == nil || c.sendIntents == nil {
		return false, nil
	}
	return c.sendIntents.ApplyMessageReaction(ctx, gatewayID, chatID, messageID, emojiType, remove)
}

func (c *Coordinator) ClearRolePark(projectID, roleID string) {
	if c == nil {
		return
	}
	if c.guards != nil {
		c.guards.ClearPark(projectID, roleID)
	}
	if c.crashBreaker != nil {
		c.crashBreaker.Reset(projectID, roleID)
	}
	if c.liveStall != nil {
		c.liveStall.RecordProgress(projectID, roleID)
	}
}

func (c *Coordinator) ClearProjectParks(ctx context.Context, projectID string) {
	if c == nil || c.store == nil {
		return
	}
	members, err := c.store.ListProjectMembers(ctx, projectID)
	if err != nil {
		return
	}
	for _, m := range members {
		c.ClearRolePark(projectID, m.RoleID)
	}
}

func (c *Coordinator) RecordRunActivity(runID string, outbound, taskMutated bool) {
	if c == nil || c.guards == nil {
		return
	}
	c.guards.RecordToolActivity(runID, outbound, taskMutated)
	if outbound || taskMutated {
		if h := c.getActiveRun(runID); h != nil && c.liveStall != nil {
			c.liveStall.RecordProgress(h.run.ProjectID, h.run.RoleID)
		}
	}
}

func (c *Coordinator) RecordLocalToolCall(runID string) {
	if c == nil || c.guards == nil {
		return
	}
	c.guards.RecordLocalToolCall(runID)
	if h := c.getActiveRun(runID); h != nil && c.liveStall != nil {
		c.liveStall.RecordProgress(h.run.ProjectID, h.run.RoleID)
	}
}

func (c *Coordinator) RecordReadActivity(runID string) {
	if c == nil || c.guards == nil {
		return
	}
	c.guards.RecordReadToolCall(runID)
}

func (c *Coordinator) RecordDecisionAsked(runID string) {
	if c == nil || c.guards == nil {
		return
	}
	c.guards.RecordDecisionAsked(runID)
}

func (c *Coordinator) HasDecisionAsked(runID string) bool {
	if c == nil || c.guards == nil {
		return false
	}
	return c.guards.HasDecisionAsked(runID)
}

func (c *Coordinator) RecordConfirmationHint(runID string) {
	if c == nil || c.guards == nil {
		return
	}
	c.guards.RecordConfirmationHint(runID)
}

func (c *Coordinator) RecordAssistantText(runID, text string) {
	if c == nil || c.guards == nil {
		return
	}
	c.guards.RecordAssistantText(runID, text)
	if strings.TrimSpace(text) != "" {
		if h := c.getActiveRun(runID); h != nil && c.liveStall != nil {
			c.liveStall.RecordProgress(h.run.ProjectID, h.run.RoleID)
		}
	}
}

func (c *Coordinator) RecordContextUsage(projectID, roleID string, tokens, pct int) {
	if c == nil || c.guards == nil {
		return
	}
	c.guards.RecordContextUsage(projectID, roleID, tokens, pct)
}

func (c *Coordinator) RecordContextUsageForScope(projectID, roleID, taskID string, tokens, pct int) {
	if c == nil || c.guards == nil {
		return
	}
	c.guards.RecordContextUsageForScope(projectID, roleID, taskID, tokens, pct)
}

func (c *Coordinator) RecordContextUtilization(projectID, roleID string, pct int) {
	c.RecordContextUsage(projectID, roleID, 0, pct)
}

func (c *Coordinator) RecordRunEvent(runID, itemID, itemKind string, started, completed bool) {
	if c == nil || strings.TrimSpace(runID) == "" {
		return
	}
	now := c.cfg.Now().UTC()
	var projID, roleID string
	c.mu.Lock()
	if handle := c.activeRuns[runID]; handle != nil {
		handle.lastEventAt = now
		projID = handle.run.ProjectID
		roleID = handle.run.RoleID
		if handle.openTools == nil {
			handle.openTools = map[string]struct{}{}
		}
		if started && itemID != "" {
			handle.openTools[itemID] = struct{}{}
		}
		if completed && itemID != "" {
			delete(handle.openTools, itemID)
		}
	}
	c.mu.Unlock()
	if completed && c.liveStall != nil && projID != "" && roleID != "" {
		c.liveStall.RecordProgress(projID, roleID)
	}
}

func (c *Coordinator) TrySteerActiveRole(ctx context.Context, projectID, roleID, content string) bool {
	return c.TrySteerActiveRoleForTask(ctx, projectID, roleID, "", content)
}

func (c *Coordinator) NotifySendIntent(ctx context.Context, runID, preview string) {
	if c == nil || c.sendIntents == nil || strings.TrimSpace(runID) == "" {
		return
	}
	if _, ok := DetectSendIntentCommand(preview); !ok {
		return
	}
	handle := c.getActiveRun(runID)
	if handle == nil {
		return
	}
	c.sendIntents.MarkTyping(ctx, runID, handle.gatewayID, handle.chatID, handle.sourceMsgID)
}

func (c *Coordinator) effectiveRecyclePolicy() SessionRecyclePolicy {
	p := c.cfg.RecyclePolicy
	if p.MaxTurns <= 0 && p.MaxAge <= 0 && p.MaxContextPct <= 0 && p.ColdCacheGap <= 0 && p.ColdMinTokens <= 0 {
		return DefaultSessionRecyclePolicy()
	}
	return p
}

func (c *Coordinator) effectiveIdleGapBriefing() time.Duration {
	if c.cfg.IdleGapBriefing <= 0 {
		return 15 * time.Minute
	}
	return c.cfg.IdleGapBriefing
}

func (c *Coordinator) resolveStateDir() string {
	stateDir := strings.TrimSpace(c.cfg.StateDir)
	if stateDir == "" && c.workspaces != nil {
		stateDir = strings.TrimSpace(c.workspaces.StateDir())
	}
	return stateDir
}

func (c *Coordinator) projectRoleTeamHomeDir(projectID, roleID string) string {
	stateDir := c.resolveStateDir()
	if stateDir == "" || strings.TrimSpace(roleID) == "" {
		return ""
	}
	return ProjectRoleHomeDir(stateDir, projectID, roleID)
}

func (c *Coordinator) releaseWarmRole(projectID, roleID string) {
	if c == nil || c.runtime == nil {
		return
	}
	if ctrl, ok := c.runtime.(WarmCarrierController); ok {
		ctrl.ReleaseWarmRole(projectID, roleID)
	}
}

func (c *Coordinator) releaseAllWarm() {
	if c == nil || c.runtime == nil {
		return
	}
	if ctrl, ok := c.runtime.(WarmCarrierController); ok {
		ctrl.ReleaseAllWarm()
	}
}

func (c *Coordinator) findAntiSilenceReplyTarget(taskPtr *Task) string {
	if taskPtr != nil && taskPtr.TaskNumber > 0 {
		return fmt.Sprintf("#group:#%d", taskPtr.TaskNumber)
	}
	return "#group"
}

func (c *Coordinator) handleRunGuardOutcome(ctx context.Context, run AgentRun, out RunGuardOutcome) {
	if c == nil || c.store == nil {
		return
	}
	if out.NeedAntiSilenceNudge {
		target := strings.TrimSpace(out.ReplyTarget)
		if target == "" {
			target = "#group"
		}
		_, _, err := c.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     fmt.Sprintf("antisilence:%s:%s", run.ProjectID, run.ID),
			ProjectID:    run.ProjectID,
			TaskID:       run.TaskID,
			TargetRoleID: run.RoleID,
			FromActor:    "system:anti-silence",
			SourceMsgID:  out.SourceMsgID,
			Content: fmt.Sprintf(
				"你刚才收到人类消息（msg_id=%s），但本轮结束后未调用 `teamctl msg send` 或任何写操作向群聊/提问者回复。请立即使用 `teamctl msg send --to %s --text \"...\"` 给出明确答复或进展同步，禁止只输出内部思考后静默结束。",
				firstNonEmpty(out.SourceMsgID, run.ID),
				target,
			),
		})
		if err == nil {
			c.Wake()
		}
		return
	}

	if out.NeedConfirmCardNudge {
		hasBlockingDecision := false
		if decisions, dErr := c.store.ListPendingDecisions(ctx, run.ProjectID); dErr == nil {
			for _, d := range decisions {
				if d.DecisionKind != "artifact_review" {
					hasBlockingDecision = true
					break
				}
			}
		}
		if !hasBlockingDecision {
			_, inserted, err := c.store.EnqueueInbox(ctx, InboxMessage{
				DedupKey:     fmt.Sprintf("confirm-card-nudge:%s:%s", run.ProjectID, run.ID),
				ProjectID:    run.ProjectID,
				TaskID:       "",
				TargetRoleID: run.RoleID,
				FromActor:    "system:decision-guard",
				SourceMsgID:  out.SourceMsgID,
				Content:      "【系统提醒：请补发交互决策卡】你上一条发往主群的消息包含待人类拍板/确认/回复的内容，但未调用 `teamctl decision ask`，手机端不会出现交互确认卡片与补充意见框。请立刻调用 `teamctl decision ask --question \"...\" --context \"...\" --option \"...\"` 发出决策卡（若有多个关联问题可汇总在一个关键决策或分卡说明），发出后立即结束本轮等待人类回应。",
			})
			if err == nil && inserted {
				c.Wake()
			}
		}
	}

	if strings.TrimSpace(out.FallbackRelayText) != "" {
		c.postGuardTeamNotice(ctx, run.ProjectID, run.RoleID, run.TaskID, out.ReplyTarget, out.FallbackRelayText)
	}

	if out.ParkedNow && c.outbox != nil {
		roleName := run.RoleID
		if role, err := c.store.GetRole(ctx, run.RoleID); err == nil && strings.TrimSpace(role.Name) != "" {
			roleName = role.Name
		}
		notice := fmt.Sprintf("⚠️ 角色 %s 连续 %d 轮未产生对外进展或任务变更，已暂停自动唤醒；请发送 `/resume` 或 `@%s` 恢复。", roleName, out.NoProgressStreak, roleName)
		c.postGuardFeishuNotice(ctx, run.ProjectID, run.RoleID, notice, true)
	}
}

func (c *Coordinator) postGuardTeamNotice(ctx context.Context, projectID, roleID, taskID, rawTarget, text string) {
	text = strings.TrimSpace(text)
	if text == "" || c.store == nil {
		return
	}
	project, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		return
	}
	role, err := c.store.GetRole(ctx, roleID)
	if err != nil {
		return
	}
	if strings.TrimSpace(role.GatewayID) == "" {
		return
	}
	if strings.TrimSpace(rawTarget) == "" {
		rawTarget = "#group"
	}
	var taskPtr *Task
	if taskID != "" {
		if t, tErr := c.store.GetTask(ctx, taskID); tErr == nil {
			taskPtr = &t
		}
	}
	ref, rErr := ResolveTargetRef(ctx, c.store, projectID, rawTarget, "", taskPtr)
	if rErr != nil {
		ref = TargetRef{Kind: TargetGroup, Canonical: "#group"}
	}
	saved, _, aErr := c.store.AppendMessage(ctx, TeamMessage{
		ProjectID:  projectID,
		Target:     ref.Canonical,
		SenderType: "agent",
		SenderID:   role.ID,
		SenderName: role.Name,
		Kind:       "chat",
		Body:       text,
		TaskID:     taskID,
	})
	if aErr == nil && c.ledger != nil {
		scopeTaskID := ""
		if role.EffectiveMaxConcurrency() > 1 && strings.TrimSpace(taskID) != "" {
			scopeTaskID = strings.TrimSpace(taskID)
		}
		c.ledger.RecordSeenForScope(projectID, role.ID, scopeTaskID, ref.Canonical, saved.Seq)
	}
	if c.outbox == nil || strings.TrimSpace(project.ChatID) == "" {
		return
	}
	threadID := ""
	if ref.Kind == TargetWorkroom {
		threadID = strings.TrimSpace(ref.WorkroomCardID)
		if threadID == "" {
			threadID = strings.TrimSpace(ref.ThreadRootMsgID)
		}
	}
	payloadBytes, _ := json.Marshal(map[string]any{
		"text":      text,
		"roleId":    role.ID,
		"taskId":    taskID,
		"target":    ref.Canonical,
		"teamMsgId": saved.ID,
	})
	if _, err := c.store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID:   role.GatewayID,
		ChatID:      project.ChatID,
		ThreadID:    threadID,
		MsgKind:     OutboxKindText,
		PayloadJSON: string(payloadBytes),
	}); err == nil {
		c.outbox.Wake()
	}
}

func (c *Coordinator) postGuardFeishuNotice(ctx context.Context, projectID, preferredRoleID, text string, mentionOwner bool) {
	if c == nil || c.store == nil || c.outbox == nil || strings.TrimSpace(text) == "" {
		return
	}
	project, err := c.store.GetProject(ctx, projectID)
	if err != nil || strings.TrimSpace(project.ChatID) == "" {
		return
	}
	gwID := ""
	if preferredRoleID != "" {
		if role, rErr := c.store.GetRole(ctx, preferredRoleID); rErr == nil {
			gwID = strings.TrimSpace(role.GatewayID)
		}
	}
	if gwID == "" {
		if leader, ok := c.resolveProjectLeader(ctx, projectID); ok {
			gwID = strings.TrimSpace(leader.GatewayID)
		}
	}
	if gwID == "" {
		return
	}
	payloadMap := map[string]any{
		"text": text,
	}
	if mentionOwner && strings.HasPrefix(strings.TrimSpace(project.OwnerOpenID), "ou_") {
		payloadMap["mentionOpenId"] = strings.TrimSpace(project.OwnerOpenID)
	}
	payloadBytes, _ := json.Marshal(payloadMap)
	if _, err := c.store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID:   gwID,
		ChatID:      project.ChatID,
		MsgKind:     OutboxKindText,
		PayloadJSON: string(payloadBytes),
	}); err == nil {
		c.outbox.Wake()
	}
}

func (c *Coordinator) checkStalledWork(ctx context.Context) {
	if c == nil || c.store == nil || c.guards == nil {
		return
	}
	interval := 15 * time.Second
	for _, d := range []time.Duration{
		c.cfg.Guards.StallThreshold,
		c.cfg.LiveStall.StdinStallTimeout,
		c.cfg.LiveStall.NonStdinStallTimeout,
		c.cfg.Cleaner.CheckInterval,
	} {
		if d > 0 && d/2 < interval {
			interval = d / 2
		}
	}
	if interval < 20*time.Millisecond {
		interval = 20 * time.Millisecond
	}
	now := c.cfg.Now().UTC()
	c.mu.Lock()
	if !c.lastStallCheck.IsZero() && now.Sub(c.lastStallCheck) < interval {
		c.mu.Unlock()
		return
	}
	c.lastStallCheck = now
	c.mu.Unlock()

	c.refreshActiveProjectStatusCards()
	c.checkLiveStalledRuns(ctx, now)
	c.checkIdleMemoryCleanup(ctx, now)
	c.checkCompletedWorktreeGC(ctx, now)
	c.checkStaleLeaderEscalations(ctx, now)

	actions := c.guards.EvaluateStalledTask(ctx, c.store, now)
	for _, act := range actions {
		c.mu.Lock()
		c.stallSeq++
		seq := c.stallSeq
		c.mu.Unlock()
		if act.EscalateMax {
			notice := fmt.Sprintf("⚠️ 任务 #%d（%s）长时间处于 %s 状态且自动恢复已达上限（%d 次），请 Leader 或人类介入检查。", act.Task.TaskNumber, act.Task.Title, act.Task.Status, c.guards.cfg.MaxStallRestarts)
			c.postGuardFeishuNotice(ctx, act.ProjectID, act.RoleID, notice, true)
			if leader, ok := c.resolveProjectLeader(ctx, act.ProjectID); ok && leader.ID != "" && leader.ID != act.RoleID {
				_, _, _ = c.store.EnqueueInbox(ctx, InboxMessage{
					DedupKey:     fmt.Sprintf("stall-esc:%s:%d", act.Task.ID, seq),
					ProjectID:    act.ProjectID,
					TaskID:       act.Task.ID,
					TargetRoleID: leader.ID,
					FromActor:    "system:stall-guard",
					Content:      notice,
				})
				c.Wake()
			}
			continue
		}
		if c.crashBreaker != nil {
			if blocked, _ := c.crashBreaker.IsBlockedAt(act.ProjectID, act.RoleID, now); blocked {
				continue
			}
		}
		if c.store.CountPendingInboxForRole(ctx, act.ProjectID, act.RoleID) > 0 {
			continue
		}
		wakeText := fmt.Sprintf(
			"系统检测到你负责的任务 #%d（%s）长时间未更新且当前无活跃运行实例。请检查进度，并通过 `teamctl task update` 或 `teamctl msg send` 汇报状态、产出或阻塞原因。",
			act.Task.TaskNumber,
			act.Task.Title,
		)
		if act.Task.Status == TaskReview {
			wakeText = fmt.Sprintf(
				"系统检测到任务 #%d（%s）长时间停留在 review 状态且当前无活跃运行实例。请尽快完成验收并通过 `teamctl task update` / `teamctl task assign` 推进流转。",
				act.Task.TaskNumber,
				act.Task.Title,
			)
		} else if act.Task.Status == TaskPending {
			wakeText = fmt.Sprintf(
				"系统检测到任务 #%d（%s）长时间处于无有效负责人或待认领（pending）状态。请 Leader 尽快通过 `teamctl task assign` 重新派单或推进处理。",
				act.Task.TaskNumber,
				act.Task.Title,
			)
		}
		_, _, err := c.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     fmt.Sprintf("stall-wake:%s:%d", act.Task.ID, seq),
			ProjectID:    act.ProjectID,
			TaskID:       act.Task.ID,
			TargetRoleID: act.RoleID,
			FromActor:    "system:stall-guard",
			Content:      wakeText,
		})
		if err == nil {
			c.Wake()
		}
	}
}

func (c *Coordinator) checkLiveStalledRuns(ctx context.Context, now time.Time) {
	if c == nil || c.store == nil || c.liveStall == nil {
		return
	}
	type candidate struct {
		handle           *activeRunHandle
		run              AgentRun
		backend          agentproto.Backend
		turnInProgress   bool
		outstandingTools int
		staleFor         time.Duration
		recovering       bool
	}
	c.mu.Lock()
	candidates := make([]candidate, 0, len(c.activeRuns))
	for _, h := range c.activeRuns {
		if h == nil {
			continue
		}
		lastEv := h.lastEventAt
		if lastEv.IsZero() {
			lastEv = h.startedAt
		}
		candidates = append(candidates, candidate{
			handle:           h,
			run:              h.run,
			backend:          h.backend,
			turnInProgress:   h.run.Status == RunRunning || strings.TrimSpace(h.run.NativeTurnID) != "",
			outstandingTools: len(h.openTools),
			staleFor:         now.Sub(lastEv),
			recovering:       h.recovering,
		})
	}
	c.mu.Unlock()

	for _, cand := range candidates {
		pending := c.store.CountPendingInboxForRole(ctx, cand.run.ProjectID, cand.run.RoleID)
		verdict := EvaluateLiveStalledRun(LiveStallFacts{
			Backend:           cand.backend,
			TurnInProgress:    cand.turnInProgress,
			PendingInboxCount: pending,
			OutstandingTools:  cand.outstandingTools,
			StaleFor:          cand.staleFor,
			RecoveryUnderway:  cand.recovering,
		}, c.cfg.LiveStall)
		if !verdict.Broken {
			continue
		}
		allowed, escalateOnce := c.liveStall.RecordRestart(cand.run.ProjectID, cand.run.RoleID, c.cfg.LiveStall.MaxRestarts)
		if !allowed {
			if escalateOnce {
				roleName := cand.run.RoleID
				if role, rErr := c.store.GetRole(ctx, cand.run.RoleID); rErr == nil && strings.TrimSpace(role.Name) != "" {
					roleName = role.Name
				}
				notice := fmt.Sprintf("⚠️ 角色 %s 在仍有 %d 条待处理消息的情况下执行卡死（连续自动重启已达上限），请 Leader 或人类介入检查。", roleName, pending)
				c.postGuardFeishuNotice(ctx, cand.run.ProjectID, cand.run.RoleID, notice, true)
				if leader, ok := c.resolveProjectLeader(ctx, cand.run.ProjectID); ok && leader.ID != "" && leader.ID != cand.run.RoleID {
					c.mu.Lock()
					c.stallSeq++
					seq := c.stallSeq
					c.mu.Unlock()
					_, _, _ = c.store.EnqueueInbox(ctx, InboxMessage{
						DedupKey:     fmt.Sprintf("live-stall-esc:%s:%d", cand.run.ID, seq),
						ProjectID:    cand.run.ProjectID,
						TaskID:       "",
						TargetRoleID: leader.ID,
						FromActor:    "system:stall-guard",
						Content:      notice,
					})
					c.Wake()
				}
			}
			continue
		}
		c.mu.Lock()
		if cand.handle.recovering || c.activeRuns[cand.run.ID] != cand.handle {
			c.mu.Unlock()
			continue
		}
		cand.handle.recovering = true
		c.mu.Unlock()

		runCopy := cand.run
		go func() {
			c.stopRun(context.Background(), runCopy, RunFailed, "stalled_with_work", true)
			c.Wake()
		}()
	}
}

func (c *Coordinator) resolveProjectLeader(ctx context.Context, projectID string) (Role, bool) {
	if c == nil || c.store == nil {
		return Role{}, false
	}
	if proj, err := c.store.GetProject(ctx, projectID); err == nil && strings.TrimSpace(proj.LeaderRoleID) != "" {
		if leader, lErr := c.store.GetRole(ctx, proj.LeaderRoleID); lErr == nil {
			return leader, true
		}
	}
	if leader, err := c.store.FindDefaultLeaderRole(ctx); err == nil {
		return leader, true
	}
	return Role{}, false
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

const workspaceUnavailableNoticeCooldown = 30 * time.Second

func (c *Coordinator) ClearWorkspaceUnavailableNotice(projectID string) {
	projectID = strings.TrimSpace(projectID)
	if c == nil || projectID == "" {
		return
	}
	c.mu.Lock()
	delete(c.workspaceNoticeAt, projectID)
	c.mu.Unlock()
}

func (c *Coordinator) postWorkspaceUnavailableNotice(ctx context.Context, project Project, roleID string, cause error) {
	if c == nil || strings.TrimSpace(project.ID) == "" || cause == nil {
		return
	}
	now := c.cfg.Now().UTC()
	c.mu.Lock()
	if c.workspaceNoticeAt == nil {
		c.workspaceNoticeAt = map[string]time.Time{}
	}
	if last, ok := c.workspaceNoticeAt[project.ID]; ok && now.Sub(last) < workspaceUnavailableNoticeCooldown {
		c.mu.Unlock()
		return
	}
	c.workspaceNoticeAt[project.ID] = now
	c.mu.Unlock()
	notice := fmt.Sprintf("⚠️ 项目绑定的工作目录已不可用（%v），当前消息无法派发。请恢复该目录，或发送 `/workspace <新目录路径>` 重新绑定后重试。", cause)
	c.postGuardFeishuNotice(ctx, project.ID, roleID, notice, true)
}

func (c *Coordinator) refreshActiveProjectStatusCards() {
	if c == nil || c.statusCard == nil {
		return
	}
	c.mu.Lock()
	if len(c.activeRuns) == 0 {
		c.mu.Unlock()
		return
	}
	seen := make(map[string]struct{}, len(c.activeRuns))
	for _, h := range c.activeRuns {
		if h != nil && strings.TrimSpace(h.run.ProjectID) != "" {
			seen[strings.TrimSpace(h.run.ProjectID)] = struct{}{}
		}
	}
	c.mu.Unlock()
	for projectID := range seen {
		c.NotifyStatusCard(projectID, false)
	}
}

func (c *Coordinator) postCrashBreakerNotice(ctx context.Context, projectID, roleID, reason string) {
	if c == nil {
		return
	}
	roleName := roleID
	if c.store != nil {
		if role, err := c.store.GetRole(ctx, roleID); err == nil && strings.TrimSpace(role.Name) != "" {
			roleName = role.Name
		}
	}
	notice := fmt.Sprintf("⛔ 角色 %s 连续启动失败或短时异常退出（%s），已触发熔断停止自动重试；排查修复后请发送 `/resume` 或 `@%s` 恢复。", roleName, reason, roleName)
	c.postGuardFeishuNotice(ctx, projectID, roleID, notice, true)
	if leader, ok := c.resolveProjectLeader(ctx, projectID); ok && leader.ID != "" && leader.ID != roleID && c.store != nil {
		now := c.cfg.Now().UTC()
		if c.crashBreaker != nil {
			if blocked, _ := c.crashBreaker.IsBlockedAt(projectID, leader.ID, now); blocked {
				return
			}
		}
		c.mu.Lock()
		c.stallSeq++
		seq := c.stallSeq
		c.mu.Unlock()
		_, _, err := c.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     fmt.Sprintf("crash-breaker:%s:%s:%d", projectID, roleID, seq),
			ProjectID:    projectID,
			TargetRoleID: leader.ID,
			FromActor:    "system:crash-breaker",
			Content:      notice + "\n请评估是否改派其他可用角色、调整任务或向人类说明阻塞原因。",
		})
		if err == nil {
			c.Wake()
		}
	}
}

func (c *Coordinator) checkDueReminders(ctx context.Context) {
	if c == nil || c.reminders == nil || c.store == nil {
		return
	}
	due := c.reminders.PopDue(c.cfg.Now().UTC())
	for _, item := range due {
		rem := item.Reminder
		if member, err := c.store.GetProjectMember(ctx, rem.ProjectID, rem.RoleID); err != nil || member.Status != MemberActive {
			continue
		}
		taskID := strings.TrimSpace(rem.TaskID)
		if taskID == "" && strings.HasPrefix(rem.Target, "#group:#") {
			if t, tErr := c.store.GetTaskByRef(ctx, rem.ProjectID, rem.Target); tErr == nil {
				taskID = t.ID
			}
		}
		if taskID != "" {
			task, tErr := c.store.GetTask(ctx, taskID)
			if tErr != nil || IsTerminalTaskStatus(task.Status) {
				_, _ = c.reminders.Cancel(rem.ID, rem.ProjectID, rem.RoleID, true)
				continue
			}
		}
		taskID = resolveInboxTaskBinding(ctx, c.store, rem.ProjectID, rem.RoleID, taskID)
		_, inserted, enqErr := c.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     fmt.Sprintf("reminder:%s:%d", rem.ID, item.FireSeq),
			ProjectID:    rem.ProjectID,
			TaskID:       taskID,
			TargetRoleID: rem.RoleID,
			FromActor:    "system:reminder",
			Content: fmt.Sprintf(
				"[定时提醒 #%d | target=%s | reminder=%s]\n%s",
				item.FireSeq,
				firstNonEmpty(rem.Target, "#group"),
				rem.ID,
				rem.Message,
			),
		})
		if enqErr == nil && inserted {
			c.Wake()
		}
	}
}

func (c *Coordinator) checkIdleMemoryCleanup(ctx context.Context, now time.Time) {
	if c == nil || c.cleaner == nil || c.store == nil {
		return
	}
	stateDir := c.resolveStateDir()
	if stateDir == "" {
		return
	}
	c.mu.Lock()
	activeRoles := make(map[string]bool, len(c.activeRuns))
	for _, h := range c.activeRuns {
		if h != nil {
			activeRoles[ledgerRoleKey(h.run.ProjectID, h.run.RoleID)] = true
		}
	}
	c.mu.Unlock()

	targets := c.cleaner.Evaluate(ctx, c.store, stateDir, activeRoles, nil, now)
	for _, target := range targets {
		content := fmt.Sprintf(
			"[系统例行维护 | MEMORY.md 索引瘦身] 当前你的 `<CODEX_REMOTE_TEAM_HOME>/MEMORY.md`（%d 行 / %d 字节）已超过启动注入上限（%d 行 / %d 字节）。请趁空闲把细节与历史记录归档到 `notes/<topic>.md`，保持 `MEMORY.md` 精简为高层索引。",
			target.Lines, target.Bytes, MaxMemoryIndexLines, MaxMemoryIndexBytes,
		)
		_, inserted, err := c.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     fmt.Sprintf("cleaner:%s:%s:%d", target.ProjectID, target.RoleID, now.Unix()),
			ProjectID:    target.ProjectID,
			TargetRoleID: target.RoleID,
			FromActor:    "system:cleaner",
			Content:      content,
		})
		if err == nil && inserted {
			c.Wake()
		}
	}
}

func (c *Coordinator) handleRunTimeoutRecovery(ctx context.Context, run AgentRun) {
	if c == nil || c.store == nil || run.ProjectID == "" || run.ID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	proj, err := c.store.GetProject(ctx, run.ProjectID)
	if err != nil || proj.Status == ProjectPaused {
		return
	}
	leader, hasLeader := c.resolveProjectLeader(ctx, run.ProjectID)
	isLeaderRun := (hasLeader && leader.ID == run.RoleID) || proj.LeaderRoleID == run.RoleID
	if !isLeaderRun {
		if role, rErr := c.store.GetRole(ctx, run.RoleID); rErr == nil && role.IsLeader {
			isLeaderRun = true
		}
	}
	if isLeaderRun {
		c.postGuardFeishuNotice(ctx, run.ProjectID, run.RoleID, "⏱ 负责人本轮运行超过 30 分钟已被自动中断，正在自动续接检查进度与收口…", false)
		leaderRecoverTaskID := resolveInboxTaskBinding(ctx, c.store, run.ProjectID, run.RoleID, run.TaskID)
		_, inserted, enqErr := c.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     "run-timeout-recover:" + run.ID,
			ProjectID:    run.ProjectID,
			TaskID:       leaderRecoverTaskID,
			TargetRoleID: run.RoleID,
			FromActor:    "system:timeout-guard",
			Content: "你的上一轮运行因超过 30 分钟被系统自动中断（为防止长时间死等造成“断线感”）。请立即执行 `teamctl task list` 检查项目状态：\n" +
				"- 若全部任务已进入终态（done），请立刻汇总结果，用 `teamctl msg send --to #group --card --title \"✅ <标题>\" --subtitle \"<一句话结论>\" --theme success --mention-owner` 在主群最底部向人类发出最终总结卡片后结束本轮；\n" +
				"- 若仍有同事在执行，如有必要简单同步一句话即可**立刻退出本轮**，交给系统在同事交工后再自动唤醒你（严禁 sleep 或原地等待）。",
		})
		if enqErr == nil && inserted {
			c.Wake()
		}
		return
	}
	if hasLeader && leader.ID != "" {
		roleName := run.RoleID
		if role, rErr := c.store.GetRole(ctx, run.RoleID); rErr == nil && strings.TrimSpace(role.Name) != "" {
			roleName = role.Name
		}
		taskHint := ""
		if run.TaskID != "" {
			if t, tErr := c.store.GetTask(ctx, run.TaskID); tErr == nil && t.TaskNumber > 0 {
				taskHint = fmt.Sprintf("（任务 #%d %s）", t.TaskNumber, t.Title)
			}
		}
		_, inserted, enqErr := c.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     "member-timeout:" + run.ID,
			ProjectID:    run.ProjectID,
			TaskID:       "",
			TargetRoleID: leader.ID,
			FromActor:    "system:timeout-guard",
			Content:      fmt.Sprintf("[超时告警] 成员 %s 执行轮次%s已运行满 30 分钟被系统强制中止，请检查其进展、催办或改派，并适时向人类汇报情况。", roleName, taskHint),
		})
		if enqErr == nil && inserted {
			c.Wake()
		}
	}
}

func (c *Coordinator) maybeNudgeLeaderFinalSummary(ctx context.Context, run AgentRun, _ time.Time) {
	if c == nil || c.store == nil || run.ProjectID == "" || run.RoleID == "" {
		return
	}
	proj, err := c.store.GetProject(ctx, run.ProjectID)
	if err != nil || proj.Status == ProjectPaused || strings.TrimSpace(proj.ChatID) == "" {
		return
	}
	isLeader := proj.LeaderRoleID == run.RoleID
	if !isLeader {
		if role, rErr := c.store.GetRole(ctx, run.RoleID); rErr == nil && role.IsLeader {
			isLeader = true
		}
	}
	if !isLeader {
		return
	}
	if c.store.CountPendingInboxForRole(ctx, run.ProjectID, run.RoleID) > 0 {
		return
	}
	tasks, err := c.store.ListTasks(ctx, run.ProjectID)
	if err != nil || len(tasks) == 0 {
		return
	}
	doneCount := 0
	var latestTaskUpdatedAt time.Time
	for _, t := range tasks {
		if !IsTerminalTaskStatus(t.Status) {
			return
		}
		if t.Status == TaskDone {
			doneCount++
		}
		if t.UpdatedAt.After(latestTaskUpdatedAt) {
			latestTaskUpdatedAt = t.UpdatedAt
		}
	}
	if doneCount == 0 || latestTaskUpdatedAt.IsZero() {
		return
	}
	if decisions, dErr := c.store.ListPendingDecisions(ctx, run.ProjectID); dErr == nil {
		for _, d := range decisions {
			if d.DecisionKind != "artifact_review" {
				return
			}
		}
	}
	msgs, mErr := c.store.ListMessages(ctx, ListMessagesQuery{
		ProjectID: run.ProjectID,
		Target:    "#group",
		Limit:     30,
		Latest:    true,
	})
	if mErr != nil {
		return
	}
	var latestHumanAt time.Time
	hasLeaderSummary := false
	cutoff := latestTaskUpdatedAt.Add(-2 * time.Second)
	for _, m := range msgs {
		if m.SenderType == "human" && m.CreatedAt.After(latestHumanAt) {
			latestHumanAt = m.CreatedAt
		}
		if m.SenderType == "agent" && m.SenderID == run.RoleID && !m.CreatedAt.Before(cutoff) {
			hasLeaderSummary = true
		}
	}
	if hasLeaderSummary {
		return
	}
	if !latestHumanAt.IsZero() && latestHumanAt.After(latestTaskUpdatedAt) {
		return
	}
	_, _, _ = c.store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     fmt.Sprintf("final-summary:%s:%s", run.ProjectID, formatTime(latestTaskUpdatedAt)),
		ProjectID:    run.ProjectID,
		TargetRoleID: run.RoleID,
		FromActor:    "system:closure-guard",
		Content: "【终局总结卡片收口提醒】检测到本项目所有任务均已结束（done），但主群 `#group` 最底部尚无你发出的最终总结。\n" +
			"请立即调用 `teamctl task list` 核对验收结果，并使用：\n" +
			"`teamctl msg send --to #group --card --title \"✅ <一句话总标题>\" --subtitle \"<关键结果>\" --theme success --mention-owner [--image <验收通过最终截图>] [--file <最终成品>]`\n" +
			"在主群最底部向人类发出最终总结卡片后结束本轮。",
	})
}
