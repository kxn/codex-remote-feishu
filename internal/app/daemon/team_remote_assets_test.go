package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestRemoteSeedMaterializesForHubLeaderThroughRuntimeWiring(t *testing.T) {
	ctx := context.Background()
	_, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "seed-source", nil)
	leader, err := tr.Store.UpsertRole(ctx, team.Role{ID: "local-leader", Name: "Leader", Backend: "codex", IsLeader: true})
	if err != nil {
		t.Fatal(err)
	}
	project, err := tr.Store.CreateProject(ctx, team.Project{ID: "remote-nongit", Name: "Source report", ChatID: "chat-seed", LeaderRoleID: leader.ID})
	if err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	if err = os.WriteFile(filepath.Join(source, "input.csv"), []byte("count\n42\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	project, _, err = tr.Coordinator.BindProjectWorkspace(ctx, project.ID, "seed-source:"+source)
	if err != nil {
		t.Fatal(err)
	}
	if project.SeedObjectID == "" {
		t.Fatal("remote seed was not packaged")
	}
	workDir, err := tr.Workspaces.EnsureMemberWorkspace(ctx, project, leader.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(workDir, "input.csv"))
	if err != nil || string(data) != "count\n42\n" {
		t.Fatalf("Hub leader did not receive source: %q, %v", data, err)
	}
}

func TestAdminRemoteKitInspectsNodeAssetsAndDeletionSurvivesPrepare(t *testing.T) {
	ctx := context.Background()
	app, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "kit-node", nil)
	role, err := tr.Store.UpsertRole(ctx, team.Role{ID: "kit-role", Name: "Remote role", Backend: "codex", NodeID: "kit-node"})
	if err != nil {
		t.Fatal(err)
	}
	hubHome, err := team.EnsureRoleKitDirs(tr.RoleDM.resolveStateDir(), role.ID)
	if err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(hubHome, "skills", "portable")
	if err = os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: portable\n---\nportable skill"), 0o644); err != nil {
		t.Fatal(err)
	}
	items, err := team.CollectRoleKitSyncManifest(hubHome)
	if err != nil {
		t.Fatal(err)
	}
	nh := app.activeNodeHub()
	provider := nodehub.NewRemoteNodeProvider(role.NodeID, nh.Registry(), nh.BaseURL())
	req := &team.PrepareRunRequest{RunID: "kit-first", ProjectID: "kit-project", RoleID: role.ID, Mode: "dm", Backend: "codex", RoleKitSyncManifest: items}
	prep, err := provider.PrepareRunContext(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	nativeDir := filepath.Join(prep.RoleHome, "skills", "node-only")
	if err = os.MkdirAll(nativeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(nativeDir, "SKILL.md"), []byte("---\nname: node-only\n---\nnode only"), 0o644); err != nil {
		t.Fatal(err)
	}
	get := doAdminTeamRequest(app, http.MethodGet, "/api/admin/team/roles/"+role.ID+"/kit", "")
	if get.Code != http.StatusOK {
		t.Fatalf("get kit: %d %s", get.Code, get.Body.String())
	}
	var response adminTeamRoleKitResponse
	if err = json.Unmarshal(get.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Kit.Skills) != 2 {
		t.Fatalf("node-only skill missing from admin: %+v", response.Kit.Skills)
	}
	del := doAdminTeamRequest(app, http.MethodDelete, "/api/admin/team/roles/"+role.ID+"/kit/skills/portable", "")
	if del.Code != http.StatusOK {
		t.Fatalf("delete kit: %d %s", del.Code, del.Body.String())
	}
	req.RunID = "kit-second"
	req.RoleKitSyncManifest, err = team.CollectRoleKitSyncManifest(hubHome)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.PrepareRunContext(ctx, req); err != nil {
		t.Fatal(err)
	}
	kit, err := provider.InspectRoleKit(ctx, role.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(kit.Skills) != 1 || kit.Skills[0].Name != "node-only" {
		t.Fatalf("deleted skill reappeared or node asset lost: %+v", kit.Skills)
	}
}
