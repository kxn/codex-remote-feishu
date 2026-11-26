package team

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

type CrashBreakerConfig struct {
	EarlyFailWindow  time.Duration
	MaxEarlyFailures int
	MaxStartFailures int
}

func DefaultCrashBreakerConfig() CrashBreakerConfig {
	return CrashBreakerConfig{
		EarlyFailWindow:  60 * time.Second,
		MaxEarlyFailures: 3,
		MaxStartFailures: 5,
	}
}

type crashRoleState struct {
	EarlyFailCount int
	StartFailCount int
	Blocked        bool
	BlockReason    string
	LastError      string
	BlockedAt      time.Time
}

// WakeCrashLoopBreaker halts repeated startup/early crashes per (project, role)
// so broken auth/profiles or wedged binaries stop burning quota until a human resets.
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
	return &WakeCrashLoopBreaker{
		cfg:   cfg,
		roles: map[string]*crashRoleState{},
	}
}

func IsFatalBootError(errText string) bool {
	lower := strings.ToLower(strings.TrimSpace(errText))
	if lower == "" {
		return false
	}
	for _, needle := range []string{
		"prepare codex team profile",
		"prepare claude team profile",
		"prepare opencode team profile",
		"prepare antigravity team",
		"claude binary not found",
		"codex binary not found",
		"opencode binary not found",
		"antigravity (agy) executable not found",
		"antigravity_binary_not_found",
		"antigravity_model_unavailable",
		"antigravity_invalid_model",
		"antigravity_auth_required",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func (b *WakeCrashLoopBreaker) stateLocked(projectID, roleID string) *crashRoleState {
	key := ledgerRoleKey(projectID, roleID)
	st := b.roles[key]
	if st == nil {
		st = &crashRoleState{}
		b.roles[key] = st
	}
	return st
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
	if b == nil {
		return false, ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.roles[ledgerRoleKey(projectID, roleID)]
	if st == nil || !st.Blocked {
		return false, ""
	}
	return true, st.BlockReason
}

func (b *WakeCrashLoopBreaker) Reset(projectID, roleID string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	delete(b.roles, ledgerRoleKey(projectID, roleID))
	b.mu.Unlock()
}
