package team

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

type runFinalizeOptions struct {
	Status             RunStatus
	SessionID          string
	Reason             string
	RequeueInbox       bool
	ReleaseWarm        bool
	ForceStopped       bool
	SkipCrashBreaker   bool
	SkipGuards         bool
	RecordStartFailure bool
}

func (c *Coordinator) projectMu(projectID string) *sync.Mutex {
	projectID = strings.TrimSpace(projectID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.projectMus == nil {
		c.projectMus = map[string]*sync.Mutex{}
	}
	mu := c.projectMus[projectID]
	if mu == nil {
		mu = &sync.Mutex{}
		c.projectMus[projectID] = mu
	}
	return mu
}

// Wait blocks until background coordinator (and attached outbox) loops exit
// after the Start context is canceled.
func (c *Coordinator) Wait() {
	if c == nil {
		return
	}
	c.wg.Wait()
	if c.outbox != nil {
		c.outbox.Wait()
	}
}

// StopTaskRunsForOtherRoles stops any active runs on taskID whose owner is not keepRoleID
// (excluding the caller's own in-flight excludeRunID so handoffs do not self-revoke mid-turn).
func (c *Coordinator) StopTaskRunsForOtherRoles(ctx context.Context, projectID, taskID, keepRoleID, excludeRunID, reason string) error {
	if c == nil || c.store == nil || strings.TrimSpace(taskID) == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	keepRoleID = strings.TrimSpace(keepRoleID)
	excludeRunID = strings.TrimSpace(excludeRunID)
	if strings.TrimSpace(reason) == "" {
		reason = "task_reassigned"
	}
	runs, err := c.store.ListActiveRuns(ctx, projectID)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.TaskID == taskID && strings.TrimSpace(run.RoleID) != keepRoleID && (excludeRunID == "" || run.ID != excludeRunID) {
			if role, rErr := c.store.GetRole(ctx, run.RoleID); rErr == nil && role.IsLeader {
				continue
			}
			c.stopRun(ctx, run, RunCanceled, reason, false)
		}
	}
	return nil
}

// StopTaskRuns cancels pending inbox messages queued for taskID and stops any active runs bound to taskID
// (excluding excludeRunID when an in-flight turn is itself canceling or deleting a task).
func (c *Coordinator) StopTaskRuns(ctx context.Context, projectID, taskID, excludeRunID, reason string) error {
	if c == nil || c.store == nil || strings.TrimSpace(taskID) == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	projectID = strings.TrimSpace(projectID)
	taskID = strings.TrimSpace(taskID)
	excludeRunID = strings.TrimSpace(excludeRunID)
	if strings.TrimSpace(reason) == "" {
		reason = "task_canceled"
	}
	_, _ = c.store.CancelPendingTaskInbox(ctx, projectID, taskID)
	runs, err := c.store.ListActiveRuns(ctx, projectID)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.TaskID == taskID && (excludeRunID == "" || run.ID != excludeRunID) {
			c.stopRun(ctx, run, RunCanceled, reason, false)
		}
	}
	_, _ = c.store.CancelPendingTaskInbox(ctx, projectID, taskID)
	return nil
}

func (c *Coordinator) recordCancelSystemNotice(ctx context.Context, proj Project, task *Task, canceledCount int) {
	if c == nil || c.store == nil || strings.TrimSpace(proj.ID) == "" {
		return
	}
	body := fmt.Sprintf("人类已执行 `/stop`，停止当前项目全部活跃执行并取消 %d 个未终结任务；请勿自动重建已停止任务，等待人类新指令。", canceledCount)
	taskID := ""
	if task != nil {
		taskID = task.ID
		if task.TaskNumber > 0 {
			body = fmt.Sprintf("人类已执行 `/stop` 停止并取消任务 #%d（%s），请勿自动重建，等待人类新指令。", task.TaskNumber, task.Title)
		} else {
			body = fmt.Sprintf("人类已执行 `/stop` 停止并取消任务（%s），请勿自动重建，等待人类新指令。", task.Title)
		}
	}
	_, _, _ = c.store.AppendMessage(ctx, TeamMessage{
		ProjectID: proj.ID, Target: "#group",
		SenderType: "system", SenderID: "system:stop", SenderName: "系统",
		Kind: "system", Body: body, TaskID: taskID,
	})
	if task != nil && task.TaskNumber > 0 {
		_, _, _ = c.store.AppendMessage(ctx, TeamMessage{
			ProjectID: proj.ID, Target: fmt.Sprintf("#group:#%d", task.TaskNumber),
			SenderType: "system", SenderID: "system:stop", SenderName: "系统",
			Kind: "system", Body: body, TaskID: task.ID,
		})
	}
}

func (c *Coordinator) finalizeActiveRun(ctx context.Context, run AgentRun, handle *activeRunHandle, opts runFinalizeOptions) {
	if c == nil || c.store == nil || strings.TrimSpace(run.ID) == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	status := opts.Status
	if !IsTerminalRunStatus(status) {
		status = RunDone
	}
	reason := opts.Reason
	requeueInbox := opts.RequeueInbox
	releaseWarm := opts.ReleaseWarm
	skipGuards := opts.SkipGuards
	skipCrashBreaker := opts.SkipCrashBreaker
	recordStartFailure := opts.RecordStartFailure

	c.mu.Lock()
	if handle == nil {
		handle = c.activeRuns[run.ID]
	}
	if handle != nil {
		if handle.finalized {
			c.mu.Unlock()
			return
		}
		handle.finalized = true
		if handle.stopped {
			if IsTerminalRunStatus(handle.stopFinalStatus) {
				status = handle.stopFinalStatus
			}
			if handle.stopReason != "" {
				reason = handle.stopReason
			}
			requeueInbox = handle.stopRequeueInbox
			releaseWarm = true
			skipGuards = true
			if status == RunCanceled || strings.HasPrefix(reason, "stalled_with_work") {
				skipCrashBreaker = true
			}
			recordStartFailure = false
		}
		if handle.cancel != nil {
			handle.cancel()
		}
	}
	c.mu.Unlock()

	now := c.cfg.Now().UTC()
	startedAt := run.StartedAt
	inboxID := ""
	taskIsolated := false
	if handle != nil {
		if !handle.startedAt.IsZero() {
			startedAt = handle.startedAt
		}
		inboxID = handle.inboxID
		taskIsolated = handle.taskIsolated
	}
	recovery, recoveryErr := c.planInterruptedTurnRecovery(ctx, run, handle, status, reason)
	if recoveryErr != nil {
		log.Printf("team interrupted-turn recovery unavailable: run=%s err=%v", run.ID, recoveryErr)
	}
	sessionID := firstNonEmpty(opts.SessionID, run.NativeSessionID)
	if recoveryErr == nil && recovery.matched {
		reason = recovery.reason
		requeueInbox = recovery.requeue
		releaseWarm = true
		skipGuards = true
		if recovery.requeue {
			skipCrashBreaker = true // Only bypass breaker while per-inbox retry budget remains.
		}
	}

	c.cancelPendingSteerOnFinish(ctx, run, handle)

	// 1. Revoke bearer token + compare-and-remove token file.
	c.tokens.RevokeByRun(run.ID, firstNonEmpty(reason, "run_finished"))
	c.releaseRunToken(handle, run.ProjectID, run.RoleID)

	// 2. Clear pending typing/pickup reactions.
	c.sendIntents.ClearTyping(ctx, run.ID)

	// 3. Preserve completed or interrupted native sessions through the
	// same ownership fences before FinishRun / inbox settlement so timeouts,
	// stalls, and mid-turn exits never lose resumable session context.
	if status == RunDone {
		if handle != nil {
			_ = c.store.RecordCompletedRunSession(ctx, run, string(handle.backend), taskIsolated, sessionID, now, handle.workspaceIdentity)
		}
		if c.liveStall != nil {
			c.liveStall.RecordProgress(run.ProjectID, run.RoleID)
		}
	} else if strings.TrimSpace(sessionID) != "" && handle != nil {
		_ = c.store.RecordInterruptedRunSession(ctx, run, string(handle.backend), taskIsolated, sessionID, now, handle.workspaceIdentity)
	}

	// 4. Transition inbox row before releasing the active-run gate in FinishRun.
	if inboxID != "" {
		if requeueInbox {
			_ = c.store.RequeueInbox(ctx, inboxID)
		} else {
			_ = c.store.MarkInboxDone(ctx, inboxID)
		}
	}

	// 5. Commit terminal run state LAST so ClaimNextInbox's active-run gate stays closed until state is consistent.
	if dbErr := c.store.FinishRun(ctx, run.ID, status, sessionID, reason); dbErr != nil {
		// Still clear in-memory handles cleanly on DB error.
		_ = dbErr
	}
	if handle != nil && handle.teamHomeDir != "" && handle.standingDigest.FullHash != "" && strings.TrimSpace(sessionID) != "" {
		CommitStandingPromptDigest(handle.teamHomeDir, sessionID, handle.standingDigest, now)
	}

	// 6. Remove active handle, unblock stop waiters, and drop warm slot if requested.
	c.removeActiveRun(run.ID)
	if handle != nil {
		handle.closeDone()
	}
	if releaseWarm && !taskIsolated {
		c.releaseWarmRole(run.ProjectID, run.RoleID)
	}

	// 7. Update guards & crash-loop breaker.
	if c.crashBreaker != nil && !skipCrashBreaker {
		if recordStartFailure {
			if tripped, tripReason := c.crashBreaker.RecordStartFailure(run.ProjectID, run.RoleID, reason, now); tripped {
				c.postCrashBreakerNotice(ctx, run.ProjectID, run.RoleID, tripReason)
			}
		} else {
			dur := now.Sub(startedAt)
			if startedAt.IsZero() || dur < 0 {
				dur = 0
			}
			if tripped, tripReason := c.crashBreaker.RecordRunFinished(run.ProjectID, run.RoleID, status, dur, reason, now); tripped {
				c.postCrashBreakerNotice(ctx, run.ProjectID, run.RoleID, tripReason)
			}
		}
	}
	guardOut := c.guards.FinishRun(run.ID, status, now)
	if !skipGuards && status != RunCanceled {
		c.handleRunGuardOutcome(ctx, run, guardOut)
	}
	if status == RunDone && !skipGuards {
		c.auditMainWorkspacePollutionOnRunComplete(ctx, run, handle)
		c.maybeNudgeLeaderFinalSummary(ctx, run, startedAt)
	}
	if recoveryErr == nil && recovery.exhausted {
		c.notifyInterruptedTurnExhausted(ctx, run)
	}

	c.NotifyStatusCard(run.ProjectID, true)
	c.Wake()
}

func (c *Coordinator) snapshotHandleRun(handle *activeRunHandle) AgentRun {
	if handle == nil {
		return AgentRun{}
	}
	c.mu.Lock()
	run := handle.run
	c.mu.Unlock()
	return run
}

func (c *Coordinator) failLaunch(ctx context.Context, handle *activeRunHandle, pid int, reason string) {
	if handle == nil {
		return
	}
	run := c.snapshotHandleRun(handle)
	c.stopPreparedCarrier(ctx, run, pid, time.Second)
	c.finalizeActiveRun(ctx, run, handle, runFinalizeOptions{
		Status:             RunFailed,
		Reason:             reason,
		RequeueInbox:       true,
		ReleaseWarm:        true,
		SkipGuards:         true,
		RecordStartFailure: true,
	})
}

// Remote carriers are owned by their instance/run identity, not a Hub PID.
// A successful remote Prepare can require cleanup before any OS process exists.
func (c *Coordinator) stopPreparedCarrier(ctx context.Context, run AgentRun, pid int, grace time.Duration) {
	if c == nil || c.runtime == nil || strings.TrimSpace(run.CarrierInstanceID) == "" {
		return
	}
	if NormalizeNodeID(run.NodeID) != LocalNodeID {
		pid = 0
	} else if pid <= 0 {
		return
	}
	_ = c.runtime.Stop(ctx, run.CarrierInstanceID, pid, grace)
}

func (c *Coordinator) HandleCarrierTurnCompleted(ctx context.Context, runID, sessionID string, status RunStatus, exitReason string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !IsTerminalRunStatus(status) {
		status = RunDone
	}
	dbRun, err := c.store.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	c.mu.Lock()
	handle := c.activeRuns[runID]
	c.mu.Unlock()
	if handle == nil && IsTerminalRunStatus(dbRun.Status) {
		return nil
	}
	if dbRun.Status == RunStopping && status == RunDone {
		status = RunCanceled
	}
	stoppingOrCanceled := status == RunCanceled || dbRun.Status == RunStopping
	c.finalizeActiveRun(ctx, dbRun, handle, runFinalizeOptions{
		Status:           status,
		SessionID:        sessionID,
		Reason:           exitReason,
		RequeueInbox:     false,
		ReleaseWarm:      false,
		SkipCrashBreaker: stoppingOrCanceled,
		SkipGuards:       stoppingOrCanceled,
	})
	return nil
}

func (c *Coordinator) stopRun(ctx context.Context, run AgentRun, finalStatus RunStatus, reason string, requeueInbox bool) {
	if c == nil || c.store == nil || strings.TrimSpace(run.ID) == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !IsTerminalRunStatus(finalStatus) {
		finalStatus = RunCanceled
	}

	c.mu.Lock()
	handle := c.activeRuns[run.ID]
	pid := 0
	turnID := run.NativeTurnID
	sessionID := run.NativeSessionID
	if handle != nil {
		if handle.finalized {
			c.mu.Unlock()
			return
		}
		handle.stopped = true
		handle.stopFinalStatus = finalStatus
		handle.stopReason = reason
		handle.stopRequeueInbox = requeueInbox
		pid = handle.pid
		if handle.run.NativeTurnID != "" {
			turnID = handle.run.NativeTurnID
		}
		if handle.run.NativeSessionID != "" {
			sessionID = handle.run.NativeSessionID
		}
	}
	c.mu.Unlock()

	c.tokens.RevokeByRun(run.ID, reason)
	_ = c.store.MarkRunStopping(ctx, run.ID, reason)

	if c.runtime != nil {
		_ = c.runtime.Interrupt(ctx, run.CarrierInstanceID, sessionID, turnID)
	}

	if handle != nil {
		timer := time.NewTimer(c.cfg.StopTimeout)
		select {
		case <-handle.doneCh:
			timer.Stop()
		case <-timer.C:
			if c.runtime != nil {
				_ = c.runtime.Stop(ctx, run.CarrierInstanceID, pid, time.Second)
			}
		}
	}

	c.finalizeActiveRun(ctx, run, handle, runFinalizeOptions{
		Status:           finalStatus,
		Reason:           reason,
		RequeueInbox:     requeueInbox,
		ReleaseWarm:      true,
		ForceStopped:     true,
		SkipCrashBreaker: finalStatus == RunCanceled,
		SkipGuards:       true,
	})
}

func (c *Coordinator) buildProjectRoster(ctx context.Context, projectID string) []RosterMemberInfo {
	if c == nil || c.store == nil {
		return nil
	}
	members, err := c.store.ListProjectMembers(ctx, projectID)
	if err != nil || len(members) == 0 {
		return nil
	}
	activeRuns, _ := c.store.ListActiveRuns(ctx, projectID)
	busyCounts := make(map[string]int, len(activeRuns))
	for _, r := range activeRuns {
		busyCounts[r.RoleID]++
	}
	out := make([]RosterMemberInfo, 0, len(members))
	for _, m := range members {
		if m.Status == MemberRemoved {
			continue
		}
		role, rErr := c.store.GetRole(ctx, m.RoleID)
		if rErr != nil {
			continue
		}
		cnt := busyCounts[m.RoleID]
		out = append(out, RosterMemberInfo{
			Role:           role,
			MemberStatus:   m.Status,
			ActiveBusy:     cnt > 0,
			ActiveRunCount: cnt,
			NodeOnline:     c.isNodeOnline(role.NodeID),
		})
	}
	return out
}

func (c *Coordinator) collectWakeWorkroomMessages(ctx context.Context, projectID string, role Role, taskPtr *Task) []TeamMessage {
	if c == nil || c.store == nil || taskPtr == nil || taskPtr.TaskNumber <= 0 || role.ReviewerIsolation {
		return nil
	}
	workroomTarget := fmt.Sprintf("#group:#%d", taskPtr.TaskNumber)
	msgs, err := c.store.ListMessages(ctx, ListMessagesQuery{
		ProjectID: projectID,
		Target:    workroomTarget,
		Limit:     10,
		Latest:    true,
	})
	if err != nil || len(msgs) == 0 {
		return nil
	}
	return msgs
}

func (c *Coordinator) recordWakeSourceSeen(ctx context.Context, projectID, roleID, scopeTaskID string, msg InboxMessage, workroomMsgs []TeamMessage) {
	if c == nil || c.store == nil || c.ledger == nil {
		return
	}
	if msg.SourceMsgID != "" {
		if m, err := c.store.GetMessageByRef(ctx, projectID, msg.SourceMsgID); err == nil {
			c.ledger.RecordSeenForScope(projectID, roleID, scopeTaskID, m.Target, m.Seq)
			_ = c.store.AdvanceReadCursor(ctx, projectID, roleID, m.Target, m.Seq, m.ShortID)
		}
	}
	if len(workroomMsgs) > 0 {
		last := workroomMsgs[len(workroomMsgs)-1]
		c.ledger.RecordSeenForScope(projectID, roleID, scopeTaskID, last.Target, last.Seq)
		_ = c.store.AdvanceReadCursor(ctx, projectID, roleID, last.Target, last.Seq, last.ShortID)
	}
}
