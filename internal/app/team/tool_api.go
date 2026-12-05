package team

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

type callerContext struct {
	Auth    RunAuth
	Role    Role
	Project Project
	Member  ProjectMember
	Task    *Task
}

func NewToolHandler(coord *Coordinator) http.Handler {
	mux := http.NewServeMux()
	withCaller := func(fn func(http.ResponseWriter, *http.Request, callerContext)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if coord == nil || coord.store == nil || coord.tokens == nil {
				writeJSONError(w, http.StatusServiceUnavailable, "unavailable", "team coordinator is not initialized")
				return
			}
			caller, status, code, msg := authenticateCaller(r.Context(), coord, r.Header.Get("Authorization"), r)
			if status != 0 {
				writeJSONError(w, status, code, msg)
				return
			}
			rec := &toolStatusRecorder{ResponseWriter: w, status: http.StatusOK}
			fn(rec, r, caller)
			if rec.status >= 200 && rec.status < 300 && w.Header().Get("X-Team-Activity-Skip") != "1" {
				outbound, mutated := classifyToolActivityPath(r.URL.Path)
				if outbound || mutated {
					coord.RecordRunActivity(caller.Auth.RunID, outbound, mutated)
				} else if classifyToolReadPath(r.URL.Path) {
					coord.RecordReadActivity(caller.Auth.RunID)
				}
			}
		}
	}

	mux.HandleFunc("POST /api/team/v1/msg/send", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleMsgSend(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/delegate", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleDelegate(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/update", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskUpdate(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/artifact/publish", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleArtifactPublish(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/decision/ask", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleDecisionAsk(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/memory/put", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleMemoryPut(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/memory/list", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleMemoryList(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/memory/revoke", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleMemoryRevoke(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/git/info", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleGitInfo(w, r, coord, caller)
	}))
	registerManualRoutes(mux, withCaller)
	registerRaftToolRoutes(mux, withCaller, coord)
	registerWaveCToolRoutes(mux, withCaller, coord)
	registerExchangeToolRoutes(mux, withCaller, coord)
	registerHandbookToolRoutes(mux, withCaller, coord)
	return mux
}

type toolStatusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *toolStatusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func classifyToolActivityPath(path string) (outbound, taskMutated bool) {
	switch path {
	case "/api/team/v1/msg/send",
		"/api/team/v1/msg/react",
		"/api/team/v1/channel/invite",
		"/api/team/v1/task/reply",
		"/api/team/v1/decision/ask",
		"/api/team/v1/artifact/publish",
		"/api/team/v1/reminder/schedule",
		"/api/team/v1/reminder/snooze",
		"/api/team/v1/reminder/update",
		"/api/team/v1/reminder/cancel",
		"/api/team/v1/exchange/put",
		"/api/team/v1/exchange/rm",
		"/api/team/v1/exchange/pin":
		return true, false
	case "/api/team/v1/delegate",
		"/api/team/v1/task/create",
		"/api/team/v1/task/claim",
		"/api/team/v1/task/unclaim",
		"/api/team/v1/task/assign",
		"/api/team/v1/task/unassign",
		"/api/team/v1/task/update",
		"/api/team/v1/task/amend",
		"/api/team/v1/task/delete",
		"/api/team/v1/task/convert",
		"/api/team/v1/task/receipt":
		return true, true
	default:
		return false, false
	}
}

func classifyToolHeldWritePath(path string) bool {
	switch path {
	case "/api/team/v1/msg/send",
		"/api/team/v1/task/reply",
		"/api/team/v1/task/create",
		"/api/team/v1/task/claim",
		"/api/team/v1/task/assign":
		return true
	default:
		return false
	}
}

func classifyToolReadPath(path string) bool {
	switch path {
	case "/api/team/v1/inbox/check",
		"/api/team/v1/msg/read",
		"/api/team/v1/msg/search",
		"/api/team/v1/channel/members",
		"/api/team/v1/target/follow",
		"/api/team/v1/target/unfollow",
		"/api/team/v1/task/list",
		"/api/team/v1/task/view",
		"/api/team/v1/task/read",
		"/api/team/v1/task/history",
		"/api/team/v1/memory/put",
		"/api/team/v1/memory/list",
		"/api/team/v1/memory/revoke",
		"/api/team/v1/manual/search",
		"/api/team/v1/manual/get",
		"/api/team/v1/reminder/list",
		"/api/team/v1/reminder/log",
		"/api/team/v1/exchange/ls",
		"/api/team/v1/exchange/get",
		"/api/team/v1/exchange/stats",
		"/api/team/v1/git/info":
		return true
	default:
		return false
	}
}

func requestHasDiscardDraft(r *http.Request) bool {
	if r == nil || r.Body == nil || r.Method != http.MethodPost || !classifyToolHeldWritePath(r.URL.Path) {
		return false
	}
	origBody := r.Body
	peek, err := io.ReadAll(io.LimitReader(origBody, 256*1024))
	r.Body = struct {
		io.Reader
		io.Closer
	}{
		Reader: io.MultiReader(bytes.NewReader(peek), origBody),
		Closer: origBody,
	}
	if err != nil || len(peek) == 0 {
		return false
	}
	var probe struct {
		DiscardDraft string `json:"discard_draft"`
	}
	if json.Unmarshal(peek, &probe) != nil {
		return false
	}
	return strings.TrimSpace(probe.DiscardDraft) != ""
}

func authenticateCaller(ctx context.Context, coord *Coordinator, authHeader string, r *http.Request) (callerContext, int, string, string) {
	const prefix = "Bearer "
	if len(authHeader) <= len(prefix) || !strings.EqualFold(authHeader[:len(prefix)], prefix) {
		return callerContext{}, http.StatusUnauthorized, "unauthorized", "missing bearer token"
	}
	auth, ok := coord.tokens.Validate(authHeader[len(prefix):])
	if !ok {
		return callerContext{}, http.StatusUnauthorized, "unauthorized", "invalid bearer token"
	}
	if auth.Revoked {
		return callerContext{}, http.StatusConflict, "run_superseded", "run token has been revoked: " + auth.RevokeReason
	}
	run, err := coord.store.GetRun(ctx, auth.RunID)
	if err != nil || (run.Status != RunStarting && run.Status != RunRunning) {
		return callerContext{}, http.StatusConflict, "run_superseded", "run is no longer active"
	}
	project, err := coord.store.GetProject(ctx, auth.ProjectID)
	if err != nil || project.Status != ProjectActive {
		return callerContext{}, http.StatusForbidden, "project_inactive", "project is not active"
	}
	member, err := coord.store.GetProjectMember(ctx, auth.ProjectID, auth.RoleID)
	if err != nil || member.Status != MemberActive {
		return callerContext{}, http.StatusForbidden, "member_inactive", "member is not active in project"
	}
	role, err := coord.store.GetRole(ctx, auth.RoleID)
	if err != nil {
		return callerContext{}, http.StatusForbidden, "role_missing", "role definition not found"
	}
	var taskPtr *Task
	if auth.TaskID != "" {
		urlPath := ""
		if r != nil && r.URL != nil {
			urlPath = r.URL.Path
		}
		task, err := coord.store.GetTask(ctx, auth.TaskID)
		if err != nil || task.SpecVersion != auth.SpecVersion || IsTerminalTaskStatus(task.Status) {
			if err == nil && (classifyToolReadPath(urlPath) || requestHasDiscardDraft(r)) {
				taskPtr = &task
			} else {
				return callerContext{}, http.StatusConflict, "run_superseded", "task spec changed or task already terminal"
			}
		} else {
			taskPtr = &task
		}
	}
	return callerContext{
		Auth:    auth,
		Role:    role,
		Project: project,
		Member:  member,
		Task:    taskPtr,
	}, 0, "", ""
}

func handleMsgSend(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req msgSendPayload
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	handleMsgSendUnified(w, r, coord, caller, req)
}

func handleDelegate(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		ToRoleID        string `json:"to_role_id"`
		Title           string `json:"title"`
		Description     string `json:"description"`
		AssigneeReason  string `json:"assignee_reason"`
		ParentTaskID    string `json:"parent_task_id"`
		ThreadRootMsgID string `json:"thread_root_msg_id"`
		SourceMsgID     string `json:"source_msg_id"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	parentTaskID := resolveOptionalParentTaskID(r.Context(), coord.store, caller.Project.ID, req.ParentTaskID)
	task, inbox, err := coord.store.DelegateTask(r.Context(), DelegateTaskRequest{
		ProjectID:       caller.Project.ID,
		ParentTaskID:    parentTaskID,
		Title:           req.Title,
		Description:     req.Description,
		OwnerRoleID:     req.ToRoleID,
		AssigneeReason:  req.AssigneeReason,
		FromActor:       "role:" + caller.Role.ID,
		ThreadRootMsgID: req.ThreadRootMsgID,
		SourceMsgID:     req.SourceMsgID,
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrInactiveMember), errors.Is(err, ErrInactiveProject):
			writeJSONError(w, http.StatusForbidden, "forbidden", err.Error())
		case errors.Is(err, ErrInvalidArgument):
			writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		default:
			writeJSONError(w, http.StatusInternalServerError, "delegate_failed", err.Error())
		}
		return
	}
	enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, task)
	coord.Wake()
	writeJSONOK(w, map[string]any{
		"ok":      true,
		"task":    task,
		"inboxId": inbox.ID,
		"target":  fmt.Sprintf("#group:#%d", task.TaskNumber),
	})
}

func handleTaskUpdate(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		TaskID        string     `json:"task_id"`
		Task          string     `json:"task"`
		Status        TaskStatus `json:"status"`
		ResultSummary string     `json:"result_summary"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	taskRef := strings.TrimSpace(req.TaskID)
	if taskRef == "" {
		taskRef = strings.TrimSpace(req.Task)
	}
	if taskRef == "" {
		taskRef = caller.Auth.TaskID
	}
	existing, err := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, taskRef)
	if err != nil || existing.ProjectID != caller.Project.ID {
		writeJSONError(w, http.StatusNotFound, "not_found", "task not found in project")
		return
	}
	blockMsg, mainPollutionWarn := coord.checkMainWorkspacePollutionOnTaskUpdate(r.Context(), caller, existing, req.Status)
	if blockMsg != "" {
		writeJSONError(w, http.StatusConflict, "main_workspace_polluted", blockMsg)
		return
	}
	updated, canceledDecisions, err := coord.store.updateTaskStatusWithCanceledDecisions(r.Context(), existing.ID, req.Status, req.ResultSummary)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	enqueueCanceledDecisionCardPatches(r.Context(), coord.store, coord.outbox, caller.Project.ChatID, caller.Role.GatewayID, canceledDecisions)
	if updated.Status == TaskCanceled {
		_ = coord.StopTaskRuns(r.Context(), caller.Project.ID, updated.ID, caller.Auth.RunID, "task_canceled")
		coord.NotifyStatusCard(caller.Project.ID, true)
	}
	var workroomTarget string
	var unseen *FreshnessResult
	if updated.TaskNumber > 0 {
		workroomTarget = fmt.Sprintf("#group:#%d", updated.TaskNumber)
		_, _, _ = coord.store.AppendMessage(r.Context(), TeamMessage{
			ProjectID:  caller.Project.ID,
			Target:     workroomTarget,
			SenderType: "system",
			SenderID:   caller.Role.ID,
			SenderName: caller.Role.Name,
			Kind:       "system",
			Body:       fmt.Sprintf("`%s` 将任务 #%d 状态更新为 `%s`。", caller.Role.ID, updated.TaskNumber, updated.Status),
			TaskID:     updated.ID,
		})
		unseen = collectAttachUnseen(r.Context(), coord.store, coord.ledger, caller, workroomTarget, true)
		enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, updated)
	}
	notifyTarget := resolveTaskCompletionNotifyRole(r.Context(), coord.store, caller, updated)
	if updated.Status == TaskReview || IsTerminalTaskStatus(updated.Status) {
		_, _ = coord.store.CancelPendingTaskInboxForRole(r.Context(), caller.Project.ID, updated.ID, caller.Role.ID)
	}
	if IsTerminalTaskStatus(updated.Status) && coord.reminders != nil {
		coord.reminders.CancelByTask(caller.Project.ID, updated.ID, workroomTarget, "task_"+string(updated.Status))
	}
	var gitReport string
	var allTasks []Task
	if updated.Status == TaskReview || updated.Status == TaskDone {
		allTasks, _ = coord.store.ListTasks(r.Context(), caller.Project.ID)
		gitReport = CollectTaskGitReport(r.Context(), caller.Project, updated, allTasks)
		if mainPollutionWarn != "" {
			if gitReport != "" {
				gitReport += "\n" + mainPollutionWarn
			} else {
				gitReport = mainPollutionWarn
			}
		}
	}
	var (
		allClosed         bool
		closureReminder   string
		resolvedNotifyBox = resolveInboxTaskBinding(r.Context(), coord.store, caller.Project.ID, notifyTarget, updated.ParentTaskID)
	)
	leader, hasLeader := coord.resolveProjectLeader(r.Context(), caller.Project.ID)
	if updated.Status == TaskDone && len(allTasks) > 0 {
		openCount := 0
		for _, t := range allTasks {
			if !IsTerminalTaskStatus(t.Status) {
				openCount++
			}
		}
		allClosed = openCount == 0
		if allClosed {
			closureReminder = "\n\n【项目终局收口提醒】当前项目下全部任务均已进入终态。请核查验收证据后，务必使用 `teamctl msg send --to '#group' --card --title \"✅ <标题>\" --subtitle \"<一句话结论>\" --theme success --mention-owner` 在主群最底部向人类发出最终总结卡片（若有验收通过的关键验证截图或最终成品包，可一并附 `--image`/`--file`），发完即结束本轮。"
		}
	}
	if notifyTarget != "" {
		notifyContent := fmt.Sprintf("[子任务状态回报] 任务 #%d `%s`（%s）已更新为 `%s`（汇报人：`%s`）。",
			updated.TaskNumber, updated.ID, updated.Title, updated.Status, caller.Role.ID)
		if summary := strings.TrimSpace(updated.ResultSummary); summary != "" {
			notifyContent += "\n结果摘要：\n" + summary
		}
		if gitReport != "" {
			notifyContent += "\n\n" + gitReport
		}
		if allClosed && hasLeader && notifyTarget == leader.ID {
			notifyContent += closureReminder
		}
		_, inserted, enqErr := coord.store.EnqueueInbox(r.Context(), InboxMessage{
			DedupKey:     fmt.Sprintf("task-status:%s:%s:%s", updated.ID, updated.Status, formatTime(updated.UpdatedAt)),
			ProjectID:    caller.Project.ID,
			TaskID:       resolvedNotifyBox,
			TargetRoleID: notifyTarget,
			FromActor:    "role:" + caller.Role.ID,
			Content:      notifyContent,
		})
		if enqErr == nil && inserted {
			coord.Wake()
		}
	}
	if allClosed {
		if hasLeader && leader.ID != "" && leader.ID != caller.Role.ID && leader.ID != notifyTarget {
			closureContent := fmt.Sprintf("[子任务状态回报] 任务 #%d `%s`（%s）已更新为 `%s`（汇报人：`%s`）。",
				updated.TaskNumber, updated.ID, updated.Title, updated.Status, caller.Role.ID)
			if summary := strings.TrimSpace(updated.ResultSummary); summary != "" {
				closureContent += "\n结果摘要：\n" + summary
			}
			closureContent += closureReminder
			_, inserted, enqErr := coord.store.EnqueueInbox(r.Context(), InboxMessage{
				DedupKey:     fmt.Sprintf("project-closure:%s:%s:%s", caller.Project.ID, updated.ID, formatTime(updated.UpdatedAt)),
				ProjectID:    caller.Project.ID,
				TaskID:       "",
				TargetRoleID: leader.ID,
				FromActor:    "role:" + caller.Role.ID,
				Content:      closureContent,
			})
			if enqErr == nil && inserted {
				coord.Wake()
			}
		}
	}
	resp := map[string]any{"ok": true, "task": updated}
	if gitReport != "" {
		resp["gitReport"] = gitReport
	}
	if workroomTarget != "" {
		resp["target"] = workroomTarget
	}
	if unseen != nil {
		resp["freshness"] = unseen
	}
	writeJSONOK(w, resp)
}

func resolveTaskCompletionNotifyRole(ctx context.Context, store *Store, caller callerContext, updated Task) string {
	switch updated.Status {
	case TaskDone, TaskReview, TaskFailed:
	default:
		return ""
	}
	var candidates []string
	if strings.TrimSpace(updated.ParentTaskID) != "" {
		if parent, err := store.GetTask(ctx, updated.ParentTaskID); err == nil && strings.TrimSpace(parent.OwnerRoleID) != "" {
			candidates = append(candidates, strings.TrimSpace(parent.OwnerRoleID))
		}
	}
	if strings.TrimSpace(caller.Project.LeaderRoleID) != "" {
		candidates = append(candidates, strings.TrimSpace(caller.Project.LeaderRoleID))
	}
	for _, roleID := range candidates {
		if roleID == "" || roleID == caller.Role.ID {
			continue
		}
		if m, err := store.GetProjectMember(ctx, caller.Project.ID, roleID); err == nil && m.Status == MemberActive {
			return roleID
		}
	}
	return ""
}

func resolveOptionalTaskID(ctx context.Context, coord *Coordinator, caller callerContext, rawRef string) (string, error) {
	ref := strings.TrimSpace(rawRef)
	if ref == "" {
		return caller.Auth.TaskID, nil
	}
	t, err := coord.store.GetTaskByRef(ctx, caller.Project.ID, ref)
	if err != nil {
		return "", err
	}
	return t.ID, nil
}

func handleArtifactPublish(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		TaskID      string       `json:"task_id"`
		Kind        ArtifactKind `json:"kind"`
		Title       string       `json:"title"`
		Summary     string       `json:"summary"`
		LocalPath   string       `json:"local_path"`
		DocContent  string       `json:"doc_content"`
		ExternalURL string       `json:"external_url"`
		DocToken    string       `json:"doc_token"`
		Notify      bool         `json:"notify"`
		PinTab      *bool        `json:"pin_tab"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	taskID, tErr := resolveOptionalTaskID(r.Context(), coord, caller, req.TaskID)
	if tErr != nil {
		writeTaskMutationErr(w, tErr)
		return
	}
	docToken := strings.TrimSpace(req.DocToken)
	externalURL := strings.TrimSpace(req.ExternalURL)
	if req.Kind == ArtifactDoc && externalURL == "" && strings.TrimSpace(caller.Role.GatewayID) != "" {
		if deliverer := coord.docDeliverer(); deliverer != nil {
			content := strings.TrimSpace(req.DocContent)
			if content == "" {
				content = strings.TrimSpace(req.Summary)
			}
			if strings.TrimSpace(req.DocContent) == "" {
				if localPath := strings.TrimSpace(req.LocalPath); localPath != "" {
					if strings.HasPrefix(localPath, "exchange://") && coord.getExchangeBackend() != nil {
						if rc, _, openErr := coord.getExchangeBackend().OpenStream(r.Context(), parseExchangeIDArg(localPath)); openErr == nil {
							if data, rErr := io.ReadAll(io.LimitReader(rc, 2*1024*1024)); rErr == nil && len(strings.TrimSpace(string(data))) > 0 {
								content = string(data)
							}
							_ = rc.Close()
						}
					} else if NormalizeNodeID(caller.Role.NodeID) == LocalNodeID {
						if data, readErr := os.ReadFile(localPath); readErr == nil && len(strings.TrimSpace(string(data))) > 0 {
							content = string(data)
						}
					}
				}
			}
			if content == "" {
				content = req.Title
			}
			res, deliverErr := deliverer.PublishDoc(r.Context(), DocPublishRequest{
				GatewayID:        caller.Role.GatewayID,
				WikiSpaceID:      caller.Project.WikiSpaceID,
				DocHomeToken:     caller.Project.DocHomeToken,
				ExistingDocToken: docToken,
				Title:            req.Title,
				Content:          content,
			})
			if deliverErr != nil {
				writeJSONError(w, http.StatusBadGateway, "doc_delivery_failed", deliverErr.Error())
				return
			}
			if strings.TrimSpace(res.DocToken) != "" {
				docToken = strings.TrimSpace(res.DocToken)
			}
			if strings.TrimSpace(res.ExternalURL) != "" {
				externalURL = strings.TrimSpace(res.ExternalURL)
			}
		}
	}
	art, err := coord.store.PublishArtifact(r.Context(), Artifact{
		ProjectID:    caller.Project.ID,
		TaskID:       taskID,
		AuthorRoleID: caller.Role.ID,
		Kind:         req.Kind,
		Title:        req.Title,
		Summary:      req.Summary,
		LocalPath:    req.LocalPath,
		ExternalURL:  externalURL,
		DocToken:     docToken,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var outboxID, decisionID string
	taskNumber := resolveTaskNumber(r.Context(), coord, art.TaskID)
	ownerOpenID := ""
	if caller.Role.IsLeader {
		ownerOpenID = validFeishuOpenID(caller.Project.OwnerOpenID)
	}
	notifyThreadID := ""
	if !caller.Role.IsLeader && strings.TrimSpace(art.TaskID) != "" {
		if t, tErr := coord.store.GetTask(r.Context(), art.TaskID); tErr == nil {
			notifyThreadID = firstNonEmptyTrimmed(t.WorkroomCardMsgID, t.ThreadRootMsgID)
		}
	}
	if req.Notify && !caller.Auth.IsTemporaryHelper && strings.TrimSpace(caller.Role.GatewayID) != "" {
		decID := NewID("dec")
		reviewOpts, _ := json.Marshal([]string{"验收通过"})
		question := fmt.Sprintf("交付物验收：%s (v%d)", art.Title, art.Version)
		payloadJSON := marshalOutboxCardPayload(outboxCardPayload{
			ArtifactID:    art.ID,
			DecisionID:    decID,
			ArtifactKind:  string(art.Kind),
			Title:         art.Title,
			Version:       art.Version,
			Summary:       art.Summary,
			URL:           art.ExternalURL,
			DocToken:      art.DocToken,
			RoleID:        caller.Role.ID,
			RoleName:      caller.Role.Name,
			TaskID:        art.TaskID,
			TaskNumber:    taskNumber,
			MentionOpenID: ownerOpenID,
		})
		// Leave TaskID empty on the review decision so posting an artifact card never blocks the task as waiting_human.
		dec, dErr := coord.store.CreateDecision(r.Context(), HumanDecision{
			ID:                decID,
			ProjectID:         caller.Project.ID,
			RequestedByRoleID: caller.Role.ID,
			DecisionKind:      "artifact_review",
			Question:          question,
			OptionsJSON:       string(reviewOpts),
			TargetUserOpenID:  ownerOpenID,
		}, OutboxItem{
			GatewayID:   caller.Role.GatewayID,
			ChatID:      caller.Project.ChatID,
			ThreadID:    notifyThreadID,
			MsgKind:     OutboxKindCard,
			PayloadJSON: payloadJSON,
		})
		if dErr == nil {
			decisionID = dec.ID
			if coord.outbox != nil {
				coord.outbox.Wake()
			}
			coord.NotifyStatusCard(caller.Project.ID, true)
		}
	}
	var tabPinned *bool
	if caller.Role.IsLeader && req.Kind == ArtifactDoc && externalURL != "" && (req.PinTab == nil || *req.PinTab) {
		pinned := coord.SyncProjectDocTab(r.Context(), caller.Project, caller.Role.GatewayID, art.Title, externalURL)
		tabPinned = &pinned
	}
	resp := map[string]any{"ok": true, "artifact": art, "outboxId": outboxID}
	if decisionID != "" {
		resp["decisionId"] = decisionID
	}
	if tabPinned != nil {
		resp["tabPinned"] = *tabPinned
	}
	writeJSONOK(w, resp)
}

func resolveTaskNumber(ctx context.Context, coord *Coordinator, taskID string) int {
	if coord == nil || coord.store == nil || strings.TrimSpace(taskID) == "" {
		return 0
	}
	t, err := coord.store.GetTask(ctx, taskID)
	if err != nil {
		return 0
	}
	return t.TaskNumber
}

func handleDecisionAsk(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		TaskID       string   `json:"task_id"`
		DecisionKind string   `json:"decision_kind"`
		Context      string   `json:"context"`
		Preview      string   `json:"preview"`
		Question     string   `json:"question"`
		Options      []string `json:"options"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if caller.Auth.IsTemporaryHelper {
		writeJSONError(w, http.StatusForbidden, "forbidden", "temporary helpers cannot ask blocking group decisions")
		return
	}
	if strings.TrimSpace(caller.Role.GatewayID) == "" {
		writeJSONError(w, http.StatusBadRequest, "missing_gateway", "role has no configured gatewayId")
		return
	}
	taskID, tErr := resolveOptionalTaskID(r.Context(), coord, caller, req.TaskID)
	if tErr != nil {
		writeTaskMutationErr(w, tErr)
		return
	}
	decisionKind := strings.TrimSpace(req.DecisionKind)
	if decisionKind == "" {
		decisionKind = "decision"
	}
	preview := strings.TrimSpace(req.Preview)
	contextText := strings.TrimSpace(req.Context)
	taskNumber := resolveTaskNumber(r.Context(), coord, taskID)
	ownerOpenID := validFeishuOpenID(caller.Project.OwnerOpenID)
	optsBytes, _ := json.Marshal(req.Options)
	decID := NewID("dec")
	cardPayload := marshalOutboxCardPayload(outboxCardPayload{
		DecisionID:    decID,
		DecisionKind:  decisionKind,
		Context:       contextText,
		Preview:       preview,
		Question:      req.Question,
		Options:       req.Options,
		TaskID:        taskID,
		TaskNumber:    taskNumber,
		RoleID:        caller.Role.ID,
		RoleName:      caller.Role.Name,
		MentionOpenID: ownerOpenID,
	})
	dec, err := coord.store.CreateDecision(r.Context(), HumanDecision{
		ID:                decID,
		ProjectID:         caller.Project.ID,
		TaskID:            taskID,
		RequestedByRoleID: caller.Role.ID,
		DecisionKind:      decisionKind,
		Question:          req.Question,
		Context:           contextText,
		OptionsJSON:       string(optsBytes),
		TargetUserOpenID:  ownerOpenID,
	}, OutboxItem{
		GatewayID:   caller.Role.GatewayID,
		ChatID:      caller.Project.ChatID,
		MsgKind:     OutboxKindCard,
		PayloadJSON: cardPayload,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	coord.RecordDecisionAsked(caller.Auth.RunID)
	if decisionKind != "artifact_review" {
		if taskID == "" {
			supersedePendingProjectDecisions(r.Context(), coord, caller.Project, dec.ID, caller.Role.GatewayID)
		} else if superseded, supErr := coord.store.SupersedePendingTaskDecisions(r.Context(), caller.Project.ID, taskID, decisionKind, dec.ID, "已被新的决策卡取代", "system:superseded"); supErr == nil {
			enqueueCanceledDecisionCardPatches(r.Context(), coord.store, coord.outbox, caller.Project.ChatID, caller.Role.GatewayID, superseded)
		}
	}
	coord.NotifyStatusCard(caller.Project.ID, true)
	if coord.outbox != nil {
		coord.outbox.Wake()
	}
	writeJSONOK(w, map[string]any{
		"ok":       true,
		"decision": dec,
		"nextStep": "决策卡已发送，请立即结束本轮等待人类回应，禁止继续调用 teamctl msg send 向主群补发重复文字。",
	})
}

func resolveMemoryScopeID(scope MemoryScope, rawScopeID string, caller callerContext) string {
	rawScopeID = strings.TrimSpace(rawScopeID)
	if rawScopeID != "" {
		return rawScopeID
	}
	switch scope {
	case MemoryScopeProject:
		return caller.Project.ID
	case MemoryScopeRole:
		return caller.Role.ID
	case MemoryScopeGlobal:
		return "global"
	default:
		return ""
	}
}

func handleMemoryPut(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		Scope       MemoryScope `json:"scope"`
		ScopeID     string      `json:"scope_id"`
		Key         string      `json:"key"`
		Content     string      `json:"content"`
		SourceMsgID string      `json:"source_msg_id"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Scope == "" {
		req.Scope = MemoryScopeProject
	}
	mem, err := coord.store.PutMemory(r.Context(), Memory{
		Scope:       req.Scope,
		ScopeID:     resolveMemoryScopeID(req.Scope, req.ScopeID, caller),
		Key:         req.Key,
		Content:     req.Content,
		SourceMsgID: req.SourceMsgID,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	writeJSONOK(w, map[string]any{"ok": true, "memory": mem})
}

func handleMemoryList(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	q := r.URL.Query()
	scope := MemoryScope(strings.TrimSpace(q.Get("scope")))
	scopeID := resolveMemoryScopeID(scope, q.Get("scope_id"), caller)
	key := strings.TrimSpace(q.Get("key"))
	mems, err := coord.store.ListActiveMemories(r.Context(), scope, scopeID, key)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "query_failed", err.Error())
		return
	}
	writeJSONOK(w, map[string]any{"ok": true, "memories": mems})
}

func handleMemoryRevoke(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		ID      string      `json:"id"`
		Scope   MemoryScope `json:"scope"`
		ScopeID string      `json:"scope_id"`
		Key     string      `json:"key"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	scopeID := resolveMemoryScopeID(req.Scope, req.ScopeID, caller)
	if err := coord.store.RevokeMemory(r.Context(), req.ID, req.Scope, scopeID, req.Key); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		writeJSONError(w, status, "revoke_failed", err.Error())
		return
	}
	writeJSONOK(w, map[string]any{"ok": true})
}

func decodeJSONBody(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	return dec.Decode(dst)
}

func writeJSONOK(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      false,
		"error":   code,
		"message": message,
	})
}

func handleGitInfo(w http.ResponseWriter, _ *http.Request, _ *Coordinator, caller callerContext) {
	bareDir := strings.TrimSpace(caller.Project.GitRelayBareDir)
	repoStem := sanitizeGitRelayRepoName(caller.Project.ID)
	gitRelayEnabled := bareDir != "" && repoStem != ""
	gitRelayPath := ""
	if gitRelayEnabled {
		gitRelayPath = "/api/node/v1/git/" + repoStem + ".git"
	}
	taskBranch := ""
	if caller.Task != nil {
		taskBranch = strings.TrimSpace(caller.Task.GitBranch)
	}
	writeJSONOK(w, map[string]any{
		"ok":              true,
		"projectId":       caller.Project.ID,
		"primaryNodeId":   NormalizeNodeID(caller.Project.PrimaryWorkspaceNodeID),
		"gitRelayEnabled": gitRelayEnabled,
		"gitRelayPath":    gitRelayPath,
		"bareDir":         bareDir,
		"taskBranch":      taskBranch,
	})
}

func sanitizeGitRelayRepoName(projectID string) string {
	raw := strings.TrimSpace(projectID)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}
