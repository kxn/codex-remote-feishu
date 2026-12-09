package codex

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

// ParseRateLimitsQuotaSnapshot parses Codex `account/rateLimits/read` or
// `account/rateLimits/updated` payloads into the canonical official quota snapshot.
// Non-ChatGPT accounts or payloads without displayable official limits return nil.
func ParseRateLimitsQuotaSnapshot(payload map[string]any, account *agentproto.AccountState, source agentproto.AccountQuotaSource, observedAt time.Time) *agentproto.AccountQuotaSnapshot {
	if len(payload) == 0 {
		return nil
	}
	if account != nil {
		if authMode := strings.TrimSpace(account.AuthMode); authMode != "" && !strings.EqualFold(authMode, "chatgpt") {
			return nil
		}
	}

	primaryRaw := lookupMap(payload, "rateLimits")
	if len(primaryRaw) == 0 && hasDirectRateLimitSnapshotFields(payload) {
		primaryRaw = payload
	}
	byLimitID := lookupMap(payload, "rateLimitsByLimitId")

	planType := strings.TrimSpace(xutil.LookupStringFromAny(primaryRaw["planType"]))
	if planType == "" && account != nil {
		planType = strings.TrimSpace(account.PlanType)
	}
	if strings.EqualFold(planType, "unknown") {
		planType = ""
	}

	mainLimitID := xutil.FirstNonEmpty(
		strings.TrimSpace(xutil.LookupStringFromAny(primaryRaw["limitId"])),
		"codex",
	)
	creditsText := ""
	var groups []agentproto.AccountQuotaGroup
	seenBucketIDs := map[string]bool{}

	if len(primaryRaw) > 0 {
		grp, bucketPlan, bucketCredits, ok := parseCodexRateLimitBucket(primaryRaw, mainLimitID, "")
		if planType == "" && bucketPlan != "" {
			planType = bucketPlan
		}
		if creditsText == "" && bucketCredits != "" {
			creditsText = bucketCredits
		}
		if ok {
			groups = append(groups, grp)
			seenBucketIDs[mainLimitID] = true
		}
	}

	if len(byLimitID) > 0 {
		keys := make([]string, 0, len(byLimitID))
		for k := range byLimitID {
			if strings.TrimSpace(k) != "" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)

		// If primaryRaw did not exist, check main bucket first so it renders unnamed.
		if len(groups) == 0 {
			if mainBucket := lookupMap(byLimitID, mainLimitID); len(mainBucket) > 0 {
				grp, bucketPlan, bucketCredits, ok := parseCodexRateLimitBucket(mainBucket, mainLimitID, "")
				if planType == "" && bucketPlan != "" {
					planType = bucketPlan
				}
				if creditsText == "" && bucketCredits != "" {
					creditsText = bucketCredits
				}
				if ok {
					groups = append(groups, grp)
					seenBucketIDs[mainLimitID] = true
				}
			}
		}

		for _, key := range keys {
			bucket := lookupMap(byLimitID, key)
			if len(bucket) == 0 {
				continue
			}
			bucketID := xutil.FirstNonEmpty(strings.TrimSpace(xutil.LookupStringFromAny(bucket["limitId"])), strings.TrimSpace(key))
			if seenBucketIDs[bucketID] || seenBucketIDs[strings.TrimSpace(key)] {
				if planType == "" {
					if pt := normalizeCodexPlanType(bucket["planType"]); pt != "" {
						planType = pt
					}
				}
				if creditsText == "" {
					creditsText = parseCodexCreditsText(bucket["credits"])
				}
				continue
			}
			groupName := xutil.FirstNonEmpty(
				strings.TrimSpace(xutil.LookupStringFromAny(bucket["limitName"])),
				strings.TrimSpace(xutil.LookupStringFromAny(bucket["normalModelSlug"])),
				bucketID,
			)
			if strings.EqualFold(bucketID, "codex") && strings.TrimSpace(xutil.LookupStringFromAny(bucket["limitName"])) == "" {
				groupName = ""
			}
			grp, bucketPlan, bucketCredits, ok := parseCodexRateLimitBucket(bucket, bucketID, groupName)
			if planType == "" && bucketPlan != "" {
				planType = bucketPlan
			}
			if creditsText == "" && bucketCredits != "" {
				creditsText = bucketCredits
			}
			if ok {
				groups = append(groups, grp)
				seenBucketIDs[bucketID] = true
			}
		}
	}

	if len(groups) == 0 && creditsText == "" {
		return nil
	}
	return agentproto.NormalizeAccountQuotaSnapshot(&agentproto.AccountQuotaSnapshot{
		Backend:      agentproto.BackendCodex,
		OfficialPlan: true,
		AuthMode:     "chatgpt",
		PlanType:     planType,
		Source:       source,
		ObservedAt:   observedAt,
		Groups:       groups,
		CreditsText:  creditsText,
	})
}

func hasDirectRateLimitSnapshotFields(payload map[string]any) bool {
	return payload["primary"] != nil || payload["secondary"] != nil || payload["credits"] != nil
}

func normalizeCodexPlanType(raw any) string {
	planType := strings.TrimSpace(xutil.LookupStringFromAny(raw))
	if strings.EqualFold(planType, "unknown") {
		return ""
	}
	return planType
}

func parseCodexRateLimitBucket(raw map[string]any, groupID, groupName string) (agentproto.AccountQuotaGroup, string, string, bool) {
	if len(raw) == 0 {
		return agentproto.AccountQuotaGroup{}, "", "", false
	}
	planType := normalizeCodexPlanType(raw["planType"])
	creditsText := parseCodexCreditsText(raw["credits"])
	var windows []agentproto.AccountQuotaWindow
	if win, ok := parseCodexRateLimitWindow(lookupMap(raw, "primary"), "primary"); ok {
		windows = append(windows, win)
	}
	if win, ok := parseCodexRateLimitWindow(lookupMap(raw, "secondary"), "secondary"); ok {
		windows = append(windows, win)
	}
	if len(windows) == 0 {
		return agentproto.AccountQuotaGroup{}, planType, creditsText, false
	}
	return agentproto.AccountQuotaGroup{
		ID:      groupID,
		Name:    groupName,
		Windows: windows,
	}, planType, creditsText, true
}

func parseCodexRateLimitWindow(raw map[string]any, id string) (agentproto.AccountQuotaWindow, bool) {
	if len(raw) == 0 {
		return agentproto.AccountQuotaWindow{}, false
	}
	usedPercent, ok := lookupFloat64(raw["usedPercent"])
	if !ok {
		return agentproto.AccountQuotaWindow{}, false
	}
	durationMins, _ := lookupInt64(raw["windowDurationMins"])
	var resetsAt *time.Time
	if ts, ok := parseCodexResetTime(raw["resetsAt"]); ok {
		resetsAt = &ts
	}
	rem := 100 - usedPercent
	return agentproto.AccountQuotaWindow{
		ID:                 id,
		Label:              codexWindowLabel(id, durationMins),
		WindowDurationMins: durationMins,
		RemainingPercent:   &rem,
		UsedPercent:        &usedPercent,
		ResetsAt:           resetsAt,
	}, true
}

func codexWindowLabel(id string, durationMins int64) string {
	switch {
	case durationMins == 10080:
		return "周"
	case durationMins > 0 && durationMins%1440 == 0:
		return fmt.Sprintf("%dd", durationMins/1440)
	case durationMins > 0 && durationMins%60 == 0:
		return fmt.Sprintf("%dh", durationMins/60)
	case durationMins > 0:
		return fmt.Sprintf("%dm", durationMins)
	case id == "primary":
		return "5h"
	case id == "secondary":
		return "周"
	default:
		return id
	}
}

func parseCodexCreditsText(raw any) string {
	credits, _ := raw.(map[string]any)
	if len(credits) == 0 {
		return ""
	}
	if xutil.LookupBoolFromAny(credits["unlimited"]) {
		return "额外额度不限"
	}
	if !xutil.LookupBoolFromAny(credits["hasCredits"]) {
		return ""
	}
	balance := strings.TrimSpace(xutil.LookupStringFromAny(credits["balance"]))
	if balance == "" {
		return ""
	}
	if parsed, err := strconv.ParseFloat(balance, 64); err == nil && parsed <= 0 {
		return ""
	}
	return "额外余额 " + balance
}

func parseCodexResetTime(raw any) (time.Time, bool) {
	if ts, ok := lookupInt64(raw); ok && ts > 0 {
		return time.Unix(ts, 0).UTC(), true
	}
	if str := strings.TrimSpace(xutil.LookupStringFromAny(raw)); str != "" {
		if parsed, err := time.Parse(time.RFC3339, str); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

func lookupFloat64(raw any) (float64, bool) {
	switch typed := raw.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case int32:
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

func lookupInt64(raw any) (int64, bool) {
	switch typed := raw.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case float64:
		return int64(typed), true
	case float32:
		return int64(typed), true
	case json.Number:
		if v, err := typed.Int64(); err == nil {
			return v, true
		}
		if f, err := typed.Float64(); err == nil {
			return int64(f), true
		}
		return 0, false
	case string:
		v, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return v, err == nil
	default:
		return 0, false
	}
}
