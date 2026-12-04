package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

// Caller holds the project's source writer lane. Local repositories and remote
// staging repos share this publication/metadata commit contract.
func (a *App) publishGitWorkspaceBinding(ctx context.Context, projectID string, binding team.ProjectWorkspaceBinding, sourceRepo, sourceRef string) (team.Project, string, error) {
	if err := ctx.Err(); err != nil {
		return team.Project{}, "", err
	}
	tr, nh := a.activeTeamRuntime(), a.activeNodeHub()
	if tr == nil || nh == nil || nh.GitRelay() == nil {
		return team.Project{}, "", fmt.Errorf("Git workspace publication is unavailable")
	}
	previous, err := tr.Store.GetProject(ctx, projectID)
	if err != nil {
		return team.Project{}, "", err
	}
	// Cancel before publication aborts. Once mutation starts, finish (or repair)
	// the bounded transaction even if an HTTP client closes its request.
	if err := ctx.Err(); err != nil {
		return team.Project{}, "", err
	}
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var committed team.Project
	sha, err := nh.GitRelay().PublishRepoRefToRelay(commitCtx, sourceRepo, sourceRef, binding.GitRelayBareDir, func(sha string) error {
		binding.HeadSHA = sha
		var err error
		committed, err = tr.Store.UpdateProjectWorkspaceBinding(commitCtx, projectID, binding)
		if err == nil {
			return nil
		}
		// Resolve an ambiguous commit error before deciding to undo the Git ref.
		// A normal rollback leaves the previous binding; a completed SQLite commit
		// can be recognized by the requested new source identity.
		verifyCtx, verifyCancel := context.WithTimeout(context.WithoutCancel(commitCtx), 3*time.Second)
		defer verifyCancel()
		current, readErr := tr.Store.GetProject(verifyCtx, projectID)
		if readErr == nil && !samePublishedBinding(previous, binding) && samePublishedBinding(current, binding) {
			committed = current
			return nil
		}
		return err
	})
	if err != nil {
		if errors.Is(err, nodehub.ErrSourceReconciliationPending) {
			return committed, sha, fmt.Errorf("绑定已保存，同步归档待恢复: %w", err)
		}
		return team.Project{}, "", err
	}
	return committed, sha, nil
}

func samePublishedBinding(project team.Project, binding team.ProjectWorkspaceBinding) bool {
	return project.WorkspaceRoot == binding.WorkspaceRoot && project.RepoOrigin == binding.RepoOrigin &&
		team.NormalizeNodeID(project.PrimaryWorkspaceNodeID) == team.NormalizeNodeID(binding.PrimaryWorkspaceNodeID) &&
		project.GitRelayBareDir == binding.GitRelayBareDir && project.SeedObjectID == binding.SeedObjectID
}

func bootstrapRemoteGitStaging(ctx context.Context, relay *nodehub.GitRelay, provider *nodehub.RemoteNodeProvider, sourcePath string) (string, func(), error) {
	stagingID, stagingDir, cleanup, err := relay.NewSourceStagingRepo(ctx)
	if err != nil {
		return "", func() {}, err
	}
	if _, err := provider.BootstrapGitRepo(ctx, &team.GitBootstrapRequest{ProjectID: stagingID, LocalPath: sourcePath}); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return stagingDir, cleanup, nil
}
