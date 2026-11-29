package team

import (
	"context"
	"strings"
	"sync"
	"time"
)

type MemoryCleanerConfig struct {
	IdleThreshold time.Duration
	CheckInterval time.Duration
	Cooldown      time.Duration
	MaxLines      int
	MaxBytes      int
}

func DefaultMemoryCleanerConfig() MemoryCleanerConfig {
	return MemoryCleanerConfig{
		IdleThreshold: 10 * time.Minute,
		CheckInterval: 5 * time.Minute,
		Cooldown:      2 * time.Hour,
		MaxLines:      MaxMemoryIndexLines,
		MaxBytes:      MaxMemoryIndexBytes,
	}
}

type MemoryCleanTarget struct {
	ProjectID   string
	RoleID      string
	TeamHomeDir string
	Lines       int
	Bytes       int
	Reason      string
}

// MemoryCleaner schedules background maintenance wakes for idle roles whose
// `<TEAM_HOME>/MEMORY.md` index has outgrown the startup prompt cap, keeping
// cleanup out of hot startup prompts (Prompt Cache friendly).
type MemoryCleaner struct {
	cfg          MemoryCleanerConfig
	mu           sync.Mutex
	lastScan     time.Time
	lastPrompted map[string]time.Time
}

func NewMemoryCleaner(cfg MemoryCleanerConfig) *MemoryCleaner {
	def := DefaultMemoryCleanerConfig()
	if cfg.IdleThreshold <= 0 {
		cfg.IdleThreshold = def.IdleThreshold
	}
	if cfg.CheckInterval <= 0 {
		cfg.CheckInterval = def.CheckInterval
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = def.Cooldown
	}
	if cfg.MaxLines <= 0 {
		cfg.MaxLines = def.MaxLines
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = def.MaxBytes
	}
	return &MemoryCleaner{
		cfg:          cfg,
		lastPrompted: map[string]time.Time{},
	}
}

func (m *MemoryCleaner) ShouldScan(now time.Time) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.lastScan.IsZero() && now.Sub(m.lastScan) < m.cfg.CheckInterval {
		return false
	}
	m.lastScan = now
	return true
}

func (m *MemoryCleaner) Evaluate(
	ctx context.Context,
	store *Store,
	stateDir string,
	activeRoles map[string]bool,
	pendingByRole map[string]int,
	now time.Time,
) []MemoryCleanTarget {
	if m == nil || store == nil || strings.TrimSpace(stateDir) == "" {
		return nil
	}
	if !m.ShouldScan(now) {
		return nil
	}
	projects, err := store.ListProjects(ctx)
	if err != nil {
		return nil
	}
	var targets []MemoryCleanTarget
	for _, proj := range projects {
		if proj.Status != ProjectActive {
			continue
		}
		members, mErr := store.ListProjectMembers(ctx, proj.ID)
		if mErr != nil {
			continue
		}
		for _, member := range members {
			if member.Status != MemberActive || member.LastActiveAt.IsZero() {
				continue
			}
			if now.UTC().Sub(member.LastActiveAt.UTC()) < m.cfg.IdleThreshold {
				continue
			}
			roleKey := ledgerRoleKey(proj.ID, member.RoleID)
			if activeRoles[roleKey] {
				continue
			}
			if pendingByRole != nil {
				if pendingByRole[roleKey] > 0 {
					continue
				}
			}
			homeDir := ProjectRoleHomeDir(stateDir, proj.ID, member.RoleID)
			lines, byteLen, exists := InspectMemoryFile(homeDir)
			if !exists || (lines <= m.cfg.MaxLines && byteLen <= m.cfg.MaxBytes) {
				continue
			}
			if pendingByRole == nil && store.CountPendingInboxForRole(ctx, proj.ID, member.RoleID) > 0 {
				continue
			}

			m.mu.Lock()
			prev, seen := m.lastPrompted[roleKey]
			onCooldown := seen && now.Sub(prev) < m.cfg.Cooldown
			if !onCooldown {
				m.lastPrompted[roleKey] = now
			}
			m.mu.Unlock()
			if onCooldown {
				continue
			}

			reason := "line_cap_exceeded"
			if byteLen > m.cfg.MaxBytes {
				reason = "byte_cap_exceeded"
			}
			targets = append(targets, MemoryCleanTarget{
				ProjectID:   proj.ID,
				RoleID:      member.RoleID,
				TeamHomeDir: homeDir,
				Lines:       lines,
				Bytes:       byteLen,
				Reason:      reason,
			})
		}
	}
	return targets
}
