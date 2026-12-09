package agentproto

import (
	"math"
	"strings"
	"time"
)

type AccountQuotaSource string

const (
	AccountQuotaSourceActive  AccountQuotaSource = "active"
	AccountQuotaSourcePassive AccountQuotaSource = "passive"
)

var minValidQuotaResetAt = time.Date(1971, 1, 1, 0, 0, 0, 0, time.UTC)

// AccountQuotaWindow describes a single rate-limit window (e.g. 5h or weekly).
type AccountQuotaWindow struct {
	ID                 string     `json:"id"`
	Label              string     `json:"label,omitempty"`
	WindowDurationMins int64      `json:"windowDurationMins,omitempty"`
	RemainingPercent   *float64   `json:"remainingPercent,omitempty"`
	UsedPercent        *float64   `json:"usedPercent,omitempty"`
	ResetsAt           *time.Time `json:"resetsAt,omitempty"`
	Status             string     `json:"status,omitempty"`
}

// AccountQuotaGroup groups one or more windows (for example, per model pool).
type AccountQuotaGroup struct {
	ID      string               `json:"id"`
	Name    string               `json:"name,omitempty"`
	Windows []AccountQuotaWindow `json:"windows,omitempty"`
}

// AccountQuotaSnapshot is the canonical official subscription quota state.
type AccountQuotaSnapshot struct {
	Backend      Backend             `json:"backend"`
	OfficialPlan bool                `json:"officialPlan"`
	AuthMode     string              `json:"authMode,omitempty"`
	PlanType     string              `json:"planType,omitempty"`
	Source       AccountQuotaSource  `json:"source,omitempty"`
	ObservedAt   time.Time           `json:"observedAt,omitempty"`
	Groups       []AccountQuotaGroup `json:"groups,omitempty"`
	CreditsText  string              `json:"creditsText,omitempty"`
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, -1) {
		return 0
	}
	if math.IsInf(v, 1) || v > 100 {
		return 100
	}
	if v < 0 {
		return 0
	}
	return v
}

func floatPtr(v float64) *float64 {
	out := v
	return &out
}

func cloneTimePtr(in *time.Time) *time.Time {
	if in == nil || in.IsZero() {
		return nil
	}
	utc := in.UTC()
	if !utc.After(minValidQuotaResetAt) {
		return nil
	}
	return &utc
}

func normalizeQuotaWindow(win AccountQuotaWindow) (AccountQuotaWindow, bool) {
	out := AccountQuotaWindow{
		ID:                 strings.TrimSpace(win.ID),
		Label:              strings.TrimSpace(win.Label),
		WindowDurationMins: win.WindowDurationMins,
		ResetsAt:           cloneTimePtr(win.ResetsAt),
		Status:             strings.TrimSpace(win.Status),
	}
	if out.ID == "" {
		out.ID = strings.ToLower(out.Label)
	}
	switch {
	case win.RemainingPercent != nil && win.UsedPercent == nil:
		rem := clampPercent(*win.RemainingPercent)
		out.RemainingPercent = floatPtr(rem)
		out.UsedPercent = floatPtr(clampPercent(100 - rem))
	case win.UsedPercent != nil && win.RemainingPercent == nil:
		used := clampPercent(*win.UsedPercent)
		out.UsedPercent = floatPtr(used)
		out.RemainingPercent = floatPtr(clampPercent(100 - used))
	case win.RemainingPercent != nil && win.UsedPercent != nil:
		out.RemainingPercent = floatPtr(clampPercent(*win.RemainingPercent))
		out.UsedPercent = floatPtr(clampPercent(*win.UsedPercent))
	}
	if out.RemainingPercent == nil && out.UsedPercent == nil && !strings.EqualFold(out.Status, "rejected") {
		return AccountQuotaWindow{}, false
	}
	if out.ID == "" {
		out.ID = "default"
	}
	return out, true
}

func cloneQuotaWindow(win AccountQuotaWindow) AccountQuotaWindow {
	out := win
	if win.RemainingPercent != nil {
		out.RemainingPercent = floatPtr(*win.RemainingPercent)
	}
	if win.UsedPercent != nil {
		out.UsedPercent = floatPtr(*win.UsedPercent)
	}
	if win.ResetsAt != nil {
		utc := win.ResetsAt.UTC()
		out.ResetsAt = &utc
	}
	return out
}

func normalizeAccountQuotaSource(source AccountQuotaSource) AccountQuotaSource {
	switch AccountQuotaSource(strings.ToLower(strings.TrimSpace(string(source)))) {
	case AccountQuotaSourceActive:
		return AccountQuotaSourceActive
	case AccountQuotaSourcePassive:
		return AccountQuotaSourcePassive
	default:
		return ""
	}
}

// NormalizeAccountQuotaSnapshot normalizes, clamps, and validates a quota snapshot.
// Non-official or non-displayable snapshots normalize to nil.
func NormalizeAccountQuotaSnapshot(in *AccountQuotaSnapshot) *AccountQuotaSnapshot {
	if in == nil || !in.OfficialPlan {
		return nil
	}
	backend, ok := ParseBackend(in.Backend)
	if !ok && strings.TrimSpace(string(in.Backend)) == "" {
		return nil
	}
	if !ok {
		backend = Backend(strings.ToLower(strings.TrimSpace(string(in.Backend))))
	}
	planType := strings.TrimSpace(in.PlanType)
	if strings.EqualFold(planType, "unknown") {
		planType = ""
	}
	creditsText := strings.TrimSpace(in.CreditsText)
	out := &AccountQuotaSnapshot{
		Backend:      backend,
		OfficialPlan: true,
		AuthMode:     strings.TrimSpace(in.AuthMode),
		PlanType:     planType,
		Source:       normalizeAccountQuotaSource(in.Source),
		ObservedAt:   in.ObservedAt.UTC(),
		CreditsText:  creditsText,
	}
	if in.ObservedAt.IsZero() {
		out.ObservedAt = time.Time{}
	}
	for _, grp := range in.Groups {
		normGrp := AccountQuotaGroup{
			ID:   strings.TrimSpace(grp.ID),
			Name: strings.TrimSpace(grp.Name),
		}
		if normGrp.ID == "" {
			normGrp.ID = strings.ToLower(normGrp.Name)
		}
		if normGrp.ID == "" {
			normGrp.ID = "default"
		}
		for _, win := range grp.Windows {
			if normWin, keep := normalizeQuotaWindow(win); keep {
				normGrp.Windows = append(normGrp.Windows, normWin)
			}
		}
		if len(normGrp.Windows) > 0 {
			out.Groups = append(out.Groups, normGrp)
		}
	}
	if !out.HasDisplayableQuota() {
		return nil
	}
	return out
}

// CloneAccountQuotaSnapshot returns a deep copy of the normalized snapshot.
func CloneAccountQuotaSnapshot(in *AccountQuotaSnapshot) *AccountQuotaSnapshot {
	if in == nil {
		return nil
	}
	out := &AccountQuotaSnapshot{
		Backend:      in.Backend,
		OfficialPlan: in.OfficialPlan,
		AuthMode:     in.AuthMode,
		PlanType:     in.PlanType,
		Source:       in.Source,
		ObservedAt:   in.ObservedAt,
		CreditsText:  in.CreditsText,
	}
	if len(in.Groups) > 0 {
		out.Groups = make([]AccountQuotaGroup, len(in.Groups))
		for i, grp := range in.Groups {
			out.Groups[i] = AccountQuotaGroup{
				ID:   grp.ID,
				Name: grp.Name,
			}
			if len(grp.Windows) > 0 {
				out.Groups[i].Windows = make([]AccountQuotaWindow, len(grp.Windows))
				for j, win := range grp.Windows {
					out.Groups[i].Windows[j] = cloneQuotaWindow(win)
				}
			}
		}
	}
	return out
}

// HasDisplayableQuota reports whether the snapshot has at least one displayable
// quota window or non-empty credit balance for an official plan.
func (s *AccountQuotaSnapshot) HasDisplayableQuota() bool {
	if s == nil || !s.OfficialPlan {
		return false
	}
	if strings.TrimSpace(s.CreditsText) != "" {
		return true
	}
	for _, grp := range s.Groups {
		for _, win := range grp.Windows {
			if win.RemainingPercent != nil || win.UsedPercent != nil || strings.EqualFold(strings.TrimSpace(win.Status), "rejected") {
				return true
			}
		}
	}
	return false
}

// MergeAccountQuotaSnapshot merges sparse passive quota updates into base while
// preserving previously observed metadata and sibling groups/windows.
func MergeAccountQuotaSnapshot(base, patch *AccountQuotaSnapshot) *AccountQuotaSnapshot {
	normPatch := NormalizeAccountQuotaSnapshot(patch)
	normBase := NormalizeAccountQuotaSnapshot(base)
	if normBase == nil {
		return normPatch
	}
	if normPatch == nil {
		return normBase
	}
	if normBase.Backend != normPatch.Backend {
		return normPatch
	}
	merged := CloneAccountQuotaSnapshot(normBase)
	if normPatch.AuthMode != "" {
		merged.AuthMode = normPatch.AuthMode
	}
	if normPatch.PlanType != "" {
		merged.PlanType = normPatch.PlanType
	}
	if normPatch.CreditsText != "" {
		merged.CreditsText = normPatch.CreditsText
	}
	if normPatch.Source != "" {
		merged.Source = normPatch.Source
	}
	if !normPatch.ObservedAt.IsZero() && (merged.ObservedAt.IsZero() || normPatch.ObservedAt.After(merged.ObservedAt)) {
		merged.ObservedAt = normPatch.ObservedAt
	}

	groupIndex := make(map[string]int, len(merged.Groups))
	for i, grp := range merged.Groups {
		groupIndex[grp.ID] = i
	}
	for _, patchGrp := range normPatch.Groups {
		idx, exists := groupIndex[patchGrp.ID]
		if !exists {
			groupIndex[patchGrp.ID] = len(merged.Groups)
			merged.Groups = append(merged.Groups, cloneQuotaGroup(patchGrp))
			continue
		}
		targetGrp := &merged.Groups[idx]
		if patchGrp.Name != "" {
			targetGrp.Name = patchGrp.Name
		}
		winIndex := make(map[string]int, len(targetGrp.Windows))
		for j, win := range targetGrp.Windows {
			winIndex[win.ID] = j
		}
		for _, patchWin := range patchGrp.Windows {
			if wIdx, ok := winIndex[patchWin.ID]; ok {
				targetGrp.Windows[wIdx] = cloneQuotaWindow(patchWin)
			} else {
				winIndex[patchWin.ID] = len(targetGrp.Windows)
				targetGrp.Windows = append(targetGrp.Windows, cloneQuotaWindow(patchWin))
			}
		}
	}
	return NormalizeAccountQuotaSnapshot(merged)
}

func cloneQuotaGroup(grp AccountQuotaGroup) AccountQuotaGroup {
	out := AccountQuotaGroup{
		ID:   grp.ID,
		Name: grp.Name,
	}
	if len(grp.Windows) > 0 {
		out.Windows = make([]AccountQuotaWindow, len(grp.Windows))
		for i, win := range grp.Windows {
			out.Windows[i] = cloneQuotaWindow(win)
		}
	}
	return out
}

// PruneExpiredAccountQuotaWindows returns a deep copy with windows whose reset
// time has already elapsed removed. Returns nil if no displayable quota remains.
func PruneExpiredAccountQuotaWindows(in *AccountQuotaSnapshot, now time.Time) *AccountQuotaSnapshot {
	norm := NormalizeAccountQuotaSnapshot(in)
	if norm == nil {
		return nil
	}
	if now.IsZero() {
		return CloneAccountQuotaSnapshot(norm)
	}
	nowUTC := now.UTC()
	out := CloneAccountQuotaSnapshot(norm)
	keptGroups := make([]AccountQuotaGroup, 0, len(out.Groups))
	for _, grp := range out.Groups {
		keptWindows := make([]AccountQuotaWindow, 0, len(grp.Windows))
		for _, win := range grp.Windows {
			if win.ResetsAt != nil && !win.ResetsAt.After(nowUTC) {
				continue
			}
			keptWindows = append(keptWindows, win)
		}
		if len(keptWindows) > 0 {
			grp.Windows = keptWindows
			keptGroups = append(keptGroups, grp)
		}
	}
	out.Groups = keptGroups
	if !out.HasDisplayableQuota() {
		return nil
	}
	return out
}
