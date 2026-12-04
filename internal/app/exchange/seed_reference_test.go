package exchange

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestCurrentProjectSeedSurvivesGCForColdStartAfterEightDays(t *testing.T) {
	store, db := openTestExchange(t, 1<<20)
	ctx := context.Background()
	clock := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return clock }
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	const content = "authoritative non-Git project data"
	if err := tw.WriteHeader(&tar.Header{Name: "README.txt", Size: int64(len(content)), Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(tw, content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	seed, err := store.Put(ctx, PutMeta{ProjectID: "long-project", Scope: "seed", Filename: "workspace.tar.gz"}, bytes.NewReader(archive.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateProject(ctx, team.Project{ID: "long-project", Name: "Long-running non-Git project", ChatID: "chat-long-project", SeedObjectID: seed.ID}); err != nil {
		t.Fatal(err)
	}
	orphan, err := store.Put(ctx, PutMeta{Scope: "seed", Filename: "abandoned.tar.gz"}, bytes.NewBufferString("unbound seed"))
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(8 * 24 * time.Hour)
	if _, err := store.RunGC(ctx, clock); err != nil {
		t.Fatal(err)
	}
	// A brand-new role/machine downloads the current seed for the first time.
	rc, _, err := store.Open(ctx, seed.ID)
	if err != nil {
		t.Fatalf("current project seed must remain cold-startable after eight days: %v", err)
	}
	defer rc.Close()
	zr, err := gzip.NewReader(rc)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	reader := tar.NewReader(zr)
	header, err := reader.Next()
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil || header.Name != "README.txt" || string(data) != content {
		t.Fatalf("cold seed contents changed: header=%+v data=%q err=%v", header, data, err)
	}
	if _, err := store.Head(ctx, orphan.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unbound seeds must still expire: %v", err)
	}
}
