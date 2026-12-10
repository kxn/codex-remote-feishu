package team

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
)

func dispatchWorkspaceCLI(ctx context.Context, group, action string, args []string, baseURL, token string, stdout, stderr io.Writer) (bool, error) {
	if strings.TrimSpace(group) != "workspace" {
		return false, nil
	}
	switch strings.TrimSpace(action) {
	case "enable-git":
		return true, runWorkspaceEnableGitCLI(ctx, args, baseURL, token, stdout, stderr)
	default:
		return true, fmt.Errorf("unknown workspace subcommand %q (want enable-git)", action)
	}
}

func runWorkspaceEnableGitCLI(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl workspace enable-git", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	pathFlag := fs.String("path", "", "Optional target workspace path to initialize/bind")
	if err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	targetPath := strings.TrimSpace(*pathFlag)
	if targetPath == "" && fs.NArg() > 0 {
		targetPath = strings.TrimSpace(fs.Arg(0))
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/workspace/enable-git", map[string]any{
		"path": targetPath,
	}, stdout)
}
