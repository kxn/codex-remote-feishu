package team

import (
	"context"
	"flag"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func dispatchRaftCLI(ctx context.Context, group, action string, args []string, baseURL, token string, stdin io.Reader, stdout, stderr io.Writer) (bool, error) {
	switch {
	case group == "inbox" && (action == "check" || action == ""):
		return true, runInboxCheck(ctx, args, baseURL, token, stdout, stderr)
	case group == "msg" && action == "read":
		return true, runMsgRead(ctx, args, baseURL, token, "", stdout, stderr)
	case group == "msg" && action == "search":
		return true, runMsgSearch(ctx, args, baseURL, token, stdout, stderr)
	case group == "channel" && action == "members":
		return true, runChannelMembers(ctx, args, baseURL, token, stdout, stderr)
	case group == "channel" && action == "invite":
		return true, runChannelInvite(ctx, args, baseURL, token, stdout, stderr)
	case (group == "thread" || group == "task") && (action == "follow" || action == "unfollow"):
		return true, runTargetFollow(ctx, group, action == "follow", args, baseURL, token, stdout, stderr)
	case group == "task" && action == "list":
		return true, runTaskList(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "view":
		return true, runTaskView(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "create":
		return true, runTaskCreate(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "claim":
		return true, runTaskClaim(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "unclaim":
		return true, runTaskUnclaim(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "assign":
		return true, runTaskAssign(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "amend":
		return true, runTaskAmend(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "reply":
		return true, runTaskReply(ctx, args, baseURL, token, stdin, stdout, stderr)
	case group == "task" && action == "read":
		return true, runTaskRead(ctx, args, baseURL, token, stdout, stderr)
	case group == "manual":
		return true, runManualCLI(ctx, action, args, baseURL, token, stdout, stderr)
	default:
		return false, nil
	}
}

func runInboxCheck(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl inbox check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	view := fs.String("view", "all", "all | mentions")
	if err := fs.Parse(args); err != nil {
		return err
	}
	u := "/api/team/v1/inbox/check"
	if v := strings.TrimSpace(*view); v != "" && strings.ToLower(v) != "all" {
		u += "?view=" + url.QueryEscape(v)
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, u, nil, stdout)
}

func runMsgRead(ctx context.Context, args []string, baseURL, token, forcedTask string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl msg read", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	target := fs.String("target", "#group", "Target (#group | #group:<short> | #group:#<N>)")
	taskRef := fs.String("task", forcedTask, "Task number or ID")
	unread := fs.Bool("unread", false, "Only show unread messages")
	around := fs.String("around", "", "Short message ID to center window around")
	limit := fs.Int("limit", 20, "Max messages")
	maxBytes := fs.Int("max-bytes", DefaultMsgReadMaxBytes, "Max total envelope bytes (0 disables truncation)")
	allKinds := fs.Bool("all", true, "Include system messages")
	full := fs.Bool("full", false, "Include full raw message objects in addition to envelopes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	q := url.Values{}
	if strings.TrimSpace(*taskRef) != "" {
		q.Set("task", strings.TrimSpace(*taskRef))
	} else {
		q.Set("target", strings.TrimSpace(*target))
	}
	if *unread {
		q.Set("unread", "1")
	}
	if strings.TrimSpace(*around) != "" {
		q.Set("around", strings.TrimSpace(*around))
	}
	q.Set("limit", strconv.Itoa(*limit))
	if *full {
		q.Set("max_bytes", "0")
	} else {
		q.Set("compact", "1")
		if *maxBytes >= 0 {
			q.Set("max_bytes", strconv.Itoa(*maxBytes))
		}
	}
	if *allKinds {
		q.Set("include_system", "1")
	} else {
		q.Set("include_system", "0")
	}
	endpoint := "/api/team/v1/msg/read"
	if strings.TrimSpace(*taskRef) != "" {
		endpoint = "/api/team/v1/task/read"
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, endpoint+"?"+q.Encode(), nil, stdout)
}

func runMsgSearch(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl msg search", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	queryText := fs.String("query", "", "Search keywords")
	qAlias := fs.String("q", "", "Search keywords")
	target := fs.String("target", "", "Optional target scope")
	limit := fs.Int("limit", 20, "Max results")
	full := fs.Bool("full", false, "Include full raw message objects in addition to envelopes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	kw := strings.TrimSpace(*queryText)
	if kw == "" {
		kw = strings.TrimSpace(*qAlias)
	}
	if kw == "" && fs.NArg() > 0 {
		kw = strings.Join(fs.Args(), " ")
	}
	q := url.Values{}
	q.Set("q", kw)
	if strings.TrimSpace(*target) != "" {
		q.Set("target", strings.TrimSpace(*target))
	}
	q.Set("limit", strconv.Itoa(*limit))
	if !*full {
		q.Set("compact", "1")
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, "/api/team/v1/msg/search?"+q.Encode(), nil, stdout)
}

func runChannelMembers(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl channel members", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, "/api/team/v1/channel/members", nil, stdout)
}

func runChannelInvite(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl channel invite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	var roleFlags stringListFlag
	fs.Var(&roleFlags, "role", "Role name or ID to invite (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	roles := append([]string(nil), roleFlags...)
	for _, arg := range fs.Args() {
		if t := strings.TrimSpace(arg); t != "" {
			roles = append(roles, t)
		}
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/channel/invite", map[string]any{
		"roles": roles,
	}, stdout)
}

func runTargetFollow(ctx context.Context, group string, follow bool, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl "+group, flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	target := fs.String("target", "", "Target ref")
	taskRef := fs.String("task", "", "Task number or ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := "/api/team/v1/target/unfollow"
	if follow {
		path = "/api/team/v1/target/follow"
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, path, map[string]any{
		"target": *target,
		"task":   *taskRef,
	}, stdout)
}

func runTaskList(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	status := fs.String("status", "", "Filter by task status")
	owner := fs.String("owner", "", "Filter by owner role ID")
	mine := fs.Bool("mine", false, "Only my tasks")
	if err := fs.Parse(args); err != nil {
		return err
	}
	q := url.Values{}
	if strings.TrimSpace(*status) != "" {
		q.Set("status", strings.TrimSpace(*status))
	}
	if strings.TrimSpace(*owner) != "" {
		q.Set("owner", strings.TrimSpace(*owner))
	}
	if *mine {
		q.Set("mine", "1")
	}
	path := "/api/team/v1/task/list"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, path, nil, stdout)
}

func runTaskView(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task view", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	idAlias := fs.String("id", "", "Task ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ref := strings.TrimSpace(*taskRef)
	if ref == "" {
		ref = strings.TrimSpace(*idAlias)
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, "/api/team/v1/task/view?task="+url.QueryEscape(ref), nil, stdout)
}

func runTaskCreate(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	title := fs.String("title", "", "Task title")
	desc := fs.String("desc", "", "Task description")
	to := fs.String("to", "", "Optional assignee role ID")
	assigneeAlias := fs.String("assignee", "", "Alias for --to")
	reason := fs.String("reason", "", "Reason for assignment")
	parent := fs.String("parent", "", "Parent task ID")
	baseRef := fs.String("base-ref", "", "Base git branch, commit, or #N task branch")
	source := fs.String("source", "", "Source Feishu/short message ID")
	threadRoot := fs.String("thread-root", "", "Feishu thread root message ID")
	sendDraft := fs.String("send-draft", "", "Commit held draft ID")
	discardDraft := fs.String("discard-draft", "", "Discard held draft ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	owner := strings.TrimSpace(*to)
	if owner == "" {
		owner = strings.TrimSpace(*assigneeAlias)
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/create", map[string]any{
		"title":              *title,
		"description":        *desc,
		"to_role_id":         owner,
		"reason":             *reason,
		"parent_task_id":     *parent,
		"base_ref":           *baseRef,
		"source_msg_id":      *source,
		"thread_root_msg_id": *threadRoot,
		"send_draft":         *sendDraft,
		"discard_draft":      *discardDraft,
	}, stdout)
}

func runTaskClaim(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task claim", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	idAlias := fs.String("id", "", "Task ID")
	sendDraft := fs.String("send-draft", "", "Commit held draft ID")
	discardDraft := fs.String("discard-draft", "", "Discard held draft ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ref := firstNonEmptyTrimmed(*taskRef, *idAlias)
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/claim", map[string]any{
		"task":          ref,
		"send_draft":    *sendDraft,
		"discard_draft": *discardDraft,
	}, stdout)
}

func runTaskUnclaim(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task unclaim", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	idAlias := fs.String("id", "", "Task ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/unclaim", map[string]any{
		"task": firstNonEmptyTrimmed(*taskRef, *idAlias),
	}, stdout)
}

func runTaskAssign(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task assign", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	idAlias := fs.String("id", "", "Task ID")
	to := fs.String("to", "", "Target role ID")
	reason := fs.String("reason", "", "What you are waiting on the assignee to do")
	sendDraft := fs.String("send-draft", "", "Commit held draft ID")
	discardDraft := fs.String("discard-draft", "", "Discard held draft ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/assign", map[string]any{
		"task":          firstNonEmptyTrimmed(*taskRef, *idAlias),
		"to_role_id":    *to,
		"reason":        *reason,
		"send_draft":    *sendDraft,
		"discard_draft": *discardDraft,
	}, stdout)
}

func runTaskAmend(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task amend", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	idAlias := fs.String("id", "", "Task ID")
	title := fs.String("title", "", "New task title")
	desc := fs.String("desc", "", "Updated task specification")
	restart := fs.Bool("restart", false, "Force-stop active runs and restart from pending instead of live steer")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/amend", map[string]any{
		"task":        firstNonEmptyTrimmed(*taskRef, *idAlias),
		"title":       *title,
		"description": *desc,
		"restart":     *restart,
	}, stdout)
}

func runTaskReply(ctx context.Context, args []string, baseURL, token string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task reply", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	text := fs.String("text", "", "Message body (reads stdin if omitted)")
	bodyAlias := fs.String("body", "", "Alias for --text")
	bodyFile := fs.String("body-file", "", "Read message body from UTF-8 file (BOM stripped)")
	filePath := fs.String("file", "", "Local file path to upload and send")
	imagePath := fs.String("image", "", "Local image path to upload and send")
	sendDraft := fs.String("send-draft", "", "Commit held draft ID")
	discardDraft := fs.String("discard-draft", "", "Discard held draft ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	allowStdin := strings.TrimSpace(*sendDraft) == "" &&
		strings.TrimSpace(*discardDraft) == "" &&
		strings.TrimSpace(*filePath) == "" &&
		strings.TrimSpace(*imagePath) == ""
	body, err := resolveCLITextBody(*text, *bodyAlias, *bodyFile, stdin, allowStdin)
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
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/reply", map[string]any{
		"task":          *taskRef,
		"text":          body,
		"file":          resolvedFile,
		"image":         resolvedImage,
		"send_draft":    *sendDraft,
		"discard_draft": *discardDraft,
	}, stdout)
}

func runTaskRead(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	return runMsgRead(ctx, args, baseURL, token, "", stdout, stderr)
}

func firstNonEmptyTrimmed(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func raftTeamctlUsageLines() string {
	return `  teamctl inbox check [--view all|mentions]
  teamctl msg send --to #group|#group:<short>|#group:#<N>|dm:<role> [--text <msg> | --body <msg> | --body-file <utf8-path> | stdin] [--card --title <title> [--subtitle <sub>] [--theme final|success|progress|error]] [--mention-owner] [--image <path>] [--file <path>] [--send-draft <id> | --discard-draft <id>]
  teamctl msg read --target <target> [--unread] [--around <shortId>] [--limit N]
  teamctl msg search --query <keywords> [--target <target>]
  teamctl msg react --msg <id|shortId|om_...> --emoji <type> [--remove]
  teamctl channel members
  teamctl channel invite --role <name|id> [--role ...]
  teamctl thread|task follow|unfollow [--target <target> | --task <#N>]
  teamctl task list|view|create|claim|unclaim|assign|unassign|update|amend|delete|reply|read|history|convert|receipt ... (task reply supports --body-file <utf8-path>)
  teamctl reminder schedule|list|snooze|update|cancel|log ...`
}
