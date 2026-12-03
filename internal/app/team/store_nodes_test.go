package team

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNodeStoreCRUDHeartbeatAndGuards(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	// node:local cannot be deleted or marked offline.
	if err := store.DeleteNode(ctx, LocalNodeID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden deleting node:local, got %v", err)
	}
	if err := store.MarkNodeStatus(ctx, LocalNodeID, NodeOffline); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden marking node:local offline, got %v", err)
	}

	now := time.Now().UTC().Add(-2 * time.Minute)
	created, err := store.UpsertNode(ctx, NodeRecord{
		ID:                "win-dev-01",
		DisplayName:       "Windows Workstation",
		OS:                "windows",
		Arch:              "amd64",
		Hostname:          "WIN-BUILD-01",
		AgentVersion:      "1.0.0",
		SecretHash:        "deadbeef",
		BackendsJSON:      `["codex","claude"]`,
		LocalProfilesJSON: `{"codex":["work"]}`,
		Status:            NodeOnline,
		LastHeartbeatAt:   now,
	})
	if err != nil {
		t.Fatalf("UpsertNode: %v", err)
	}
	if created.ID != "win-dev-01" || created.OS != "windows" || created.Status != NodeOnline {
		t.Fatalf("unexpected created node: %+v", created)
	}

	// VerifyNodeSecret checks hash constant-time and rejects disabled nodes.
	if _, ok, err := store.VerifyNodeSecret(ctx, "win-dev-01", "DEADBEEF"); err != nil || !ok {
		t.Fatalf("expected VerifyNodeSecret match, got ok=%v err=%v", ok, err)
	}
	if _, ok, err := store.VerifyNodeSecret(ctx, "win-dev-01", "wrong"); err != nil || ok {
		t.Fatalf("expected VerifyNodeSecret reject wrong hash, got ok=%v err=%v", ok, err)
	}

	// Stale heartbeat reaper marks old online remote nodes offline, preserving node:local.
	marked, err := store.MarkStaleNodesOffline(ctx, time.Now().UTC().Add(-45*time.Second))
	if err != nil {
		t.Fatalf("MarkStaleNodesOffline: %v", err)
	}
	if len(marked) != 1 || marked[0] != "win-dev-01" {
		t.Fatalf("expected [win-dev-01] marked offline, got %v", marked)
	}
	reloaded, err := store.GetNode(ctx, "win-dev-01")
	if err != nil || reloaded.Status != NodeOffline {
		t.Fatalf("expected win-dev-01 offline, got %+v err=%v", reloaded, err)
	}

	// Bound role blocks DeleteNode with ErrConflict.
	if _, err := store.UpsertRole(ctx, Role{
		ID:                "win-role",
		Name:              "Windows Dev",
		Backend:           "codex",
		NodeID:            "win-dev-01",
		ModelSource:       ModelSourceHubDispatch,
		HubProviderID:     "prov-1",
		BindingGeneration: 3,
	}); err != nil {
		t.Fatalf("UpsertRole: %v", err)
	}
	fetchedRole, err := store.GetRole(ctx, "win-role")
	if err != nil {
		t.Fatalf("GetRole: %v", err)
	}
	if fetchedRole.NodeID != "win-dev-01" || fetchedRole.ModelSource != ModelSourceHubDispatch || fetchedRole.HubProviderID != "prov-1" || fetchedRole.BindingGeneration != 3 {
		t.Fatalf("role node fields round-trip mismatch: %+v", fetchedRole)
	}
	if err := store.DeleteNode(ctx, "win-dev-01"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict deleting bound node, got %v", err)
	}
}

func TestProjectNodeWorkspacesAndRunNodeRoundTrip(t *testing.T) {
	store := openTestStore(t)
	proj, _, eng := seedTestProject(t, store)
	ctx := context.Background()

	if _, err := store.UpsertNode(ctx, NodeRecord{ID: "mac-studio", OS: "darwin", Arch: "arm64", Status: NodeOnline}); err != nil {
		t.Fatal(err)
	}
	ws, err := store.UpsertProjectNodeWorkspace(ctx, ProjectNodeWorkspace{
		ProjectID:       proj.ID,
		NodeID:          "mac-studio",
		WorkspaceKind:   "git",
		LocalRootPath:   "/repos/portal",
		LastVerifiedSHA: "abc1234",
		SyncStatus:      "ready",
	})
	if err != nil {
		t.Fatalf("UpsertProjectNodeWorkspace: %v", err)
	}
	if ws.LocalRootPath != "/repos/portal" || ws.LastVerifiedSHA != "abc1234" {
		t.Fatalf("unexpected ProjectNodeWorkspace: %+v", ws)
	}

	run, err := store.CreateRun(ctx, AgentRun{
		ProjectID: proj.ID,
		RoleID:    eng.ID,
		NodeID:    "mac-studio",
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	gotRun, err := store.GetRun(ctx, run.ID)
	if err != nil || gotRun.NodeID != "mac-studio" {
		t.Fatalf("expected run NodeID 'mac-studio', got %+v err=%v", gotRun, err)
	}
}
