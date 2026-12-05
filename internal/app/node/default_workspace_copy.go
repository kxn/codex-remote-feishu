package node

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const defaultMaxWorkspaceCopyBytes int64 = 2 << 30

type defaultCopyOptions struct {
	metadata    bool
	merge       bool
	sourceRoot  string
	finalRoot   string
	gitRoots    *[]string
	copiedBytes *int64
	maxBytes    int64
}

// Copy real bytes, never hardlinks: a project/task edit must not mutate another
// project's copy or the retained personal workspace.
func copyDefaultWorkspace(ctx context.Context, source, target, final string) error {
	source, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(source); err == nil {
		source = real
	}
	final, err = filepath.Abs(final)
	if err != nil {
		return err
	}
	var gitRoots []string
	var copied int64
	options := defaultCopyOptions{
		sourceRoot:  source,
		finalRoot:   final,
		gitRoots:    &gitRoots,
		copiedBytes: &copied,
		maxBytes:    defaultMaxWorkspaceCopyBytes,
	}
	if err := copyDefaultTree(ctx, source, target, "", options, map[string]bool{}); err != nil {
		return err
	}
	// Normalize nested repositories before probing their parent: parent status
	// may recurse into submodules whose original gitfiles were intentionally omitted.
	depth := func(path string) int {
		if path == "." || path == "" {
			return 0
		}
		return strings.Count(filepath.Clean(path), string(filepath.Separator)) + 1
	}
	sort.SliceStable(gitRoots, func(i, j int) bool { return depth(gitRoots[i]) > depth(gitRoots[j]) })
	for _, relative := range gitRoots {
		if err := copyDefaultGit(ctx, filepath.Join(source, relative), filepath.Join(target, relative)); err != nil {
			return err
		}
	}
	return nil
}

func copyDefaultTree(ctx context.Context, source, target, relative string, options defaultCopyOptions, visiting map[string]bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !options.metadata && relative == defaultWorkspaceMarker {
		return nil
	}
	if options.metadata && skipDefaultGitMetadata(relative) {
		return nil
	}
	if !options.metadata && relative != "" && shouldSkipDefaultWorkspaceDir(relative) {
		return nil
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !options.metadata && filepath.Base(source) == ".git" && relative != "" {
		data, readErr := os.ReadFile(source)
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 || (readErr == nil && strings.HasPrefix(strings.TrimSpace(string(data)), "gitdir:")) {
			if options.gitRoots != nil {
				*options.gitRoots = append(*options.gitRoots, filepath.Dir(relative))
			}
			return nil
		}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if !options.metadata {
			link, err := os.Readlink(source)
			if err != nil {
				return err
			}
			resolved := link
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(filepath.Dir(source), resolved)
			}
			if real, err := filepath.EvalSymlinks(resolved); err == nil {
				resolved = real
			}
			if defaultPathWithin(options.sourceRoot, resolved) {
				rel, err := filepath.Rel(options.sourceRoot, resolved)
				if err != nil {
					return err
				}
				mapped := filepath.Join(options.finalRoot, rel)
				if filepath.IsAbs(link) {
					link = mapped
				} else {
					link, err = filepath.Rel(filepath.Dir(filepath.Join(options.finalRoot, relative)), mapped)
					if err != nil {
						return err
					}
				}
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		info, err = os.Stat(source)
		if err != nil {
			return err
		}
	}
	if info.IsDir() {
		canonical := source
		if real, err := filepath.EvalSymlinks(source); err == nil {
			canonical = real
		}
		if visiting[canonical] {
			return fmt.Errorf("workspace metadata contains a directory link cycle: %s", source)
		}
		visiting[canonical] = true
		defer delete(visiting, canonical)
		if err := os.MkdirAll(target, info.Mode().Perm()|0700); err != nil {
			return err
		}
		entries, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			rel := entry.Name()
			if relative != "" {
				rel = filepath.Join(relative, rel)
			}
			if err := copyDefaultTree(ctx, filepath.Join(source, entry.Name()), filepath.Join(target, entry.Name()), rel, options, visiting); err != nil {
				return err
			}
		}
		return os.Chmod(target, info.Mode().Perm())
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cannot duplicate active/special workspace file %s (%s)", source, info.Mode())
	}
	if !options.metadata && options.copiedBytes != nil && options.maxBytes > 0 {
		if *options.copiedBytes+info.Size() > options.maxBytes {
			return fmt.Errorf("default workspace copy exceeds %d byte budget at %s", options.maxBytes, relative)
		}
		*options.copiedBytes += info.Size()
	}
	if options.merge {
		if existing, err := os.Lstat(target); err == nil {
			if existing.IsDir() {
				return fmt.Errorf("Git metadata type conflict at %s", target)
			}
			if err := os.Remove(target); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, &defaultContextReader{ctx: ctx, reader: in})
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Chtimes(target, info.ModTime(), info.ModTime())
}

func shouldSkipDefaultWorkspaceDir(rel string) bool {
	slash := filepath.ToSlash(filepath.Clean(rel))
	base := filepath.Base(rel)
	switch base {
	case "node_modules", ".venv", "venv", "__pycache__", ".cache":
		return true
	}
	return slash == "target/debug" || slash == "target/release" ||
		strings.HasSuffix(slash, "/target/debug") || strings.HasSuffix(slash, "/target/release")
}

type defaultContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *defaultContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
