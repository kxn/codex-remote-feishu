package team

import (
	"fmt"
	"strings"
	"time"
)

const maxRunRecentActions = 3

// RecordRunActionSummary appends a concise human-readable action entry onto an active
// run for read-only Feishu status card observability and refreshes live progress.
func (c *Coordinator) RecordRunActionSummary(runID, action string) {
	if c == nil {
		return
	}
	runID = strings.TrimSpace(runID)
	action = compactLine(action, 24)
	if runID == "" || action == "" {
		return
	}
	now := c.cfg.Now().UTC()
	var (
		projectID string
		roleID    string
		changed   bool
	)
	c.mu.Lock()
	if handle := c.activeRuns[runID]; handle != nil && !handle.finalized {
		handle.lastEventAt = now
		if handle.stalledWarn {
			handle.stalledWarn = false
			changed = true
		}
		updated := appendCompactRecentAction(handle.recentActions, action)
		if len(updated) != len(handle.recentActions) || (len(updated) > 0 && updated[len(updated)-1] != handle.recentActions[len(handle.recentActions)-1]) {
			handle.recentActions = updated
			changed = true
		}
		projectID = handle.run.ProjectID
		roleID = handle.run.RoleID
	}
	c.mu.Unlock()
	if c.liveStall != nil && projectID != "" && roleID != "" {
		c.liveStall.RecordProgress(projectID, roleID)
	}
	if changed && projectID != "" {
		c.NotifyStatusCard(projectID, false)
	}
}

func appendCompactRecentAction(existing []string, action string) []string {
	cleaned := compactLine(action, 24)
	if cleaned == "" || cleaned == "处理中" {
		return existing
	}
	if len(existing) > 0 && existing[len(existing)-1] == cleaned {
		return existing
	}
	next := make([]string, len(existing), len(existing)+1)
	copy(next, existing)
	next = append(next, cleaned)
	if len(next) > maxRunRecentActions {
		next = next[len(next)-maxRunRecentActions:]
	}
	return next
}

func formatActiveRunObservationBadges(now time.Time, run ActiveRunSnapshot) string {
	var badges []string
	if run.Compacting {
		badges = append(badges, "🗜️ 上下文压缩中")
	}
	if run.SteerPending {
		badges = append(badges, "📩 新指令待读")
	}
	if run.StallWarning {
		silent := run.SilentFor
		if silent <= 0 && !run.StartedAt.IsZero() && now.After(run.StartedAt) {
			silent = now.Sub(run.StartedAt)
		}
		if silent > 0 {
			badges = append(badges, fmt.Sprintf("🟡 静默 %s，监控中", formatCompactDuration(silent)))
		} else {
			badges = append(badges, "🟡 静默监控中")
		}
	}
	if len(run.RecentActions) > 0 {
		start := 0
		if len(run.RecentActions) > 2 {
			start = len(run.RecentActions) - 2
		}
		badges = append(badges, "▸ 最近："+strings.Join(run.RecentActions[start:], " → "))
	}
	if len(badges) == 0 {
		return ""
	}
	return " · " + strings.Join(badges, " · ")
}

func decorateStatusCardStallIndicator(subtitle, theme string, runs []ActiveRunSnapshot) (string, string) {
	for _, run := range runs {
		if run.StallWarning {
			if theme == "info" {
				theme = "warn"
			}
			return subtitle + " · 🟡 存在静默提醒", theme
		}
	}
	return subtitle, theme
}
