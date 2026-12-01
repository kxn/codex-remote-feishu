package team

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type CrashBreakerConfig struct {
	EarlyFailWindow  time.Duration
	MaxEarlyFailures int
	MaxStartFailures int
	Cooldown         time.Duration
	Now              func() time.Time
}

func DefaultCrashBreakerConfig() CrashBreakerConfig {
	return CrashBreakerConfig{
		EarlyFailWindow:  60 * time.Second,
		MaxEarlyFailures: 3,
		MaxStartFailures: 5,
		Cooldown:         5 * time.Minute,
	}
}

type crashRoleState struct {
	ProjectID      string
	RoleID         string
	EarlyFailCount int
	StartFailCount int
	Blocked        bool
	BlockReason    string
	LastError      string
	BlockedAt      time.Time
}

// WakeCrashLoopBreaker halts repeated startup/early crashes per (project, role)
// so broken auth/profiles or wedged binaries stop burning quota until cooled down or reset.
type WakeCrashLoopBreaker struct {
	cfg   CrashBreakerConfig
	mu    sync.Mutex
	roles map[string]*crashRoleState
}

func NewWakeCrashLoopBreaker(cfg CrashBreakerConfig) *WakeCrashLoopBreaker {
	def := DefaultCrashBreakerConfig()
	if cfg.EarlyFailWindow <= 0 {
		cfg.EarlyFailWindow = def.EarlyFailWindow
	}
	if cfg.MaxEarlyFailures <= 0 {
		cfg.MaxEarlyFailures = def.MaxEarlyFailures
	}
	if cfg.MaxStartFailures <= 0 {
		cfg.MaxStartFailures = def.MaxStartFailures
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = def.Cooldown
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	return &WakeCrashLoopBreaker{
		cfg:   cfg,
		roles: map[string]*crashRoleState{},
	}
}

func IsFatalBootError(errText string) bool {
	return agentproto.IsFatalBootErrorText(errText)
}

func (b *WakeCrashLoopBreaker) stateLocked(projectID, roleID string) *crashRoleState {
	key := ledgerRoleKey(projectID, roleID)
	st := b.roles[key]
	if st == nil {
		st = &crashRoleState{ProjectID: projectID, RoleID: roleID}
		b.roles[key] = st
	}
	return st
}

func (b *WakeCrashLoopBreaker) unblockIfExpiredLocked(st *crashRoleState, now time.Time) bool {
	if st == nil || !st.Blocked {
		return false
	}
	if strings.HasPrefix(st.BlockReason, "fatal_boot_error:") || b.cfg.Cooldown <= 0 {
		return false
	}
	if !st.BlockedAt.IsZero() && now.UTC().Sub(st.BlockedAt.UTC()) >= b.cfg.Cooldown {
		st.Blocked = false
		st.BlockReason = ""
		st.EarlyFailCount = 0
		st.StartFailCount = 0
		st.LastError = ""
		st.BlockedAt = time.Time{}
		return true
	}
	return false
}

func (b *WakeCrashLoopBreaker) RecordStartFailure(projectID, roleID, errText string, now time.Time) (trippedNow bool, reason string) {
	if b == nil {
		return false, ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.stateLocked(projectID, roleID)
	st.LastError = compactLine(errText, 160)
	if IsFatalBootError(errText) {
		wasBlocked := st.Blocked
		st.Blocked = true
		st.BlockReason = fmt.Sprintf("fatal_boot_error: %s", st.LastError)
		st.BlockedAt = now.UTC()
		return !wasBlocked, st.BlockReason
	}
	st.StartFailCount++
	if !st.Blocked && st.StartFailCount >= b.cfg.MaxStartFailures {
		st.Blocked = true
		st.BlockReason = fmt.Sprintf("start_fail_streak:%d (%s)", st.StartFailCount, st.LastError)
		st.BlockedAt = now.UTC()
		return true, st.BlockReason
	}
	return false, st.BlockReason
}

func (b *WakeCrashLoopBreaker) RecordRunFinished(projectID, roleID string, status RunStatus, duration time.Duration, exitReason string, now time.Time) (trippedNow bool, reason string) {
	if b == nil {
		return false, ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.stateLocked(projectID, roleID)
	if status == RunDone {
		st.EarlyFailCount = 0
		st.StartFailCount = 0
		st.LastError = ""
		return false, ""
	}
	if status != RunFailed {
		return false, ""
	}
	if IsFatalBootError(exitReason) {
		wasBlocked := st.Blocked
		st.Blocked = true
		st.BlockReason = fmt.Sprintf("fatal_boot_error: %s", compactLine(exitReason, 160))
		st.BlockedAt = now.UTC()
		return !wasBlocked, st.BlockReason
	}
	if duration >= 0 && duration < b.cfg.EarlyFailWindow {
		st.EarlyFailCount++
		st.LastError = compactLine(exitReason, 160)
		if !st.Blocked && st.EarlyFailCount >= b.cfg.MaxEarlyFailures {
			st.Blocked = true
			st.BlockReason = fmt.Sprintf("early_crash_streak:%d (<%s, last=%s)", st.EarlyFailCount, b.cfg.EarlyFailWindow, st.LastError)
			st.BlockedAt = now.UTC()
			return true, st.BlockReason
		}
	}
	return false, st.BlockReason
}

func (b *WakeCrashLoopBreaker) IsBlocked(projectID, roleID string) (bool, string) {
	now := time.Now().UTC()
	if b != nil && b.cfg.Now != nil {
		now = b.cfg.Now().UTC()
	}
	return b.IsBlockedAt(projectID, roleID, now)
}

func (b *WakeCrashLoopBreaker) IsBlockedAt(projectID, roleID string, now time.Time) (bool, string) {
	if b == nil {
		return false, ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.roles[ledgerRoleKey(projectID, roleID)]
	if st == nil || !st.Blocked {
		return false, ""
	}
	if b.unblockIfExpiredLocked(st, now) {
		return false, ""
	}
	return true, st.BlockReason
}

func (b *WakeCrashLoopBreaker) BlockedPairs(now time.Time) [][2]string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var pairs [][2]string
	for _, st := range b.roles {
		if st == nil || !st.Blocked {
			continue
		}
		if b.unblockIfExpiredLocked(st, now) {
			continue
		}
		if st.ProjectID != "" && st.RoleID != "" {
			pairs = append(pairs, [2]string{st.ProjectID, st.RoleID})
		}
	}
	return pairs
}

func (b *WakeCrashLoopBreaker) Reset(projectID, roleID string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	delete(b.roles, ledgerRoleKey(projectID, roleID))
	b.mu.Unlock()
}
