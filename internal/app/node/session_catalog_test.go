package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/antigravitystate"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	_ "modernc.org/sqlite"
)

type stubPersistedCatalog struct {
	workspaces    map[string]time.Time
	threads       []state.ThreadRecord
	explicitNames map[string]string
}

func (s *stubPersistedCatalog) RecentWorkspaces(limit int) (map[string]time.Time, error) {
	out := make(map[string]time.Time, len(s.workspaces))
	for k, v := range s.workspaces {
		out[k] = v
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *stubPersistedCatalog) RecentThreads(limit int) ([]state.ThreadRecord, error) {
	if limit > 0 && len(s.threads) > limit {
		return append([]state.ThreadRecord(nil), s.threads[:limit]...), nil
	}
	return append([]state.ThreadRecord(nil), s.threads...), nil
}

func (s *stubPersistedCatalog) ThreadByID(threadID string) (*state.ThreadRecord, error) {
	for i := range s.threads {
		if s.threads[i].ThreadID == threadID {
			cp := s.threads[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *stubPersistedCatalog) ExplicitThreadNames(threadIDs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range threadIDs {
		if name, ok := s.explicitNames[id]; ok {
			out[id] = name
		}
	}
	return out, nil
}

func TestCatalogServiceQueriesFiltersAndRealBackendDB(t *testing.T) {
	tempHome := t.TempDir()
	t.Setenv("HOME", tempHome)
	t.Setenv("CODEX_HOME", filepath.Join(tempHome, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(tempHome, ".claude"))
	t.Setenv("OPENCODE_DB", filepath.Join(tempHome, ".opencode", "opencode.db"))
	t.Setenv(config.UnifiedConfigEnvPath, filepath.Join(tempHome, "absent.json"))

	// Create a real Antigravity SQLite state DB via env override to exercise openCatalog end-to-end.
	dbPath := filepath.Join(tempHome, "agy_summaries.db")
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	agyWorkspace := filepath.ToSlash(filepath.Join(tempHome, "repo-agy"))
	if _, err := db.Exec(`
CREATE TABLE conversation_summaries (
	conversation_id TEXT PRIMARY KEY,
	title TEXT NOT NULL DEFAULT "",
	preview TEXT NOT NULL DEFAULT "",
	step_count INTEGER NOT NULL DEFAULT 0,
	last_modified_time DATETIME NOT NULL,
	workspace_uris TEXT NOT NULL,
	parent_conversation_id TEXT NOT NULL DEFAULT "",
	nesting_depth INTEGER NOT NULL DEFAULT 0,
	killed NUMERIC NOT NULL DEFAULT false,
	app_data_dir TEXT NOT NULL DEFAULT ""
);
INSERT INTO conversation_summaries (conversation_id, title, preview, step_count, last_modified_time, workspace_uris, parent_conversation_id, nesting_depth, killed, app_data_dir)
VALUES ('agy-real-1', 'AGY Title', 'Preview text', 1, '2026-11-27 07:00:00+00:00', ?, '', 0, 0, 'antigravity-cli');
`, `["file://`+agyWorkspace+`"]`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()
	t.Setenv(antigravitystate.AntigravityStateDBEnv, dbPath)

	svc := NewCatalogService(nil)

	// Missing codex DB yields empty cleanly (no nil-interface panic).
	emptyCodex, rpcErr := svc.HandleCatalogThreadsRPC(context.Background(), mustMarshalCatalog(t, nodehub.CatalogThreadsRequest{
		Backend: "codex",
	}))
	if rpcErr != nil {
		t.Fatalf("empty codex catalog RPC failed: %+v", rpcErr)
	}
	if resp := emptyCodex.(nodehub.CatalogThreadsResponse); len(resp.Threads) != 0 {
		t.Fatalf("expected 0 codex threads on empty home, got %+v", resp.Threads)
	}

	// Real antigravity DB lookup through CatalogService.
	agyWS, err := svc.CatalogWorkspaces(context.Background(), nodehub.CatalogWorkspacesRequest{Backend: "antigravity"})
	if err != nil || len(agyWS.Workspaces) != 1 {
		t.Fatalf("CatalogWorkspaces(antigravity) = %+v err=%v", agyWS, err)
	}
	agyThreads, err := svc.CatalogThreads(context.Background(), nodehub.CatalogThreadsRequest{Backend: "antigravity", ThreadID: "agy-real-1"})
	if err != nil || len(agyThreads.Threads) != 1 || agyThreads.Threads[0].Name != "AGY Title" {
		t.Fatalf("CatalogThreads(antigravity) = %+v err=%v", agyThreads, err)
	}

	// Override codex catalog to verify workspace filtering, ThreadID lookup, and explicit name hydration.
	svc.SetCatalogOverride(agentproto.BackendCodex, &stubPersistedCatalog{
		workspaces: map[string]time.Time{
			"/ws/alpha": time.Unix(1700000200, 0).UTC(),
			"/ws/beta":  time.Unix(1700000100, 0).UTC(),
		},
		threads: []state.ThreadRecord{
			{ThreadID: "t1", Name: "fallback-1", WorkspaceKey: "/ws/alpha", CWD: "/ws/alpha", ExplicitModel: "gpt-5.4"},
			{ThreadID: "t2", Name: "beta-task", WorkspaceKey: "/ws/beta", CWD: "/ws/beta"},
			{ThreadID: "t3", Name: "alpha-2", WorkspaceKey: "/ws/alpha", CWD: "/ws/alpha"},
		},
		explicitNames: map[string]string{"t1": "Explicit Alpha Name"},
	})

	wsRaw, rpcErr := svc.HandleCatalogWorkspacesRPC(context.Background(), mustMarshalCatalog(t, nodehub.CatalogWorkspacesRequest{Backend: "codex"}))
	if rpcErr != nil {
		t.Fatalf("HandleCatalogWorkspacesRPC failed: %+v", rpcErr)
	}
	if len(wsRaw.(nodehub.CatalogWorkspacesResponse).Workspaces) != 2 {
		t.Fatalf("expected 2 workspaces, got %+v", wsRaw)
	}

	filtered, err := svc.CatalogThreads(context.Background(), nodehub.CatalogThreadsRequest{
		Backend:      "codex",
		WorkspaceKey: "/ws/alpha",
	})
	if err != nil || len(filtered.Threads) != 2 || filtered.Threads[0].Name != "Explicit Alpha Name" || filtered.Threads[1].ThreadID != "t3" {
		t.Fatalf("unexpected filtered codex threads: %+v err=%v", filtered, err)
	}

	byID, err := svc.CatalogThreads(context.Background(), nodehub.CatalogThreadsRequest{
		Backend:      "codex",
		WorkspaceKey: "/ws/beta",
		ThreadID:     "t1", // t1 belongs to alpha, so workspace filter excludes it.
	})
	if err != nil || len(byID.Threads) != 0 {
		t.Fatalf("expected workspace mismatch for threadID lookup to return empty, got %+v err=%v", byID, err)
	}

	// Unsupported backend returns RPC error.
	if _, err := svc.HandleCatalogThreadsRPC(context.Background(), mustMarshalCatalog(t, nodehub.CatalogThreadsRequest{Backend: "unknown"})); err == nil {
		t.Fatal("expected error for unsupported backend")
	}
}

func mustMarshalCatalog(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
