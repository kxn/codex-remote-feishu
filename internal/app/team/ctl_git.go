package team

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/gitworkspace"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

type teamGitInfoResponse struct {
	OK              bool   `json:"ok"`
	ProjectID       string `json:"projectId"`
	PrimaryNodeID   string `json:"primaryNodeId"`
	GitRelayEnabled bool   `json:"gitRelayEnabled"`
	GitRelayPath    string `json:"gitRelayPath"`
	BareDir         string `json:"bareDir"`
	TaskBranch      string `json:"taskBranch"`
}

func dispatchGitCLI(ctx context.Context, group, action string, args []string, baseURL, token string, stdout, stderr io.Writer) (bool, error) {
	if group != "git" {
		return false, nil
	}
	if action == "-h" || action == "--help" || (action == "" && len(args) > 0 && (args[0] == "-h" || args[0] == "--help")) {
		_, _ = io.WriteString(stdout, "Usage:\n  teamctl git sync [--repo <path>]\n  teamctl git push [--branch <name>] [--repo <path>]\n")
		return true, nil
	}
	switch action {
	case "sync":
		return true, runGitSyncCLI(ctx, args, baseURL, token, stdout, stderr)
	case "push":
		return true, runGitPushCLI(ctx, args, baseURL, token, stdout, stderr)
	default:
		return true, fmt.Errorf("unknown git subcommand %q (want sync|push)", action)
	}
}

func fetchTeamGitInfo(ctx context.Context, baseURL, token string) (teamGitInfoResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/api/team/v1/git/info", nil)
	if err != nil {
		return teamGitInfoResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	applyTeamctlNodeHeaders(ctx, req)

	client, cleanup := newExchangeHTTPClient()
	defer cleanup()
	resp, err := client.Do(req)
	if err != nil {
		return teamGitInfoResponse{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return teamGitInfoResponse{}, fmt.Errorf("git info HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out teamGitInfoResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return teamGitInfoResponse{}, fmt.Errorf("decode git info response: %w", err)
	}
	return out, nil
}

func resolveGitTargetForTeamctl(ctx context.Context, baseURL string, info teamGitInfoResponse) (targetURL string, extraHeaders []string, localBare bool, err error) {
	if !info.GitRelayEnabled {
		return "", nil, false, nil
	}
	if !isRemoteTeamctlContext(ctx) {
		bareDir := strings.TrimSpace(info.BareDir)
		if bareDir != "" {
			if _, statErr := os.Stat(filepath.Join(bareDir, "HEAD")); statErr == nil {
				return bareDir, nil, true, nil
			}
		}
	}
	if strings.TrimSpace(info.GitRelayPath) == "" {
		return "", nil, false, fmt.Errorf("hub did not return gitRelayPath")
	}
	nodeID := strings.TrimSpace(lookupTeamCTLEnv(os.Environ(), "TEAMCTL_NODE_ID"))
	nodeSecret := strings.TrimSpace(lookupTeamCTLEnv(os.Environ(), "TEAMCTL_NODE_SECRET"))
	if nodeID == "" || nodeSecret == "" {
		return "", nil, false, fmt.Errorf("TEAMCTL_NODE_ID and TEAMCTL_NODE_SECRET are required for remote teamctl git")
	}
	targetURL = strings.TrimRight(strings.TrimSpace(baseURL), "/") + info.GitRelayPath
	extraHeaders = []string{
		"Authorization: Bearer " + nodeSecret,
		"X-Node-ID: " + nodeID,
	}
	return targetURL, extraHeaders, false, nil
}

func runTeamctlGitCmd(ctx context.Context, repoDir string, extraHeaders []string, args ...string) (string, string, error) {
	cmdArgs := []string{"-C", repoDir, "-c", "core.quotepath=false"}
	if len(extraHeaders) > 0 {
		cmdArgs = append(cmdArgs, "-c", "http.postBuffer=67108864")
	}
	for _, h := range extraHeaders {
		if trimmed := strings.TrimSpace(h); trimmed != "" {
			cmdArgs = append(cmdArgs, "-c", "http.extraHeader="+trimmed)
		}
	}
	cmdArgs = append(cmdArgs, args...)
	cmd := execlaunch.CommandContext(ctx, "git", cmdArgs...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	gitworkspace.PrepareCommand(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return strings.TrimSpace(execlaunch.DecodeConsoleOutput(stdout.Bytes())), strings.TrimSpace(execlaunch.DecodeConsoleOutput(stderr.Bytes())), err
}

func resolveTeamctlGitRepo(ctx context.Context, repoFlag string) (string, error) {
	dir := strings.TrimSpace(repoFlag)
	if dir == "" {
		dir = "."
	}
	top, stderr, err := runTeamctlGitCmd(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSpace(top) == "" {
		return "", fmt.Errorf("not a git working tree (%s): %s %v", dir, stderr, err)
	}
	return top, nil
}

func runGitSyncCLI(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl git sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	repoFlag := fs.String("repo", ".", "Path inside git working tree")
	if err := fs.Parse(args); err != nil {
		return err
	}
	info, err := fetchTeamGitInfo(ctx, baseURL, token)
	if err != nil {
		return err
	}
	targetURL, extraHeaders, _, err := resolveGitTargetForTeamctl(ctx, baseURL, info)
	if err != nil {
		return err
	}
	if targetURL == "" {
		return writeCLIJSON(stdout, map[string]any{
			"ok":      true,
			"skipped": true,
			"synced":  false,
			"reason":  "git relay is not enabled for this project",
			"hint":    "当前项目未启用 Git 中继（非 Git Seed 快照或未绑定外部仓库）；跨机拉取同事代码或产物请使用 teamctl exchange get exchange://obj_... --out .，或请人类执行 /workspace <git仓库路径> 绑定仓库。",
		})
	}
	repoDir, err := resolveTeamctlGitRepo(ctx, *repoFlag)
	if err != nil {
		return err
	}
	_, fetchErrOut, fetchErr := runTeamctlGitCmd(ctx, repoDir, extraHeaders,
		"fetch", "--prune", targetURL,
		"+refs/team/*:refs/team/*",
	)
	if fetchErr != nil {
		return fmt.Errorf("git sync fetch failed: %s (%w)", fetchErrOut, fetchErr)
	}
	if _, originErrOut, originErr := runTeamctlGitCmd(ctx, repoDir, extraHeaders,
		"fetch", targetURL,
		"+refs/team/team/*:refs/remotes/origin/team/*",
	); originErr != nil {
		return fmt.Errorf("git sync origin team refs failed: %s (%w)", originErrOut, originErr)
	}
	refsRaw, _, _ := runTeamctlGitCmd(ctx, repoDir, nil, "for-each-ref", "--format=%(refname:short)", "refs/remotes/origin")
	var branches []string
	for _, line := range strings.Split(refsRaw, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			branches = append(branches, t)
		}
	}
	return writeCLIJSON(stdout, map[string]any{
		"ok":       true,
		"synced":   true,
		"branches": branches,
	})
}

func runGitPushCLI(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl git push", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	repoFlag := fs.String("repo", ".", "Path inside git working tree")
	branchFlag := fs.String("branch", "", "Branch name to push under refs/team/<branch>")
	if err := fs.Parse(args); err != nil {
		return err
	}
	info, err := fetchTeamGitInfo(ctx, baseURL, token)
	if err != nil {
		return err
	}
	targetURL, extraHeaders, _, err := resolveGitTargetForTeamctl(ctx, baseURL, info)
	if err != nil {
		return err
	}
	if targetURL == "" {
		return writeCLIJSON(stdout, map[string]any{
			"ok":      true,
			"skipped": true,
			"pushed":  false,
			"reason":  "git relay is not enabled for this project",
			"hint":    "当前项目未启用 Git 中继（非 Git Seed 快照或未绑定外部仓库），本次未向任何节点推送代码；跨机交付代码或报告请改用 teamctl exchange put <path> 并在交接回复中附 exchange://obj_... URI。",
		})
	}
	repoDir, err := resolveTeamctlGitRepo(ctx, *repoFlag)
	if err != nil {
		return err
	}
	branch := strings.TrimSpace(*branchFlag)
	if branch == "" {
		branch, _, _ = runTeamctlGitCmd(ctx, repoDir, nil, "symbolic-ref", "--short", "HEAD")
	}
	if branch == "" {
		branch = strings.TrimSpace(info.TaskBranch)
	}
	if branch == "" {
		branch = strings.TrimSpace(lookupTeamCTLEnv(os.Environ(), "TEAMCTL_GIT_BRANCH"))
	}
	branch = strings.TrimPrefix(strings.TrimPrefix(branch, "refs/heads/"), "refs/team/")
	if strings.TrimSpace(*branchFlag) == "" {
		branch = gitworkspace.TeamLogicalBranch(branch)
	}
	if branch == "" {
		return fmt.Errorf("cannot determine target branch; pass --branch <name>")
	}
	targetRef := "refs/team/" + branch
	_, pushErrOut, pushErr := runTeamctlGitCmd(ctx, repoDir, extraHeaders,
		"push", targetURL, "HEAD:"+targetRef,
	)
	if pushErr != nil {
		return fmt.Errorf("git push failed: %s (%w)", pushErrOut, pushErr)
	}
	return writeCLIJSON(stdout, map[string]any{
		"ok":     true,
		"pushed": true,
		"ref":    targetRef,
	})
}

func writeCLIJSON(w io.Writer, payload any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(payload)
}
