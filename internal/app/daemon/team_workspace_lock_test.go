package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/node"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func sourceLockTestRepo(t *testing.T, name string) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), name)
	runTestGitLocal(t, "", "init", repo)
	if err := os.WriteFile(filepath.Join(repo, name+".txt"), []byte(name), 0644); err != nil {
		t.Fatal(err)
	}
	runTestGitLocal(t, repo, "add", name+".txt")
	runTestGitLocal(t, repo, "-c", "user.name=SourceTest", "-c", "user.email=source@example.com", "commit", "-m", name)
	return repo
}

func TestQueuedRemoteLaunchRereadsBindingBeforeRefreshingBase(t *testing.T) {
	ctx := context.Background()
	app, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "source-node", nil)
	role, err := tr.Store.UpsertRole(ctx, team.Role{ID: "source-dev", Name: "Source Dev", Backend: "codex", NodeID: "source-node", ModelSource: team.ModelSourceNodeLocal})
	if err != nil {
		t.Fatal(err)
	}
	project, err := tr.Store.CreateProject(ctx, team.Project{Name: "Source lock", ChatID: "source-lock-chat", LeaderRoleID: role.ID})
	if err != nil {
		t.Fatal(err)
	}
	first := sourceLockTestRepo(t, "source-a")
	second := sourceLockTestRepo(t, "source-b")
	if _, _, err := app.bindProjectWorkspace(ctx, project.ID, first); err != nil {
		t.Fatal(err)
	}
	if err := tr.Store.RecordMemberSessionTurnOnNode(ctx, project.ID, role.ID, "session-from-source-a", role.NodeID, time.Now()); err != nil {
		t.Fatal(err)
	}
	captured, err := tr.Store.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Hold the exact production lock while executing the binding's real relay and
	// store seams. A launch carrying an earlier caller snapshot must queue here.
	unlock := app.lockProjectWorkspaceSource(project.ID)
	held := true
	defer func() {
		if held {
			unlock()
		}
	}()
	launched := make(chan error, 1)
	entered := make(chan struct{})
	req := team.CarrierLaunchRequest{RunID: "queued-old-source-launch", InstanceID: "queued-old-source-slot", ProjectID: project.ID, RoleID: role.ID, NodeID: role.NodeID, Backend: agentproto.BackendCodex, ModelSource: team.ModelSourceNodeLocal, ToolToken: "source-test-token", WorktreePath: captured.WorkspaceRoot, SessionID: "session-from-source-a", PreviousSessionNode: role.NodeID, GitBranch: "team/" + project.ID + "/" + role.ID}
	go func() {
		close(entered)
		_, err := tr.Carrier.launchRemoteSlot(ctx, req, agentproto.BackendCodex, nil)
		launched <- err
	}()
	<-entered
	select {
	case err := <-launched:
		t.Fatalf("launch escaped source transaction before bind committed: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	relay := app.activeNodeHub().GitRelay()
	bare, err := relay.EnsureBareRepo(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := relay.SeedLocalRepoToRelay(ctx, second, bare)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Store.UpdateProjectWorkspaceBinding(ctx, project.ID, team.ProjectWorkspaceBinding{WorkspaceRoot: second, PrimaryWorkspaceNodeID: team.LocalNodeID, WorkspaceKind: "git", GitRelayBareDir: bare, HeadSHA: sha}); err != nil {
		t.Fatal(err)
	}
	unlock()
	held = false
	select {
	case err := <-launched:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queued launch did not resume after source transaction")
	}
	if actual := runTestGitLocal(t, bare, "rev-parse", "refs/team/base"); actual != sha {
		t.Fatalf("stale A launch replaced committed B base: %s want %s", actual, sha)
	}
	tr.Carrier.mu.Lock()
	slot := tr.Carrier.slots[req.InstanceID]
	actualSession := slot.sessionID
	tr.Carrier.mu.Unlock()
	if actualSession != "" {
		t.Fatalf("queued launch resumed old source A session against B source: %s", actualSession)
	}
	dir := tr.Carrier.SlotWorkDir(req.InstanceID)
	raw, err := os.ReadFile(filepath.Join(dir, "source-b.txt"))
	if err != nil || string(raw) != "source-b" {
		t.Fatalf("queued run did not use freshly committed B binding: %q %v", raw, err)
	}
	// A real coordinator request carries the source used to build its prompt.
	// If that source changed while queued, reprepare from fresh project facts.
	req.RunID = "stale-source-snapshot"
	req.InstanceID = "stale-source-snapshot"
	req.WorkspaceIdentity = team.ProjectWorkspaceIdentity(team.Project{WorkspaceRoot: first, PrimaryWorkspaceNodeID: team.LocalNodeID})
	if _, err := tr.Carrier.launchRemoteSlot(ctx, req, agentproto.BackendCodex, nil); !errors.Is(err, team.ErrWorkspaceChanged) {
		t.Fatalf("stale prompt snapshot must request fresh preparation: %v", err)
	}
	if tr.Carrier.SlotWorkDir(req.InstanceID) != "" {
		t.Fatal("stale source prompt created a carrier before reprepare")
	}
}

func TestWorkspaceBindingUsesSameSourceWriterLane(t *testing.T) {
	ctx := context.Background()
	app, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "binding-source-node", func(context.Context, node.NodeConfig, team.RunDispatchRequest, *node.MaterializedBackendEnv, func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
		return nil, nil
	})
	project, err := tr.Store.CreateProject(ctx, team.Project{Name: "Binding lock", ChatID: "binding-source-chat"})
	if err != nil {
		t.Fatal(err)
	}
	repo := sourceLockTestRepo(t, "bound-source")
	unlock := app.lockProjectWorkspaceSource(project.ID)
	held := true
	defer func() {
		if held {
			unlock()
		}
	}()
	bound := make(chan error, 1)
	entered := make(chan struct{})
	go func() { close(entered); _, _, err := app.bindProjectWorkspace(ctx, project.ID, repo); bound <- err }()
	<-entered
	select {
	case err := <-bound:
		t.Fatalf("binding escaped another source writer: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	held = false
	select {
	case err := <-bound:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("binding did not resume after earlier source writer")
	}
	saved, err := tr.Store.GetProject(ctx, project.ID)
	if err != nil || saved.WorkspaceRoot != repo {
		t.Fatalf("binding failed to commit new source: %+v %v", saved, err)
	}
}
