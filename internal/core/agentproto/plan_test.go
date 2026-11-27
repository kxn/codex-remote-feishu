package agentproto

import (
	"reflect"
	"testing"
)

func TestBuildTodoPlanSnapshot(t *testing.T) {
	if got := BuildTodoPlanSnapshot(nil); got != nil {
		t.Fatalf("expected nil for empty input, got %#v", got)
	}

	got := BuildTodoPlanSnapshot(map[string]any{
		"items": []any{
			map[string]any{"title": "Inspect schema", "status": "Completed"},
			map[string]any{"step": "Apply patch", "status": "inProgress", "activeForm": "Applying patch"},
			map[string]any{"activeForm": "Run tests"},
			map[string]any{"status": "pending"},
		},
	})
	want := &TurnPlanSnapshot{
		Explanation: "Applying patch",
		Steps: []TurnPlanStep{
			{Step: "Inspect schema", Status: TurnPlanStepStatusCompleted},
			{Step: "Apply patch", Status: TurnPlanStepStatusInProgress},
			{Step: "Run tests", Status: TurnPlanStepStatusPending},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildTodoPlanSnapshot = %#v, want %#v", got, want)
	}
}
