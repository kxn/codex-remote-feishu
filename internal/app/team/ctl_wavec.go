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

func dispatchWaveCCLI(ctx context.Context, group, action string, args []string, baseURL, token string, stdin io.Reader, stdout, stderr io.Writer) (bool, error) {
	switch {
	case group == "msg" && action == "react":
		return true, runMsgReact(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "unassign":
		return true, runTaskUnassign(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "delete":
		return true, runTaskDelete(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "history":
		return true, runTaskHistory(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "convert":
		return true, runTaskConvert(ctx, args, baseURL, token, stdout, stderr)
	case group == "task" && action == "receipt":
		return true, runTaskReceipt(ctx, args, baseURL, token, stdin, stdout, stderr)
	case group == "reminder" && action == "schedule":
		return true, runReminderSchedule(ctx, args, baseURL, token, stdin, stdout, stderr)
	case group == "reminder" && (action == "list" || action == ""):
		return true, runReminderList(ctx, args, baseURL, token, stdout, stderr)
	case group == "reminder" && action == "snooze":
		return true, runReminderSnooze(ctx, args, baseURL, token, stdout, stderr)
	case group == "reminder" && action == "update":
		return true, runReminderUpdate(ctx, args, baseURL, token, stdout, stderr)
	case group == "reminder" && action == "cancel":
		return true, runReminderCancel(ctx, args, baseURL, token, stdout, stderr)
	case group == "reminder" && action == "log":
		return true, runReminderLog(ctx, args, baseURL, token, stdout, stderr)
	default:
		return false, nil
	}
}

func runMsgReact(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl msg react", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	msgRef := fs.String("msg", "", "Team message ID, short ID, or Feishu om_* ID")
	msgID := fs.String("message-id", "", "Alias for --msg")
	emoji := fs.String("emoji", "", "Emoji type or alias (LOOKS, THUMBSUP, DONE, eyes, ...)")
	remove := fs.Bool("remove", false, "Remove the reaction instead of adding")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/msg/react", map[string]any{
		"msg":    firstNonEmptyTrimmed(*msgRef, *msgID),
		"emoji":  *emoji,
		"remove": *remove,
	}, stdout)
}

func runTaskUnassign(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task unassign", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	idAlias := fs.String("id", "", "Task ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/unassign", map[string]any{
		"task": firstNonEmptyTrimmed(*taskRef, *idAlias),
	}, stdout)
}

func runTaskDelete(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task delete", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	idAlias := fs.String("id", "", "Task ID")
	reason := fs.String("reason", "", "Reason for deleting/canceling task")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/delete", map[string]any{
		"task":   firstNonEmptyTrimmed(*taskRef, *idAlias),
		"reason": *reason,
	}, stdout)
}

func runTaskHistory(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task history", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	idAlias := fs.String("id", "", "Task ID")
	limit := fs.Int("limit", 50, "Max history entries")
	if err := fs.Parse(args); err != nil {
		return err
	}
	q := url.Values{}
	if ref := firstNonEmptyTrimmed(*taskRef, *idAlias); ref != "" {
		q.Set("task", ref)
	}
	q.Set("limit", strconv.Itoa(*limit))
	return callToolJSON(ctx, http.MethodGet, baseURL, token, "/api/team/v1/task/history?"+q.Encode(), nil, stdout)
}

func runTaskConvert(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task convert", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	msgRef := fs.String("msg", "", "Source message ID, short ID, or om_* ID")
	msgID := fs.String("message-id", "", "Alias for --msg")
	title := fs.String("title", "", "Optional task title")
	desc := fs.String("desc", "", "Optional task description")
	assignee := fs.String("assignee", "", "Optional assignee role ID")
	toRole := fs.String("to", "", "Alias for --assignee")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/convert", map[string]any{
		"msg":              firstNonEmptyTrimmed(*msgRef, *msgID),
		"title":            *title,
		"description":      *desc,
		"assignee_role_id": firstNonEmptyTrimmed(*assignee, *toRole),
	}, stdout)
}

func runTaskReceipt(ctx context.Context, args []string, baseURL, token string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl task receipt", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	taskRef := fs.String("task", "", "Task number (#3) or ID")
	idAlias := fs.String("id", "", "Task ID")
	surface := fs.String("surface", "", "Verified acceptance surface")
	proof := fs.String("proof", "", "Observed verification proof (reads stdin if omitted)")
	proven := fs.String("proven", "", "What this check proves")
	notProven := fs.String("not-proven", "", "What remains unverified")
	title := fs.String("title", "", "Optional receipt title")
	if err := fs.Parse(args); err != nil {
		return err
	}
	proofText := *proof
	if strings.TrimSpace(proofText) == "" {
		proofText = readOptionalStdinText(stdin)
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/task/receipt", map[string]any{
		"task":       firstNonEmptyTrimmed(*taskRef, *idAlias),
		"surface":    *surface,
		"proof":      proofText,
		"proven":     *proven,
		"not_proven": *notProven,
		"title":      *title,
	}, stdout)
}

func runReminderSchedule(ctx context.Context, args []string, baseURL, token string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl reminder schedule", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	in := fs.String("in", "", "Relative duration (e.g. 20m, 2h, 1d)")
	at := fs.String("at", "", "RFC3339 fire timestamp")
	repeat := fs.String("repeat", "", "Optional repeat interval (e.g. 6h)")
	target := fs.String("target", "", "Optional target (#group or #group:#N)")
	taskRef := fs.String("task", "", "Optional task number (#3) or ID")
	msg := fs.String("message", "", "Reminder text (reads stdin if omitted)")
	textAlias := fs.String("text", "", "Alias for --message")
	if err := fs.Parse(args); err != nil {
		return err
	}
	body := firstNonEmptyTrimmed(*msg, *textAlias)
	if body == "" {
		body = strings.TrimSpace(readOptionalStdinText(stdin))
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/reminder/schedule", map[string]any{
		"in":      *in,
		"at":      *at,
		"repeat":  *repeat,
		"target":  *target,
		"task":    *taskRef,
		"message": body,
	}, stdout)
}

func runReminderList(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl reminder list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	all := fs.Bool("all", false, "Include fired/canceled reminders")
	teamAll := fs.Bool("team", false, "List reminders across team (leader only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	q := url.Values{}
	if *all {
		q.Set("all", "1")
	}
	if *teamAll {
		q.Set("team", "1")
	}
	suffix := ""
	if enc := q.Encode(); enc != "" {
		suffix = "?" + enc
	}
	return callToolJSON(ctx, http.MethodGet, baseURL, token, "/api/team/v1/reminder/list"+suffix, nil, stdout)
}

func runReminderSnooze(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl reminder snooze", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	id := fs.String("id", "", "Reminder ID")
	in := fs.String("in", "", "Snooze duration (e.g. 30m)")
	at := fs.String("at", "", "RFC3339 target timestamp")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/reminder/snooze", map[string]any{
		"id": *id,
		"in": *in,
		"at": *at,
	}, stdout)
}

func runReminderUpdate(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl reminder update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	id := fs.String("id", "", "Reminder ID")
	msg := fs.String("message", "", "Updated reminder text")
	target := fs.String("target", "", "Updated target")
	in := fs.String("in", "", "Reschedule relative duration")
	at := fs.String("at", "", "Reschedule RFC3339 time")
	repeat := fs.String("repeat", "", "Updated repeat interval (use 'none' to clear)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	payload := map[string]any{"id": *id}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "message":
			payload["message"] = *msg
		case "target":
			payload["target"] = *target
		case "in":
			payload["in"] = *in
		case "at":
			payload["at"] = *at
		case "repeat":
			payload["repeat"] = *repeat
		}
	})
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/reminder/update", payload, stdout)
}

func runReminderCancel(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl reminder cancel", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	id := fs.String("id", "", "Reminder ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return callToolJSON(ctx, http.MethodPost, baseURL, token, "/api/team/v1/reminder/cancel", map[string]any{
		"id": *id,
	}, stdout)
}

func runReminderLog(ctx context.Context, args []string, baseURL, token string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("teamctl reminder log", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindCommonFlags(fs, &baseURL, &token)
	id := fs.String("id", "", "Optional reminder ID filter")
	limit := fs.Int("limit", 50, "Max log entries")
	if err := fs.Parse(args); err != nil {
		return err
	}
	q := url.Values{}
	if strings.TrimSpace(*id) != "" {
		q.Set("id", strings.TrimSpace(*id))
	}
	q.Set("limit", strconv.Itoa(*limit))
	return callToolJSON(ctx, http.MethodGet, baseURL, token, "/api/team/v1/reminder/log?"+q.Encode(), nil, stdout)
}
