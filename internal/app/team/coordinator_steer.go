package team

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// A delivery belongs to one active run and one canonical channel. The same
// record spans debounce, startup, compaction, retry, read and finish. All
// fields and the containing map are protected by Coordinator.mu.
type steerDelivery struct {
	taskID  string // original inbox binding (group mentions can be unbound)
	senders []string
	unread  map[int64]struct{}
	timer   *time.Timer
	sending bool
	sentAt  time.Time
	retried bool
}

func (h *activeRunHandle) steerBlocked() bool {
	return h.compacting || (h.run.Status == RunStarting && h.run.NativeTurnID == "")
}

func (c *Coordinator) steerRecipientLocked(projectID, roleID, taskID string) *activeRunHandle {
	var found *activeRunHandle
	for _, h := range c.activeRuns {
		if h == nil || h.stopped || h.finalized || h.run.ProjectID != projectID || h.run.RoleID != roleID {
			continue
		}
		if taskID != "" && h.run.TaskID != taskID {
			continue
		}
		if found != nil {
			// An unbound message must not pick a task by map iteration order.
			return nil
		}
		found = h
	}
	if found != nil && found.backend != "" && !SupportsLiveTurnSteer(found.backend) {
		return nil
	}
	return found
}

func appendUniqueSteerSender(senders []string, sender string) []string {
	sender = strings.TrimSpace(sender)
	if sender == "" {
		return senders
	}
	for _, s := range senders {
		if s == sender {
			return senders
		}
	}
	return append(senders, sender)
}

func formatContentFreeSteerNotice(target string, senders []string) string {
	who := strings.Join(senders, "、")
	if who == "" {
		who = "团队成员"
	}
	target = firstNonEmptyTrimmed(target, "#group")
	return fmt.Sprintf(
		"[团队新消息提醒] %s 在 %s 发来新消息。请完成当前原子步骤后执行 `teamctl msg read --target '%s' --unread` 查看并按最新约束处理。",
		who, target, target,
	)
}

// Only schedule notices for persisted messages a worker can actually read.
// Without a live recipient, the caller queues the original inbox message.
func (c *Coordinator) scheduleAgentSteer(roleID, taskID string, msg TeamMessage, sender string) bool {
	if _, ok := c.runtime.(RunSteerController); !ok || msg.Seq <= 0 || msg.Target == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.steerRecipientLocked(msg.ProjectID, roleID, taskID)
	if h == nil {
		return false
	}
	if h.pendingSteers == nil {
		h.pendingSteers = make(map[string]*steerDelivery)
	}
	// Replace the entry so a racing timer or completion for a previous
	// notice cannot dispatch or acknowledge the newly coalesced message.
	d := &steerDelivery{taskID: taskID}
	if prev := h.pendingSteers[msg.Target]; prev != nil {
		if _, exists := prev.unread[msg.Seq]; exists {
			return true
		}
		if prev.timer != nil {
			prev.timer.Stop()
		}
		d.unread = prev.unread
		d.senders = prev.senders
	} else {
		d.unread = make(map[int64]struct{})
	}
	d.unread[msg.Seq] = struct{}{}
	d.senders = appendUniqueSteerSender(d.senders, sender)
	h.pendingSteers[msg.Target] = d
	if !h.steerBlocked() {
		runID, target := h.run.ID, msg.Target
		d.timer = time.AfterFunc(c.cfg.SteerDebounceWindow, func() { c.dispatchSteer(runID, target, d, false) })
	}
	return true
}

// Held deliveries have neither a debounce timer nor a sent timestamp.
func (c *Coordinator) flushHeldSteers(runID string) {
	c.dispatchPendingSteers(runID, time.Time{})
}

func (c *Coordinator) retryPendingSteers(runID string, now time.Time) {
	c.dispatchPendingSteers(runID, now)
}

func (c *Coordinator) dispatchPendingSteers(runID string, retryAt time.Time) {
	c.mu.Lock()
	var due map[string]*steerDelivery
	if h := c.activeRuns[runID]; h != nil && !h.stopped && !h.finalized && !h.steerBlocked() {
		for target, d := range h.pendingSteers {
			if d.timer != nil || d.sending || d.sentAt.IsZero() != retryAt.IsZero() {
				continue
			}
			if !retryAt.IsZero() && (d.retried || retryAt.Sub(d.sentAt) < c.cfg.SteerConsumeTimeout) {
				continue
			}
			if due == nil {
				due = make(map[string]*steerDelivery)
			}
			due[target] = d
		}
	}
	c.mu.Unlock()
	for target, d := range due {
		c.dispatchSteer(runID, target, d, !retryAt.IsZero())
	}
}

func (c *Coordinator) dispatchSteer(runID, target string, d *steerDelivery, retry bool) {
	c.mu.Lock()
	h := c.activeRuns[runID]
	if h == nil || h.stopped || h.finalized || h.pendingSteers[target] != d || d.sending ||
		(retry && d.retried) || (!retry && !d.sentAt.IsZero()) {
		c.mu.Unlock()
		return
	}
	d.timer = nil
	if h.steerBlocked() {
		c.mu.Unlock()
		return
	}
	run := h.run
	d.sending = true
	notice := formatContentFreeSteerNotice(target, d.senders)
	c.mu.Unlock()

	ok, err := c.runtime.(RunSteerController).SteerActiveTurn(context.Background(), run, notice)
	c.mu.Lock()
	if h.finalized || h.pendingSteers[target] != d {
		c.mu.Unlock()
		return
	}
	d.sending = false
	if errors.Is(err, ErrCarrierCompacting) {
		h.compacting = true
		c.mu.Unlock()
		return
	}
	if err != nil || !ok {
		delete(h.pendingSteers, target)
		c.mu.Unlock()
		c.enqueueFallbackSteerInbox(context.Background(), run, target, d)
	} else {
		d.sentAt = c.cfg.Now().UTC()
		d.retried = retry
		c.mu.Unlock()
		if c.liveStall != nil {
			c.liveStall.RecordProgress(run.ProjectID, run.RoleID)
		}
	}
	c.NotifyStatusCard(run.ProjectID, false)
}

// A sibling task or direct message may have advanced the role-level cursor.
// Do not let that hide messages this particular run has not received.
func (c *Coordinator) unreadAfterSeq(runID, target string, cursor int64) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if h := c.activeRuns[runID]; h != nil && !h.finalized {
		if d := h.pendingSteers[target]; d != nil {
			for seq := range d.unread {
				cursor = min(cursor, seq-1)
			}
		}
	}
	return cursor
}

// Summaries, omitted envelopes and reads by other runs cannot settle a notice.
func (c *Coordinator) recordSteerRead(runID, target string, delivered []TeamMessage) {
	c.mu.Lock()
	h := c.activeRuns[runID]
	if h == nil || h.finalized {
		c.mu.Unlock()
		return
	}
	run := h.run
	h.lastEventAt = c.cfg.Now().UTC()
	h.stalledWarn = false
	d := h.pendingSteers[target]
	if d != nil {
		for _, msg := range delivered {
			delete(d.unread, msg.Seq)
		}
		if len(d.unread) == 0 {
			if d.timer != nil {
				d.timer.Stop()
			}
			delete(h.pendingSteers, target)
		}
	}
	c.mu.Unlock()
	if c.liveStall != nil {
		c.liveStall.RecordProgress(run.ProjectID, run.RoleID)
	}
	if d != nil {
		c.NotifyStatusCard(run.ProjectID, false)
	}
}

// Direct human steers carry the message body. Return the recipient's actual
// ledger scope, including when an unbound mention reaches a single isolated task.
func (c *Coordinator) steerMessage(ctx context.Context, projectID, roleID, taskID, content string) (string, bool) {
	ctrl, ok := c.runtime.(RunSteerController)
	if !ok || strings.TrimSpace(content) == "" {
		return "", false
	}
	c.mu.Lock()
	h := c.steerRecipientLocked(projectID, roleID, taskID)
	if h == nil || h.steerBlocked() {
		c.mu.Unlock()
		return "", false
	}
	run := h.run
	scope := ""
	if h.taskIsolated {
		scope = run.TaskID
	}
	c.mu.Unlock()

	steered, err := ctrl.SteerActiveTurn(ctx, run, content)
	c.mu.Lock()
	if !h.finalized {
		if errors.Is(err, ErrCarrierCompacting) {
			h.compacting = true
		}
		if steered && err == nil {
			h.lastEventAt = c.cfg.Now().UTC()
			h.stalledWarn = false
		}
	}
	c.mu.Unlock()
	if err != nil || !steered {
		return "", false
	}
	if c.liveStall != nil {
		c.liveStall.RecordProgress(projectID, roleID)
	}
	return scope, true
}

func (c *Coordinator) RecordRunCompacting(runID string, compacting bool) {
	runID = strings.TrimSpace(runID)
	c.mu.Lock()
	h := c.activeRuns[runID]
	if h == nil || h.finalized {
		c.mu.Unlock()
		return
	}
	h.compacting = compacting
	h.lastEventAt = c.cfg.Now().UTC()
	h.stalledWarn = false
	run := h.run
	c.mu.Unlock()
	if c.liveStall != nil {
		c.liveStall.RecordProgress(run.ProjectID, run.RoleID)
	}
	c.NotifyStatusCard(run.ProjectID, false)
	if !compacting {
		c.flushHeldSteers(runID)
	}
}

func (c *Coordinator) cancelPendingSteerOnFinish(ctx context.Context, run AgentRun, h *activeRunHandle) {
	if h == nil {
		return
	}
	c.mu.Lock()
	pending := h.pendingSteers
	h.pendingSteers = nil
	c.mu.Unlock()
	for target, d := range pending {
		if d.timer != nil {
			d.timer.Stop()
		}
		c.enqueueFallbackSteerInbox(context.WithoutCancel(ctx), run, target, d)
	}
}

func (c *Coordinator) enqueueFallbackSteerInbox(ctx context.Context, run AgentRun, target string, d *steerDelivery) {
	var latest int64
	for seq := range d.unread {
		latest = max(latest, seq)
	}
	who := firstNonEmptyTrimmed(strings.Join(d.senders, "、"), "团队成员")
	inboxTaskID := resolveInboxTaskBinding(ctx, c.store, run.ProjectID, run.RoleID, d.taskID)
	_, inserted, err := c.store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     fmt.Sprintf("steer-fallback:%s:%s:%d", run.ID, target, latest),
		ProjectID:    run.ProjectID,
		TaskID:       inboxTaskID,
		TargetRoleID: run.RoleID,
		FromActor:    "system:steer-fallback",
		Content:      fmt.Sprintf("[未读新消息提醒] %s 在 %s 发来新消息，请立即执行 `teamctl msg read --target '%s' --unread` 查看并处理。", who, target, target),
	})
	if err != nil {
		log.Printf("team steer fallback failed run=%s target=%s seq=%d: %v", run.ID, target, latest, err)
	} else if inserted {
		c.Wake()
	}
}

func (c *Coordinator) resolveSpecActorLabel(ctx context.Context, fromActor string) string {
	actor := strings.TrimSpace(fromActor)
	switch {
	case strings.HasPrefix(actor, "role:"):
		rid := strings.TrimSpace(strings.TrimPrefix(actor, "role:"))
		if c != nil && c.store != nil && rid != "" {
			if role, err := c.store.GetRole(ctx, rid); err == nil && strings.TrimSpace(role.Name) != "" {
				return strings.TrimSpace(role.Name)
			}
		}
		if rid != "" {
			return rid
		}
	case strings.HasPrefix(actor, "user:") || actor == "user":
		return "人类"
	}
	return "系统"
}

// deliverSpecUpdateToActiveRuns aligns UpdateTaskSpec with Raft `task amend`:
// default to appending the amendment to the task workroom, updating active token/run
// SpecVersion, and notifying running workers via live turn/steer (or inbox fallback
// when the backend does not support mid-turn steer) instead of killing active runs.
func (c *Coordinator) deliverSpecUpdateToActiveRuns(ctx context.Context, updated Task, activeRuns []AgentRun, fromActor, sourceMsgID string) {
	if c == nil || c.store == nil || len(activeRuns) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	senderLabel := c.resolveSpecActorLabel(ctx, fromActor)
	content := fmt.Sprintf("[要求更新 v%d] %s\n\n%s", updated.SpecVersion, updated.Title, updated.Description)
	var msg TeamMessage
	if updated.TaskNumber > 0 {
		workroomTarget := fmt.Sprintf("#group:#%d", updated.TaskNumber)
		msg, _, _ = c.store.AppendMessage(ctx, TeamMessage{
			ProjectID:   updated.ProjectID,
			Target:      workroomTarget,
			SenderType:  "system",
			SenderID:    firstNonEmptyTrimmed(fromActor, "system:spec"),
			SenderName:  senderLabel,
			Kind:        "system",
			Body:        content,
			SourceMsgID: strings.TrimSpace(sourceMsgID),
			TaskID:      updated.ID,
		})
	}
	seenRoles := map[string]bool{}
	for _, run := range activeRuns {
		if c.tokens != nil {
			c.tokens.UpdateSpecVersionByRun(run.ID, updated.SpecVersion)
		}
		c.mu.Lock()
		if h := c.activeRuns[run.ID]; h != nil && !h.finalized {
			h.run.SpecVersion = updated.SpecVersion
		}
		c.mu.Unlock()
		if run.RoleID == "" || seenRoles[run.RoleID] {
			continue
		}
		seenRoles[run.RoleID] = true
		if c.scheduleAgentSteer(run.RoleID, updated.ID, msg, senderLabel) {
			continue
		}
		_, _, _ = c.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     fmt.Sprintf("spec:%s:v%d:%s", updated.ID, updated.SpecVersion, run.RoleID),
			ProjectID:    updated.ProjectID,
			TaskID:       updated.ID,
			TargetRoleID: run.RoleID,
			FromActor:    firstNonEmptyTrimmed(fromActor, "system:spec"),
			SourceMsgID:  strings.TrimSpace(sourceMsgID),
			Content:      content,
		})
	}
}
