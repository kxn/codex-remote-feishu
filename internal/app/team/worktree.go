package team

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/app/gitworkspace"
	"github.com/kxn/codex-remote-feishu/internal/app/workspaceseed"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

type WorkspaceManager struct {
	stateDir     string
	mu           sync.Mutex
	destLocks    map[string]*sync.Mutex
	seedLoader   workspaceseed.Loader
	seedResolver func(context.Context, Project) Project
}

func NewWorkspaceManager(stateDir string) *WorkspaceManager {
	return &WorkspaceManager{
		stateDir:  filepath.Clean(strings.TrimSpace(stateDir)),
		destLocks: map[string]*sync.Mutex{},
	}
}

func (m *WorkspaceManager) lockDest(dest string) func() {
	if m == nil {
		return func() {}
	}
	clean := filepath.Clean(strings.TrimSpace(dest))
	m.mu.Lock()
	if m.destLocks == nil {
		m.destLocks = map[string]*sync.Mutex{}
	}
	dmu := m.destLocks[clean]
	if dmu == nil {
		dmu = &sync.Mutex{}
		m.destLocks[clean] = dmu
	}
	m.mu.Unlock()
	dmu.Lock()
	return dmu.Unlock
}

// StateDir returns the base runtime state directory configured on the workspace manager.
func (m *WorkspaceManager) StateDir() string {
	if m == nil {
		return ""
	}
	return m.stateDir
}

var ErrWorkspaceUnavailable = errors.New("workspace unavailable")

func resolveWorkspaceRoot(ctx context.Context, root string) (cleanRoot string, isGit bool, err error) {
	root = filepath.Clean(strings.TrimSpace(root))
	info, err := os.Stat(root)
	if err != nil {
		return "", false, fmt.Errorf("%w: project workspace %q is not an accessible directory: %v", ErrWorkspaceUnavailable, root, err)
	}
	if !info.IsDir() {
		return "", false, fmt.Errorf("%w: project workspace %q is not a directory", ErrWorkspaceUnavailable, root)
	}
	return root, isGitWorkTree(ctx, root), nil
}

func gitCommonDir(ctx context.Context, dir string) string {
	out, _, err := runGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		out, _, err = runGit(ctx, dir, "rev-parse", "--git-common-dir")
		if err != nil {
			return ""
		}
		trimmed := strings.TrimSpace(out)
		if !filepath.IsAbs(trimmed) {
			trimmed = filepath.Join(dir, trimmed)
		}
		out = trimmed
	}
	clean := filepath.Clean(strings.TrimSpace(out))
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	return clean
}

func sameGitRepo(ctx context.Context, wtDir, rootDir string) bool {
	wtCommon := gitCommonDir(ctx, wtDir)
	rootCommon := gitCommonDir(ctx, rootDir)
	return wtCommon != "" && rootCommon != "" && wtCommon == rootCommon
}

func (m *WorkspaceManager) ensureIsolatedGitWorktree(ctx context.Context, root, dest, branch, baseRef, kindLabel string) (string, error) {
	original := dest
	if isGitWorkTree(ctx, dest) && !sameGitRepo(ctx, dest, root) {
		dest = workspaceForSource(dest, gitCommonDir(ctx, root))
	}
	resolvedBase := resolveTaskBaseRef(ctx, root, false, baseRef)
	unlock := m.lockDest(dest)
	defer unlock()
	active, _, err := gitworkspace.TeamSourceWorktree(ctx, root, dest, branch, resolvedBase)
	if err != nil {
		return "", fmt.Errorf("create/update %s worktree: %w", kindLabel, err)
	}
	historySwitch := active != dest
	dest = active
	if dest != original && !historySwitch {
		if err := gitworkspace.RecordTeamSyncNotice(ctx, root, dest, "source", fmt.Sprintf("项目已切换源仓库。旧工作目录 `%s` 及其中成果原样保留；当前任务使用新源工作目录 `%s`。需要旧成果时请对照两边差异后迁移。", original, dest)); err != nil {
			return "", err
		}
	}
	return dest, nil
}

func (m *WorkspaceManager) EnsureMemberWorkspace(ctx context.Context, project Project, roleID string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if project.SeedObjectID == "" && project.GitRelayBareDir == "" && project.WorkspaceRoot != "" && NormalizeNodeID(project.PrimaryWorkspaceNodeID) == LocalNodeID && !isGitWorkTree(ctx, project.WorkspaceRoot) {
		project = m.resolveSeedProject(ctx, project)
	}

	projToken := sanitizePathToken(project.ID, "project")
	roleToken := sanitizePathToken(roleID, "role")
	if NormalizeNodeID(project.PrimaryWorkspaceNodeID) != LocalNodeID || (strings.TrimSpace(project.SeedObjectID) != "" && strings.TrimSpace(project.GitRelayBareDir) == "") {
		if bareDir := strings.TrimSpace(project.GitRelayBareDir); bareDir != "" {
			dest := filepath.Join(m.stateDir, "team-worktrees", projToken, roleToken)
			branch := fmt.Sprintf("team/%s/%s", projToken, roleToken)
			return m.ensureIsolatedGitWorktreeFromBare(ctx, bareDir, dest, branch, "", "member")
		}
		dir := filepath.Join(m.stateDir, "team-workspaces", projToken, roleToken)
		if err := m.materializeSeedWorkspace(ctx, project, dir); err != nil {
			return "", err
		}
		return dir, nil
	}
	root := strings.TrimSpace(project.WorkspaceRoot)
	if root == "" {
		dir := filepath.Join(m.stateDir, "team-workspaces", projToken, roleToken)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("create member workspace: %w", err)
		}
		return dir, nil
	}
	cleanRoot, isGit, err := resolveWorkspaceRoot(ctx, root)
	if err != nil {
		return "", err
	}
	if !isGit {
		if m.hasSeedResolver() {
			return "", fmt.Errorf("%w: non-Git authoritative workspace %q failed to materialize isolated seed copy", ErrWorkspaceUnavailable, cleanRoot)
		}
		return cleanRoot, nil
	}
	syncErr := m.syncLocalRepoFromGitRelay(ctx, project, cleanRoot)
	dest := filepath.Join(m.stateDir, "team-worktrees", projToken, roleToken)
	branch := fmt.Sprintf("team/%s/%s", projToken, roleToken)
	wt, err := m.ensureIsolatedGitWorktree(ctx, cleanRoot, dest, branch, "", "member")
	if err != nil {
		return "", err
	}
	if err := recordWorkspaceFetch(ctx, cleanRoot, wt, syncErr); err != nil {
		return "", err
	}
	return wt, nil
}

func (m *WorkspaceManager) ensureIsolatedGitWorktreeFromBare(ctx context.Context, bareDir, dest, branch, baseRef, kindLabel string) (string, error) {
	cleanBare := canonicalWorkspacePath(bareDir)
	original := dest
	if isGitWorkTree(ctx, dest) && gitCommonDir(ctx, dest) != cleanBare {
		dest = workspaceForSource(dest, cleanBare)
	}
	resolvedBase := resolveTaskBaseRef(ctx, cleanBare, true, baseRef)
	unlock := m.lockDest(dest)
	defer unlock()
	active, _, err := gitworkspace.TeamSourceWorktree(ctx, cleanBare, dest, branch, resolvedBase)
	if err != nil {
		return "", fmt.Errorf("create/update %s worktree from relay: %w", kindLabel, err)
	}
	historySwitch := active != dest
	dest = active
	if dest != original && !historySwitch {
		if err := gitworkspace.RecordTeamSyncNotice(ctx, cleanBare, dest, "source", fmt.Sprintf("项目已切换源仓库。旧工作目录 `%s` 和既有成果保持原样，当前使用新源工作目录 `%s`。", original, dest)); err != nil {
			return "", err
		}
	}
	return dest, nil
}

func workspaceForSource(dest, source string) string {
	sum := sha256.Sum256([]byte(source))
	return dest + "-source-" + hex.EncodeToString(sum[:6])
}

// EnsureTaskWorkspace provisions an isolated directory (and git worktree/branch
// when the project binds a git repository) for concurrent task execution.
func (m *WorkspaceManager) EnsureTaskWorkspace(ctx context.Context, project Project, task Task) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if project.SeedObjectID == "" && project.GitRelayBareDir == "" && project.WorkspaceRoot != "" && NormalizeNodeID(project.PrimaryWorkspaceNodeID) == LocalNodeID && !isGitWorkTree(ctx, project.WorkspaceRoot) {
		project = m.resolveSeedProject(ctx, project)
	}

	projToken := sanitizePathToken(project.ID, "project")
	taskToken := sanitizePathToken(task.ID, "task")
	if task.TaskNumber > 0 {
		taskToken = fmt.Sprintf("task-%d", task.TaskNumber)
	}
	branch := strings.TrimSpace(task.GitBranch)
	if branch == "" {
		branch = fmt.Sprintf("team/%s/%s", projToken, taskToken)
	}
	if NormalizeNodeID(project.PrimaryWorkspaceNodeID) != LocalNodeID || (strings.TrimSpace(project.SeedObjectID) != "" && strings.TrimSpace(project.GitRelayBareDir) == "") {
		if bareDir := strings.TrimSpace(project.GitRelayBareDir); bareDir != "" {
			dest := filepath.Join(m.stateDir, "team-worktrees", projToken, taskToken)
			wt, err := m.ensureIsolatedGitWorktreeFromBare(ctx, bareDir, dest, branch, task.BaseRef, "task")
			if err != nil {
				return "", "", err
			}
			return wt, branch, nil
		}
		dir := filepath.Join(m.stateDir, "team-workspaces", projToken, taskToken)
		if err := m.materializeSeedWorkspace(ctx, project, dir); err != nil {
			return "", "", err
		}
		return dir, "", nil
	}
	root := strings.TrimSpace(project.WorkspaceRoot)
	if root == "" {
		dir := filepath.Join(m.stateDir, "team-workspaces", projToken, taskToken)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", "", fmt.Errorf("create task workspace: %w", err)
		}
		return dir, "", nil
	}
	cleanRoot, isGit, err := resolveWorkspaceRoot(ctx, root)
	if err != nil {
		return "", "", err
	}
	if !isGit {
		if m.hasSeedResolver() {
			return "", "", fmt.Errorf("%w: non-Git authoritative workspace %q failed to materialize isolated seed copy", ErrWorkspaceUnavailable, cleanRoot)
		}
		return cleanRoot, "", nil
	}
	syncErr := m.syncLocalRepoFromGitRelay(ctx, project, cleanRoot)
	if existingWT := strings.TrimSpace(task.WorktreePath); existingWT != "" && isGitWorkTree(ctx, existingWT) && sameGitRepo(ctx, existingWT, cleanRoot) {
		wt, err := m.ensureIsolatedGitWorktree(ctx, cleanRoot, existingWT, branch, task.BaseRef, "task")
		if err == nil {
			err = recordWorkspaceFetch(ctx, cleanRoot, wt, syncErr)
		}
		return wt, branch, err
	}
	dest := filepath.Join(m.stateDir, "team-worktrees", projToken, taskToken)
	wt, err := m.ensureIsolatedGitWorktree(ctx, cleanRoot, dest, branch, task.BaseRef, "task")
	if err != nil {
		return "", "", err
	}
	if err := recordWorkspaceFetch(ctx, cleanRoot, wt, syncErr); err != nil {
		return "", "", err
	}
	return wt, branch, nil
}

func resolveTaskBaseRef(ctx context.Context, repo string, bare bool, rawBase string) string {
	trimmed := strings.TrimSpace(rawBase)
	if trimmed == "" {
		return ""
	}
	logical := gitworkspace.TeamLogicalBranch(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(trimmed, "origin/"), "refs/heads/"), "refs/team/"))
	var candidates []string
	if bare {
		candidates = []string{trimmed, "refs/team/" + logical, "refs/heads/" + logical}
	} else {
		candidates = []string{trimmed, "refs/heads/" + logical, "refs/remotes/origin/" + logical, "refs/team/" + logical}
	}
	for _, cand := range candidates {
		var err error
		if bare {
			_, _, err = runGitBare(ctx, repo, "rev-parse", "--verify", cand+"^{commit}")
		} else {
			_, _, err = runGit(ctx, repo, "rev-parse", "--verify", cand+"^{commit}")
		}
		if err == nil {
			return cand
		}
	}
	return trimmed
}

func recordWorkspaceFetch(ctx context.Context, repo, workDir string, fetchErr error) error {
	notice := ""
	if fetchErr != nil {
		notice = fmt.Sprintf("Git中继本次同步失败，继续使用已有工作区和最近缓存的提交，未宣称已取得最新版本。原因：%v。请在网络恢复后执行 `teamctl git sync`，再检查/合并对应 `origin/...` 分支。", fetchErr)
	}
	return gitworkspace.RecordTeamSyncNotice(ctx, repo, workDir, "git-fetch", notice)
}

func (m *WorkspaceManager) syncLocalRepoFromGitRelay(ctx context.Context, project Project, cleanRoot string) error {
	bareDir := strings.TrimSpace(project.GitRelayBareDir)
	if bareDir == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(bareDir, "HEAD")); err != nil {
		return fmt.Errorf("%w: Git relay is unavailable: %v", ErrWorkspaceUnavailable, err)
	}
	unlock := gitworkspace.LockRepository(cleanRoot)
	defer unlock()
	if _, stderr, err := runGit(ctx, cleanRoot, "fetch", "--prune", bareDir, "+refs/team/*:refs/team/*"); err != nil {
		return fmt.Errorf("sync local workspace from Git relay: %s (%w)", stderr, err)
	}
	if _, stderr, err := runGit(ctx, cleanRoot, "fetch", bareDir, "+refs/team/team/*:refs/remotes/origin/team/*"); err != nil {
		return fmt.Errorf("sync local workspace team origin refs: %s (%w)", stderr, err)
	}
	return nil
}

// CollectTaskGitReport summarizes committed/working-tree file changes on a task's
// isolated git branch and warns on file overlaps or merge-tree conflicts with peer branches.
func CollectTaskGitReport(ctx context.Context, project Project, task Task, peerTasks []Task) string {
	branch := strings.TrimSpace(task.GitBranch)
	if branch == "" {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	isRemotePrimary := NormalizeNodeID(project.PrimaryWorkspaceNodeID) != LocalNodeID
	useBare := isRemotePrimary || (NormalizeNodeID(task.AssignedNodeID) != LocalNodeID && strings.TrimSpace(project.GitRelayBareDir) != "")
	gitDir := ""
	baseRef := "HEAD"
	if useBare {
		gitDir = strings.TrimSpace(project.GitRelayBareDir)
		baseRef = "refs/team/base"
		if gitDir == "" {
			return ""
		}
	} else {
		root := strings.TrimSpace(project.WorkspaceRoot)
		if root == "" {
			return ""
		}
		cleanRoot := filepath.Clean(root)
		if !isGitWorkTree(ctx, cleanRoot) {
			return ""
		}
		gitDir = cleanRoot
	}
	runGitTarget := func(args ...string) (string, string, error) {
		if useBare {
			return runGitBare(ctx, gitDir, args...)
		}
		return runGit(ctx, gitDir, args...)
	}
	resolveBranchRef := func(br string) (string, bool) {
		logical := gitworkspace.TeamLogicalBranch(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(br), "refs/heads/"), "refs/team/"))
		physical := gitworkspace.TeamPhysicalBranch(ctx, gitDir, logical)
		candidates := []string{"refs/heads/" + physical, "refs/team/" + logical}
		if useBare {
			candidates = []string{"refs/team/" + logical, "refs/heads/" + physical}
		}
		for _, ref := range candidates {
			if _, _, err := runGitTarget("rev-parse", "--verify", ref+"^{commit}"); err == nil {
				return ref, true
			}
		}
		return "", false
	}
	branchRef, ok := resolveBranchRef(branch)
	if !ok {
		return ""
	}
	if _, _, err := runGitTarget("rev-parse", "--verify", baseRef+"^{commit}"); err != nil {
		baseRef = "HEAD"
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("[Git 分支摘要] branch=`%s`", branch))
	if NormalizeNodeID(task.AssignedNodeID) == LocalNodeID {
		if wt := strings.TrimSpace(task.WorktreePath); wt != "" {
			lines = append(lines, fmt.Sprintf("worktree=`%s`", wt))
			if isGitWorkTree(ctx, wt) {
				if statusOut, _, sErr := runGit(ctx, wt, "status", "--short"); sErr == nil && strings.TrimSpace(statusOut) != "" {
					lines = append(lines, "未提交改动：\n"+compactLine(statusOut, 260))
				}
			}
		}
	} else if wt := strings.TrimSpace(task.WorktreePath); wt != "" {
		lines = append(lines, fmt.Sprintf("worktree=`%s:%s`", NormalizeNodeID(task.AssignedNodeID), wt))
	}
	diffStat, _, dErr := runGitTarget("diff", "--stat", baseRef+"..."+branchRef)
	if dErr == nil && strings.TrimSpace(diffStat) != "" {
		lines = append(lines, "已提交改动：\n"+strings.TrimSpace(diffStat))
	} else {
		lines = append(lines, "已提交改动：无新提交")
	}

	myFilesOut, _, _ := runGitTarget("diff", "--name-only", baseRef+"..."+branchRef)
	myFiles := nonEmptyLineSet(myFilesOut)
	if len(myFiles) > 0 {
		var warnings []string
		for _, peer := range peerTasks {
			peerBranch := strings.TrimSpace(peer.GitBranch)
			if peer.ID == task.ID || peerBranch == "" || peerBranch == branch {
				continue
			}
			if peer.Status == TaskCanceled || peer.Status == TaskFailed {
				continue
			}
			peerRef, pOK := resolveBranchRef(peerBranch)
			if !pOK {
				continue
			}
			if _, _, ancErr := runGitTarget("merge-base", "--is-ancestor", peerRef, baseRef); ancErr == nil {
				continue
			}
			peerFilesOut, _, pErr := runGitTarget("diff", "--name-only", baseRef+"..."+peerRef)
			if pErr != nil {
				continue
			}
			var overlaps []string
			for f := range nonEmptyLineSet(peerFilesOut) {
				if myFiles[f] {
					overlaps = append(overlaps, f)
				}
			}
			if len(overlaps) == 0 {
				continue
			}
			conflictNote := "同改文件重叠"
			if _, _, mtErr := runGitTarget("merge-tree", "--write-tree", branchRef, peerRef); mtErr != nil {
				conflictNote = "存在潜在合并冲突（`merge-tree` 未净合）"
			}
			warnings = append(warnings, fmt.Sprintf("- 与 #%d (`%s`) %s：%s", peer.TaskNumber, peerBranch, conflictNote, strings.Join(overlaps, ", ")))
		}
		if len(warnings) > 0 {
			lines = append(lines, "⚠ 并发合并预检：\n"+strings.Join(warnings, "\n"))
		}
	}
	report := strings.Join(lines, "\n")
	runes := []rune(report)
	if len(runes) > 1200 {
		return strings.TrimRight(string(runes[:1199]), "\n ") + "…"
	}
	return report
}

func nonEmptyLineSet(raw string) map[string]bool {
	out := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out[trimmed] = true
		}
	}
	return out
}

func (m *WorkspaceManager) RemoveMemberWorktree(ctx context.Context, project Project, worktreePath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	worktreePath = strings.TrimSpace(worktreePath)
	if worktreePath == "" {
		return nil
	}
	cleanTarget := filepath.Clean(worktreePath)
	managedBase := filepath.Clean(filepath.Join(m.stateDir, "team-worktrees"))
	rel, err := filepath.Rel(managedBase, cleanTarget)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return nil
	}
	if NormalizeNodeID(project.PrimaryWorkspaceNodeID) != LocalNodeID {
		if bareDir := strings.TrimSpace(project.GitRelayBareDir); bareDir != "" {
			if _, statErr := os.Stat(filepath.Join(bareDir, "HEAD")); statErr == nil {
				_, _, _ = runGitBare(ctx, bareDir, "worktree", "remove", "--force", cleanTarget)
				_, _, _ = runGitBare(ctx, bareDir, "worktree", "prune")
			}
		}
	} else if root := strings.TrimSpace(project.WorkspaceRoot); root != "" && isGitWorkTree(ctx, root) {
		_, _, _ = runGit(ctx, filepath.Clean(root), "worktree", "remove", "--force", cleanTarget)
		_, _, _ = runGit(ctx, filepath.Clean(root), "worktree", "prune")
	}
	return os.RemoveAll(cleanTarget)
}

func ValidateWorkspacePath(ctx context.Context, rawPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cleanPath := filepath.Clean(strings.TrimSpace(rawPath))
	if cleanPath == "" || cleanPath == "." {
		return fmt.Errorf("工作目录不能为空")
	}
	info, err := os.Stat(cleanPath)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("目录不存在或不可访问：%s", cleanPath)
	}
	if isGitWorkTree(ctx, cleanPath) {
		if _, stderr, err := runGit(ctx, cleanPath, "rev-parse", "--verify", "HEAD"); err != nil {
			return fmt.Errorf("git 仓库尚无初始提交（HEAD），无法创建成员隔离 worktree；请先至少提交一次 commit 后再绑定：%s", stderr)
		}
	}
	return nil
}

func isGitWorkTree(ctx context.Context, dir string) bool {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return false
	}
	stdout, _, err := runGit(ctx, dir, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(stdout) == "true"
}

func runGit(ctx context.Context, dir string, args ...string) (string, string, error) {
	cmdArgs := append([]string{"-C", dir, "-c", "core.quotepath=false"}, args...)
	cmd := execlaunch.CommandContext(ctx, "git", cmdArgs...)
	gitworkspace.PrepareCommand(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), strings.TrimSpace(stderr.String()), err
}

func runGitBare(ctx context.Context, bareDir string, args ...string) (string, string, error) {
	cmdArgs := append([]string{"--git-dir", bareDir, "-c", "core.quotepath=false"}, args...)
	cmd := execlaunch.CommandContext(ctx, "git", cmdArgs...)
	gitworkspace.PrepareCommand(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), strings.TrimSpace(stderr.String()), err
}

func sanitizePathToken(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	var b strings.Builder
	altered := false
	for _, r := range raw {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
			altered = true
		}
	}
	cleaned := strings.Trim(b.String(), ".")
	if cleaned != b.String() {
		altered = true
	}
	sum := sha256.Sum256([]byte(raw))
	suffix := "-" + hex.EncodeToString(sum[:4])
	if cleaned == "" {
		return fallback + suffix
	}
	if altered {
		return cleaned + suffix
	}
	return cleaned
}
