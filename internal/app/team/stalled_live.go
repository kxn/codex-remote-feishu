package team

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type LiveStallConfig struct {
	StdinStallTimeout    time.Duration
	NonStdinStallTimeout time.Duration
	MaxRestarts          int
}

func DefaultLiveStallConfig() LiveStallConfig {
	return LiveStallConfig{
		StdinStallTimeout:    15 * time.Minute,
		NonStdinStallTimeout: 60 * time.Minute,
		MaxRestarts:          2,
	}
}

type LiveStallFacts struct {
	Backend           agentproto.Backend
	TurnInProgress    bool
	PendingInboxCount int
	OutstandingTools  int
	StaleFor          time.Duration
	RecoveryUnderway  bool
}

type LiveStallVerdict struct {
	Broken    bool
	Reason    string
	Threshold time.Duration
}

// SupportsLiveTurnSteer returns true for backends that accept live mid-turn
// CommandTurnSteer injection according to agentproto's capability SSOT.
func SupportsLiveTurnSteer(backend agentproto.Backend) bool {
	return agentproto.DefaultCapabilitiesForBackend(backend).TurnSteer
}

// EvaluateLiveStalledRun implements Raft's pure stalledWithWork verdict:
// a running turn is broken ONLY when work is waiting in inbox, no tool is
// actively executing, and no runtime progress occurred past the backend threshold.
func EvaluateLiveStalledRun(facts LiveStallFacts, cfg LiveStallConfig) LiveStallVerdict {
	def := DefaultLiveStallConfig()
	if cfg.StdinStallTimeout <= 0 {
		cfg.StdinStallTimeout = def.StdinStallTimeout
	}
	if cfg.NonStdinStallTimeout <= 0 {
		cfg.NonStdinStallTimeout = def.NonStdinStallTimeout
	}
	if facts.PendingInboxCount <= 0 {
		return LiveStallVerdict{Reason: "empty_inbox"}
	}
	if facts.RecoveryUnderway {
		return LiveStallVerdict{Reason: "recovery_underway"}
	}
	if !facts.TurnInProgress {
		return LiveStallVerdict{Reason: "turn_not_in_progress"}
	}
	if facts.OutstandingTools > 0 {
		return LiveStallVerdict{Reason: "outstanding_tool_running"}
	}
	threshold := cfg.StdinStallTimeout
	if !SupportsLiveTurnSteer(facts.Backend) {
		threshold = cfg.NonStdinStallTimeout
	}
	if facts.StaleFor < threshold {
		return LiveStallVerdict{Reason: "runtime_progress_recent", Threshold: threshold}
	}
	return LiveStallVerdict{Broken: true, Reason: "stalled_with_work", Threshold: threshold}
}

// LiveStallTracker bounds consecutive automatic restarts per live role run
// (max 2) so a permanently wedged session escalates once instead of thrashing.
type LiveStallTracker struct {
	mu      sync.Mutex
	streaks map[string]int
	gaveUp  map[string]bool
}

func NewLiveStallTracker() *LiveStallTracker {
	return &LiveStallTracker{
		streaks: map[string]int{},
		gaveUp:  map[string]bool{},
	}
}

func (t *LiveStallTracker) RecordProgress(projectID, roleID string) {
	if t == nil {
		return
	}
	key := ledgerRoleKey(projectID, roleID)
	t.mu.Lock()
	delete(t.streaks, key)
	delete(t.gaveUp, key)
	t.mu.Unlock()
}

func (t *LiveStallTracker) RecordRestart(projectID, roleID string, maxRestarts int) (allowed bool, escalateOnce bool) {
	if t == nil {
		return true, false
	}
	if maxRestarts <= 0 {
		maxRestarts = 2
	}
	key := ledgerRoleKey(projectID, roleID)
	t.mu.Lock()
	defer t.mu.Unlock()
	cur := t.streaks[key]
	if cur >= maxRestarts {
		if !t.gaveUp[key] {
			t.gaveUp[key] = true
			return false, true
		}
		return false, false
	}
	t.streaks[key] = cur + 1
	return true, false
}

func (s *Store) CountPendingInboxForRole(ctx context.Context, projectID, roleID string) int {
	if s == nil {
		return 0
	}
	var count int
	_ = s.WithTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM inbox_messages im
			JOIN projects p ON p.id = im.project_id
			JOIN project_members pm ON pm.project_id = im.project_id AND pm.role_id = im.target_role_id
			LEFT JOIN tasks t ON t.id = im.task_id
			WHERE im.project_id = ? AND im.target_role_id = ? AND im.status = ?
			  AND p.status = ?
			  AND pm.status = ?
			  AND (im.task_id = '' OR (t.id IS NOT NULL AND t.status NOT IN ('waiting_human', 'done', 'canceled', 'failed')))
		`, strings.TrimSpace(projectID), strings.TrimSpace(roleID), string(InboxPending), string(ProjectActive), string(MemberActive)).Scan(&count)
	})
	return count
}
