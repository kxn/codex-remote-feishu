package team

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/netutil"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func resolveCLIMediaPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || filepath.IsAbs(trimmed) {
		return trimmed
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		return abs
	}
	return trimmed
}

type stringListFlag []string

func (s *stringListFlag) String() string { return strings.Join(*s, ",") }
func (s *stringListFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// RunCLI executes the `teamctl` subcommands against the daemon's HTTP Team Tool API.
func RunCLI(ctx context.Context, args []string, env []string, stdout, stderr io.Writer) error {
	return RunCLIWithIO(ctx, args, env, nil, stdout, stderr)
}

// RunCLIWithIO executes the `teamctl` subcommands with optional stdin support (for heredoc text).
func RunCLIWithIO(ctx context.Context, args []string, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = withTeamctlNodeAuth(ctx, env)
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	baseURL := lookupTeamCTLEnv(env, "TEAMCTL_URL")
	token := readTokenFromFileEnv(env)
	if token == "" {
		token = lookupTeamCTLEnv(env, "TEAMCTL_TOKEN")
	}

	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch {
		case args[0] == "--url" && len(args) >= 2:
			baseURL = args[1]
			args = args[2:]
		case strings.HasPrefix(args[0], "--url="):
			baseURL = strings.TrimPrefix(args[0], "--url=")
			args = args[1:]
		case args[0] == "--token" && len(args) >= 2:
			token = args[1]
			args = args[2:]
		case strings.HasPrefix(args[0], "--token="):
			token = strings.TrimPrefix(args[0], "--token=")
			args = args[1:]
		case args[0] == "-h" || args[0] == "--help":
			_, _ = io.WriteString(stdout, teamctlUsage())
			return nil
		default:
			return fmt.Errorf("unknown flag %s\n\n%s", args[0], teamctlUsage())
		}
	}

	if len(args) < 1 {
		return fmt.Errorf("missing subcommand\n\n%s", teamctlUsage())
	}
	group := args[0]
	action := ""
	rest := args[1:]
	if len(args) >= 2 && !strings.HasPrefix(args[1], "-") {
		action = args[1]
		rest = args[2:]
	}
	if group == "delegate" {
		rest = args[1:]
		action = ""
	}
	if handled, err := dispatchRaftCLI(ctx, group, action, rest, baseURL, token, stdin, stdout, stderr); handled {
		return err
	}
	if handled, err := dispatchWaveCCLI(ctx, group, action, rest, baseURL, token, stdin, stdout, stderr); handled {
		return err
	}
	if handled, err := dispatchExchangeCLI(ctx, group, action, rest, baseURL, token, stdout, stderr); handled {
		return err
	}
	if handled, err := dispatchGitCLI(ctx, group, action, rest, baseURL, token, stdout, stderr); handled {
		return err
	}
	if handled, err := dispatchHandbookCLI(ctx, group, action, rest, baseURL, token, stdin, stdout, stderr); handled {
		return err
	}
	if handled, err := dispatchWorkspaceCLI(ctx, group, action, rest, baseURL, token, stdout, stderr); handled {
		return err
	}

	switch {
	case group == "msg" && action == "send":
		return runMsgSend(ctx, rest, baseURL, token, stdin, stdout, stderr)
	case group == "delegate":
		return runDelegate(ctx, rest, baseURL, token, stdout, stderr)
	case group == "task" && action == "update":
		return runTaskUpdate(ctx, rest, baseURL, token, stdout, stderr)
	case group == "artifact" && action == "publish":
		return runArtifactPublish(ctx, rest, baseURL, token, stdout, stderr)
	case group == "decision" && action == "ask":
		return runDecisionAsk(ctx, rest, baseURL, token, "", stdin, stdout, stderr)
	case group == "decision" && action == "resolve":
		return runDecisionResolve(ctx, rest, baseURL, token, stdout, stderr)
	case group == "commit" && action == "request":
		return runDecisionAsk(ctx, rest, baseURL, token, "external_commit", stdin, stdout, stderr)
	case group == "memory" && action == "put":
		return runMemoryPut(ctx, rest, baseURL, token, stdout, stderr)
	case group == "memory" && (action == "get" || action == "list"):
		return runMemoryGet(ctx, rest, baseURL, token, stdout, stderr)
	case group == "memory" && action == "revoke":
		return runMemoryRevoke(ctx, rest, baseURL, token, stdout, stderr)
	default:
		return fmt.Errorf("unsupported command: %s %s\n\n%s", group, action, teamctlUsage())
	}
}

func bindCommonFlags(fs *flag.FlagSet, baseURL, token *string) {
	fs.StringVar(baseURL, "url", *baseURL, "Team Tool API base URL")
	fs.StringVar(token, "token", *token, "Scoped run bearer token")
}

func runMsgSend(ctx context.Context, args []string, baseURL, token string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl msg send", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	to := fs.String("to", "", "#group | #group:<short> | #group:#<N> | dm:<role> | thread")
	targetAlias := fs.String("target", "", "Alias for --to")
	threadID := fs.String("thread", "", "Thread root message ID")
	text := fs.String("text", "", "Message text (reads stdin if omitted)")
	bodyAlias := fs.String("body", "", "Alias for --text")
	bodyFile := fs.String("body-file", "", "Read message text from UTF-8 file (BOM stripped)")
	card := fs.Bool("card", false, "Send as formatted Feishu interactive card instead of plain text")
	cardTitle := fs.String("title", "", "Card header title (implies --card)")
	cardSubtitle := fs.String("subtitle", "", "Card header subtitle")
	cardTheme := fs.String("theme", "final", "Card theme: final | success | progress | error")
	filePath := fs.String("file", "", "Local file path to upload and send")
	imagePath := fs.String("image", "", "Local image path to upload and send")
	sendDraft := fs.String("send-draft", "", "Commit held draft ID")
	discardDraft := fs.String("discard-draft", "", "Discard held draft ID")
	mentionOwner := fs.Bool("mention-owner", false, "Mention project human owner on Feishu group")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resolvedTo := firstNonEmptyTrimmed(*to, *targetAlias)
	useCard := *card || strings.TrimSpace(*cardTitle) != ""
	allowStdin := strings.TrimSpace(*sendDraft) == "" &&
		strings.TrimSpace(*discardDraft) == "" &&
		(useCard || (strings.TrimSpace(*filePath) == "" && strings.TrimSpace(*imagePath) == ""))
	msgText, err := resolveCLITextBody(*text, *bodyAlias, *bodyFile, stdin, allowStdin)
	if err != nil {
		return err
	}
	resolvedFile, err := resolveAndUploadCLIMedia(ctx, baseURL, token, *filePath, "file")
	if err != nil {
		return err
	}
	resolvedImage, err := resolveAndUploadCLIMedia(ctx, baseURL, token, *imagePath, "image")
	if err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/msg/send", map[string]any{
		"to":            resolvedTo,
		"thread_id":     *threadID,
		"text":          msgText,
		"card":          useCard,
		"title":         strings.TrimSpace(*cardTitle),
		"subtitle":      strings.TrimSpace(*cardSubtitle),
		"theme":         strings.TrimSpace(*cardTheme),
		"file":          resolvedFile,
		"image":         resolvedImage,
		"send_draft":    *sendDraft,
		"discard_draft": *discardDraft,
		"mention_owner": *mentionOwner,
	}, stdout)
}

func runDelegate(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl delegate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	to := fs.String("to", "", "Target role ID")
	title := fs.String("title", "", "Task title")
	desc := fs.String("desc", "", "Task description")
	reason := fs.String("reason", "", "Reason for delegating")
	parent := fs.String("parent", "", "Parent task ID")
	baseRef := fs.String("base-ref", "", "Base git branch, commit, or #N task branch")
	threadRoot := fs.String("thread-root", "", "Feishu thread root message ID")
	source := fs.String("source", "", "Source message ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/delegate", map[string]any{
		"to_role_id":         *to,
		"title":              *title,
		"description":        *desc,
		"assignee_reason":    *reason,
		"parent_task_id":     *parent,
		"base_ref":           *baseRef,
		"thread_root_msg_id": *threadRoot,
		"source_msg_id":      *source,
	}, stdout)
}

func runTaskUpdate(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	id := fs.String("id", "", "Task ID")
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	status := fs.String("status", "", "New task status")
	summary := fs.String("summary", "", "Result summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/update", map[string]any{
		"task_id":        firstNonEmptyTrimmed(*id, *taskRef),
		"task":           firstNonEmptyTrimmed(*taskRef, *id),
		"status":         *status,
		"result_summary": *summary,
	}, stdout)
}

func runArtifactPublish(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl artifact publish", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	kind := fs.String("kind", "report", "report | doc | file | patch")
	title := fs.String("title", "", "Artifact title")
	summary := fs.String("summary", "", "Artifact summary")
	localPath := fs.String("path", "", "Local artifact path")
	extURL := fs.String("url-ref", "", "External URL")
	docToken := fs.String("doc-token", "", "Feishu doc/wiki token")
	taskID := fs.String("task", "", "Task ID")
	notify := fs.Bool("notify", false, "Notify project chat")
	pinTab := fs.Bool("pin-tab", true, "Attach doc artifact as project chat tab")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resolvedPath := strings.TrimSpace(*localPath)
	var docContent string
	if isRemoteTeamctlContext(ctx) && resolvedPath != "" && !strings.HasPrefix(resolvedPath, "exchange://") {
		absPath := resolveCLIMediaPath(resolvedPath)
		if strings.EqualFold(strings.TrimSpace(*kind), string(ArtifactDoc)) {
			if raw, rErr := os.ReadFile(absPath); rErr == nil {
				if len(raw) > 2*1024*1024 {
					raw = raw[:2*1024*1024]
				}
				docContent = string(raw)
			}
		} else {
			uri, err := uploadLocalFileForTeamctl(ctx, baseURL, token, absPath, "artifact")
			if err != nil {
				return fmt.Errorf("upload artifact to exchange: %w", err)
			}
			resolvedPath = uri
		}
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/artifact/publish", map[string]any{
		"task_id":      *taskID,
		"kind":         *kind,
		"title":        *title,
		"summary":      *summary,
		"local_path":   resolvedPath,
		"doc_content":  docContent,
		"external_url": *extURL,
		"doc_token":    *docToken,
		"notify":       *notify,
		"pin_tab":      *pinTab,
	}, stdout)
}

func runDecisionAsk(ctx context.Context, args []string, baseURL, token, forcedKind string, stdin io.Reader, stdout, stderr io.Writer) error {
	name := "teamctl decision ask"
	if forcedKind == "external_commit" {
		name = "teamctl commit request"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskID := fs.String("task", "", "Task ID")
	fromDecisionID := fs.String("from", "", "Parent escalation decision ID (Leader only)")
	kind := fs.String("kind", forcedKind, "Decision kind: decision | external_commit | artifact_review")
	preview := fs.String("preview", "", "Exact preview payload (sent=0 before approval)")
	previewFile := fs.String("preview-file", "", "Read preview payload from file")
	ctxFlag := fs.String("context", "", "Background and option comparison shown inside card")
	ctxFile := fs.String("context-file", "", "Read decision context from file")
	question := fs.String("question", "", "Decision question")
	var options stringListFlag
	fs.Var(&options, "option", "Decision option (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resolvedKind := strings.TrimSpace(*kind)
	if forcedKind != "" {
		resolvedKind = forcedKind
	}
	previewText := strings.TrimSpace(*preview)
	if previewFilePath := strings.TrimSpace(*previewFile); previewFilePath != "" {
		data, rErr := os.ReadFile(previewFilePath)
		if rErr != nil {
			return fmt.Errorf("read preview-file: %w", rErr)
		}
		previewText = strings.TrimSpace(string(data))
	} else if previewText == "-" || (previewText == "" && resolvedKind == "external_commit") {
		if piped := strings.TrimSpace(readOptionalStdinText(stdin)); piped != "" {
			previewText = piped
		}
	}
	contextText := normalizeCLIMultilineFlag(strings.TrimSpace(*ctxFlag))
	if ctxFilePath := strings.TrimSpace(*ctxFile); ctxFilePath != "" {
		data, rErr := os.ReadFile(ctxFilePath)
		if rErr != nil {
			return fmt.Errorf("read context-file: %w", rErr)
		}
		contextText = strings.TrimSpace(string(data))
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/decision/ask", map[string]any{
		"task_id":          *taskID,
		"from_decision_id": strings.TrimSpace(*fromDecisionID),
		"decision_kind":    resolvedKind,
		"context":          contextText,
		"preview":          previewText,
		"question":         *question,
		"options":          []string(options),
	}, stdout)
}

func runDecisionResolve(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl decision resolve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	id := fs.String("id", "", "Escalation decision ID")
	decision := fs.String("decision", "", "Leader decision text")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/decision/resolve", map[string]any{
		"decision_id": strings.TrimSpace(*id),
		"decision":    strings.TrimSpace(*decision),
	}, stdout)
}

// normalizeCLIMultilineFlag expands literal `\n` sequences passed on a single CLI
// flag line while keeping raw multiline text, backtick code spans, escaped `\\n`,
// and Windows drive paths like `C:\new` intact.
func normalizeCLIMultilineFlag(raw string) string {
	if raw == "" || strings.Contains(raw, "\n") {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	inCode := false
	for i := 0; i < len(raw); i++ {
		if raw[i] == '`' {
			inCode = !inCode
			b.WriteByte(raw[i])
			continue
		}
		if !inCode && i+1 < len(raw) && raw[i] == '\\' && raw[i+1] == 'n' {
			prev := byte(0)
			if i > 0 {
				prev = raw[i-1]
			}
			if prev != '\\' && prev != ':' {
				b.WriteByte('\n')
				i++
				continue
			}
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

func runMemoryPut(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl memory put", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	scope := fs.String("scope", "project", "project | role | global")
	scopeID := fs.String("scope-id", "", "Optional scope identifier")
	key := fs.String("key", "", "Memory key")
	content := fs.String("content", "", "Memory content")
	sourceMsgID := fs.String("source-msg", "", "Source Feishu message ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/memory/put", map[string]any{
		"scope":         *scope,
		"scope_id":      *scopeID,
		"key":           *key,
		"content":       *content,
		"source_msg_id": *sourceMsgID,
	}, stdout)
}

func runMemoryGet(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl memory get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	scope := fs.String("scope", "", "project | role | global")
	scopeID := fs.String("scope-id", "", "Optional scope identifier")
	key := fs.String("key", "", "Optional memory key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	q := url.Values{}
	if strings.TrimSpace(*scope) != "" {
		q.Set("scope", strings.TrimSpace(*scope))
	}
	if strings.TrimSpace(*scopeID) != "" {
		q.Set("scope_id", strings.TrimSpace(*scopeID))
	}
	if strings.TrimSpace(*key) != "" {
		q.Set("key", strings.TrimSpace(*key))
	}
	path := "/api/team/v1/memory/list"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, path, nil, stdout)
}

func runMemoryRevoke(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl memory revoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	id := fs.String("id", "", "Memory ID")
	scope := fs.String("scope", "project", "project | role | global")
	scopeID := fs.String("scope-id", "", "Optional scope identifier")
	key := fs.String("key", "", "Memory key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/memory/revoke", map[string]any{
		"id":       *id,
		"scope":    *scope,
		"scope_id": *scopeID,
		"key":      *key,
	}, stdout)
}

func callToolJSON(ctx context.Context, method, baseURL, token, path string, body any, stdout io.Writer) error {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	token = strings.TrimSpace(token)
	if baseURL == "" {
		return fmt.Errorf("TEAMCTL_URL or --url is required")
	}
	if token == "" {
		return fmt.Errorf("TEAMCTL_TOKEN or --token is required")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	applyTeamctlNodeHeaders(ctx, req)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(r *http.Request) (*url.URL, error) {
		if r != nil && netutil.IsLoopbackHost(r.URL.Hostname()) {
			return nil, nil
		}
		return http.ProxyFromEnvironment(r)
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{Timeout: 15 * time.Second, Transport: transport}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(string(respBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("team tool API HTTP %d: %s", resp.StatusCode, trimmed)
	}
	if trimmed != "" {
		_, _ = fmt.Fprintln(stdout, trimmed)
	}
	return nil
}

func readOptionalStdinText(stdin io.Reader) string {
	if stdin == nil {
		return ""
	}
	if f, ok := stdin.(*os.File); ok {
		info, err := f.Stat()
		if err != nil || (info.Mode()&os.ModeCharDevice) != 0 {
			return ""
		}
	}
	data, err := io.ReadAll(io.LimitReader(stdin, 256*1024))
	if err != nil {
		return ""
	}
	return execlaunch.DecodeConsoleOutput(data)
}

func readTokenFromFileEnv(env []string) string {
	path := strings.TrimSpace(lookupTeamCTLEnv(env, "TEAMCTL_TOKEN_FILE"))
	if path == "" {
		path = strings.TrimSpace(lookupTeamCTLEnv(env, "TEAMCTL_AUTH_FILE"))
	}
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func lookupTeamCTLEnv(env []string, key string) string {
	if runtime.GOOS == "windows" {
		return envutil.LookupFoldOrEmpty(env, key)
	}
	return envutil.LookupOrEmpty(env, key)
}

func teamctlUsage() string {
	return `Usage:
` + raftTeamctlUsageLines() + `
  teamctl delegate --to <role_id> --title <title> [--desc <desc>] [--reason <why>] [--parent <task_id>] [--base-ref <branch|commit|#N>] [--thread-root <msg_id>]
  teamctl artifact publish --kind report|doc|file|patch --title <title> [--summary <text>] [--path <path>] [--url-ref <url>] [--doc-token <tok>] [--task <id>] [--notify] [--pin-tab]
  teamctl decision ask [--task <id>] [--from <esc_id>] [--kind decision|external_commit] [--context <text>|--context-file <path>] [--preview <text>|--preview-file <path>] --question <text> [--option <choice>...]
  teamctl decision resolve --id <esc_id> --decision <text>
  teamctl commit request [--task <id>] --question <text> --preview <text> [--preview-file <path>] [--option <choice>...]
  teamctl memory put --scope project|role|global [--scope-id <id>] --key <key> --content <text> [--source-msg <id>]
  teamctl memory get [--scope ...] [--scope-id ...] [--key ...]
  teamctl memory revoke [--id <mem_id>] [--scope ...] [--scope-id ...] [--key ...]
  teamctl exchange put|get|ls|rm|pin|stats ...
  teamctl workspace enable-git [--path <dir>]
  teamctl git sync [--repo <path>]
  teamctl git push [--branch <name>] [--repo <path>]
  teamctl handbook get|presets|set ...
  Note: teamctl msg send supports --text <text> | --body <text> | --body-file <utf8-path>
`
}

// resolveCLITextBody resolves text from --text/--body, --body-file (BOM-stripped UTF-8), or optional stdin.
func resolveCLITextBody(textFlag, bodyAlias, bodyFileFlag string, stdin io.Reader, allowStdin bool) (string, error) {
	msgText := firstNonEmptyTrimmed(textFlag, bodyAlias)
	if strings.TrimSpace(bodyFileFlag) != "" {
		if strings.TrimSpace(msgText) != "" {
			return "", fmt.Errorf("use either --text/--body or --body-file, not both")
		}
		resolvedBodyPath := resolveCLIMediaPath(bodyFileFlag)
		rawBody, err := os.ReadFile(resolvedBodyPath)
		if err != nil {
			return "", fmt.Errorf("read --body-file %s: %w", resolvedBodyPath, err)
		}
		return strings.TrimPrefix(execlaunch.DecodeConsoleOutput(rawBody), "\ufeff"), nil
	}
	if textFlag != "" {
		msgText = textFlag
	} else if bodyAlias != "" {
		msgText = bodyAlias
	}
	if strings.TrimSpace(msgText) == "" && allowStdin {
		msgText = readOptionalStdinText(stdin)
	}
	return msgText, nil
}

// resolveAndUploadCLIMedia normalizes a local media path and uploads it to Exchange when running on a remote node.
func resolveAndUploadCLIMedia(ctx context.Context, baseURL, token, rawPath, label string) (string, error) {
	resolved := resolveCLIMediaPath(rawPath)
	if resolved != "" && !strings.HasPrefix(resolved, "exchange://") && isRemoteTeamctlContext(ctx) {
		uri, err := uploadLocalFileForTeamctl(ctx, baseURL, token, resolved, "handoff")
		if err != nil {
			return "", fmt.Errorf("upload %s to exchange: %w", label, err)
		}
		return uri, nil
	}
	return resolved, nil
}
