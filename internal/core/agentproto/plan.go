package agentproto

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type TurnPlanStepStatus string

const (
	TurnPlanStepStatusPending    TurnPlanStepStatus = "pending"
	TurnPlanStepStatusInProgress TurnPlanStepStatus = "in_progress"
	TurnPlanStepStatusCompleted  TurnPlanStepStatus = "completed"
)

type TurnPlanStep struct {
	Step   string             `json:"step,omitempty"`
	Status TurnPlanStepStatus `json:"status,omitempty"`
}

type TurnPlanSnapshot struct {
	Explanation string         `json:"explanation,omitempty"`
	Steps       []TurnPlanStep `json:"steps,omitempty"`
}

func NormalizeTurnPlanStepStatus(raw string) TurnPlanStepStatus {
	switch strings.TrimSpace(raw) {
	case "pending", "Pending":
		return TurnPlanStepStatusPending
	case "inProgress", "in_progress", "InProgress":
		return TurnPlanStepStatusInProgress
	case "completed", "Completed":
		return TurnPlanStepStatusCompleted
	default:
		raw = strings.TrimSpace(raw)
		raw = strings.ReplaceAll(raw, " ", "_")
		return TurnPlanStepStatus(strings.ToLower(raw))
	}
}

func CloneTurnPlanSnapshot(snapshot *TurnPlanSnapshot) *TurnPlanSnapshot {
	if snapshot == nil {
		return nil
	}
	cloned := &TurnPlanSnapshot{
		Explanation: snapshot.Explanation,
	}
	if len(snapshot.Steps) > 0 {
		cloned.Steps = append([]TurnPlanStep(nil), snapshot.Steps...)
	}
	return cloned
}

// BuildTodoPlanSnapshot converts structured todo/item tool payloads emitted by
// coding agents (Claude TodoWrite, OpenCode/Antigravity todo updates) into a
// normalized TurnPlanSnapshot.
func BuildTodoPlanSnapshot(input map[string]any) *TurnPlanSnapshot {
	if len(input) == 0 {
		return nil
	}
	records := xutil.MapsFromAny(input["todos"])
	if len(records) == 0 {
		records = xutil.MapsFromAny(input["items"])
	}
	if len(records) == 0 {
		return nil
	}
	snapshot := &TurnPlanSnapshot{Steps: make([]TurnPlanStep, 0, len(records))}
	activeForms := make([]string, 0, len(records))
	for _, record := range records {
		step := strings.TrimSpace(xutil.FirstNonEmpty(
			xutil.LookupStringFromAny(record["content"]),
			xutil.LookupStringFromAny(record["step"]),
			xutil.LookupStringFromAny(record["title"]),
			xutil.LookupStringFromAny(record["activeForm"]),
		))
		if step == "" {
			continue
		}
		status := NormalizeTurnPlanStepStatus(xutil.LookupStringFromAny(record["status"]))
		if status == "" {
			status = TurnPlanStepStatusPending
		}
		snapshot.Steps = append(snapshot.Steps, TurnPlanStep{Step: step, Status: status})
		if active := strings.TrimSpace(xutil.LookupStringFromAny(record["activeForm"])); active != "" && status == TurnPlanStepStatusInProgress {
			activeForms = append(activeForms, active)
		}
	}
	if len(snapshot.Steps) == 0 {
		return nil
	}
	if len(activeForms) != 0 {
		snapshot.Explanation = strings.Join(activeForms, "；")
	}
	return snapshot
}
