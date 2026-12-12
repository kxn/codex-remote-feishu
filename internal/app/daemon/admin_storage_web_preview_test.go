package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestWebPreviewCacheStatusAndCleanupRoutes(t *testing.T) {
	app, _, peer, _, edgeWorkDir, _ := setupRemoteSingleChatIntegration(t)

	hubCacheDir := filepath.Join(t.TempDir(), "web-preview-cache")
	previewer := previewpkg.NewDriveMarkdownPreviewer(nil, previewpkg.MarkdownPreviewConfig{
		CacheDir: hubCacheDir,
	})
	app.SetFinalBlockPreviewer(previewer)

	// 1. Seed one local Hub web-preview artifact in Hub CacheDir.
	localBlobDir := filepath.Join(hubCacheDir, "blobs", "sha256", "aa")
	if err := os.MkdirAll(localBlobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localBlobPath := filepath.Join(localBlobDir, "aa11.bin")
	if err := os.WriteFile(localBlobPath, bytes.Repeat([]byte{'L'}, 120), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Seed one remote Edge Node preview snapshot on online node "win-01".
	remoteImg := filepath.Join(edgeWorkDir, "shot.png")
	if err := os.WriteFile(remoteImg, bytes.Repeat([]byte{'R'}, 250), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := peer.previewStore.Snapshot(context.Background(), nodehub.PreviewSnapshotRequest{
		BaseDirs:  []string{edgeWorkDir},
		RawTarget: "shot.png",
	})
	if err != nil || !snap.Found {
		t.Fatalf("remote Snapshot failed: res=%+v err=%v", snap, err)
	}

	// 3. Seed one offline remote node in store so we verify graceful skip behavior.
	store, err := app.openNodesStoreForAdmin()
	if err != nil {
		t.Fatalf("openNodesStoreForAdmin: %v", err)
	}
	now := time.Now().UTC()
	if _, err := store.UpsertNode(context.Background(), team.NodeRecord{
		ID:          "offline-edge",
		DisplayName: "Offline Edge",
		OS:          "linux",
		Arch:        "amd64",
		Status:      team.NodeOffline,
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("UpsertNode offline: %v", err)
	}

	// 4. GET /api/admin/storage/web-preview aggregates local + online remote + offline status.
	statusRec := performAdminRequest(t, app, http.MethodGet, "/api/admin/storage/web-preview", "")
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET web-preview status=%d body=%s", statusRec.Code, statusRec.Body.String())
	}
	var status webPreviewCacheStatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Local.FileCount != 1 || status.Local.TotalBytes != 120 {
		t.Fatalf("unexpected local summary: %+v", status.Local)
	}
	if status.OnlineNodeCount != 1 || status.OfflineNodeCount != 1 || status.TotalFiles != 2 || status.TotalBytes != 370 {
		t.Fatalf("unexpected aggregated status: %+v", status)
	}

	// 5. POST /api/admin/storage/web-preview/cleanup cleans both local + online remote and skips offline cleanly.
	cleanRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/storage/web-preview/cleanup", `{"all":true}`)
	if cleanRec.Code != http.StatusOK {
		t.Fatalf("POST web-preview/cleanup status=%d body=%s", cleanRec.Code, cleanRec.Body.String())
	}
	var cleaned webPreviewCacheCleanupResponse
	if err := json.Unmarshal(cleanRec.Body.Bytes(), &cleaned); err != nil {
		t.Fatalf("decode cleanup: %v", err)
	}
	if cleaned.DeletedFiles != 2 || cleaned.DeletedBytes != 370 || cleaned.RemainingFiles != 0 || cleaned.RemainingBytes != 0 {
		t.Fatalf("unexpected cleanup totals: %+v", cleaned)
	}
	if len(cleaned.SkippedOfflineNodes) != 1 || cleaned.SkippedOfflineNodes[0] != "Offline Edge" {
		t.Fatalf("expected Offline Edge in skippedOfflineNodes, got %+v", cleaned.SkippedOfflineNodes)
	}
}
