package daemon

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func (a *App) recoverProjectSeed(ctx context.Context, project team.Project) team.Project {
	unlock := a.lockProjectWorkspaceSource(project.ID)
	defer unlock()
	return a.recoverProjectSeedLocked(ctx, project)
}

// A missing old snapshot can be rebuilt from its primary without discarding
// cached workspaces. Failure deliberately preserves the old reference: the
// materializer can continue a validated copy while the primary is offline.
// Callers hold the same source lane used by workspace rebinding.
func (a *App) recoverProjectSeedLocked(ctx context.Context, project team.Project) team.Project {
	tr := a.activeTeamRuntime()
	if tr == nil || tr.Store == nil || tr.Exchange == nil || strings.TrimSpace(project.WorkspaceRoot) == "" || project.GitRelayBareDir != "" {
		return project
	}

	if project.SeedObjectID != "" {
		reader, _, err := tr.Exchange.Open(ctx, project.SeedObjectID)
		if err == nil {
			_ = reader.Close()
			return project
		}
		if !errors.Is(err, exchange.ErrNotFound) {
			return project
		}
	} else if team.NormalizeNodeID(project.PrimaryWorkspaceNodeID) == team.LocalNodeID && isLocalDirGitRepo(ctx, project.WorkspaceRoot) {
		return project
	}

	current, err := tr.Store.GetProject(ctx, project.ID)
	if err != nil || team.ProjectWorkspaceIdentity(current) != team.ProjectWorkspaceIdentity(project) {
		return project
	}
	if current.SeedObjectID != project.SeedObjectID {
		return current
	}
	// A recovery attempt must not hold a role's launch indefinitely when the
	// source's transport is half open. A shorter caller deadline still wins.
	repairCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var objectID string
	if team.NormalizeNodeID(project.PrimaryWorkspaceNodeID) == team.LocalNodeID {
		objectID, err = seedLocalNonGitToExchange(repairCtx, tr.Exchange, project.ID, project.WorkspaceRoot)
	} else {
		hub := a.activeNodeHub()
		if hub == nil || !hub.Registry().IsOnline(project.PrimaryWorkspaceNodeID) {
			return project
		}
		provider := nodehub.NewRemoteNodeProvider(project.PrimaryWorkspaceNodeID, hub.Registry(), hub.BaseURL())
		result, packageErr := provider.PackageSeed(repairCtx, &team.SeedPackageRequest{ProjectID: project.ID, LocalPath: project.WorkspaceRoot})
		err = packageErr
		if err == nil && result != nil {
			objectID = result.ObjectID
		}
	}
	if err != nil || objectID == "" {
		return project
	}
	repaired, err := tr.Store.UpdateProjectWorkspaceBinding(ctx, project.ID, team.ProjectWorkspaceBinding{
		WorkspaceRoot: project.WorkspaceRoot, RepoOrigin: project.RepoOrigin,
		PrimaryWorkspaceNodeID: project.PrimaryWorkspaceNodeID, WorkspaceKind: "non_git", SeedObjectID: objectID,
	})
	if err != nil {
		return project
	}
	return repaired
}
