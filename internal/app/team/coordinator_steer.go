package team

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type pendingSteerItem struct {
	key               string
	projectID         string
	roleID            string
	taskID            string
	target            string
	senders           []string
	heldForCompaction bool
	heldForStartup    bool
	timer             *time.Timer
}

type steerScheduler struct {
	coord    *Coordinator
	debounce time.Duration
	mu       sync.Mutex
	pending  map[string]*pendingSteerItem
}

func newSteerScheduler(coord *Coordinator, debounce time.Duration) *steerScheduler {
	if debounce < 0 {
		debounce = 0
	}
	return &steerScheduler{
		coord:    coord,
		debounce: debounce,
		pending:  map[string]*pendingSteerItem{},
	}
}

func steerScheduleKey(projectID, roleID, taskID, target string) string {
	return strings.TrimSpace(projectID) + "::" + strings.TrimSpace(roleID) + "::" + strings.TrimSpace(taskID) + "::" + strings.TrimSpace(target)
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

// ScheduleAgentSteer coalesces rapid mid-turn notifications to a live steerable
// worker using Raft's Content-free Notice pattern. It returns true when handled
// live (or scheduled/held for compaction) and false when cold inbox fallback is needed.
func (c *Coordinator) ScheduleAgentSteer(ctx context.Context, projectID, roleID, taskID, target, senderName string) bool {
	if c == nil || c.runtime == nil {
		return false
	}
	projectID = strings.TrimSpace(projectID)
	roleID = strings.TrimSpace(roleID)
	taskID = strings.TrimSpace(taskID)
	target = firstNonEmptyTrimmed(target, "#group")
	if projectID == "" || roleID == "" {
		return false
	}
	if !c.hasSteerController() {
		return false
	}
	handle := c.findActiveHandleForSteer(projectID, roleID, taskID)
	if handle != nil {
		if handle.backend != "" && !SupportsLiveTurnSteer(handle.backend) {
			return false
		}
		if c.steerSched == nil {
			return c.dispatchContentFreeSteerItem(ctx, projectID, roleID, taskID, target, []string{senderName})
		}
		c.mu.Lock()
		handleStarting := !handle.stopped && !handle.finalized && handle.run.Status == RunStarting && strings.TrimSpace(handle.run.NativeTurnID) == ""
		c.mu.Unlock()
		key := steerScheduleKey(projectID, roleID, taskID, target)
		if handleStarting {
			c.steerSched.enqueueStartup(key, projectID, roleID, taskID, target, senderName)
			return true
		}
		if c.steerSched.debounce == 0 {
			return c.dispatchContentFreeSteerItem(ctx, projectID, roleID, taskID, target, []string{senderName})
		}
		c.steerSched.enqueue(key, projectID, roleID, taskID, target, senderName)
		return true
	}

	// Fallback for lightweight unit tests that create active runs directly in store
	// without going through Coordinator.launchForInbox.
	if c.hasLiveStoreRunForSteer(ctx, projectID, roleID, taskID) {
		notice := formatContentFreeSteerNotice(target, []string{senderName})
		steered, err := c.dispatchSteerNow(ctx, projectID, roleID, taskID, notice)
		return err == nil && steered
	}
	return false
}

func (c *Coordinator) hasSteerController() bool {
	if c == nil || c.runtime == nil {
		return false
	}
	if _, ok := c.runtime.(TaskAwareSteerController); ok {
		return true
	}
	_, ok := c.runtime.(BusySteerController)
	return ok
}

func (c *Coordinator) findActiveHandleForSteer(projectID, roleID, taskID string) *activeRunHandle {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var fallback *activeRunHandle
	for _, h := range c.activeRuns {
		if h == nil || h.stopped || h.finalized {
			continue
		}
		if h.run.ProjectID != projectID || h.run.RoleID != roleID {
			continue
		}
		if taskID != "" && h.run.TaskID == taskID {
			return h
		}
		if fallback == nil {
			fallback = h
		} else if taskID == "" {
			// Ambiguous multiple runs without taskID.
			return nil
		}
	}
	if taskID != "" {
		return nil
	}
	return fallback
}

func (c *Coordinator) hasLiveStoreRunForSteer(ctx context.Context, projectID, roleID, taskID string) bool {
	if c == nil || c.store == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runs, err := c.store.ListActiveRuns(ctx, projectID)
	if err != nil {
		return false
	}
	matched := 0
	for _, run := range runs {
		if run.RoleID != roleID {
			continue
		}
		if taskID != "" && run.TaskID != taskID {
			continue
		}
		matched++
	}
	if matched != 1 {
		return false
	}
	if role, err := c.store.GetRole(ctx, roleID); err == nil && role.Backend != "" {
		if b, ok := agentproto.ParseBackend(agentproto.Backend(role.Backend)); ok && !SupportsLiveTurnSteer(b) {
			return false
		}
	}
	return true
}

func (s *steerScheduler) enqueue(key, projectID, roleID, taskID, target, senderName string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.pending[key]; existing != nil {
		existing.senders = appendUniqueSteerSender(existing.senders, senderName)
		if existing.heldForCompaction || existing.heldForStartup {
			return
		}
		if existing.timer != nil {
			existing.timer.Reset(s.debounce)
		} else {
			existing.timer = time.AfterFunc(s.debounce, func() { s.flushKey(key) })
		}
		return
	}
	item := &pendingSteerItem{
		key:       key,
		projectID: projectID,
		roleID:    roleID,
		taskID:    taskID,
		target:    target,
		senders:   appendUniqueSteerSender(nil, senderName),
	}
	item.timer = time.AfterFunc(s.debounce, func() { s.flushKey(key) })
	s.pending[key] = item
}

func (s *steerScheduler) enqueueStartup(key, projectID, roleID, taskID, target, senderName string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.pending[key]; existing != nil {
		existing.senders = appendUniqueSteerSender(existing.senders, senderName)
		existing.heldForStartup = true
		if existing.timer != nil {
			existing.timer.Stop()
			existing.timer = nil
		}
		return
	}
	s.pending[key] = &pendingSteerItem{
		key:            key,
		projectID:      projectID,
		roleID:         roleID,
		taskID:         taskID,
		target:         target,
		senders:        appendUniqueSteerSender(nil, senderName),
		heldForStartup: true,
	}
}

func (s *steerScheduler) flushKey(key string) {
	s.mu.Lock()
	item := s.pending[key]
	if item == nil {
		s.mu.Unlock()
		return
	}
	if item.timer != nil {
		item.timer.Stop()
		item.timer = nil
	}
	handle := s.coord.findActiveHandleForSteer(item.projectID, item.roleID, item.taskID)
	if handle != nil {
		s.coord.mu.Lock()
		compacting := handle.compacting
		starting := handle.run.Status == RunStarting && strings.TrimSpace(handle.run.NativeTurnID) == ""
		s.coord.mu.Unlock()
		if compacting || starting {
			if compacting {
				item.heldForCompaction = true
			}
			if starting {
				item.heldForStartup = true
			}
			s.mu.Unlock()
			return
		}
	}
	delete(s.pending, key)
	itemCopy := *item
	itemCopy.senders = append([]string(nil), item.senders...)
	s.mu.Unlock()

	if handle == nil {
		s.coord.enqueueFallbackSteerInbox(context.Background(), itemCopy.projectID, itemCopy.roleID, itemCopy.taskID, itemCopy.target, itemCopy.senders)
		return
	}
	if !s.coord.dispatchContentFreeSteerItem(context.Background(), itemCopy.projectID, itemCopy.roleID, itemCopy.taskID, itemCopy.target, itemCopy.senders) {
		s.coord.mu.Lock()
		stillCompacting := handle.compacting && !handle.stopped && !handle.finalized
		s.coord.mu.Unlock()
		if stillCompacting {
			s.mu.Lock()
			itemCopy.heldForCompaction = true
			s.pending[key] = &itemCopy
			s.mu.Unlock()
			return
		}
		s.coord.enqueueFallbackSteerInbox(context.Background(), itemCopy.projectID, itemCopy.roleID, itemCopy.taskID, itemCopy.target, itemCopy.senders)
	}
}

func (c *Coordinator) dispatchContentFreeSteerItem(ctx context.Context, projectID, roleID, taskID, target string, senders []string) bool {
	notice := formatContentFreeSteerNotice(target, senders)
	steered, err := c.dispatchSteerNow(ctx, projectID, roleID, taskID, notice)
	if errors.Is(err, ErrCarrierCompacting) {
		if handle := c.findActiveHandleForSteer(projectID, roleID, taskID); handle != nil {
			c.mu.Lock()
			handle.compacting = true
			c.mu.Unlock()
		}
		return false
	}
	if err != nil || !steered {
		return false
	}
	now := c.cfg.Now().UTC()
	if handle := c.findActiveHandleForSteer(projectID, roleID, taskID); handle != nil {
		c.mu.Lock()
		if !handle.finalized {
			handle.lastSteerSentAt = now
			handle.pendingSteerTarget = target
			handle.pendingSteerText = notice
			handle.steerRetryCount = 0
		}
		c.mu.Unlock()
		c.NotifyStatusCard(projectID, false)
	}
	if c.liveStall != nil {
		c.liveStall.RecordProgress(projectID, roleID)
	}
	return true
}

func (c *Coordinator) dispatchSteerNow(ctx context.Context, projectID, roleID, taskID, prompt string) (bool, error) {
	if c == nil || c.runtime == nil || strings.TrimSpace(prompt) == "" {
		return false, nil
	}
	if taskCtrl, ok := c.runtime.(TaskAwareSteerController); ok {
		return taskCtrl.SteerActiveTurnForTask(ctx, projectID, roleID, taskID, prompt)
	}
	if ctrl, ok := c.runtime.(BusySteerController); ok {
		return ctrl.SteerActiveTurn(ctx, projectID, roleID, prompt)
	}
	return false, nil
}

// TrySteerActiveRoleForTask steers a live non-compacting active run for the
// target role/task. Returns false cleanly during compaction or unsupported backends
// so callers fall back to durable inbox queuing without race/collision.
func (c *Coordinator) TrySteerActiveRoleForTask(ctx context.Context, projectID, roleID, taskID, content string) bool {
	if c == nil || c.runtime == nil || strings.TrimSpace(content) == "" {
		return false
	}
	projectID = strings.TrimSpace(projectID)
	roleID = strings.TrimSpace(roleID)
	taskID = strings.TrimSpace(taskID)
	if projectID == "" || roleID == "" {
		return false
	}
	handle := c.findActiveHandleForSteer(projectID, roleID, taskID)
	if handle != nil {
		if handle.backend != "" && !SupportsLiveTurnSteer(handle.backend) {
			return false
		}
		c.mu.Lock()
		compacting := handle.compacting
		c.mu.Unlock()
		if compacting {
			return false
		}
	}
	steered, err := c.dispatchSteerNow(ctx, projectID, roleID, taskID, content)
	if errors.Is(err, ErrCarrierCompacting) {
		if handle != nil {
			c.mu.Lock()
			handle.compacting = true
			c.mu.Unlock()
		}
		return false
	}
	if err != nil || !steered {
		return false
	}
	now := c.cfg.Now().UTC()
	if handle == nil {
		handle = c.findActiveHandleForSteer(projectID, roleID, taskID)
	}
	if handle != nil {
		c.mu.Lock()
		if !handle.finalized {
			handle.lastEventAt = now
			handle.stalledWarn = false
		}
		c.mu.Unlock()
	}
	if c.liveStall != nil {
		c.liveStall.RecordProgress(projectID, roleID)
	}
	return true
}

// RecordRunCompacting tracks active compaction state so mid-turn steers wait
// cleanly for compaction to finish and stall watch does not fire mid-compaction.
func (c *Coordinator) RecordRunCompacting(runID string, compacting bool) {
	if c == nil || strings.TrimSpace(runID) == "" {
		return
	}
	now := c.cfg.Now().UTC()
	var projectID, roleID, taskID string
	c.mu.Lock()
	if h := c.activeRuns[strings.TrimSpace(runID)]; h != nil && !h.finalized {
		h.compacting = compacting
		h.lastEventAt = now
		h.stalledWarn = false
		projectID = h.run.ProjectID
		roleID = h.run.RoleID
		taskID = h.run.TaskID
	}
	c.mu.Unlock()
	if projectID == "" {
		return
	}
	if c.liveStall != nil && roleID != "" {
		c.liveStall.RecordProgress(projectID, roleID)
	}
	c.NotifyStatusCard(projectID, false)
	if !compacting && c.steerSched != nil {
		c.steerSched.flushHeldForRun(projectID, roleID, taskID)
	}
}

func (s *steerScheduler) flushHeldForRun(projectID, roleID, taskID string) {
	s.flushHeldMatching(projectID, roleID, taskID, false)
}

func (s *steerScheduler) flushHeldForStartup(projectID, roleID, taskID string) {
	s.flushHeldMatching(projectID, roleID, taskID, true)
}

func (s *steerScheduler) flushHeldMatching(projectID, roleID, taskID string, startupOnly bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	var keys []string
	for k, item := range s.pending {
		if item.projectID != projectID || item.roleID != roleID {
			continue
		}
		if taskID != "" && item.taskID != "" && item.taskID != taskID {
			continue
		}
		if startupOnly {
			if item.heldForStartup {
				item.heldForStartup = false
				keys = append(keys, k)
			}
		} else if item.heldForCompaction {
			item.heldForCompaction = false
			keys = append(keys, k)
		}
	}
	s.mu.Unlock()
	for _, k := range keys {
		s.flushKey(k)
	}
}

// RecordSteerConsumed clears pending steer consumption watch when the active
// role executes msg read or inbox check on the matching target.
func (c *Coordinator) RecordSteerConsumed(projectID, roleID, taskID, target string) {
	if c == nil || strings.TrimSpace(projectID) == "" || strings.TrimSpace(roleID) == "" {
		return
	}
	now := c.cfg.Now().UTC()
	var updated bool
	c.mu.Lock()
	for _, h := range c.activeRuns {
		if h == nil || h.finalized {
			continue
		}
		if h.run.ProjectID != projectID || h.run.RoleID != roleID {
			continue
		}
		if taskID != "" && h.run.TaskID != "" && h.run.TaskID != taskID {
			continue
		}
		if h.pendingSteerTarget != "" && target != "" && !strings.EqualFold(h.pendingSteerTarget, target) {
			continue
		}
		if !h.lastSteerSentAt.IsZero() && h.steerConsumedAt.Before(h.lastSteerSentAt) {
			h.steerConsumedAt = now
			h.pendingSteerTarget = ""
			h.pendingSteerText = ""
			h.steerRetryCount = 0
			updated = true
		}
		h.lastEventAt = now
		h.stalledWarn = false
	}
	c.mu.Unlock()
	if c.liveStall != nil {
		c.liveStall.RecordProgress(projectID, roleID)
	}
	if updated {
		c.NotifyStatusCard(projectID, false)
	}
}

func (c *Coordinator) cancelPendingSteerOnFinish(ctx context.Context, run AgentRun, handle *activeRunHandle) {
	if c == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if c.steerSched != nil {
		items := c.steerSched.takeForRun(run.ProjectID, run.RoleID, run.TaskID)
		for _, item := range items {
			c.enqueueFallbackSteerInbox(ctx, item.projectID, item.roleID, item.taskID, item.target, item.senders)
		}
	}
	if handle != nil {
		c.mu.Lock()
		unconsumedTarget := ""
		if !handle.lastSteerSentAt.IsZero() && handle.steerConsumedAt.Before(handle.lastSteerSentAt) && handle.pendingSteerTarget != "" {
			unconsumedTarget = handle.pendingSteerTarget
			handle.pendingSteerTarget = ""
			handle.pendingSteerText = ""
		}
		c.mu.Unlock()
		if unconsumedTarget != "" {
			c.enqueueFallbackSteerInbox(ctx, run.ProjectID, run.RoleID, run.TaskID, unconsumedTarget, []string{"团队成员"})
		}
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
	workroomTarget := ""
	if updated.TaskNumber > 0 {
		workroomTarget = fmt.Sprintf("#group:#%d", updated.TaskNumber)
		_, _, _ = c.store.AppendMessage(ctx, TeamMessage{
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
		steerTarget := firstNonEmptyTrimmed(workroomTarget, "#group")
		if c.ScheduleAgentSteer(ctx, updated.ProjectID, run.RoleID, updated.ID, steerTarget, senderLabel) {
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

func (s *steerScheduler) takeForRun(projectID, roleID, taskID string) []pendingSteerItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []pendingSteerItem
	for k, item := range s.pending {
		if item.projectID != projectID || item.roleID != roleID {
			continue
		}
		if taskID != "" && item.taskID != "" && item.taskID != taskID {
			continue
		}
		if item.timer != nil {
			item.timer.Stop()
			item.timer = nil
		}
		out = append(out, *item)
		delete(s.pending, k)
	}
	return out
}

func (c *Coordinator) enqueueFallbackSteerInbox(ctx context.Context, projectID, roleID, taskID, target string, senders []string) {
	if c == nil || c.store == nil || projectID == "" || roleID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	who := strings.Join(senders, "、")
	if who == "" {
		who = "团队成员"
	}
	target = firstNonEmptyTrimmed(target, "#group")
	inboxTaskID := resolveInboxTaskBinding(ctx, c.store, projectID, roleID, taskID)
	_, inserted, err := c.store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     fmt.Sprintf("steer-fallback:%s:%s:%s:%s", projectID, roleID, target, NewID("sf")),
		ProjectID:    projectID,
		TaskID:       inboxTaskID,
		TargetRoleID: roleID,
		FromActor:    "system:steer-fallback",
		Content: fmt.Sprintf(
			"[未读新消息提醒] %s 在 %s 发来新消息，请立即执行 `teamctl msg read --target '%s' --unread` 查看并处理。",
			who, target, target,
		),
	})
	if err == nil && inserted {
		c.Wake()
	}
}
