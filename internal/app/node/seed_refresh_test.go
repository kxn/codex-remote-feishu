package node

import (
	"context"
	"github.com/kxn/codex-remote-feishu/internal/app/workspacestatus"
	"os"
	"path/filepath"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func TestRemoteSeedRefreshRemovesOldSourceAndKeepsRoleOutput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tmp, store, srv, _, _ := setupNodeTestHub(t, ctx)
	cfg := registerTestNodeConfig(t, ctx, store, srv, tmp, "node-seed-refresh")
	source := t.TempDir()
	_ = os.WriteFile(filepath.Join(source, "old.txt"), []byte("old"), 0644)
	seed, err := PackageAndUploadSeed(ctx, cfg, team.SeedPackageRequest{ProjectID: "project", LocalPath: source})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := UnpackSeedSnapshot(ctx, cfg, "project", "dev", "task", seed.ObjectID)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "role-output.txt"), []byte("keep"), 0644)
	_ = os.Remove(filepath.Join(source, "old.txt"))
	_ = os.WriteFile(filepath.Join(source, "new.txt"), []byte("new"), 0644)
	seed, err = PackageAndUploadSeed(ctx, cfg, team.SeedPackageRequest{ProjectID: "project", LocalPath: source})
	if err != nil {
		t.Fatal(err)
	}
	next, err := UnpackSeedSnapshot(ctx, cfg, "project", "dev", "task", seed.ObjectID)
	if err != nil {
		t.Fatal(err)
	}
	if next != dir {
		t.Fatalf("workspace identity changed: %s to %s", dir, next)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("removed source still exists: %v", err)
	}
	for name, want := range map[string]string{"new.txt": "new", "role-output.txt": "keep"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(raw) != want {
			t.Fatalf("%s=%q err=%v", name, raw, err)
		}
	}
}

func TestSeedPublicationExcludesRecoveryMetadataAndKeepsRealOutputs(t *testing.T) {
	source := t.TempDir()
	_ = os.MkdirAll(filepath.Join(source, workspacestatus.Directory), 0755)
	_ = os.WriteFile(filepath.Join(source, workspacestatus.Directory, "seed.md"), []byte("generated warning"), 0600)
	_ = os.WriteFile(filepath.Join(source, ".seed-object-id"), []byte("old"), 0644)
	_ = os.WriteFile(filepath.Join(source, ".seed-manifest.json"), []byte("{}"), 0644)
	_ = os.WriteFile(filepath.Join(source, "real-result.txt"), []byte("preserve output"), 0644)
	archive := filepath.Join(t.TempDir(), "seed.tar.gz")
	if _, err := ArchiveDirTarGz(source, archive, MaxSeedUploadBytes); err != nil {
		t.Fatal(err)
	}
	extracted := t.TempDir()
	if err := ExtractTarGzSafe(archive, extracted); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{workspacestatus.Directory, ".seed-object-id", ".seed-manifest.json"} {
		if _, err := os.Stat(filepath.Join(extracted, name)); !os.IsNotExist(err) {
			t.Fatalf("generated metadata published: %s %v", name, err)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(extracted, "real-result.txt"))
	if string(raw) != "preserve output" {
		t.Fatalf("real output lost: %q", raw)
	}
}
