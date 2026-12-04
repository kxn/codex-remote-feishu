package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func HubGitProjectURL(hubBaseURL, projectID string) string {
	base := strings.TrimRight(strings.TrimSpace(hubBaseURL), "/")
	stem := nodehub.SanitizeProjectRepoName(projectID)
	if base == "" || stem == "" {
		return ""
	}
	return base + nodehub.GitRelayPrefix + stem + ".git"
}

func gitNodeAuthArgs(cfg NodeConfig, args ...string) []string {
	out := make([]string, 0, len(args)+6)
	out = append(out, "-c", "http.postBuffer=67108864")
	if strings.TrimSpace(cfg.NodeSecret) != "" {
		out = append(out, "-c", "http.extraHeader=Authorization: Bearer "+cfg.NodeSecret)
	}
	if strings.TrimSpace(cfg.NodeID) != "" {
		out = append(out, "-c", "http.extraHeader=X-Node-ID: "+cfg.NodeID)
	}
	if cfg.TLSInsecureSkipVerify {
		out = append(out, "-c", "http.sslVerify=false")
	}
	out = append(out, args...)
	return out
}

func runGitCmd(ctx context.Context, workDir string, args ...string) (string, error) {
	cmd := execlaunch.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	raw, err := cmd.CombinedOutput()
	out := execlaunch.DecodeConsoleOutput(raw)
	if err != nil {
		return out, fmt.Errorf("git %v: %w (%s)", args, err, strings.TrimSpace(out))
	}
	return strings.TrimSpace(out), nil
}

// BootstrapRemoteGitRepo pushes the authoritative remote repo HEAD to Hub bare relay `refs/team/base`
// without writing any credentials into local `.git/config`.
func BootstrapRemoteGitRepo(ctx context.Context, cfg NodeConfig, req team.GitBootstrapRequest) (*team.GitBootstrapResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	localPath := strings.TrimSpace(req.LocalPath)
	if localPath == "" {
		return nil, fmt.Errorf("local_path is required")
	}
	if out, err := runGitCmd(ctx, localPath, "rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(out) != "true" {
		return nil, fmt.Errorf("directory %s is not a git work tree: %v", localPath, err)
	}
	headSHA, err := runGitCmd(ctx, localPath, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("resolve HEAD in %s (repo may have no commits): %w", localPath, err)
	}
	branch, _ := runGitCmd(ctx, localPath, "rev-parse", "--abbrev-ref", "HEAD")
	hubURL := HubGitProjectURL(cfg.HubBaseURL, req.ProjectID)
	if hubURL == "" {
		return nil, fmt.Errorf("cannot build hub git relay URL (hubBaseURL=%q, projectID=%q)", cfg.HubBaseURL, req.ProjectID)
	}
	pushArgs := append([]string{"-C", localPath}, gitNodeAuthArgs(cfg, "push", "--force", hubURL, "HEAD:refs/team/base")...)
	if _, err := runGitCmd(ctx, "", pushArgs...); err != nil {
		return nil, fmt.Errorf("bootstrap push to hub relay: %w", err)
	}
	return &team.GitBootstrapResult{
		HeadSHA: headSHA,
		Branch:  branch,
	}, nil
}

// SyncProjectGitWorktree maintains a clean per-project mirror under `WorkspaceRootDir`
// and creates/refreshes an isolated worktree without writing any Hub secret into `.git/config`.
func SyncProjectGitWorktree(ctx context.Context, cfg NodeConfig, req team.PrepareRunRequest) (workDir, headSHA string, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg = cfg.Normalized("")
	projToken := nodehub.SanitizeProjectRepoName(req.ProjectID)
	if projToken == "" {
		projToken = sanitizeNodeToken(req.ProjectID, "default")
	}
	projBase := filepath.Join(cfg.WorkspaceRootDir, projToken)
	mirrorDir := filepath.Join(projBase, "mirror.git")
	if err := os.MkdirAll(projBase, 0o755); err != nil {
		return "", "", fmt.Errorf("create project workspace root: %w", err)
	}
	if _, err := os.Stat(filepath.Join(mirrorDir, "HEAD")); err != nil {
		if _, initErr := runGitCmd(ctx, "", "init", "--bare", mirrorDir); initErr != nil {
			return "", "", fmt.Errorf("init git mirror: %w", initErr)
		}
	}

	hubURL := HubGitProjectURL(cfg.HubBaseURL, req.ProjectID)
	if hubURL != "" {
		fetchArgs := append([]string{"--git-dir", mirrorDir}, gitNodeAuthArgs(cfg, "fetch", "--prune", hubURL, "+refs/team/*:refs/team/*", "+refs/team/*:refs/remotes/origin/*")...)
		if _, fErr := runGitCmd(ctx, "", fetchArgs...); fErr != nil {
			return "", "", fmt.Errorf("fetch refs/team/* from hub relay: %w", fErr)
		}
	}

	branch := strings.TrimSpace(req.WorktreeBranch)
	branch = strings.TrimPrefix(branch, "refs/heads/")
	roleToken := sanitizeNodeToken(req.RoleID, "role")
	if branch == "" {
		branch = fmt.Sprintf("team/%s/%s", projToken, roleToken)
	}

	wtToken := roleToken
	roleBranch := fmt.Sprintf("team/%s/%s", projToken, roleToken)
	if strings.TrimSpace(req.TaskID) != "" && branch != roleBranch {
		wtToken = "task_" + sanitizeNodeToken(req.TaskID, "task")
	}
	wtDir := filepath.Join(projBase, "wt-"+wtToken)

	_, _ = runGitCmd(ctx, "", "--git-dir", mirrorDir, "worktree", "prune")
	startRef := resolveSyncStartRef(ctx, mirrorDir, strings.TrimSpace(req.BaseCommitSHA), branch)
	if _, err := os.Stat(filepath.Join(wtDir, ".git")); err != nil {
		if startRef == "" {
			return "", "", fmt.Errorf("no base commit or refs/team/base available in mirror for project %s", req.ProjectID)
		}
		detachSiblingWorktreesOnBranch(ctx, mirrorDir, branch, wtDir)
		if _, wtErr := runGitCmd(ctx, "", "--git-dir", mirrorDir, "worktree", "add", "--force", "-B", branch, wtDir, startRef); wtErr != nil {
			return "", "", fmt.Errorf("git worktree add %s: %w", wtDir, wtErr)
		}
	} else {
		syncExistingWorktree(ctx, mirrorDir, wtDir, branch, startRef)
	}
	headSHA, _ = runGitCmd(ctx, wtDir, "rev-parse", "HEAD")
	return wtDir, headSHA, nil
}

func resolveSyncStartRef(ctx context.Context, mirrorDir, explicitBaseSHA, branch string) string {
	candidates := []string{}
	if explicitBaseSHA != "" {
		candidates = append(candidates, explicitBaseSHA)
	}
	if branch != "" {
		candidates = append(candidates, "refs/team/"+branch, "refs/heads/"+branch)
	}
	candidates = append(candidates, "refs/team/base")
	for _, ref := range candidates {
		if _, err := runGitCmd(ctx, "", "--git-dir", mirrorDir, "rev-parse", "--verify", ref+"^{commit}"); err == nil {
			return ref
		}
	}
	return ""
}

func detachSiblingWorktreesOnBranch(ctx context.Context, mirrorDir, branch, keepWTDir string) {
	raw, err := runGitCmd(ctx, "", "--git-dir", mirrorDir, "worktree", "list", "--porcelain")
	if err != nil {
		return
	}
	wantBranch := "refs/heads/" + branch
	keepClean := filepath.Clean(keepWTDir)
	var curPath, curBranch string
	flush := func() {
		if curPath != "" && curBranch == wantBranch && filepath.Clean(curPath) != keepClean {
			if _, statErr := os.Stat(curPath); statErr == nil {
				_, _ = runGitCmd(ctx, curPath, "checkout", "--detach")
			}
		}
		curPath = ""
		curBranch = ""
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			curPath = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		} else if strings.HasPrefix(line, "branch ") {
			curBranch = strings.TrimSpace(strings.TrimPrefix(line, "branch "))
		}
	}
	flush()
}

func syncExistingWorktree(ctx context.Context, mirrorDir, wtDir, branch, startRef string) {
	statusOut, err := runGitCmd(ctx, wtDir, "status", "--porcelain")
	if err != nil || strings.TrimSpace(statusOut) != "" {
		return
	}
	curBranch, _ := runGitCmd(ctx, wtDir, "symbolic-ref", "--short", "HEAD")
	if curBranch != branch && branch != "" && startRef != "" {
		detachSiblingWorktreesOnBranch(ctx, mirrorDir, branch, wtDir)
		_, _ = runGitCmd(ctx, wtDir, "checkout", "-B", branch, startRef)
		return
	}
	if relayRef := "refs/team/" + branch; branch != "" {
		if _, vErr := runGitCmd(ctx, "", "--git-dir", mirrorDir, "rev-parse", "--verify", relayRef+"^{commit}"); vErr == nil {
			if _, ancErr := runGitCmd(ctx, wtDir, "merge-base", "--is-ancestor", "HEAD", relayRef); ancErr == nil {
				_, _ = runGitCmd(ctx, wtDir, "merge", "--ff-only", relayRef)
			}
		}
	}
}

// RunGitVerify executes verification commands inside a node's worktree directory.
func RunGitVerify(ctx context.Context, req team.GitVerifyRequest) (*team.GitVerifyResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	wtPath := strings.TrimSpace(req.WorktreePath)
	if wtPath == "" {
		return nil, fmt.Errorf("worktree_path is required")
	}
	timeout := time.Duration(req.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var summary strings.Builder
	res := &team.GitVerifyResult{Passed: true}
	for _, rawCmd := range req.Commands {
		command := strings.TrimSpace(rawCmd)
		if command == "" {
			continue
		}
		shBin, shFlag := "sh", "-c"
		if runtime.GOOS == "windows" {
			shBin, shFlag = "cmd", "/C"
		}
		cmd := execlaunch.CommandContext(runCtx, shBin, shFlag, command)
		cmd.Dir = wtPath
		outRaw, err := cmd.CombinedOutput()
		outStr := strings.TrimSpace(execlaunch.DecodeConsoleOutput(outRaw))
		if len(outStr) > 4096 {
			outStr = outStr[len(outStr)-4096:]
		}
		fmt.Fprintf(&summary, "$ %s\n%s\n", command, outStr)
		if err != nil {
			res.Passed = false
			res.ExitCode = 1
			var exitErr interface{ ExitCode() int }
			if errors.As(err, &exitErr) {
				res.ExitCode = exitErr.ExitCode()
			}
			break
		}
	}
	res.HeadSHA, _ = runGitCmd(ctx, wtPath, "rev-parse", "HEAD")
	s := strings.TrimSpace(summary.String())
	if len(s) > 8192 {
		s = s[len(s)-8192:]
	}
	res.Summary = s
	return res, nil
}

// PushWorktreeBranchToRelay pushes the checked-out worktree HEAD to Hub's bare relay at
// `refs/team/<branch>` using transient `-c http.extraHeader` auth without editing `.git/config`.
func PushWorktreeBranchToRelay(ctx context.Context, cfg NodeConfig, projectID, workDir, branch string) error {
	projectID = strings.TrimSpace(projectID)
	workDir = strings.TrimSpace(workDir)
	branch = strings.TrimSpace(branch)
	if projectID == "" || workDir == "" || branch == "" || strings.TrimSpace(cfg.HubBaseURL) == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(workDir, ".git")); err != nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := runGitCmd(ctx, workDir, "rev-parse", "--verify", "HEAD"); err != nil {
		return nil
	}
	refSuffix := strings.TrimPrefix(strings.TrimPrefix(branch, "refs/heads/"), "refs/team/")
	if refSuffix == "" {
		return nil
	}
	hubURL := HubGitProjectURL(cfg.HubBaseURL, projectID)
	if hubURL == "" {
		return nil
	}
	pushArgs := append([]string{"-C", workDir}, gitNodeAuthArgs(cfg, "push", "--force", hubURL, "HEAD:refs/team/"+refSuffix)...)
	if _, err := runGitCmd(ctx, "", pushArgs...); err != nil {
		return fmt.Errorf("push worktree branch to hub relay: %w", err)
	}
	return nil
}
