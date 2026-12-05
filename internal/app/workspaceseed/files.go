package workspaceseed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func loadSnapshot(ctx context.Context, load Loader, id, stage string) (manifest, error) {
	out := manifest{Version: 1, SeedID: id, Files: map[string]fingerprint{}}
	if err := os.MkdirAll(stage, 0755); err != nil {
		return out, err
	}
	archive := filepath.Join(stage, "seed.tar.gz")
	if err := load(ctx, id, archive); err != nil {
		return out, fmt.Errorf("load seed %s: %w", id, err)
	}
	root := filepath.Join(stage, "files")
	if err := ExtractTarGzSafe(archive, root); err != nil {
		return out, err
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel != "." {
				out.Dirs = append(out.Dirs, filepath.ToSlash(rel))
			}
			return nil
		}
		if rel == MarkerFilename || rel == manifestFilename {
			return fmt.Errorf("reserved seed metadata filename %q", rel)
		}
		fp, err := fingerprintFile(path)
		if err != nil {
			return err
		}
		out.Files[filepath.ToSlash(rel)] = fp
		return nil
	})
	return out, err
}

func fingerprintFile(path string) (fingerprint, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return fingerprint{}, err
	}
	if !info.Mode().IsRegular() {
		return fingerprint{}, fmt.Errorf("not a regular file: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return fingerprint{}, err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return fingerprint{}, err
	}
	return fingerprint{SHA256: hex.EncodeToString(sum.Sum(nil)), Mode: uint32(info.Mode().Perm())}, nil
}

func planChanges(root string, old, next map[string]fingerprint, oldDirs []string) ([]string, error) {
	keys := map[string]bool{}
	for rel := range old {
		keys[rel] = true
	}
	for rel := range next {
		keys[rel] = true
	}
	var changes []string
	for rel := range keys {
		clean := filepath.Clean(filepath.FromSlash(rel))
		if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("invalid seed baseline path %q", rel)
		}
		before, wasManaged := old[rel]
		after, isManaged := next[rel]
		if wasManaged && isManaged && before == after {
			continue
		}
		path := filepath.Join(root, clean)
		parentRemoved := false
		for parent := filepath.Dir(path); parent != filepath.Clean(root) && parent != "."; parent = filepath.Dir(parent) {
			if managedRemoval(root, parent, old, next) {
				parentRemoved = true
			}
			if info, err := os.Lstat(parent); err == nil && !info.IsDir() && !managedRemoval(root, parent, old, next) {
				return nil, fmt.Errorf("seed update conflicts with local path %s", parent)
			}
		}
		current, err := fingerprintFile(path)
		if parentRemoved {
			err = os.ErrNotExist
		}
		if os.IsNotExist(err) {
			if !wasManaged || !isManaged {
				if isManaged {
					changes = append(changes, rel)
				}
				continue
			}
			return nil, fmt.Errorf("seed update conflicts with locally deleted file %s", rel)
		}
		if err != nil {
			if !wasManaged && isManaged && managedDirectory(root, rel, old, oldDirs) {
				changes = append(changes, rel)
				continue
			}
			return nil, fmt.Errorf("seed update conflicts with local file %s: %w", rel, err)
		}
		if isManaged && current == after {
			continue
		}
		if !wasManaged || current != before {
			return nil, fmt.Errorf("seed update conflicts with local changes in %s", rel)
		}
		changes = append(changes, rel)
	}
	sort.Slice(changes, func(i, j int) bool {
		a, b := strings.Count(changes[i], "/"), strings.Count(changes[j], "/")
		if a == b {
			return changes[i] < changes[j]
		}
		return a > b
	})
	return changes, nil
}

// cloneWorkspace uses hard links for unchanged files; replacements always unlink
// before writing, so staging cannot modify files in the previous workspace.
func cloneWorkspace(ctx context.Context, src, dst string) error {
	if err := os.MkdirAll(dst, 0755); err != nil {
		return err
	}
	if _, err := os.Stat(src); os.IsNotExist(err) {
		return nil
	}
	type dirModeRestore struct {
		path string
		mode os.FileMode
	}
	var restores []dirModeRestore
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			perm := info.Mode().Perm()
			if err := os.MkdirAll(target, perm|0700); err != nil {
				return err
			}
			if perm&0700 != 0700 {
				restores = append(restores, dirModeRestore{path: target, mode: perm})
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("cannot preserve special workspace file %s", path)
		}
		if err := os.Link(path, target); err == nil {
			return nil
		}
		return copyFile(path, target)
	})
	if err != nil {
		return err
	}
	for i := len(restores) - 1; i >= 0; i-- {
		if cErr := os.Chmod(restores[i].path, restores[i].mode); cErr != nil {
			return cErr
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func validateDirectories(root string, dirs []string, old, next map[string]fingerprint) error {
	for _, rel := range dirs {
		for path := filepath.Join(root, filepath.FromSlash(rel)); path != filepath.Clean(root) && path != "."; path = filepath.Dir(path) {
			if info, err := os.Lstat(path); err == nil && !info.IsDir() && !managedRemoval(root, path, old, next) {
				return fmt.Errorf("seed update conflicts with local path %s", path)
			} else if err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

func removeObsoleteEmptyDirectories(root string, oldDirs, nextDirs []string) error {
	keep := map[string]bool{}
	for _, rel := range nextDirs {
		keep[rel] = true
	}
	dirs := append([]string(nil), oldDirs...)
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
dirsLoop:
	for _, rel := range dirs {
		clean := filepath.Clean(filepath.FromSlash(rel))
		if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("invalid seed baseline directory %q", rel)
		}
		if keep[rel] {
			continue
		}
		path := filepath.Join(root, clean)
		for parent := filepath.Dir(path); parent != filepath.Clean(root) && parent != "."; parent = filepath.Dir(parent) {
			if info, err := os.Lstat(parent); err == nil && !info.IsDir() {
				continue dirsLoop
			}
		}
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// A source file can become a directory only if its previous seed contents are unchanged.
func managedRemoval(root, path string, old, next map[string]fingerprint) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	before, managed := old[rel]
	_, remaining := next[rel]
	if !managed || remaining {
		return false
	}
	current, err := fingerprintFile(path)
	return err == nil && current == before
}

// Directory-to-file source changes may remove only unchanged seed entries.
func managedDirectory(root, rel string, old map[string]fingerprint, oldDirs []string) bool {
	dirs := map[string]bool{}
	for _, name := range oldDirs {
		dirs[name] = true
	}
	if !dirs[rel] {
		return false
	}
	return filepath.WalkDir(filepath.Join(root, filepath.FromSlash(rel)), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if d.IsDir() {
			if !dirs[name] {
				return fmt.Errorf("local directory %s", name)
			}
			return nil
		}
		before, ok := old[name]
		if !ok {
			return fmt.Errorf("local file %s", name)
		}
		current, err := fingerprintFile(path)
		if err != nil {
			return err
		}
		if current != before {
			return fmt.Errorf("modified file %s", name)
		}
		return nil
	}) == nil
}
