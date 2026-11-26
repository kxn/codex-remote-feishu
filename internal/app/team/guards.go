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
	RunID             string
	ProjectID         string
	RoleID            string
	TaskID            string
	TriggerKind       string
	ReplyTarget       string
	SourceMsgID       string
	OutboundToolCalls int
	TaskMutations     int
	LastAssistantText string
}

type roleGuardState struct {
	NoProgressStreak int
	BackoffUntil     time.Time
	Parked           bool
	ParkReason       string
	StallRestarts    map[string]int
	AntiSilenceSent  map[string]int
	ContextPct       int
}

// GuardTracker enforces Raft-style WakeLoopGuard (2 no-progress -> 60s backoff,
// 3 -> park), stalledWithWork (bounded auto-restart max 2), and anti-silence
// communication-gap handling.
type GuardTracker struct {
	cfg GuardConfig
	mu  sync.Mutex

	runs  map[string]*RunTelemetry
	roles map[string]*roleGuardState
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
		cfg:   cfg,
		runs:  map[string]*RunTelemetry{},
		roles: map[string]*roleGuardState{},
	}
}

func (g *GuardTracker) roleStateLocked(projectID, roleID string) *roleGuardState {
	key := ledgerRoleKey(projectID, roleID)
	st := g.roles[key]
	if st == nil {
		st = &roleGuardState{
			StallRestarts:   map[string]int{},
			AntiSilenceSent: map[string]int{},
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
	}
	if outbound || taskMutated {
		st := g.roleStateLocked(rt.ProjectID, rt.RoleID)
		st.NoProgressStreak = 0
		st.BackoffUntil = time.Time{}
		st.Parked = false
		st.ParkReason = ""
		if rt.TaskID != "" {
			delete(st.StallRestarts, rt.TaskID)
		}
	}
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

func (g *GuardTracker) RecordContextUtilization(projectID, roleID string, pct int) {
	if g == nil || pct <= 0 {
		return
	}
	g.mu.Lock()
	g.roleStateLocked(projectID, roleID).ContextPct = pct
	g.mu.Unlock()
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
	g.roleStateLocked(projectID, roleID).ContextPct = 0
	g.mu.Unlock()
}

func (g *GuardTracker) ClearPark(projectID, roleID string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	st := g.roleStateLocked(projectID, roleID)
	st.NoProgressStreak = 0
	st.BackoffUntil = time.Time{}
	st.Parked = false
	st.ParkReason = ""
	st.StallRestarts = map[string]int{}
	g.mu.Unlock()
}

func (g *GuardTracker) IsDispatchAllowed(projectID, roleID string, now time.Time) (bool, string) {
	if g == nil {
		return true, ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.roleStateLocked(projectID, roleID)
	if st.Parked {
		return false, "parked:" + st.ParkReason
	}
	if !st.BackoffUntil.IsZero() && now.UTC().Before(st.BackoffUntil.UTC()) {
		return false, "backoff"
	}
	return true, ""
}

type RunGuardOutcome struct {
	ParkedNow            bool
	NoProgressStreak     int
	BackoffUntil         time.Time
	NeedAntiSilenceNudge bool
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

	if rt.OutboundToolCalls > 0 || rt.TaskMutations > 0 {
		st.NoProgressStreak = 0
		st.BackoffUntil = time.Time{}
		st.Parked = false
		st.ParkReason = ""
		return out
	}

	// Only count unexpected/idle endings (not explicit cancellation from human/spec change).
	if status == RunDone || status == RunFailed {
		st.NoProgressStreak++
		out.NoProgressStreak = st.NoProgressStreak
		if st.NoProgressStreak == 2 {
			st.BackoffUntil = now.UTC().Add(g.cfg.WakeLoopBackoff)
			out.BackoffUntil = st.BackoffUntil
		} else if st.NoProgressStreak >= g.cfg.MaxNoProgressRun {
			st.Parked = true
			st.ParkReason = fmt.Sprintf("%d consecutive no-progress turns", st.NoProgressStreak)
			out.ParkedNow = true
		}
	}

	if (rt.TriggerKind == "human" || rt.TriggerKind == "anti-silence") && status == RunDone {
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
	return out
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
		for _, r := range activeRuns {
			busyRole[r.RoleID] = true
		}
		tasks, _ := store.ListTasks(ctx, proj.ID)
		for _, t := range tasks {
			if t.Status != TaskRunning || strings.TrimSpace(t.OwnerRoleID) == "" {
				continue
			}
			if busyRole[t.OwnerRoleID] {
				continue
			}
			if now.UTC().Sub(t.UpdatedAt.UTC()) < g.cfg.StallThreshold {
				continue
			}
			g.mu.Lock()
			st := g.roleStateLocked(proj.ID, t.OwnerRoleID)
			if st.Parked || (!st.BackoffUntil.IsZero() && now.UTC().Before(st.BackoffUntil.UTC())) {
				g.mu.Unlock()
				continue
			}
			streak := st.StallRestarts[t.ID]
			if streak > g.cfg.MaxStallRestarts {
				g.mu.Unlock()
				continue
			}
			st.StallRestarts[t.ID] = streak + 1
			g.mu.Unlock()

			actions = append(actions, struct {
				ProjectID   string
				RoleID      string
				Task        Task
				EscalateMax bool
			}{
				ProjectID:   proj.ID,
				RoleID:      t.OwnerRoleID,
				Task:        t,
				EscalateMax: streak >= g.cfg.MaxStallRestarts,
			})
		}
	}
	return actions
}
