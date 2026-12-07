package deepseekstate

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestThreadCatalogReadsProjCacheSessionsGracefully(t *testing.T) {
	home := t.TempDir()
	sessionsDir := filepath.Join(home, "storages", "session_projcache", "sessions")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ws1 := filepath.Join(home, "ws1")
	ws2 := filepath.Join(home, "ws2")
	_ = os.MkdirAll(ws1, 0o755)
	_ = os.MkdirAll(ws2, 0o755)

	writeSess := func(id, cwd, title, firstInput string, origin string, createdAt int64, mtime time.Time) {
		t.Helper()
		payload := `{"version":7,"record":{"identity":{"createdAt":` + itoa64(createdAt) + `,"cwd":` + jsonStr(cwd) + `,"origin":` + jsonStr(origin) + `},"rows":{"title":{"val":` + jsonStr(title) + `},"titleInput":{"val":{"first":{"text":` + jsonStr(firstInput) + `},"count":1}}}}}`
		p := filepath.Join(sessionsDir, id+".json")
		if err := os.WriteFile(p, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Truncate(time.Second)
	writeSess("sess-old", ws1, "Old task", "old prompt", "", 1700000000000, now.Add(-2*time.Hour))
	writeSess("sess-new", ws2, "", "New input prompt without title", "", 1700001000000, now.Add(-10*time.Minute))
	writeSess("sess-sub", ws1, "Subagent", "sub", "subagent", 1700002000000, now)
	// Real dsh-session-projection-cache omits identity.origin and stores rows.subagent.val.identity.
	subRowPayload := `{"version":7,"record":{"identity":{"formatVersion":4,"createdAt":1700003000000,"cwd":` + jsonStr(ws1) + `},"rows":{"title":{"val":"Child Subagent"},"subagent":{"val":{"identity":{"mode":"continuable","label":"helper","seq":0}}}}}}`
	if err := os.WriteFile(filepath.Join(sessionsDir, "sess-sub-row.json"), []byte(subRowPayload), 0o600); err != nil {
		t.Fatal(err)
	}
	teamWS := filepath.Join(home, "team-workspaces", "proj_1", "role_1")
	_ = os.MkdirAll(teamWS, 0o755)
	writeSess("sess-team", teamWS, "AI 团队协作唤醒简报", "brief", "", 1700004000000, now)
	probeWS := filepath.Join(home, "codex-remote-catalog-probe")
	_ = os.MkdirAll(probeWS, 0o755)
	writeSess("sess-probe", probeWS, "Catalog Probe", "probe", "", 1700005000000, now)
	_ = os.WriteFile(filepath.Join(sessionsDir, "corrupt.json"), []byte("{not json"), 0o600)

	cat := NewDefaultThreadCatalog("", CatalogOptions{HomeDir: home})
	threads, err := cat.RecentThreads(10)
	if err != nil {
		t.Fatalf("RecentThreads: %v", err)
	}
	if len(threads) != 2 {
		t.Fatalf("expected 2 non-subagent valid threads, got %d: %#v", len(threads), threads)
	}
	if threads[0].ThreadID != "sess-new" || threads[0].Name != "New input prompt without title" {
		t.Fatalf("unexpected first thread: %#v", threads[0])
	}
	if threads[1].ThreadID != "sess-old" || threads[1].Name != "Old task" {
		t.Fatalf("unexpected second thread: %#v", threads[1])
	}

	workspaces, err := cat.RecentWorkspaces(10)
	if err != nil {
		t.Fatalf("RecentWorkspaces: %v", err)
	}
	if len(workspaces) != 2 {
		t.Fatalf("expected 2 workspaces, got %#v", workspaces)
	}

	got, err := cat.ThreadByID("sess-old")
	if err != nil || got == nil || got.ThreadID != "sess-old" {
		t.Fatalf("ThreadByID(sess-old) = %#v err=%v", got, err)
	}
	if missing, err := cat.ThreadByID("../escape"); err != nil || missing != nil {
		t.Fatalf("ThreadByID path traversal = %#v err=%v", missing, err)
	}
}

func jsonStr(s string) string {
	out := `"`
	for _, r := range s {
		switch r {
		case '\\':
			out += `\\`
		case '"':
			out += `\"`
		default:
			out += string(r)
		}
	}
	return out + `"`
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
