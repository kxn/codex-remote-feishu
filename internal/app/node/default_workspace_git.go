package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/gitworkspace"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func defaultWorkspaceGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := execlaunch.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// A parent CLI's repo-scoped environment must not redirect a migration probe or
	// configuration update back into another project's Git directory/index.
	scoped := map[string]bool{"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_COMMON_DIR": true, "GIT_INDEX_FILE": true, "GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !scoped[strings.ToUpper(key)] {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	gitworkspace.PrepareCommand(cmd)
	raw, err := cmd.CombinedOutput()
	output := strings.TrimSpace(execlaunch.DecodeConsoleOutput(raw))
	if err != nil {
		return output, fmt.Errorf("workspace Git migration command failed: %w (%s)", err, RedactSecrets(output))
	}
	return output, nil
}

func copyDefaultGit(ctx context.Context, source, target string) error {
	gitDir, err := defaultWorkspaceGit(ctx, source, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	common, err := defaultWorkspaceGit(ctx, source, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		common, err = defaultWorkspaceGit(ctx, source, "rev-parse", "--git-common-dir")
		if err != nil {
			return err
		}
		if !filepath.IsAbs(common) {
			common = filepath.Join(source, common)
		}
	}
	gitDir = filepath.Clean(gitDir)
	common = filepath.Clean(common)
	targetGit := filepath.Join(target, ".git")
	options := defaultCopyOptions{metadata: true, merge: true}
	if err := copyDefaultTree(ctx, common, targetGit, "", options, map[string]bool{}); err != nil {
		return err
	}
	// A linked worktree keeps its own HEAD/index/merge state outside the common
	// directory. Overlay those facts, omitting gitdir/commondir back-pointers.
	if !sameDefaultWorkspace(common, gitDir) {
		if err := copyDefaultTree(ctx, gitDir, targetGit, "", options, map[string]bool{}); err != nil {
			return err
		}
	}
	if err := flattenDefaultAlternates(ctx, filepath.Join(common, "objects"), filepath.Join(targetGit, "objects"), map[string]bool{}); err != nil {
		return err
	}
	for _, name := range []string{"config", "config.worktree"} {
		configPath := filepath.Join(targetGit, name)
		if _, err := os.Stat(configPath); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		// Submodule configs resolve core.worktree relative to their original
		// .git/modules directory. Override both paths during repair; otherwise Git
		// tries to chdir through the stale value before the config command can unset it.
		configArgs := []string{"--git-dir", targetGit, "--work-tree", target, "config", "--file", configPath}
		if _, err := defaultWorkspaceGit(ctx, target, append(configArgs, "core.bare", "false")...); err != nil {
			return err
		}
		if _, err := defaultWorkspaceGit(ctx, target, append(configArgs, "--get-all", "core.worktree")...); err == nil {
			if _, err := defaultWorkspaceGit(ctx, target, append(configArgs, "--unset-all", "core.worktree")...); err != nil {
				return err
			}
		}
	}
	actual, err := defaultWorkspaceGit(ctx, target, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	if !sameDefaultWorkspace(actual, targetGit) {
		return fmt.Errorf("copied workspace still references external Git metadata: %s", actual)
	}
	workTree, err := defaultWorkspaceGit(ctx, target, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if !sameDefaultWorkspace(workTree, target) {
		return fmt.Errorf("copied Git config still redirects to another worktree: %s", workTree)
	}
	if _, err := defaultWorkspaceGit(ctx, target, "status", "--porcelain", "--untracked-files=no"); err != nil {
		return err
	}
	return nil
}

func skipDefaultGitMetadata(relative string) bool {
	relative = filepath.ToSlash(relative)
	first, _, _ := strings.Cut(relative, "/")
	if first == "worktrees" || first == "modules" || relative == "commondir" || relative == "gitdir" {
		return true
	}
	if relative == "objects/info/alternates" || relative == "gc.pid" || strings.HasSuffix(relative, ".lock") {
		return true
	}
	return false
}

func flattenDefaultAlternates(ctx context.Context, objects, target string, seen map[string]bool) error {
	canonical, err := filepath.Abs(objects)
	if err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(canonical); err == nil {
		canonical = real
	}
	if seen[canonical] {
		return nil
	}
	seen[canonical] = true
	raw, err := os.ReadFile(filepath.Join(objects, "info", "alternates"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		alternate := strings.TrimSpace(line)
		if alternate == "" || strings.HasPrefix(alternate, "#") {
			continue
		}
		if strings.HasPrefix(alternate, "\"") {
			decoded, err := strconv.Unquote(alternate)
			if err != nil {
				return err
			}
			alternate = decoded
		}
		if !filepath.IsAbs(alternate) {
			alternate = filepath.Join(canonical, alternate)
		}
		if err := copyDefaultTree(ctx, alternate, target, "objects", defaultCopyOptions{metadata: true, merge: true}, map[string]bool{}); err != nil {
			return err
		}
		if err := flattenDefaultAlternates(ctx, alternate, target, seen); err != nil {
			return err
		}
	}
	return nil
}

func ignoreDefaultWorkspaceMarker(ctx context.Context, workspace string) error {
	if info, err := os.Stat(filepath.Join(workspace, ".git")); err != nil || !info.IsDir() {
		return nil
	}
	path := filepath.Join(workspace, ".git", "info", "exclude")
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	rule := "/" + defaultWorkspaceMarker
	if strings.Contains("\n"+string(raw)+"\n", "\n"+rule+"\n") {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString("\n" + rule + "\n")
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
