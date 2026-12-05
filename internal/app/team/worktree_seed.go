package team

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/workspaceseed"
)

// SetSeedLoader supplies local Exchange access without coupling team to the
// node runtime or concrete Exchange implementation.
func (m *WorkspaceManager) SetSeedLoader(load workspaceseed.Loader) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seedLoader = load
}

// SetSeedResolver repairs unavailable snapshots from the authoritative source.
// A resolver must preserve the original snapshot on recovery failure so a
// validated existing workspace can still continue without the source online.
func (m *WorkspaceManager) SetSeedResolver(resolve func(context.Context, Project) Project) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seedResolver = resolve
}

func (m *WorkspaceManager) hasSeedResolver() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seedResolver != nil
}

func (m *WorkspaceManager) resolveSeedProject(ctx context.Context, project Project) Project {
	m.mu.Lock()
	resolve := m.seedResolver
	m.mu.Unlock()
	if resolve != nil {
		return resolve(ctx, project)
	}
	return project
}

func (m *WorkspaceManager) materializeSeedWorkspace(ctx context.Context, project Project, dir string) error {
	project = m.resolveSeedProject(ctx, project)

	if strings.TrimSpace(project.SeedObjectID) == "" {
		if strings.TrimSpace(project.WorkspaceRoot) != "" {
			return fmt.Errorf("%w: remote non-Git workspace has no seed snapshot", ErrWorkspaceUnavailable)
		}
		return os.MkdirAll(dir, 0755)
	}
	m.mu.Lock()
	load := m.seedLoader
	m.mu.Unlock()
	if load == nil {
		return fmt.Errorf("%w: seed loader is not configured", ErrWorkspaceUnavailable)
	}
	if err := workspaceseed.Materialize(ctx, dir, project.SeedObjectID, load); err != nil {
		return fmt.Errorf("materialize project seed: %w", err)
	}
	return nil
}
