package daemon

import (
	"context"
	"io"
	"os"

	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func configureTeamWorkspaceSeed(workspaces *team.WorkspaceManager, store *exchange.LocalCASStore) {
	workspaces.SetSeedLoader(func(ctx context.Context, objectID, archivePath string) error {
		reader, _, err := store.Open(ctx, objectID)
		if err != nil {
			return err
		}
		defer reader.Close()
		file, err := os.OpenFile(archivePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(file, reader)
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}
