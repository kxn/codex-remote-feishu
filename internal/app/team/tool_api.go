package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

type callerContextKey struct{}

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
			caller, status, code, msg := authenticateCaller(r.Context(), coord, r.Header.Get("Authorization"))
			if status != 0 {
				writeJSONError(w, status, code, msg)
				return
			}
			fn(w, r, caller)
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
	return mux
}

func authenticateCaller(ctx context.Context, coord *Coordinator, authHeader string) (callerContext, int, string, string) {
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
		task, err := coord.store.GetTask(ctx, auth.TaskID)
		if err != nil || task.SpecVersion != auth.SpecVersion || IsTerminalTaskStatus(task.Status) {
			return callerContext{}, http.StatusConflict, "run_superseded", "task spec changed or task already terminal"
		}
		taskPtr = &task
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
	var req struct {
		To       string `json:"to"`
		ThreadID string `json:"thread_id"`
		Text     string `json:"text"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.To = strings.TrimSpace(req.To)
	req.ThreadID = strings.TrimSpace(req.ThreadID)
	req.Text = strings.TrimSpace(req.Text)
	if req.To == "" || req.Text == "" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "to and text are required")
		return
	}
	if strings.HasPrefix(req.To, "role:") {
		targetRoleID := strings.TrimSpace(strings.TrimPrefix(req.To, "role:"))
		targetMember, err := coord.store.GetProjectMember(r.Context(), caller.Project.ID, targetRoleID)
		if err != nil || targetMember.Status != MemberActive {
			writeJSONError(w, http.StatusForbidden, "member_inactive", "target role is not an active project member")
			return
		}
		msg, _, err := coord.store.EnqueueInbox(r.Context(), InboxMessage{
			DedupKey:     "peer:" + caller.Auth.RunID + ":" + NewID("m"),
			ProjectID:    caller.Project.ID,
			TaskID:       caller.Auth.TaskID,
			TargetRoleID: targetRoleID,
			FromActor:    "role:" + caller.Role.ID,
			Content:      req.Text,
		})
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "enqueue_failed", err.Error())
			return
		}
		coord.Wake()
		writeJSONOK(w, map[string]any{"ok": true, "inboxId": msg.ID})
		return
	}
	if req.To != "group" && req.To != "thread" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "to must be group, thread, or role:<id>")
		return
	}
	if caller.Auth.IsTemporaryHelper {
		writeJSONError(w, http.StatusForbidden, "forbidden", "temporary helpers cannot post directly to group or thread")
		return
	}
	if strings.TrimSpace(caller.Role.GatewayID) == "" {
		writeJSONError(w, http.StatusBadRequest, "missing_gateway", "role has no configured gatewayId")
		return
	}
	threadID := ""
	if req.To == "thread" {
		threadID = req.ThreadID
		if threadID == "" && caller.Task != nil {
			threadID = caller.Task.ThreadRootMsgID
		}
		if threadID == "" {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "thread_id required when to=thread")
			return
		}
	}
	payloadBytes, _ := json.Marshal(map[string]any{
		"text":   req.Text,
		"roleId": caller.Role.ID,
		"taskId": caller.Auth.TaskID,
	})
	item, err := coord.store.EnqueueOutbox(r.Context(), OutboxItem{
		GatewayID:   caller.Role.GatewayID,
		ChatID:      caller.Project.ChatID,
		ThreadID:    threadID,
		MsgKind:     OutboxKindText,
		PayloadJSON: string(payloadBytes),
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "outbox_failed", err.Error())
		return
	}
	if coord.outbox != nil {
		coord.outbox.Wake()
	}
	writeJSONOK(w, map[string]any{"ok": true, "outboxId": item.ID})
}

func handleDelegate(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		ToRoleID        string `json:"to_role_id"`
		Title           string `json:"title"`
		Description     string `json:"description"`
		ParentTaskID    string `json:"parent_task_id"`
		ThreadRootMsgID string `json:"thread_root_msg_id"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	task, inbox, err := coord.store.DelegateTask(r.Context(), DelegateTaskRequest{
		ProjectID:       caller.Project.ID,
		ParentTaskID:    req.ParentTaskID,
		Title:           req.Title,
		Description:     req.Description,
		OwnerRoleID:     req.ToRoleID,
		FromActor:       "role:" + caller.Role.ID,
		ThreadRootMsgID: req.ThreadRootMsgID,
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
	coord.Wake()
	writeJSONOK(w, map[string]any{"ok": true, "task": task, "inboxId": inbox.ID})
}

func handleTaskUpdate(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		TaskID        string     `json:"task_id"`
		Status        TaskStatus `json:"status"`
		ResultSummary string     `json:"result_summary"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		taskID = caller.Auth.TaskID
	}
	existing, err := coord.store.GetTask(r.Context(), taskID)
	if err != nil || existing.ProjectID != caller.Project.ID {
		writeJSONError(w, http.StatusNotFound, "not_found", "task not found in project")
		return
	}
	updated, err := coord.store.UpdateTaskStatus(r.Context(), taskID, req.Status, req.ResultSummary)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	notifyTarget := resolveTaskCompletionNotifyRole(r.Context(), coord.store, caller, updated)
	if notifyTarget != "" {
		notifyContent := fmt.Sprintf("[子任务状态回报] 任务 `%s`（%s）已更新为 `%s`（汇报人：`%s`）。",
			updated.ID, updated.Title, updated.Status, caller.Role.ID)
		if summary := strings.TrimSpace(updated.ResultSummary); summary != "" {
			notifyContent += "\n结果摘要：\n" + summary
		}
		_, inserted, enqErr := coord.store.EnqueueInbox(r.Context(), InboxMessage{
			DedupKey:     fmt.Sprintf("task-status:%s:%s:%s", updated.ID, updated.Status, formatTime(updated.UpdatedAt)),
			ProjectID:    caller.Project.ID,
			TaskID:       updated.ParentTaskID,
			TargetRoleID: notifyTarget,
			FromActor:    "role:" + caller.Role.ID,
			Content:      notifyContent,
		})
		if enqErr == nil && inserted {
			coord.Wake()
		}
	}
	writeJSONOK(w, map[string]any{"ok": true, "task": updated})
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

func handleArtifactPublish(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		TaskID      string       `json:"task_id"`
		Kind        ArtifactKind `json:"kind"`
		Title       string       `json:"title"`
		Summary     string       `json:"summary"`
		LocalPath   string       `json:"local_path"`
		ExternalURL string       `json:"external_url"`
		DocToken    string       `json:"doc_token"`
		Notify      bool         `json:"notify"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		taskID = caller.Auth.TaskID
	}
	docToken := strings.TrimSpace(req.DocToken)
	externalURL := strings.TrimSpace(req.ExternalURL)
	if req.Kind == ArtifactDoc && externalURL == "" && strings.TrimSpace(caller.Role.GatewayID) != "" {
		if deliverer := coord.docDeliverer(); deliverer != nil {
			content := strings.TrimSpace(req.Summary)
			if localPath := strings.TrimSpace(req.LocalPath); localPath != "" {
				if data, readErr := os.ReadFile(localPath); readErr == nil && len(strings.TrimSpace(string(data))) > 0 {
					content = string(data)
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
	var outboxID string
	if req.Notify && !caller.Auth.IsTemporaryHelper && strings.TrimSpace(caller.Role.GatewayID) != "" {
		payloadBytes, _ := json.Marshal(map[string]any{
			"artifactId": art.ID,
			"title":      art.Title,
			"version":    art.Version,
			"summary":    art.Summary,
			"url":        art.ExternalURL,
			"docToken":   art.DocToken,
		})
		item, err := coord.store.EnqueueOutbox(r.Context(), OutboxItem{
			GatewayID:   caller.Role.GatewayID,
			ChatID:      caller.Project.ChatID,
			MsgKind:     OutboxKindText,
			PayloadJSON: string(payloadBytes),
		})
		if err == nil {
			outboxID = item.ID
			if coord.outbox != nil {
				coord.outbox.Wake()
			}
		}
	}
	writeJSONOK(w, map[string]any{"ok": true, "artifact": art, "outboxId": outboxID})
}

func handleDecisionAsk(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		TaskID   string   `json:"task_id"`
		Question string   `json:"question"`
		Options  []string `json:"options"`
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
	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		taskID = caller.Auth.TaskID
	}
	optsBytes, _ := json.Marshal(req.Options)
	decID := NewID("dec")
	cardPayload, _ := json.Marshal(map[string]any{
		"decisionId": decID,
		"question":   req.Question,
		"options":    req.Options,
		"taskId":     taskID,
		"roleId":     caller.Role.ID,
	})
	dec, err := coord.store.CreateDecision(r.Context(), HumanDecision{
		ID:                decID,
		ProjectID:         caller.Project.ID,
		TaskID:            taskID,
		RequestedByRoleID: caller.Role.ID,
		Question:          req.Question,
		OptionsJSON:       string(optsBytes),
	}, OutboxItem{
		GatewayID:   caller.Role.GatewayID,
		ChatID:      caller.Project.ChatID,
		MsgKind:     OutboxKindCard,
		PayloadJSON: string(cardPayload),
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if coord.outbox != nil {
		coord.outbox.Wake()
	}
	writeJSONOK(w, map[string]any{"ok": true, "decision": dec})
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
