package workspaceseed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"github.com/kxn/codex-remote-feishu/internal/app/workspacestatus"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func seedArchives(t *testing.T, snapshots map[string]map[string]string) Loader {
	t.Helper()
	archives := map[string][]byte{}
	for id, files := range snapshots {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for rel, body := range files {
			hdr := &tar.Header{Name: rel, Mode: 0644, Size: int64(len(body))}
			if strings.HasSuffix(rel, "/") {
				hdr.Typeflag = tar.TypeDir
				hdr.Mode = 0755
				hdr.Size = 0
			}
			if err := tw.WriteHeader(hdr); err != nil {
				t.Fatal(err)
			}
			if hdr.Typeflag != tar.TypeDir {
				if _, err := tw.Write([]byte(body)); err != nil {
					t.Fatal(err)
				}
			}
		}

		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		archives[id] = buf.Bytes()
	}
	return func(_ context.Context, id, path string) error {
		data, ok := archives[id]
		if !ok {
			return errors.New("missing seed")
		}
		return os.WriteFile(path, data, 0644)
	}
}

func assertSeedFile(t *testing.T, dir, path, want string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, path))
	if err != nil || string(raw) != want {
		t.Fatalf("%s=%q err=%v, want %q", path, raw, err, want)
	}
}

func TestMaterializeRefreshPreservesRoleChangesAndRemovesObsoleteSource(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "workspace")
	load := seedArchives(t, map[string]map[string]string{
		"old": {"obsolete.txt": "obsolete", "source.txt": "v1", "edited.txt": "baseline"},
		"new": {"source.txt": "v2", "edited.txt": "baseline", "added.txt": "fresh"},
	})
	if err := Materialize(ctx, dir, "old", load); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "result.txt"), []byte("role output"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "edited.txt"), []byte("role edit"), 0644)
	if err := Materialize(ctx, dir, "new", load); err != nil {
		t.Fatal(err)
	}
	assertSeedFile(t, dir, "source.txt", "v2")
	assertSeedFile(t, dir, "edited.txt", "role edit")
	assertSeedFile(t, dir, "result.txt", "role output")
	assertSeedFile(t, dir, "added.txt", "fresh")
	if _, err := os.Stat(filepath.Join(dir, "obsolete.txt")); !os.IsNotExist(err) {
		t.Fatalf("obsolete source survived: %v", err)
	}
}

func TestMaterializeContinuesWithConflictAndPreservedSource(t *testing.T) {
	for _, localChange := range []string{"edit", "delete", "addition"} {
		t.Run(localChange, func(t *testing.T) {
			ctx := context.Background()
			dir := filepath.Join(t.TempDir(), "workspace")
			load := seedArchives(t, map[string]map[string]string{"old": {"source.txt": "v1", "untouched.txt": "old"}, "new": {"source.txt": "v2", "untouched.txt": "new", "result.txt": "source addition"}})
			if err := Materialize(ctx, dir, "old", load); err != nil {
				t.Fatal(err)
			}
			switch localChange {
			case "edit":
				_ = os.WriteFile(filepath.Join(dir, "source.txt"), []byte("local"), 0644)
			case "delete":
				_ = os.Remove(filepath.Join(dir, "source.txt"))
			case "addition":
				_ = os.WriteFile(filepath.Join(dir, "result.txt"), []byte("role output"), 0644)
			}
			if err := Materialize(ctx, dir, "new", load); err != nil {
				t.Fatalf("recoverable conflict blocked task: %v", err)
			}
			if note := workspacestatus.Read(dir); !strings.Contains(note, "Seed新源待整合") || !strings.Contains(note, "new") {
				t.Fatalf("missing usable conflict briefing: %s", note)
			}
			incoming, err := filepath.Glob(dir + ".incoming-*")
			if err != nil || len(incoming) != 1 {
				t.Fatalf("incoming source missing: %v %v", incoming, err)
			}
			assertSeedFile(t, incoming[0], "source.txt", "v2")
			assertSeedFile(t, dir, "untouched.txt", "old")
			assertSeedFile(t, dir, MarkerFilename, "old\n")
			switch localChange {
			case "edit":
				assertSeedFile(t, dir, "source.txt", "local")
			case "delete":
				if _, err := os.Stat(filepath.Join(dir, "source.txt")); !os.IsNotExist(err) {
					t.Fatal("local deletion lost")
				}
			case "addition":
				assertSeedFile(t, dir, "result.txt", "role output")
			}
		})
	}
}

func TestMaterializeLegacyBaselineAndFailedRefresh(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "workspace")
	load := seedArchives(t, map[string]map[string]string{"old": {"obsolete.txt": "old", "source.txt": "v1"}, "new": {"source.txt": "v2"}})
	if err := Materialize(ctx, dir, "old", load); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(dir, manifestFilename))
	_ = os.WriteFile(filepath.Join(dir, "result.txt"), []byte("role output"), 0644)
	if err := Materialize(ctx, dir, "new", load); err != nil {
		t.Fatal(err)
	}
	assertSeedFile(t, dir, "source.txt", "v2")
	assertSeedFile(t, dir, "result.txt", "role output")
	if err := Materialize(ctx, dir, "unavailable", load); err != nil {
		t.Fatalf("known previous source should remain usable: %v", err)
	}
	if note := workspacestatus.Read(dir); !strings.Contains(note, "旧源版本") || !strings.Contains(note, "unavailable") {
		t.Fatalf("stale version was not reported: %s", note)
	}
	if err := Materialize(ctx, filepath.Join(t.TempDir(), "empty"), "unavailable", load); err == nil {
		t.Fatal("first run accepted no source at all")
	}
	assertSeedFile(t, dir, "source.txt", "v2")
	assertSeedFile(t, dir, MarkerFilename, "new\n")
	corrupt := func(_ context.Context, _, path string) error { return os.WriteFile(path, []byte("not tar.gz"), 0644) }
	if err := Materialize(ctx, dir, "corrupt", corrupt); err != nil {
		t.Fatalf("bad new archive blocked existing validated workspace: %v", err)
	}
	if note := workspacestatus.Read(dir); !strings.Contains(note, "corrupt") {
		t.Fatalf("corrupt archive fallback not reported: %s", note)
	}
	assertSeedFile(t, dir, "result.txt", "role output")
	assertSeedFile(t, dir, MarkerFilename, "new\n")
}

func TestMaterializeConcurrentSameDestination(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "workspace")
	load := seedArchives(t, map[string]map[string]string{"seed": {"source.txt": "source"}})
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- Materialize(context.Background(), dir, "seed", load) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	assertSeedFile(t, dir, "source.txt", "source")
}

func TestMaterializePreservesEmptySeedDirectories(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "workspace")
	load := seedArchives(t, map[string]map[string]string{"old": {"input/": "", "obsolete/": "", "outputs/": ""}, "new": {"input/": "", "new/": ""}})
	if err := Materialize(ctx, dir, "old", load); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"input", "obsolete", "outputs"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.IsDir() {
			t.Fatalf("seed directory %s missing: %v", name, err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "outputs", "result.txt"), []byte("role output"), 0644)
	if err := Materialize(ctx, dir, "new", load); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "obsolete")); !os.IsNotExist(err) {
		t.Fatalf("empty obsolete seed directory survived: %v", err)
	}
	assertSeedFile(t, dir, "outputs/result.txt", "role output")
	info, err := os.Stat(filepath.Join(dir, "new"))
	if err != nil || !info.IsDir() {
		t.Fatalf("new empty directory missing: %v", err)
	}
}

func TestMaterializeSourceFileDirectoryTransitions(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "workspace")
	load := seedArchives(t, map[string]map[string]string{
		"first":  {"asset": "file", "folder/": "", "folder/nested.txt": "nested"},
		"second": {"asset/": "", "asset/child.txt": "child", "folder": "replacement"},
	})
	if err := Materialize(ctx, dir, "first", load); err != nil {
		t.Fatal(err)
	}
	if err := Materialize(ctx, dir, "second", load); err != nil {
		t.Fatal(err)
	}
	assertSeedFile(t, dir, "asset/child.txt", "child")
	assertSeedFile(t, dir, "folder", "replacement")
}

func TestMaterializeNestedDirectoryToFileReplacementAndDotDotEnv(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "workspace")
	load := seedArchives(t, map[string]map[string]string{
		"first":  {"pkg/": "", "pkg/sub/": "", "pkg/sub/file.txt": "nested", "..env": "keep"},
		"second": {"pkg": "now-a-file", "..env": "keep"},
	})
	if err := Materialize(ctx, dir, "first", load); err != nil {
		t.Fatal(err)
	}
	if err := Materialize(ctx, dir, "second", load); err != nil {
		t.Fatalf("nested dir-to-file replacement failed: %v", err)
	}
	assertSeedFile(t, dir, "pkg", "now-a-file")
	assertSeedFile(t, dir, "..env", "keep")
}
