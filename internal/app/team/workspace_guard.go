package team

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

func canonicalWorkspacePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && strings.TrimSpace(resolved) != "" {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func isIsolatedFromMainWorkspace(workspaceRoot, worktreePath string) bool {
	root := canonicalWorkspacePath(workspaceRoot)
	wt := canonicalWorkspacePath(worktreePath)
	return root != "" && wt != "" && root != wt
}

func parseGitPorcelainStatusMap(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 4 {
			continue
		}
		pathPart := line[3:]
		if idx := strings.LastIndex(pathPart, " -> "); idx >= 0 {
			pathPart = pathPart[idx+4:]
		}
		pathPart = strings.TrimSpace(pathPart)
		if pathPart == "" {
			continue
		}
		out[pathPart] = line
	}
	return out
}

// CaptureGitStatusSnapshot records the current git working-tree porcelain state
// keyed by relative path for later pollution comparison.
func CaptureGitStatusSnapshot(ctx context.Context, repoRoot string) (map[string]string, bool) {
	cleanRoot := strings.TrimSpace(repoRoot)
	if cleanRoot == "" {
		return nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !isGitWorkTree(ctx, cleanRoot) {
		return nil, false
	}
	stdout, _, err := runGit(ctx, cleanRoot, "status", "--porcelain=v1", "-uall")
	if err != nil {
		return nil, false
	}
	return parseGitPorcelainStatusMap(stdout), true
}

// DiffNewMainWorkspaceDirtyPaths returns sorted paths that are newly added or changed
// in current compared to baseline.
func DiffNewMainWorkspaceDirtyPaths(baseline, current map[string]string) []string {
	if len(current) == 0 {
		return nil
	}
	var dirty []string
	for path, curLine := range current {
		if baseLine, ok := baseline[path]; !ok || baseLine != curLine {
			dirty = append(dirty, path)
		}
	}
	sort.Strings(dirty)
	return dirty
}

// WorktreeHasChanges reports whether the given isolated worktree has uncommitted
// working-tree changes or commits ahead of the main repository's HEAD.
func WorktreeHasChanges(ctx context.Context, mainRoot, worktreePath, branch string) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	wt := strings.TrimSpace(worktreePath)
	if wt != "" && isGitWorkTree(ctx, wt) {
		if out, _, err := runGit(ctx, wt, "status", "--porcelain=v1", "-uall"); err == nil && strings.TrimSpace(out) != "" {
			return true
		}
	}
	cleanMain := strings.TrimSpace(mainRoot)
	if cleanMain == "" || !isGitWorkTree(ctx, cleanMain) {
		return false
	}
	mainHead, _, err := runGit(ctx, cleanMain, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return false
	}
	baseRev := strings.TrimSpace(mainHead)
	if baseRev == "" {
		return false
	}
	if wt != "" && isGitWorkTree(ctx, wt) {
		if countOut, _, rErr := runGit(ctx, wt, "rev-list", "--count", baseRev+"..HEAD"); rErr == nil {
			if c := strings.TrimSpace(countOut); c != "" && c != "0" {
				return true
			}
		}
	}
	if br := strings.TrimSpace(branch); br != "" {
		if countOut, _, rErr := runGit(ctx, cleanMain, "rev-list", "--count", baseRev+".."+br); rErr == nil {
			if c := strings.TrimSpace(countOut); c != "" && c != "0" {
				return true
			}
		}
	}
	return false
}

func formatPollutedPathsPreview(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	limit := 8
	if len(paths) <= limit {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s 等共 %d 项", strings.Join(paths[:limit], ", "), len(paths))
}

func (c *Coordinator) countOtherActiveNonLeaderRuns(projectID, excludeRunID string) int {
	if c == nil {
		return 0
	}
	projectID = strings.TrimSpace(projectID)
	excludeRunID = strings.TrimSpace(excludeRunID)
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for id, h := range c.activeRuns {
		if h == nil || h.finalized || id == excludeRunID {
			continue
		}
		if h.run.ProjectID == projectID && !h.isLeader {
			count++
		}
	}
	return count
}

func (c *Coordinator) checkMainWorkspacePollutionOnTaskUpdate(
	ctx context.Context,
	caller callerContext,
	task Task,
	targetStatus TaskStatus,
) (blockMsg string, warningNote string) {
	if c == nil || caller.Role.IsLeader || (targetStatus != TaskReview && targetStatus != TaskDone) {
		return "", ""
	}
	h := c.getActiveRun(caller.Auth.RunID)
	if h == nil || !h.mainDirtyGuardEnabled {
		return "", ""
	}
	current, ok := CaptureGitStatusSnapshot(ctx, h.mainWorkspaceRoot)
	if !ok {
		return "", ""
	}
	dirty := DiffNewMainWorkspaceDirtyPaths(h.mainDirtyBaseline, current)
	if len(dirty) == 0 {
		return "", ""
	}
	preview := formatPollutedPathsPreview(dirty)
	wtChanged := WorktreeHasChanges(ctx, h.mainWorkspaceRoot, h.run.WorktreePath, task.GitBranch)
	otherActive := c.countOtherActiveNonLeaderRuns(caller.Project.ID, caller.Auth.RunID)
	if !wtChanged || otherActive == 0 {
		c.mu.Lock()
		h.mainPollutionReported = true
		c.mu.Unlock()
		return fmt.Sprintf(
			"检测到你把产物直接写进了项目主工作目录 `%s`（新增未归位文件：%s），而你的隔离 worktree `%s` 无对应提交或改动。请先把这些改动迁移并提交到自己的隔离 worktree，清理主工作目录后再重新提交 `%s`。",
			h.mainWorkspaceRoot, preview, h.run.WorktreePath, targetStatus,
		), ""
	}
	return "", fmt.Sprintf("⚠ 主工作区污染提醒：检测到主工作目录 `%s` 在运行期间新增未跟踪/未提交改动（%s），请 Leader 在合流前先核查并清理。", h.mainWorkspaceRoot, preview)
}

func (c *Coordinator) auditMainWorkspacePollutionOnRunComplete(ctx context.Context, run AgentRun, handle *activeRunHandle) {
	if c == nil || c.store == nil || handle == nil || !handle.mainDirtyGuardEnabled || handle.isLeader {
		return
	}
	c.mu.Lock()
	alreadyReported := handle.mainPollutionReported
	c.mu.Unlock()
	if alreadyReported {
		return
	}
	current, ok := CaptureGitStatusSnapshot(ctx, handle.mainWorkspaceRoot)
	if !ok {
		return
	}
	dirty := DiffNewMainWorkspaceDirtyPaths(handle.mainDirtyBaseline, current)
	if len(dirty) == 0 {
		return
	}
	var taskBranch string
	if strings.TrimSpace(run.TaskID) != "" {
		if t, tErr := c.store.GetTask(ctx, run.TaskID); tErr == nil {
			taskBranch = t.GitBranch
		}
	}
	wtChanged := WorktreeHasChanges(ctx, handle.mainWorkspaceRoot, handle.run.WorktreePath, taskBranch)
	otherActive := c.countOtherActiveNonLeaderRuns(run.ProjectID, run.ID)
	if wtChanged && otherActive > 0 {
		return
	}
	c.mu.Lock()
	handle.mainPollutionReported = true
	c.mu.Unlock()

	leader, hasLeader := c.resolveProjectLeader(ctx, run.ProjectID)
	if !hasLeader || strings.TrimSpace(leader.ID) == "" || leader.ID == run.RoleID {
		return
	}
	roleName := run.RoleID
	if role, rErr := c.store.GetRole(ctx, run.RoleID); rErr == nil && strings.TrimSpace(role.Name) != "" {
		roleName = role.Name
	}
	preview := formatPollutedPathsPreview(dirty)
	alert := fmt.Sprintf(
		"⚠ 系统检测到成员 %s (`%s`) 在隔离运行期间把文件写入了主工作目录 `%s`（新增改动：%s），请核对并让其迁回各自隔离 worktree 并清理主工作目录，避免合流冲突。",
		roleName, run.RoleID, handle.mainWorkspaceRoot, preview,
	)
	_, inserted, err := c.store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     fmt.Sprintf("workspace-pollution:%s", run.ID),
		ProjectID:    run.ProjectID,
		TaskID:       strings.TrimSpace(run.TaskID),
		TargetRoleID: leader.ID,
		FromActor:    "system:workspace-guard",
		Content:      alert,
	})
	if err == nil && inserted {
		c.Wake()
	}
}
