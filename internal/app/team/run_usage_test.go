package team

import (
	"context"
	"testing"
)

func TestStoreAndCoordinatorRecordRunTokenUsage(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj, _, eng := seedTestProject(t, store)

	run, err := store.CreateRun(ctx, AgentRun{
		ProjectID: proj.ID,
		RoleID:    eng.ID,
		Status:    RunRunning,
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	coord.RecordRunTokenUsage(ctx, run.ID, RunTokenUsage{
		InputTokens:           120000,
		CachedInputTokens:     110000,
		OutputTokens:          3500,
		ReasoningOutputTokens: 900,
		ContextTokens:         64000,
		ContextWindow:         1048576,
	})

	// Lower cumulative counts must not regress monotonically increasing counters, while context occupancy updates.
	coord.RecordRunTokenUsage(ctx, run.ID, RunTokenUsage{
		InputTokens:       90000,
		CachedInputTokens: 80000,
		ContextTokens:     72000,
		ContextWindow:     1048576,
	})

	got, err := store.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.InputTokens != 120000 || got.CachedInputTokens != 110000 || got.OutputTokens != 3500 ||
		got.ReasoningOutputTokens != 900 || got.ContextTokens != 72000 || got.ContextWindow != 1048576 {
		t.Fatalf("unexpected persisted run usage: %+v", got)
	}
}
