package team

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

func dispatchHandbookCLI(ctx context.Context, group, action string, args []string, baseURL, token string, stdin io.Reader, stdout, stderr io.Writer) (bool, error) {
	if group != "handbook" {
		return false, nil
	}
	if action == "-h" || action == "--help" || (action == "" && len(args) > 0 && (args[0] == "-h" || args[0] == "--help")) {
		_, _ = io.WriteString(stdout, "Usage:\n  teamctl handbook get [--refresh]\n  teamctl handbook presets\n  teamctl handbook set [--preset fine|standard|result] [--file <path>] [--content <text>]\n")
		return true, nil
	}
	switch action {
	case "get", "show":
		return true, runHandbookGetCLI(ctx, args, baseURL, token, stdout, stderr)
	case "presets":
		return true, callToolJSON(ctx, http.MethodGet, baseURL, token, "/api/team/v1/handbook/presets", nil, stdout)
	case "set":
		return true, runHandbookSetCLI(ctx, args, baseURL, token, stdin, stdout, stderr)
	default:
		return true, fmt.Errorf("unknown handbook subcommand %q (want get|presets|set)", action)
	}
}

func runHandbookGetCLI(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl handbook get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	refresh := fs.Bool("refresh", false, "Force sync from Feishu group announcement before returning")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := "/api/team/v1/handbook"
	if *refresh {
		path += "?refresh=1"
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, path, nil, stdout)
}

func runHandbookSetCLI(ctx context.Context, args []string, baseURL, token string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl handbook set", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	preset := fs.String("preset", "", "Starter preset: fine | standard | result")
	filePath := fs.String("file", "", "Read handbook markdown from UTF-8 file")
	contentFlag := fs.String("content", "", "Handbook markdown content (or stdin if omitted)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	content := strings.TrimSpace(*contentFlag)
	if strings.TrimSpace(*filePath) != "" {
		if content != "" {
			return fmt.Errorf("use either --content or --file, not both")
		}
		raw, err := os.ReadFile(resolveCLIMediaPath(*filePath))
		if err != nil {
			return fmt.Errorf("read handbook file: %w", err)
		}
		content = strings.TrimSpace(strings.TrimPrefix(string(raw), "\ufeff"))
	}
	if content == "" && strings.TrimSpace(*preset) == "" {
		content = strings.TrimSpace(readOptionalStdinText(stdin))
	}
	if content == "" && strings.TrimSpace(*preset) == "" {
		return fmt.Errorf("provide --preset, --file, --content, or stdin")
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/handbook", map[string]any{
		"preset":  strings.TrimSpace(*preset),
		"content": content,
	}, stdout)
}
