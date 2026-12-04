package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func registerWaveCToolRoutes(mux *http.ServeMux, withCaller func(func(http.ResponseWriter, *http.Request, callerContext)) http.HandlerFunc, coord *Coordinator) {
	mux.HandleFunc("POST /api/team/v1/msg/react", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleMsgReact(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/unassign", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskUnassign(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/delete", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskDelete(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/task/history", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskHistory(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/convert", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskConvert(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/receipt", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskReceipt(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/reminder/schedule", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleReminderSchedule(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/reminder/list", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleReminderList(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/reminder/snooze", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleReminderSnooze(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/reminder/update", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleReminderUpdate(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/reminder/cancel", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleReminderCancel(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/reminder/log", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleReminderLog(w, r, coord, caller)
	}))
}

func handleMsgReact(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		Msg       string `json:"msg"`
		MessageID string `json:"message_id"`
		Emoji     string `json:"emoji"`
		Remove    bool   `json:"remove"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ref := firstNonEmptyTrimmed(req.Msg, req.MessageID)
	emoji := NormalizeReactionEmoji(req.Emoji)
	if ref == "" || emoji == "" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "msg and emoji are required")
		return
	}
	var msgID, shortID, feishuMsgID string
	msg, err := coord.store.GetMessageByRef(r.Context(), caller.Project.ID, ref)
	if err != nil {
		if errors.Is(err, ErrNotFound) && strings.HasPrefix(ref, "om_") {
			feishuMsgID = ref
		} else {
			writeTaskMutationErr(w, err)
			return
		}
	} else {
		msgID = msg.ID
		shortID = msg.ShortID
		feishuMsgID = strings.TrimSpace(msg.FeishuMsgID)
	}
	synced, reactErr := coord.ReactToMessage(r.Context(), caller.Role.GatewayID, caller.Project.ChatID, feishuMsgID, emoji, req.Remove)
	if reactErr != nil {
		writeJSONError(w, http.StatusBadGateway, "reaction_failed", reactErr.Error())
		return
	}
	writeJSONOK(w, map[string]any{
		"ok":          true,
		"messageId":   msgID,
		"shortId":     shortID,
		"feishuMsgId": feishuMsgID,
		"emojiType":   emoji,
		"removed":     req.Remove,
		"synced":      synced,
	})
}

func handleTaskUnassign(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		Task   string `json:"task"`
		TaskID string `json:"task_id"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	taskRef := firstNonEmptyTrimmed(req.Task, req.TaskID)
	updated, canceledDecisions, err := coord.store.unassignTaskWithCanceledDecisions(r.Context(), caller.Project.ID, taskRef, caller.Role.ID, caller.Role.IsLeader)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	_ = coord.StopTaskRunsForOtherRoles(r.Context(), caller.Project.ID, updated.ID, "", caller.Auth.RunID, "task_unassigned")
	enqueueCanceledDecisionCardPatches(r.Context(), coord.store, coord.outbox, caller.Project.ChatID, caller.Role.GatewayID, canceledDecisions)
	workroomTarget := fmt.Sprintf("#group:#%d", updated.TaskNumber)
	_, _, _ = coord.store.AppendMessage(r.Context(), TeamMessage{
		ProjectID: caller.Project.ID, Target: workroomTarget,
		SenderType: "system", SenderID: caller.Role.ID, SenderName: caller.Role.Name,
		Kind: "system", Body: fmt.Sprintf("`%s` 取消了任务 #%d 的负责人指派（恢复待领状态）", caller.Role.ID, updated.TaskNumber), TaskID: updated.ID,
	})
	unseen := collectAttachUnseen(r.Context(), coord.store, coord.ledger, caller, workroomTarget, true)
	enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, updated)
	resp := map[string]any{"ok": true, "task": updated, "target": workroomTarget}
	if unseen != nil {
		resp["freshness"] = unseen
	}
	writeJSONOK(w, resp)
}

func handleTaskDelete(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		Task   string `json:"task"`
		TaskID string `json:"task_id"`
		Reason string `json:"reason"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	taskRef := firstNonEmptyTrimmed(req.Task, req.TaskID)
	updated, canceledDecisions, err := coord.store.deleteTaskWithCanceledDecisions(r.Context(), caller.Project.ID, taskRef, caller.Role.ID, req.Reason, caller.Role.IsLeader)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	enqueueCanceledDecisionCardPatches(r.Context(), coord.store, coord.outbox, caller.Project.ChatID, caller.Role.GatewayID, canceledDecisions)
	_ = coord.StopTaskRuns(r.Context(), caller.Project.ID, updated.ID, caller.Auth.RunID, "task_canceled")
	coord.NotifyStatusCard(caller.Project.ID, true)
	workroomTarget := fmt.Sprintf("#group:#%d", updated.TaskNumber)
	_, _, _ = coord.store.AppendMessage(r.Context(), TeamMessage{
		ProjectID: caller.Project.ID, Target: workroomTarget,
		SenderType: "system", SenderID: caller.Role.ID, SenderName: caller.Role.Name,
		Kind: "system", Body: fmt.Sprintf("`%s` 撤消了任务 #%d（%s）", caller.Role.ID, updated.TaskNumber, updated.ResultSummary), TaskID: updated.ID,
	})
	enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, updated)
	writeJSONOK(w, map[string]any{"ok": true, "task": updated, "target": workroomTarget})
}

func handleTaskHistory(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	q := r.URL.Query()
	taskRef := firstNonEmptyTrimmed(q.Get("task"), q.Get("task_id"))
	if taskRef == "" && caller.Task != nil {
		taskRef = caller.Task.ID
	}
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	report, err := coord.store.GetTaskHistory(r.Context(), caller.Project.ID, taskRef, limit)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	writeJSONOK(w, map[string]any{
		"ok":        true,
		"task":      report.Task,
		"messages":  report.Messages,
		"artifacts": report.Artifacts,
		"runs":      report.Runs,
	})
}

func handleTaskConvert(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		Msg         string `json:"msg"`
		MessageID   string `json:"message_id"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Assignee    string `json:"assignee_role_id"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	msgRef := firstNonEmptyTrimmed(req.Msg, req.MessageID)
	if msgRef == "" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "msg reference is required")
		return
	}
	task, inbox, srcMsg, err := coord.store.ConvertMessageToTask(r.Context(), caller.Project.ID, msgRef, req.Title, req.Description, req.Assignee, caller.Role.ID)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	workroomTarget := fmt.Sprintf("#group:#%d", task.TaskNumber)
	_, _, _ = coord.store.AppendMessage(r.Context(), TeamMessage{
		ProjectID: caller.Project.ID, Target: workroomTarget,
		SenderType: "system", SenderID: caller.Role.ID, SenderName: caller.Role.Name,
		Kind: "system", Body: fmt.Sprintf("`%s` 由消息 %s 创建了任务 #%d：%s", caller.Role.ID, firstNonEmpty(srcMsg.ShortID, srcMsg.ID), task.TaskNumber, task.Title), TaskID: task.ID,
	})
	enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, task)
	if inbox != nil {
		coord.Wake()
	}
	resp := map[string]any{"ok": true, "task": task, "sourceMsg": srcMsg.ID, "target": workroomTarget}
	if inbox != nil {
		resp["inboxId"] = inbox.ID
	}
	writeJSONOK(w, resp)
}

func handleTaskReceipt(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		Task      string `json:"task"`
		TaskID    string `json:"task_id"`
		Surface   string `json:"surface"`
		Proof     string `json:"proof"`
		Proven    string `json:"proven"`
		NotProven string `json:"not_proven"`
		Title     string `json:"title"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	surface := strings.TrimSpace(req.Surface)
	proof := strings.TrimSpace(req.Proof)
	if surface == "" || proof == "" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "surface and proof are required")
		return
	}
	taskRef := firstNonEmptyTrimmed(req.Task, req.TaskID)
	if taskRef == "" && caller.Task != nil {
		taskRef = caller.Task.ID
	}
	t, err := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, taskRef)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = fmt.Sprintf("工作回执：#%d %s", t.TaskNumber, t.Title)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**\n", title)
	fmt.Fprintf(&b, "- **验收面 (Surface)**: %s\n", surface)
	fmt.Fprintf(&b, "- **实测证明 (Proof)**: %s\n", proof)
	if s := strings.TrimSpace(req.Proven); s != "" {
		fmt.Fprintf(&b, "- **已证明**: %s\n", s)
	}
	if s := strings.TrimSpace(req.NotProven); s != "" {
		fmt.Fprintf(&b, "- **未覆盖/待确认**: %s\n", s)
	}
	receiptText := strings.TrimSpace(b.String())

	art, err := coord.store.PublishArtifact(r.Context(), Artifact{
		ProjectID:    caller.Project.ID,
		TaskID:       t.ID,
		AuthorRoleID: caller.Role.ID,
		Kind:         ArtifactReport,
		Title:        title,
		Summary:      receiptText,
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "receipt_artifact_failed", err.Error())
		return
	}
	workroomTarget := fmt.Sprintf("#group:#%d", t.TaskNumber)
	enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, t)
	coord.postGuardTeamNotice(r.Context(), caller.Project.ID, caller.Role.ID, t.ID, workroomTarget, receiptText)
	writeJSONOK(w, map[string]any{
		"ok":       true,
		"task":     t,
		"target":   workroomTarget,
		"artifact": art,
	})
}

func handleReminderSchedule(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	if coord.reminders == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "unavailable", "reminder store is not configured")
		return
	}
	var req struct {
		In      string `json:"in"`
		At      string `json:"at"`
		Repeat  string `json:"repeat"`
		Target  string `json:"target"`
		Task    string `json:"task"`
		Message string `json:"message"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var inDur, repeatDur time.Duration
	var atTime time.Time
	var err error
	if strings.TrimSpace(req.At) != "" {
		atTime, err = time.Parse(time.RFC3339, strings.TrimSpace(req.At))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid RFC3339 --at timestamp: "+err.Error())
			return
		}
	}
	if strings.TrimSpace(req.In) != "" {
		inDur, err = ParseReminderDuration(req.In)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	if strings.TrimSpace(req.Repeat) != "" {
		repeatDur, err = ParseReminderDuration(req.Repeat)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	taskID := ""
	target := strings.TrimSpace(req.Target)
	taskRef := strings.TrimSpace(req.Task)
	if taskRef != "" {
		if t, tErr := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, taskRef); tErr == nil {
			taskID = t.ID
			if target == "" {
				target = fmt.Sprintf("#group:#%d", t.TaskNumber)
			}
		}
	} else if strings.HasPrefix(target, "#group:#") {
		if t, tErr := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, target); tErr == nil {
			taskID = t.ID
		}
	} else if caller.Task != nil && target == "" {
		taskID = caller.Task.ID
		target = fmt.Sprintf("#group:#%d", caller.Task.TaskNumber)
	}

	rem, err := coord.reminders.Schedule(ReminderScheduleRequest{
		ProjectID:   caller.Project.ID,
		RoleID:      caller.Role.ID,
		Target:      target,
		TaskID:      taskID,
		Message:     req.Message,
		In:          inDur,
		At:          atTime,
		RepeatEvery: repeatDur,
	})
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	writeJSONOK(w, map[string]any{"ok": true, "reminder": rem})
}

func handleReminderList(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	if coord.reminders == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "unavailable", "reminder store is not configured")
		return
	}
	q := r.URL.Query()
	includeAll := q.Get("all") == "1" || strings.EqualFold(q.Get("all"), "true")
	roleFilter := caller.Role.ID
	if caller.Role.IsLeader && (q.Get("team") == "1" || strings.EqualFold(q.Get("team"), "true")) {
		roleFilter = ""
	}
	rems := coord.reminders.List(caller.Project.ID, roleFilter, includeAll)
	writeJSONOK(w, map[string]any{"ok": true, "reminders": rems})
}

func handleReminderSnooze(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	if coord.reminders == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "unavailable", "reminder store is not configured")
		return
	}
	var req struct {
		ID string `json:"id"`
		In string `json:"in"`
		At string `json:"at"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var by time.Duration
	var until time.Time
	var err error
	if strings.TrimSpace(req.At) != "" {
		until, err = time.Parse(time.RFC3339, strings.TrimSpace(req.At))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid RFC3339 --at timestamp: "+err.Error())
			return
		}
	}
	if strings.TrimSpace(req.In) != "" {
		by, err = ParseReminderDuration(req.In)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	rem, err := coord.reminders.Snooze(req.ID, caller.Project.ID, caller.Role.ID, caller.Role.IsLeader, by, until)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	writeJSONOK(w, map[string]any{"ok": true, "reminder": rem})
}

func handleReminderUpdate(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	if coord.reminders == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "unavailable", "reminder store is not configured")
		return
	}
	var req struct {
		ID      string  `json:"id"`
		Message *string `json:"message"`
		Target  *string `json:"target"`
		In      *string `json:"in"`
		At      *string `json:"at"`
		Repeat  *string `json:"repeat"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	upd := ReminderUpdateRequest{
		Message: req.Message,
		Target:  req.Target,
	}
	if req.Target != nil {
		reTaskID := ""
		if strings.HasPrefix(strings.TrimSpace(*req.Target), "#group:#") {
			if t, tErr := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, strings.TrimSpace(*req.Target)); tErr == nil {
				reTaskID = t.ID
			}
		}
		upd.TaskID = &reTaskID
	}
	if req.In != nil && strings.TrimSpace(*req.In) != "" {
		d, err := ParseReminderDuration(*req.In)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		upd.In = &d
	}
	if req.At != nil && strings.TrimSpace(*req.At) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(*req.At))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		upd.At = &t
	}
	if req.Repeat != nil {
		trimmed := strings.TrimSpace(*req.Repeat)
		if trimmed == "" || trimmed == "0" || trimmed == "none" {
			var zero time.Duration
			upd.RepeatEvery = &zero
		} else {
			d, err := ParseReminderDuration(trimmed)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
			upd.RepeatEvery = &d
		}
	}
	rem, err := coord.reminders.Update(req.ID, caller.Project.ID, caller.Role.ID, caller.Role.IsLeader, upd)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	writeJSONOK(w, map[string]any{"ok": true, "reminder": rem})
}

func handleReminderCancel(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	if coord.reminders == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "unavailable", "reminder store is not configured")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	rem, err := coord.reminders.Cancel(req.ID, caller.Project.ID, caller.Role.ID, caller.Role.IsLeader)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	writeJSONOK(w, map[string]any{"ok": true, "reminder": rem})
}

func handleReminderLog(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	if coord.reminders == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "unavailable", "reminder store is not configured")
		return
	}
	q := r.URL.Query()
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	entries := coord.reminders.GetLog(caller.Project.ID, strings.TrimSpace(q.Get("id")), limit)
	writeJSONOK(w, map[string]any{"ok": true, "logs": entries})
}

func filterMentionUnreadSummaries(ctx context.Context, store *Store, projectID string, callerRole Role, summaries []UnreadTargetSummary) ([]UnreadTargetSummary, error) {
	if store == nil || len(summaries) == 0 {
		return nil, nil
	}
	roles, err := store.ListRoles(ctx)
	if err != nil {
		return nil, err
	}
	filtered := make([]UnreadTargetSummary, 0, len(summaries))
	for _, s := range summaries {
		cursor, err := store.GetReadCursor(ctx, projectID, callerRole.ID, s.Target)
		if err != nil {
			return nil, err
		}
		msgs, err := store.ListMessages(ctx, ListMessagesQuery{
			ProjectID: projectID,
			Target:    s.Target,
			AfterSeq:  cursor.LastReadSeq,
			Limit:     200,
		})
		if err != nil {
			return nil, err
		}
		var matchCount, chatCount, sysCount int
		var latestSeq int64
		var latestShortID string
		for _, m := range msgs {
			if m.SenderType == "agent" && m.SenderID == callerRole.ID {
				continue
			}
			if !slices.Contains(MentionedRoleIDs(m.Body, roles), callerRole.ID) {
				continue
			}
			matchCount++
			if m.Kind == "system" {
				sysCount++
			} else {
				chatCount++
			}
			if m.Seq > latestSeq {
				latestSeq = m.Seq
				latestShortID = m.ShortID
			}
		}
		if matchCount == 0 {
			continue
		}
		item := s
		item.UnreadCount = matchCount
		item.ChatCount = chatCount
		item.SystemCount = sysCount
		item.LatestSeq = latestSeq
		item.LatestShortID = latestShortID
		filtered = append(filtered, item)
	}
	return filtered, nil
}

const (
	feishuMaxUploadImageBytes int64 = 10 << 20
	feishuMaxUploadFileBytes  int64 = 30 << 20
)

type teamMediaSendItem struct {
	Kind      OutboxMsgKind
	Path      string
	Name      string
	SizeBytes int64
}

func validateFeishuMediaLimits(media []teamMediaSendItem) error {
	for _, m := range media {
		switch m.Kind {
		case OutboxKindImage:
			if m.SizeBytes > feishuMaxUploadImageBytes {
				return fmt.Errorf("image %q is %.1f MiB, exceeding Feishu's 10 MiB image upload limit; resize or compress before sending", m.Name, float64(m.SizeBytes)/(1024*1024))
			}
		case OutboxKindFile:
			if m.SizeBytes > feishuMaxUploadFileBytes {
				return fmt.Errorf("file %q is %.1f MiB, exceeding Feishu's 30 MiB file upload limit (code 234006); split/compress or ship a smaller/framework-dependent package instead", m.Name, float64(m.SizeBytes)/(1024*1024))
			}
		}
	}
	return nil
}

func validateSingleMediaFile(ctx context.Context, coord *Coordinator, kind OutboxMsgKind, mediaType, rawPath string) (teamMediaSendItem, map[string]any, string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if strings.HasPrefix(trimmed, "exchange://") {
		if coord == nil || coord.getExchangeBackend() == nil {
			return teamMediaSendItem{}, nil, "", fmt.Errorf("%s exchange object unavailable: %s", mediaType, trimmed)
		}
		objID := parseExchangeIDArg(trimmed)
		rc, meta, err := coord.getExchangeBackend().OpenStream(ctx, objID)
		if err != nil {
			return teamMediaSendItem{}, nil, "", fmt.Errorf("%s exchange object invalid: %w", mediaType, err)
		}
		_ = rc.Close()
		var sizeBytes int64
		if meta != nil {
			sizeBytes = meta.SizeBytes
			if sizeBytes <= 0 {
				return teamMediaSendItem{}, nil, "", fmt.Errorf("%s file is empty: %s", mediaType, trimmed)
			}
		}
		name := objID
		if meta != nil && strings.TrimSpace(meta.Filename) != "" {
			name = strings.TrimSpace(meta.Filename)
		}
		label := "[文件] " + name
		if mediaType == "image" {
			label = "[图片] " + name
		}
		att := map[string]any{
			"type":      mediaType,
			"name":      name,
			"fileName":  name,
			"path":      trimmed,
			"localPath": trimmed,
		}
		return teamMediaSendItem{Kind: kind, Path: trimmed, Name: name, SizeBytes: sizeBytes}, att, label, nil
	}
	clean := filepath.Clean(trimmed)
	info, err := os.Stat(clean)
	if err != nil {
		return teamMediaSendItem{}, nil, "", fmt.Errorf("%s path invalid: %w", mediaType, err)
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return teamMediaSendItem{}, nil, "", fmt.Errorf("%s path is not a regular file: %s", mediaType, clean)
	}
	if info.Size() <= 0 {
		return teamMediaSendItem{}, nil, "", fmt.Errorf("%s file is empty: %s", mediaType, clean)
	}
	name := filepath.Base(clean)
	label := "[文件] " + name
	if mediaType == "image" {
		label = "[图片] " + name
	}
	att := map[string]any{
		"type":      mediaType,
		"name":      name,
		"fileName":  name,
		"path":      clean,
		"localPath": clean,
	}
	return teamMediaSendItem{Kind: kind, Path: clean, Name: name, SizeBytes: info.Size()}, att, label, nil
}

func validateTeamMediaAttachments(ctx context.Context, coord *Coordinator, filePath, imagePath string) (string, []teamMediaSendItem, string, error) {
	var media []teamMediaSendItem
	var atts []map[string]any
	var labels []string
	if strings.TrimSpace(imagePath) != "" {
		item, att, label, err := validateSingleMediaFile(ctx, coord, OutboxKindImage, "image", imagePath)
		if err != nil {
			return "", nil, "", err
		}
		media = append(media, item)
		atts = append(atts, att)
		labels = append(labels, label)
	}
	if strings.TrimSpace(filePath) != "" {
		item, att, label, err := validateSingleMediaFile(ctx, coord, OutboxKindFile, "file", filePath)
		if err != nil {
			return "", nil, "", err
		}
		media = append(media, item)
		atts = append(atts, att)
		labels = append(labels, label)
	}
	if len(atts) == 0 {
		return "[]", nil, "", nil
	}
	raw, _ := json.Marshal(atts)
	return string(raw), media, strings.Join(labels, ", "), nil
}

func enqueueTeamOutboxAttachments(
	ctx context.Context,
	store *Store,
	caller callerContext,
	ref TargetRef,
	threadID, taskID, teamMsgID string,
	attachTeamMsgIDToFirst bool,
	media []teamMediaSendItem,
) ([]string, error) {
	var ids []string
	trimmedThread := strings.TrimSpace(threadID)
	for idx, m := range media {
		payload := map[string]any{
			"localPath": m.Path,
			"path":      m.Path,
			"roleId":    caller.Role.ID,
			"taskId":    taskID,
			"target":    ref.Canonical,
		}
		if attachTeamMsgIDToFirst && idx == 0 && strings.TrimSpace(teamMsgID) != "" {
			payload["teamMsgId"] = teamMsgID
		}
		payloadBytes, _ := json.Marshal(payload)
		item, err := store.EnqueueOutbox(ctx, OutboxItem{
			GatewayID:   caller.Role.GatewayID,
			ChatID:      caller.Project.ChatID,
			ThreadID:    trimmedThread,
			MsgKind:     m.Kind,
			PayloadJSON: string(payloadBytes),
		})
		if err != nil {
			return nil, err
		}
		ids = append(ids, item.ID)
	}
	return ids, nil
}
