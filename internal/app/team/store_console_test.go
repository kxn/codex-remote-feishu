package team

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreListDecisionsAndListProjectRuns(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	if _, err := store.UpsertRole(ctx, Role{
		ID:        "role-lead",
		Name:      "总控",
		IsLeader:  true,
		Backend:   "codex",
		GatewayID: "gw-1",
	}); err != nil {
		t.Fatalf("UpsertRole: %v", err)
	}
	if _, err := store.CreateProject(ctx, Project{
		ID:           "proj-1",
		Name:         "测试项目",
		ChatID:       "oc_chat_1",
		LeaderRoleID: "role-lead",
		Status:       ProjectActive,
	}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	if _, err := store.CreateDecision(ctx, HumanDecision{
		ID:                "dec-resolved",
		ProjectID:         "proj-1",
		RequestedByRoleID: "role-lead",
		Question:          "旧决策",
		OptionsJSON:       `["A","B"]`,
		Status:            DecisionPending,
	}, OutboxItem{GatewayID: "gw-1", ChatID: "oc_chat_1", MsgKind: OutboxKindCard, PayloadJSON: "{}"}); err != nil {
		t.Fatalf("CreateDecision(resolved): %v", err)
	}
	if _, err := store.ResolveDecision(ctx, "dec-resolved", "A", "ou_user"); err != nil {
		t.Fatalf("ResolveDecision: %v", err)
	}
	if _, err := store.CreateDecision(ctx, HumanDecision{
		ID:                "dec-pending",
		ProjectID:         "proj-1",
		RequestedByRoleID: "role-lead",
		Question:          "新待决",
		OptionsJSON:       `["X","Y"]`,
		Status:            DecisionPending,
	}, OutboxItem{GatewayID: "gw-1", ChatID: "oc_chat_1", MsgKind: OutboxKindCard, PayloadJSON: "{}"}); err != nil {
		t.Fatalf("CreateDecision(pending): %v", err)
	}

	decisions, err := store.ListDecisions(ctx, "proj-1")
	if err != nil {
		t.Fatalf("ListDecisions: %v", err)
	}
	if len(decisions) != 2 || decisions[0].ID != "dec-pending" || decisions[1].ID != "dec-resolved" {
		t.Fatalf("unexpected ListDecisions order: %+v", decisions)
	}

	for _, item := range []struct {
		id string
		ts time.Time
	}{
		{id: "run-old", ts: now},
		{id: "run-new", ts: now.Add(5 * time.Minute)},
	} {
		if _, err := store.CreateRun(ctx, AgentRun{
			ID:        item.id,
			ProjectID: "proj-1",
			RoleID:    "role-lead",
			Status:    RunDone,
			StartedAt: item.ts,
		}); err != nil {
			t.Fatalf("CreateRun(%s): %v", item.id, err)
		}
	}

	runs, err := store.ListProjectRuns(ctx, "proj-1", 10)
	if err != nil {
		t.Fatalf("ListProjectRuns: %v", err)
	}
	if len(runs) != 2 || runs[0].ID != "run-new" || runs[1].ID != "run-old" {
		t.Fatalf("unexpected ListProjectRuns order: %+v", runs)
	}
}
