package team

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

type GuardConfig struct {
	WakeLoopBackoff  time.Duration
	MaxNoProgressRun int
	StallThreshold   time.Duration
	MaxStallRestarts int
}

func DefaultGuardConfig() GuardConfig {
	return GuardConfig{
		WakeLoopBackoff:  60 * time.Second,
		MaxNoProgressRun: 3,
		StallThreshold:   2 * time.Minute,
		MaxStallRestarts: 2,
	}
}

type RunTelemetry struct {
	RunID              string
	ProjectID          string
	RoleID             string
	TaskID             string
	MsgKey             string
	TriggerKind        string
	ReplyTarget        string
	SourceMsgID        string
	OutboundToolCalls  int
	TaskMutations      int
	LocalToolCalls     int
	ReadToolCalls      int
	DecisionAsked      bool
	ConfirmHintPending bool
	LastAssistantText  string
}

type roleGuardState struct {
	MsgStreaks      map[string]int
	MsgBackoffUntil map[string]time.Time
	ParkedMsgs      map[string]bool
	ParkReasons     map[string]string
	StallRestarts   map[string]int
	StallLastAt     map[string]time.Time
	StallTaskStamp  map[string]string
	AntiSilenceSent map[string]int
	ConfirmNudged   map[string]bool
	ContextTokens   int
	ContextPct      int
}

func InboxMsgGuardKey(msg InboxMessage) string {
	if s := strings.TrimSpace(msg.SourceMsgID); s != "" {
		return s
	}
	if d := strings.TrimSpace(msg.DedupKey); d != "" {
		return d
	}
	return strings.TrimSpace(msg.ID)
}

type scopeContextUsage struct {
	ContextTokens int
	ContextPct    int
}

// GuardTracker enforces Raft-style WakeLoopGuard (2 no-progress -> 60s backoff,
// 3 -> park), stalledWithWork (bounded auto-restart max 2), and anti-silence
// communication-gap handling.
type GuardTracker struct {
	cfg GuardConfig
	mu  sync.Mutex

	runs          map[string]*RunTelemetry
	roles         map[string]*roleGuardState
	taskContext   map[string]scopeContextUsage
	decisionAsked map[string]bool
}

func NewGuardTracker(cfg GuardConfig) *GuardTracker {
	def := DefaultGuardConfig()
	if cfg.WakeLoopBackoff <= 0 {
		cfg.WakeLoopBackoff = def.WakeLoopBackoff
	}
	if cfg.MaxNoProgressRun <= 0 {
		cfg.MaxNoProgressRun = def.MaxNoProgressRun
	}
	if cfg.StallThreshold <= 0 {
		cfg.StallThreshold = def.StallThreshold
	}
	if cfg.MaxStallRestarts <= 0 {
		cfg.MaxStallRestarts = def.MaxStallRestarts
	}
	return &GuardTracker{
		cfg:           cfg,
		runs:          map[string]*RunTelemetry{},
		roles:         map[string]*roleGuardState{},
		taskContext:   map[string]scopeContextUsage{},
		decisionAsked: map[string]bool{},
	}
}

func (g *GuardTracker) roleStateLocked(projectID, roleID string) *roleGuardState {
	key := ledgerRoleKey(projectID, roleID)
	st := g.roles[key]
	if st == nil {
		st = &roleGuardState{
			MsgStreaks:      map[string]int{},
			MsgBackoffUntil: map[string]time.Time{},
			ParkedMsgs:      map[string]bool{},
			ParkReasons:     map[string]string{},
			StallRestarts:   map[string]int{},
			StallLastAt:     map[string]time.Time{},
			StallTaskStamp:  map[string]string{},
			AntiSilenceSent: map[string]int{},
			ConfirmNudged:   map[string]bool{},
		}
		g.roles[key] = st
	}
	return st
}

func (g *GuardTracker) StartRun(t RunTelemetry) {
	if g == nil || strings.TrimSpace(t.RunID) == "" {
		return
	}
	g.mu.Lock()
	copyT := t
	g.runs[t.RunID] = &copyT
	g.mu.Unlock()
}

func (g *GuardTracker) resetProgressStateLocked(st *roleGuardState, taskID string, clearStall bool) {
	st.MsgStreaks = map[string]int{}
	st.MsgBackoffUntil = map[string]time.Time{}
	if clearStall && taskID != "" {
		delete(st.StallRestarts, taskID)
		delete(st.StallLastAt, taskID)
		delete(st.StallTaskStamp, taskID)
	}
}

func (g *GuardTracker) RecordToolActivity(runID string, outbound, taskMutated bool) {
	if g == nil || strings.TrimSpace(runID) == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	rt := g.runs[runID]
	if rt == nil {
		return
	}
	if outbound {
		rt.OutboundToolCalls++
	}
	if taskMutated {
		rt.TaskMutations++
		rt.ConfirmHintPending = false
	}
	if outbound || taskMutated {
		g.resetProgressStateLocked(g.roleStateLocked(rt.ProjectID, rt.RoleID), rt.TaskID, taskMutated)
	}
}

func (g *GuardTracker) RecordLocalToolCall(runID string) {
	if g == nil || strings.TrimSpace(runID) == "" {
		return
	}
	g.mu.Lock()
	if rt := g.runs[runID]; rt != nil {
		rt.LocalToolCalls++
		g.resetProgressStateLocked(g.roleStateLocked(rt.ProjectID, rt.RoleID), rt.TaskID, false)
	}
	g.mu.Unlock()
}

func (g *GuardTracker) RecordReadToolCall(runID string) {
	if g == nil || strings.TrimSpace(runID) == "" {
		return
	}
	g.mu.Lock()
	if rt := g.runs[runID]; rt != nil {
		rt.ReadToolCalls++
		g.resetProgressStateLocked(g.roleStateLocked(rt.ProjectID, rt.RoleID), rt.TaskID, false)
	}
	g.mu.Unlock()
}

func (g *GuardTracker) RecordDecisionAsked(runID string) {
	runID = strings.TrimSpace(runID)
	if g == nil || runID == "" {
		return
	}
	g.mu.Lock()
	if g.decisionAsked == nil {
		g.decisionAsked = map[string]bool{}
	}
	g.decisionAsked[runID] = true
	if rt := g.runs[runID]; rt != nil {
		rt.DecisionAsked = true
		rt.ConfirmHintPending = false
	}
	g.mu.Unlock()
}

func (g *GuardTracker) RecordConfirmationHint(runID string) {
	runID = strings.TrimSpace(runID)
	if g == nil || runID == "" {
		return
	}
	g.mu.Lock()
	if rt := g.runs[runID]; rt != nil && !rt.DecisionAsked {
		rt.ConfirmHintPending = true
	}
	g.mu.Unlock()
}

func (g *GuardTracker) HasDecisionAsked(runID string) bool {
	runID = strings.TrimSpace(runID)
	if g == nil || runID == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.decisionAsked[runID] {
		return true
	}
	if rt := g.runs[runID]; rt != nil {
		return rt.DecisionAsked
	}
	return false
}

// HasOutboundActivity reports whether the run already sent an outbound team
// message or decision card before exiting.
func (g *GuardTracker) HasOutboundActivity(runID string) bool {
	runID = strings.TrimSpace(runID)
	if g == nil || runID == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.decisionAsked[runID] {
		return true
	}
	if rt := g.runs[runID]; rt != nil {
		return rt.OutboundToolCalls > 0 || rt.DecisionAsked
	}
	return false
}

func (g *GuardTracker) RecordAssistantText(runID, text string) {
	if g == nil || strings.TrimSpace(runID) == "" {
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	g.mu.Lock()
	if rt := g.runs[runID]; rt != nil {
		rt.LastAssistantText = text
	}
	g.mu.Unlock()
}

func (g *GuardTracker) RecordContextUsage(projectID, roleID string, tokens, pct int) {
	if g == nil || (tokens <= 0 && pct <= 0) {
		return
	}
	g.mu.Lock()
	st := g.roleStateLocked(projectID, roleID)
	if tokens > 0 {
		st.ContextTokens = tokens
	}
	if pct > 0 {
		st.ContextPct = pct
	}
	g.mu.Unlock()
}

func (g *GuardTracker) RecordContextUtilization(projectID, roleID string, pct int) {
	g.RecordContextUsage(projectID, roleID, 0, pct)
}

func (g *GuardTracker) ContextTokens(projectID, roleID string) int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.roleStateLocked(projectID, roleID).ContextTokens
}

func (g *GuardTracker) ContextUtilization(projectID, roleID string) int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.roleStateLocked(projectID, roleID).ContextPct
}

func (g *GuardTracker) ResetContextUtilization(projectID, roleID string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	st := g.roleStateLocked(projectID, roleID)
	st.ContextPct = 0
	st.ContextTokens = 0
	g.mu.Unlock()
}

func (g *GuardTracker) RecordContextUsageForScope(projectID, roleID, taskID string, tokens, pct int) {
	if strings.TrimSpace(taskID) == "" {
		g.RecordContextUsage(projectID, roleID, tokens, pct)
		return
	}
	if g == nil || (tokens <= 0 && pct <= 0) {
		return
	}
	key := ledgerScopeKey(projectID, roleID, taskID)
	g.mu.Lock()
	if g.taskContext == nil {
		g.taskContext = map[string]scopeContextUsage{}
	}
	cur := g.taskContext[key]
	if tokens > 0 {
		cur.ContextTokens = tokens
	}
	if pct > 0 {
		cur.ContextPct = pct
	}
	g.taskContext[key] = cur
	g.mu.Unlock()
}

func (g *GuardTracker) ContextTokensForScope(projectID, roleID, taskID string) int {
	if strings.TrimSpace(taskID) == "" {
		return g.ContextTokens(projectID, roleID)
	}
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.taskContext[ledgerScopeKey(projectID, roleID, taskID)].ContextTokens
}

func (g *GuardTracker) ContextUtilizationForScope(projectID, roleID, taskID string) int {
	if strings.TrimSpace(taskID) == "" {
		return g.ContextUtilization(projectID, roleID)
	}
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.taskContext[ledgerScopeKey(projectID, roleID, taskID)].ContextPct
}

func (g *GuardTracker) ResetContextUtilizationForScope(projectID, roleID, taskID string) {
	if strings.TrimSpace(taskID) == "" {
		g.ResetContextUtilization(projectID, roleID)
		return
	}
	if g == nil {
		return
	}
	g.mu.Lock()
	delete(g.taskContext, ledgerScopeKey(projectID, roleID, taskID))
	g.mu.Unlock()
}

func (g *GuardTracker) ClearPark(projectID, roleID string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	st := g.roleStateLocked(projectID, roleID)
	st.MsgStreaks = map[string]int{}
	st.MsgBackoffUntil = map[string]time.Time{}
	st.ParkedMsgs = map[string]bool{}
	st.ParkReasons = map[string]string{}
	st.StallRestarts = map[string]int{}
	st.StallLastAt = map[string]time.Time{}
	st.StallTaskStamp = map[string]string{}
	g.mu.Unlock()
}

func (g *GuardTracker) IsMessageDispatchAllowed(projectID, roleID, msgKey string, now time.Time) (bool, string) {
	if g == nil {
		return true, ""
	}
	msgKey = strings.TrimSpace(msgKey)
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.roleStateLocked(projectID, roleID)
	if msgKey != "" {
		if st.ParkedMsgs[msgKey] {
			return false, "parked:" + st.ParkReasons[msgKey]
		}
		if until, ok := st.MsgBackoffUntil[msgKey]; ok {
			if !until.IsZero() && now.UTC().Before(until.UTC()) {
				return false, "backoff"
			}
			delete(st.MsgBackoffUntil, msgKey)
		}
		return true, ""
	}
	for k := range st.ParkedMsgs {
		return false, "parked:" + st.ParkReasons[k]
	}
	for k, until := range st.MsgBackoffUntil {
		if !until.IsZero() && now.UTC().Before(until.UTC()) {
			return false, "backoff"
		}
		delete(st.MsgBackoffUntil, k)
	}
	return true, ""
}

func (g *GuardTracker) IsDispatchAllowed(projectID, roleID string, now time.Time) (bool, string) {
	return g.IsMessageDispatchAllowed(projectID, roleID, "", now)
}

type RunGuardOutcome struct {
	ParkedNow            bool
	NoProgressStreak     int
	BackoffUntil         time.Time
	NeedAntiSilenceNudge bool
	NeedConfirmCardNudge bool
	FallbackRelayText    string
	ReplyTarget          string
	SourceMsgID          string
	ProjectID            string
	RoleID               string
	TaskID               string
}

func (g *GuardTracker) FinishRun(runID string, status RunStatus, now time.Time) RunGuardOutcome {
	if g == nil || strings.TrimSpace(runID) == "" {
		return RunGuardOutcome{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	rt := g.runs[runID]
	delete(g.runs, runID)
	delete(g.decisionAsked, runID)
	if rt == nil {
		return RunGuardOutcome{}
	}
	st := g.roleStateLocked(rt.ProjectID, rt.RoleID)
	out := RunGuardOutcome{
		ReplyTarget: rt.ReplyTarget,
		SourceMsgID: rt.SourceMsgID,
		ProjectID:   rt.ProjectID,
		RoleID:      rt.RoleID,
		TaskID:      rt.TaskID,
	}

	madeLoopProgress := rt.OutboundToolCalls > 0 || rt.TaskMutations > 0 || rt.LocalToolCalls > 0 || rt.ReadToolCalls > 0
	if madeLoopProgress {
		g.resetProgressStateLocked(st, rt.TaskID, rt.TaskMutations > 0)
	} else if status == RunDone || status == RunFailed {
		// Only count unexpected/idle endings (not explicit cancellation from human/spec change).
		msgKey := firstNonEmpty(rt.MsgKey, rt.SourceMsgID)
		if msgKey == "" {
			msgKey = rt.RunID
		}
		streak := st.MsgStreaks[msgKey] + 1
		st.MsgStreaks[msgKey] = streak
		out.NoProgressStreak = streak
		if streak == 2 {
			until := now.UTC().Add(g.cfg.WakeLoopBackoff)
			st.MsgBackoffUntil[msgKey] = until
			out.BackoffUntil = until
		} else if streak >= g.cfg.MaxNoProgressRun {
			st.ParkedMsgs[msgKey] = true
			st.ParkReasons[msgKey] = fmt.Sprintf("msg %s: %d consecutive no-progress turns", msgKey, streak)
			delete(st.MsgBackoffUntil, msgKey)
			out.ParkedNow = true
		}
	}

	// Anti-silence runs whenever no outward communication or task mutation happened,
	// even if the agent invoked local/read tools before writing only assistant text.
	if (rt.TriggerKind == "human" || rt.TriggerKind == "anti-silence") && status == RunDone &&
		rt.OutboundToolCalls == 0 && rt.TaskMutations == 0 {
		triggerKey := rt.SourceMsgID
		if triggerKey == "" {
			triggerKey = rt.RunID
		}
		if st.AntiSilenceSent[triggerKey] == 0 {
			st.AntiSilenceSent[triggerKey] = 1
			out.NeedAntiSilenceNudge = true
		} else if strings.TrimSpace(rt.LastAssistantText) != "" {
			out.FallbackRelayText = rt.LastAssistantText
		}
	}
	if status == RunDone && rt.ConfirmHintPending && !rt.DecisionAsked && rt.TaskMutations == 0 {
		triggerKey := firstNonEmpty(rt.MsgKey, rt.SourceMsgID)
		if triggerKey == "" {
			triggerKey = rt.RunID
		}
		if st.ConfirmNudged == nil {
			st.ConfirmNudged = map[string]bool{}
		}
		if !st.ConfirmNudged[triggerKey] {
			st.ConfirmNudged[triggerKey] = true
			out.NeedConfirmCardNudge = true
		}
	}
	return out
}

func looksLikeWaitingForHumanConfirmation(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	strongCues := []string{
		"确认开工", "是否开工", "等你确认", "等你拍板", "需要你拍板", "需要你确认",
		"需要你决定", "请拍板", "请你拍板", "可以开工吗", "告诉我选",
		"选哪个", "选哪条", "选哪种", "哪种方案",
	}
	for _, cue := range strongCues {
		if strings.Contains(trimmed, cue) {
			return true
		}
	}
	softCues := []string{
		"请确认", "请你确认", "你确认", "请回复", "你回复这",
		"是否认可", "确认一下", "同意吗", "你决定",
	}
	matchedSoft := false
	for _, cue := range softCues {
		if strings.Contains(trimmed, cue) {
			matchedSoft = true
			break
		}
	}
	if !matchedSoft {
		return false
	}
	deliveryMarkers := []string{"现正式交付", "已完成", "已止血", "已上线", "达标", "无需回复", "先按默认"}
	isDeliveryReport := false
	for _, marker := range deliveryMarkers {
		if strings.Contains(trimmed, marker) {
			isDeliveryReport = true
			break
		}
	}
	if !isDeliveryReport {
		return true
	}
	runes := []rune(trimmed)
	if len(runes) > 200 {
		runes = runes[len(runes)-200:]
	}
	tail := string(runes)
	return strings.Contains(tail, "?") || strings.Contains(tail, "？")
}

func (g *GuardTracker) EvaluateStalledTask(ctx context.Context, store *Store, now time.Time) []struct {
	ProjectID   string
	RoleID      string
	Task        Task
	EscalateMax bool
} {
	if g == nil || store == nil {
		return nil
	}
	projects, err := store.ListProjects(ctx)
	if err != nil {
		return nil
	}
	var actions []struct {
		ProjectID   string
		RoleID      string
		Task        Task
		EscalateMax bool
	}
	for _, proj := range projects {
		if proj.Status != ProjectActive {
			continue
		}
		activeRuns, _ := store.ListActiveRuns(ctx, proj.ID)
		busyRole := map[string]bool{}
		busyTask := map[string]bool{}
		for _, r := range activeRuns {
			busyRole[r.RoleID] = true
			if r.TaskID != "" {
				busyTask[r.TaskID] = true
			}
		}
		members, _ := store.ListProjectMembers(ctx, proj.ID)
		activeMember := map[string]bool{}
		for _, m := range members {
			if m.Status == MemberActive {
				activeMember[strings.TrimSpace(m.RoleID)] = true
			}
		}
		leaderID := strings.TrimSpace(proj.LeaderRoleID)
		tasks, _ := store.ListTasks(ctx, proj.ID)
		hasOpenChild := map[string]bool{}
		for _, child := range tasks {
			parentID := strings.TrimSpace(child.ParentTaskID)
			if parentID != "" && !IsTerminalTaskStatus(child.Status) {
				hasOpenChild[parentID] = true
			}
		}
		for _, t := range tasks {
			ownerID := strings.TrimSpace(t.OwnerRoleID)
			targetRoleID := ownerID
			switch t.Status {
			case TaskRunning, TaskReview:
				if ownerID == "" || busyRole[ownerID] || busyTask[t.ID] || hasOpenChild[t.ID] {
					continue
				}
			case TaskPending:
				if busyTask[t.ID] || (ownerID != "" && activeMember[ownerID]) {
					continue
				}
				if leaderID == "" || !activeMember[leaderID] || busyRole[leaderID] {
					continue
				}
				targetRoleID = leaderID
			default:
				continue
			}
			if now.UTC().Sub(t.UpdatedAt.UTC()) < g.cfg.StallThreshold {
				continue
			}
			g.mu.Lock()
			st := g.roleStateLocked(proj.ID, targetRoleID)
			for k, until := range st.MsgBackoffUntil {
				if !until.After(now.UTC()) {
					delete(st.MsgBackoffUntil, k)
				}
			}
			if len(st.ParkedMsgs) > 0 || len(st.MsgBackoffUntil) > 0 {
				g.mu.Unlock()
				continue
			}
			if st.StallLastAt == nil {
				st.StallLastAt = map[string]time.Time{}
			}
			if st.StallTaskStamp == nil {
				st.StallTaskStamp = map[string]string{}
			}
			stamp := fmt.Sprintf("%s:%d", t.Status, t.UpdatedAt.UTC().UnixNano())
			if st.StallTaskStamp[t.ID] != stamp {
				st.StallTaskStamp[t.ID] = stamp
				delete(st.StallRestarts, t.ID)
			}
			if lastAt, ok := st.StallLastAt[t.ID]; ok && now.UTC().Sub(lastAt) < g.cfg.StallThreshold {
				g.mu.Unlock()
				continue
			}
			streak := st.StallRestarts[t.ID]
			if streak > g.cfg.MaxStallRestarts {
				g.mu.Unlock()
				continue
			}
			st.StallRestarts[t.ID] = streak + 1
			st.StallLastAt[t.ID] = now.UTC()
			g.mu.Unlock()

			actions = append(actions, struct {
				ProjectID   string
				RoleID      string
				Task        Task
				EscalateMax bool
			}{
				ProjectID:   proj.ID,
				RoleID:      targetRoleID,
				Task:        t,
				EscalateMax: streak >= g.cfg.MaxStallRestarts,
			})
		}
	}
	return actions
}
