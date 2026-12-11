package team

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	defaultRunStallTimeout     = 15 * time.Minute
	defaultStallPollInterval   = 15 * time.Second
	defaultSteerConsumeTimeout = 3 * time.Minute
	defaultSteerDebounceWindow = 3 * time.Second
)

// RecordRunBinding persists discovered native thread/turn IDs as soon as the
// backend reports them so mid-turn timeouts, stalls, or restarts keep session state.
func (c *Coordinator) RecordRunBinding(ctx context.Context, runID, sessionID, turnID string) {
	if c == nil {
		return
	}
	runID = strings.TrimSpace(runID)
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if runID == "" || (sessionID == "" && turnID == "") {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := c.cfg.Now().UTC()
	var (
		run            AgentRun
		backend        string
		taskIsolated   bool
		wsIdentity     string
		teamHomeDir    string
		standingDigest StandingPromptDigest
		saveSession    bool
	)
	c.mu.Lock()
	handle := c.activeRuns[runID]
	var boundTurn bool
	if handle != nil && !handle.finalized {
		handle.lastEventAt = now
		handle.stalledWarn = false
		if sessionID != "" && strings.TrimSpace(handle.run.NativeSessionID) != sessionID {
			handle.run.NativeSessionID = sessionID
			saveSession = true
		}
		if turnID != "" && !strings.HasPrefix(turnID, "tcmd_") {
			handle.run.NativeTurnID = turnID
			if handle.run.Status == RunStarting {
				handle.run.Status = RunRunning
			}
			boundTurn = true
		}
		run = handle.run
		backend = string(handle.backend)
		taskIsolated = handle.taskIsolated
		wsIdentity = handle.workspaceIdentity
		teamHomeDir = handle.teamHomeDir
		standingDigest = handle.standingDigest
	}
	c.mu.Unlock()
	if handle == nil {
		return
	}
	if c.store != nil {
		_ = c.store.UpdateRunRuntimeBinding(ctx, runID, sessionID, turnID)
		if saveSession {
			_ = c.store.RecordInterruptedRunSession(ctx, run, backend, taskIsolated, sessionID, now, wsIdentity)
		}
	}
	if saveSession && teamHomeDir != "" && standingDigest.FullHash != "" && strings.TrimSpace(sessionID) != "" {
		CommitStandingPromptDigest(teamHomeDir, sessionID, standingDigest, now)
	}
	if boundTurn && c.steerSched != nil {
		c.steerSched.flushHeldForStartup(run.ProjectID, run.RoleID, run.TaskID)
	}
}

func (c *Coordinator) watchRunProgress(runCtx context.Context, handle *activeRunHandle) {
	if c == nil || handle == nil {
		return
	}
	poll := c.effectiveRunWatchInterval()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()

	for {
		select {
		case <-runCtx.Done():
			return
		case <-ticker.C:
			if c.evaluateRunWatchTick(handle) {
				return
			}
		}
	}
}

func (c *Coordinator) effectiveRunWatchInterval() time.Duration {
	poll := c.cfg.StallPollInterval
	if poll <= 0 {
		poll = defaultStallPollInterval
	}
	if c.cfg.RunTimeout > 0 && c.cfg.RunTimeout/2 < poll {
		poll = c.cfg.RunTimeout / 2
	}
	if c.cfg.StallTimeout > 0 && c.cfg.StallTimeout/4 < poll {
		poll = c.cfg.StallTimeout / 4
	}
	if c.cfg.SteerConsumeTimeout > 0 && c.cfg.SteerConsumeTimeout/2 < poll {
		poll = c.cfg.SteerConsumeTimeout / 2
	}
	if poll < 10*time.Millisecond {
		poll = 10 * time.Millisecond
	}
	return poll
}

func (c *Coordinator) evaluateRunWatchTick(handle *activeRunHandle) bool {
	now := c.cfg.Now().UTC()
	var (
		projectID       string
		roleID          string
		taskID          string
		runCopy         AgentRun
		startedAt       time.Time
		lastEventAt     time.Time
		compacting      bool
		stalledWarn     bool
		openToolsCount  int
		lastSteerSentAt time.Time
		steerConsumedAt time.Time
		pendingSteerTxt string
		steerRetryCount int
	)

	c.mu.Lock()
	if handle == nil || handle.stopped || handle.finalized {
		c.mu.Unlock()
		return true
	}
	runCopy = handle.run
	projectID = runCopy.ProjectID
	roleID = runCopy.RoleID
	taskID = runCopy.TaskID
	startedAt = handle.startedAt
	lastEventAt = handle.lastEventAt
	compacting = handle.compacting
	stalledWarn = handle.stalledWarn
	openToolsCount = len(handle.openTools)
	lastSteerSentAt = handle.lastSteerSentAt
	steerConsumedAt = handle.steerConsumedAt
	pendingSteerTxt = handle.pendingSteerText
	steerRetryCount = handle.steerRetryCount
	c.mu.Unlock()

	if c.cfg.RunTimeout > 0 && !startedAt.IsZero() && now.Sub(startedAt) >= c.cfg.RunTimeout {
		c.stopRun(context.Background(), runCopy, RunFailed, "run_timeout", false)
		c.handleRunTimeoutRecovery(context.Background(), runCopy)
		return true
	}

	if compacting {
		return false
	}

	if c.cfg.StallTimeout > 0 && openToolsCount == 0 && !lastEventAt.IsZero() {
		silentFor := now.Sub(lastEventAt)
		if silentFor >= c.cfg.StallTimeout {
			c.stopRun(context.Background(), runCopy, RunFailed, "run_stalled", false)
			c.handleRunStallRecovery(context.Background(), runCopy, fmt.Sprintf("超过 %s 无任何新进展事件且无活跃工具运行，疑似进程卡死或挂起", formatCompactDuration(c.cfg.StallTimeout)))
			return true
		}
		if silentFor >= c.cfg.StallTimeout/2 && !stalledWarn {
			c.mu.Lock()
			if handle != nil && !handle.stopped && !handle.finalized && !handle.stalledWarn {
				handle.stalledWarn = true
			}
			c.mu.Unlock()
			c.NotifyStatusCard(projectID, false)
		}
	}

	if c.cfg.SteerConsumeTimeout > 0 && openToolsCount == 0 && !lastSteerSentAt.IsZero() && steerConsumedAt.Before(lastSteerSentAt) {
		if now.Sub(lastSteerSentAt) >= c.cfg.SteerConsumeTimeout && steerRetryCount == 0 && strings.TrimSpace(pendingSteerTxt) != "" {
			c.mu.Lock()
			if handle != nil && !handle.stopped && !handle.finalized && handle.steerRetryCount == 0 {
				handle.steerRetryCount = 1
				handle.lastSteerSentAt = now
			}
			c.mu.Unlock()
			_, _ = c.dispatchSteerNow(context.Background(), projectID, roleID, taskID, pendingSteerTxt)
			c.NotifyStatusCard(projectID, false)
		}
	}
	return false
}

func (c *Coordinator) handleRunStallRecovery(ctx context.Context, run AgentRun, stallReason string) {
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
		c.postGuardFeishuNotice(ctx, run.ProjectID, run.RoleID, fmt.Sprintf("🟡 负责人执行疑似卡死（%s），已保留原会话并尝试自动恢复…", stallReason), false)
		leaderRecoverTaskID := resolveInboxTaskBinding(ctx, c.store, run.ProjectID, run.RoleID, run.TaskID)
		_, inserted, enqErr := c.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     "run-stall-recover:" + run.ID,
			ProjectID:    run.ProjectID,
			TaskID:       leaderRecoverTaskID,
			TargetRoleID: run.RoleID,
			FromActor:    "system:stall-guard",
			Content: fmt.Sprintf("你的上一轮运行因停滞（%s）被安全中止，原会话已保留。\n"+
				"请先执行 `teamctl task list` 与 `teamctl inbox check` 查看现场；如需介入直接动手破局或改派，严禁原地空等。", stallReason),
		})
		if enqErr == nil && inserted {
			c.Wake()
		}
		return
	}

	// Non-leader worker stalled: mark active task failed (reopenable by Leader)
	// and never requeue worker inbox immediately so Leader won't race against an auto-relaunched stale run.
	taskHint := ""
	if run.TaskID != "" {
		if t, tErr := c.store.GetTask(ctx, run.TaskID); tErr == nil {
			if t.TaskNumber > 0 {
				taskHint = fmt.Sprintf("（任务 #%d %s）", t.TaskNumber, t.Title)
			}
			if !IsTerminalTaskStatus(t.Status) && t.Status != TaskFailed {
				_, _ = c.store.UpdateTaskStatus(ctx, t.ID, TaskFailed, fmt.Sprintf("执行停滞已安全中止并保留会话：%s", stallReason))
			}
		}
	}
	roleName := run.RoleID
	if role, rErr := c.store.GetRole(ctx, run.RoleID); rErr == nil && strings.TrimSpace(role.Name) != "" {
		roleName = role.Name
	}
	if hasLeader && leader.ID != "" {
		_, inserted, enqErr := c.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     "member-stall:" + run.ID,
			ProjectID:    run.ProjectID,
			TaskID:       "",
			TargetRoleID: leader.ID,
			FromActor:    "system:stall-guard",
			Content: fmt.Sprintf("[成员执行停滞干预]%s %s 已中止并保留原生会话（原因：%s）。\n"+
				"系统已暂停自动重跑，避免与你产生竞态。请查看工作间现场后决定：补充明确约束重新指派、切换强模型、或按 Tech Lead 规则亲自出手破局。", roleName, taskHint, stallReason),
		})
		if enqErr == nil && inserted {
			c.Wake()
		}
	}
}
