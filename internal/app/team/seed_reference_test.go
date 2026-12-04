package team

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSeedRetirementStartsWhenLastProjectReleasesReference(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	clock := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return clock }
	seed, err := store.InsertExchangeObject(ctx, ExchangeObject{ID: "seed-shared", SHA256: "shared", StorageKey: "shared", Scope: "seed", SizeBytes: 100, ExpiresAt: clock.Add(SeedRetirementGrace)})
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range []Project{
		{ID: "active", Name: "Active project", ChatID: "active-chat", SeedObjectID: seed.ID},
		{ID: "paused", Name: "Paused project", ChatID: "paused-chat", SeedObjectID: seed.ID, Status: ProjectPaused},
	} {
		if _, err := store.CreateProject(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	clock = clock.Add(8 * 24 * time.Hour)
	if deleted, _, err := store.CollectExpiredExchangeObjects(ctx, clock, 0); err != nil || len(deleted) != 0 {
		t.Fatalf("referenced seed should survive expiration: deleted=%v err=%v", deleted, err)
	}
	if _, err := store.UpdateProjectWorkspaceBinding(ctx, "active", ProjectWorkspaceBinding{WorkspaceKind: "none"}); err != nil {
		t.Fatal(err)
	}
	if deleted, _, err := store.CollectExpiredExchangeObjects(ctx, clock, 0); err != nil || len(deleted) != 0 {
		t.Fatalf("paused project's reference was ignored: deleted=%v err=%v", deleted, err)
	}
	// Last reference is replaced on day ten; grace starts now, not at upload time.
	clock = clock.Add(2 * 24 * time.Hour)
	releasedAt := clock
	if _, err := store.UpdateProjectWorkspaceBinding(ctx, "paused", ProjectWorkspaceBinding{WorkspaceKind: "non_git", SeedObjectID: "new-seed"}); err != nil {
		t.Fatal(err)
	}
	retiring, err := store.GetExchangeObject(ctx, seed.ID)
	if err != nil || !retiring.ExpiresAt.Equal(releasedAt.Add(SeedRetirementGrace)) || retiring.Pinned {
		t.Fatalf("old seed must get a fresh bounded retirement grace: %+v err=%v", retiring, err)
	}
	clock = releasedAt.Add(23 * time.Hour)
	if deleted, _, err := store.CollectExpiredExchangeObjects(ctx, clock, 0); err != nil || len(deleted) != 0 {
		t.Fatalf("retiring seed was deleted before 24h: deleted=%v err=%v", deleted, err)
	}
	clock = releasedAt.Add(25 * time.Hour)
	if deleted, _, err := store.CollectExpiredExchangeObjects(ctx, clock, 0); err != nil || len(deleted) != 1 || deleted[0] != seed.ID {
		t.Fatalf("unreferenced old seed was retained forever: deleted=%v err=%v", deleted, err)
	}
	if _, err := store.GetExchangeObject(ctx, seed.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("retired seed remained active: %v", err)
	}
}

func TestExplicitlyPinnedSeedKeepsUserRetentionOnRebind(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	seed, err := store.InsertExchangeObject(ctx, ExchangeObject{ID: "seed-pinned", SHA256: "pinned", StorageKey: "pinned", Scope: "seed", Pinned: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateProject(ctx, Project{ID: "pinned-project", Name: "Pinned project", ChatID: "pinned-chat", SeedObjectID: seed.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateProjectWorkspaceBinding(ctx, "pinned-project", ProjectWorkspaceBinding{WorkspaceKind: "none"}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.GetExchangeObject(ctx, seed.ID); err != nil || !got.Pinned || !got.ExpiresAt.IsZero() {
		t.Fatalf("rebind changed explicit retention preference: %+v err=%v", got, err)
	}
}
