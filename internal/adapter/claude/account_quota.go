package claude

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (t *Translator) captureAccountControlResponse(response map[string]any) {
	if len(response) == 0 {
		return
	}
	inner := lookupMap(response, "response")
	account := lookupMap(inner, "account")
	if len(account) == 0 {
		return
	}
	if sub := strings.TrimSpace(xutil.LookupStringFromAny(account["subscriptionType"])); sub != "" {
		t.lastSubscriptionType = sub
	}
	if provider := strings.TrimSpace(xutil.LookupStringFromAny(account["apiProvider"])); provider != "" {
		t.lastAccountAPIProvider = provider
	}
	if tokenSource := strings.TrimSpace(xutil.LookupStringFromAny(account["tokenSource"])); tokenSource != "" {
		t.lastAccountTokenSource = tokenSource
	}
}

func (t *Translator) observeRateLimitEvent(message map[string]any) Result {
	if t.lastAccountAPIProvider != "" && !strings.EqualFold(t.lastAccountAPIProvider, "firstParty") {
		return Result{}
	}
	if strings.EqualFold(t.lastAccountTokenSource, "ANTHROPIC_API_KEY") {
		return Result{}
	}
	quota := ParseClaudeRateLimitEvent(message, t.lastSubscriptionType, time.Now().UTC())
	if quota == nil {
		return Result{}
	}
	return Result{
		Events: []agentproto.Event{{
			Kind:     agentproto.EventCapabilityStateUpdated,
			ThreadID: t.sessionID,
			CapabilityState: &agentproto.CapabilityStateUpdate{
				Method:       "rate_limit_event",
				ThreadID:     t.sessionID,
				AccountQuota: quota,
			},
		}},
	}
}

// ParseClaudeRateLimitEvent parses Claude CLI `rate_limit_event` stream-json
// frames into the canonical official quota snapshot.
func ParseClaudeRateLimitEvent(message map[string]any, subscriptionType string, observedAt time.Time) *agentproto.AccountQuotaSnapshot {
	if len(message) == 0 {
		return nil
	}
	info := lookupMap(message, "rate_limit_info")
	subType := xutil.FirstNonEmpty(
		strings.TrimSpace(subscriptionType),
		strings.TrimSpace(xutil.LookupStringFromAny(message["subscription_type"])),
		strings.TrimSpace(xutil.LookupStringFromAny(message["subscriptionType"])),
		strings.TrimSpace(xutil.LookupStringFromAny(info["subscription_type"])),
		strings.TrimSpace(xutil.LookupStringFromAny(info["subscriptionType"])),
	)

	windowsByID := map[string]agentproto.AccountQuotaWindow{}
	addWindow := func(win agentproto.AccountQuotaWindow, ok bool) {
		if !ok {
			return
		}
		windowsByID[win.ID] = win
	}

	for _, rawWindows := range []map[string]any{
		lookupMap(info, "unifiedWindows"),
		lookupMap(info, "unified_windows"),
		lookupMap(info, "rate_limits"),
		lookupMap(message, "rate_limits"),
	} {
		for rawKey, rawVal := range rawWindows {
			winMap, _ := rawVal.(map[string]any)
			if len(winMap) == 0 {
				continue
			}
			addWindow(parseClaudeWindow(rawKey, winMap))
		}
	}

	if rateType := xutil.FirstNonEmpty(
		strings.TrimSpace(xutil.LookupStringFromAny(info["rateLimitType"])),
		strings.TrimSpace(xutil.LookupStringFromAny(info["rate_limit_type"])),
	); rateType != "" {
		win, ok := parseClaudeWindow(rateType, info)
		if ok {
			if _, exists := windowsByID[win.ID]; !exists || win.RemainingPercent != nil || win.UsedPercent != nil {
				windowsByID[win.ID] = win
			}
		}
	}

	if len(windowsByID) == 0 {
		return nil
	}
	windows := make([]agentproto.AccountQuotaWindow, 0, len(windowsByID))
	for _, win := range windowsByID {
		windows = append(windows, win)
	}
	sort.Slice(windows, func(i, j int) bool {
		if windows[i].WindowDurationMins != windows[j].WindowDurationMins {
			if windows[i].WindowDurationMins == 0 {
				return false
			}
			if windows[j].WindowDurationMins == 0 {
				return true
			}
			return windows[i].WindowDurationMins < windows[j].WindowDurationMins
		}
		return windows[i].ID < windows[j].ID
	})

	return agentproto.NormalizeAccountQuotaSnapshot(&agentproto.AccountQuotaSnapshot{
		Backend:      agentproto.BackendClaude,
		OfficialPlan: true,
		AuthMode:     "claude.ai",
		PlanType:     subType,
		Source:       agentproto.AccountQuotaSourcePassive,
		ObservedAt:   observedAt,
		Groups: []agentproto.AccountQuotaGroup{{
			ID:      "default",
			Windows: windows,
		}},
	})
}

func parseClaudeWindow(rawID string, raw map[string]any) (agentproto.AccountQuotaWindow, bool) {
	id, label, durationMins := canonicalClaudeWindowSpec(rawID)
	if id == "" {
		return agentproto.AccountQuotaWindow{}, false
	}
	status := strings.TrimSpace(xutil.LookupStringFromAny(raw["status"]))

	var usedPercent *float64
	var remPercent *float64

	if v, ok := lookupClaudeFloat(raw["used_percentage"]); ok {
		usedPercent = &v
	} else if v, ok := lookupClaudeFloat(raw["usedPercent"]); ok {
		usedPercent = &v
	} else if v, ok := lookupClaudeFloat(raw["utilization"]); ok {
		if v >= 0 && v <= 1.0 {
			v *= 100
		}
		usedPercent = &v
	} else if v, ok := lookupClaudeFloat(raw["remaining_percentage"]); ok {
		remPercent = &v
	} else if v, ok := lookupClaudeFloat(raw["remainingPercent"]); ok {
		remPercent = &v
	}

	if usedPercent == nil && remPercent == nil && !strings.EqualFold(status, "rejected") {
		return agentproto.AccountQuotaWindow{}, false
	}

	var resetsAt *time.Time
	if ts, ok := parseClaudeResetTime(raw["resetsAt"], raw["resets_at"]); ok {
		resetsAt = &ts
	}

	return agentproto.AccountQuotaWindow{
		ID:                 id,
		Label:              label,
		WindowDurationMins: durationMins,
		RemainingPercent:   remPercent,
		UsedPercent:        usedPercent,
		ResetsAt:           resetsAt,
		Status:             status,
	}, true
}

func canonicalClaudeWindowSpec(rawID string) (string, string, int64) {
	norm := strings.ToLower(strings.TrimSpace(rawID))
	switch norm {
	case "five_hour", "5h", "session":
		return "five_hour", "5h", 300
	case "seven_day", "7d", "weekly":
		return "seven_day", "周", 10080
	case "seven_day_opus", "7d_opus", "opus":
		return "seven_day_opus", "Opus周", 10080
	case "seven_day_sonnet", "7d_sonnet", "sonnet":
		return "seven_day_sonnet", "Sonnet周", 10080
	case "":
		return "", "", 0
	default:
		return norm, norm, 0
	}
}

func parseClaudeResetTime(values ...any) (time.Time, bool) {
	for _, raw := range values {
		switch typed := raw.(type) {
		case int64:
			if typed > 0 {
				return time.Unix(typed, 0).UTC(), true
			}
		case int:
			if typed > 0 {
				return time.Unix(int64(typed), 0).UTC(), true
			}
		case float64:
			if typed > 0 {
				return time.Unix(int64(typed), 0).UTC(), true
			}
		case json.Number:
			if v, err := typed.Int64(); err == nil && v > 0 {
				return time.Unix(v, 0).UTC(), true
			}
		case string:
			trimmed := strings.TrimSpace(typed)
			if trimmed == "" {
				continue
			}
			if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
				return parsed.UTC(), true
			}
			if v, err := strconv.ParseInt(trimmed, 10, 64); err == nil && v > 0 {
				return time.Unix(v, 0).UTC(), true
			}
		}
	}
	return time.Time{}, false
}

func lookupClaudeFloat(raw any) (float64, bool) {
	switch typed := raw.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		v, err := typed.Float64()
		return v, err == nil
	case string:
		v, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return v, err == nil
	default:
		return 0, false
	}
}
