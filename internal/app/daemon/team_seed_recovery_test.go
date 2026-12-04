package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestMissingSeedRebuildsFromLocalOrRemotePrimaryForColdRole(t *testing.T) {
	for _, remote := range []bool{false, true} {
		name := "local"
		if remote {
			name = "remote"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			app, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "seed-repair-node", nil)
			project, err := tr.Store.CreateProject(ctx, team.Project{Name: "Repair snapshot", ChatID: "repair-" + name})
			if err != nil {
				t.Fatal(err)
			}
			source := t.TempDir()
			if err := os.WriteFile(filepath.Join(source, "input.txt"), []byte("authoritative data"), 0644); err != nil {
				t.Fatal(err)
			}
			spec := source
			if remote {
				spec = "seed-repair-node:" + source
			}
			project, _, err = app.bindProjectWorkspace(ctx, project.ID, spec)
			if err != nil {
				t.Fatal(err)
			}
			oldID := project.SeedObjectID
			old, err := tr.Exchange.Head(ctx, oldID)
			if err != nil {
				t.Fatal(err)
			}
			if old.Pinned {
				t.Fatal("system snapshots must be retained by project references rather than permanent pins")
			}
			if err := tr.Exchange.Delete(ctx, oldID); err != nil {
				t.Fatal(err)
			}
			// A new role has no validated local fallback. The normal production
			// WorkspaceManager wiring must repair and materialize its real inputs.
			dir, err := tr.Workspaces.EnsureMemberWorkspace(ctx, project, "cold-role")
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "input.txt"))
			if err != nil || string(raw) != "authoritative data" {
				t.Fatalf("cold role input=%q: %v", raw, err)
			}
			current, err := tr.Store.GetProject(ctx, project.ID)
			if err != nil || current.SeedObjectID == oldID || current.SeedObjectID == "" {
				t.Fatalf("seed binding was not repaired: %+v %v", current, err)
			}
			if err := tr.Exchange.Delete(ctx, current.SeedObjectID); err != nil {
				t.Fatal(err)
			}
			request := team.CarrierLaunchRequest{RunID: "cold-remote-" + name, InstanceID: "cold-remote-" + name, ProjectID: project.ID, RoleID: "cold-edge-role", NodeID: "seed-repair-node", Backend: agentproto.BackendCodex, ModelSource: team.ModelSourceNodeLocal, ToolToken: "test-token"}
			if _, err := tr.Carrier.launchRemoteSlot(ctx, request, agentproto.BackendCodex, nil); err != nil {
				t.Fatalf("remote cold prepare did not repair missing input: %v", err)
			}
			remoteDir := tr.Carrier.SlotWorkDir(request.InstanceID)
			raw, err = os.ReadFile(filepath.Join(remoteDir, "input.txt"))
			if err != nil || string(raw) != "authoritative data" {
				t.Fatalf("remote cold input=%q: %v", raw, err)
			}

		})
	}
}

func TestSeedRecoveryKeepsValidatedWorkspaceWhenPrimaryUnavailable(t *testing.T) {
	ctx := context.Background()
	app, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "seed-fallback", nil)
	project, err := tr.Store.CreateProject(ctx, team.Project{Name: "Fallback", ChatID: "seed-fallback"})
	if err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "input.txt"), []byte("cached input"), 0644); err != nil {
		t.Fatal(err)
	}
	project, _, err = app.bindProjectWorkspace(ctx, project.ID, source)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := tr.Workspaces.EnsureMemberWorkspace(ctx, project, "role")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unfinished.txt"), []byte("keep output"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := tr.Exchange.Delete(ctx, project.SeedObjectID); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	next, err := tr.Workspaces.EnsureMemberWorkspace(ctx, project, "role")
	if err != nil || next != dir {
		t.Fatalf("usable cached work was blocked: %s %v", next, err)
	}
	for file, want := range map[string]string{"input.txt": "cached input", "unfinished.txt": "keep output"} {
		raw, err := os.ReadFile(filepath.Join(next, file))
		if err != nil || string(raw) != want {
			t.Fatalf("%s=%q %v", file, raw, err)
		}
	}
}

func TestLegacyLocalNonGitBindingLazilyGetsIsolatedSeedWorkspaces(t *testing.T) {
	ctx := context.Background()
	_, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "legacy-seed-node", nil)
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "input.txt"), []byte("legacy source and outputs"), 0644); err != nil {
		t.Fatal(err)
	}
	project, err := tr.Store.CreateProject(ctx, team.Project{Name: "Old local project", ChatID: "legacy-local-seed", WorkspaceRoot: source, PrimaryWorkspaceNodeID: team.LocalNodeID})
	if err != nil {
		t.Fatal(err)
	}
	a, err := tr.Workspaces.EnsureMemberWorkspace(ctx, project, "role-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := tr.Workspaces.EnsureMemberWorkspace(ctx, project, "role-b")
	if err != nil {
		t.Fatal(err)
	}
	if a == b || a == source || b == source {
		t.Fatalf("legacy roles still share authority or each other: %s %s", a, b)
	}
	current, err := tr.Store.GetProject(ctx, project.ID)
	if err != nil || current.SeedObjectID == "" {
		t.Fatalf("legacy snapshot was not persisted: %+v %v", current, err)
	}
	for _, dir := range []string{source, a, b} {
		raw, err := os.ReadFile(filepath.Join(dir, "input.txt"))
		if err != nil || string(raw) != "legacy source and outputs" {
			t.Fatalf("legacy files lost: %s %q %v", dir, raw, err)
		}
	}
}
