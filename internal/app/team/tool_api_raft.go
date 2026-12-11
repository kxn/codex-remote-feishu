package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

func registerRaftToolRoutes(mux *http.ServeMux, withCaller func(func(http.ResponseWriter, *http.Request, callerContext)) http.HandlerFunc, coord *Coordinator) {
	mux.HandleFunc("GET /api/team/v1/inbox/check", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleInboxCheck(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/msg/read", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleMsgRead(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/msg/search", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleMsgSearch(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/channel/members", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleChannelMembers(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/channel/invite", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleChannelInvite(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/target/follow", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTargetFollow(w, r, coord, caller, true)
	}))
	mux.HandleFunc("POST /api/team/v1/target/unfollow", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTargetFollow(w, r, coord, caller, false)
	}))
	mux.HandleFunc("GET /api/team/v1/task/list", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskList(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/task/view", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskView(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/create", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskCreate(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/claim", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskClaim(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/unclaim", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskUnclaim(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/assign", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskAssign(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/amend", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskAmend(w, r, coord, caller)
	}))
	mux.HandleFunc("POST /api/team/v1/task/reply", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskReply(w, r, coord, caller)
	}))
	mux.HandleFunc("GET /api/team/v1/task/read", withCaller(func(w http.ResponseWriter, r *http.Request, caller callerContext) {
		handleTaskRead(w, r, coord, caller)
	}))
}

type msgSendPayload struct {
	To           string `json:"to"`
	Target       string `json:"target"`
	ThreadID     string `json:"thread_id"`
	Text         string `json:"text"`
	Card         bool   `json:"card"`
	Title        string `json:"title"`
	Subtitle     string `json:"subtitle"`
	Theme        string `json:"theme"`
	FilePath     string `json:"file"`
	ImagePath    string `json:"image"`
	SendDraft    string `json:"send_draft"`
	DiscardDraft string `json:"discard_draft"`
	MentionOwner bool   `json:"mention_owner"`
}

func handleMsgSendUnified(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext, req msgSendPayload) {
	minBaseline, handled := resolveDraftRequest(w, coord.ledger, caller, "msg_send", req.SendDraft, req.DiscardDraft, func(draftID string, saved msgSendPayload) {
		req = saved
		req.SendDraft = draftID
	})
	if handled {
		return
	}

	rawTo := strings.TrimSpace(req.To)
	if rawTo == "" {
		rawTo = strings.TrimSpace(req.Target)
	}
	req.ThreadID = strings.TrimSpace(req.ThreadID)
	req.Text = strings.TrimSpace(req.Text)
	req.Title = strings.TrimSpace(req.Title)
	req.Subtitle = strings.TrimSpace(req.Subtitle)
	req.Theme = strings.TrimSpace(req.Theme)
	req.FilePath = strings.TrimSpace(req.FilePath)
	req.ImagePath = strings.TrimSpace(req.ImagePath)
	useCard := req.Card || req.Title != ""
	if useCard && req.Text == "" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "card message requires non-empty text")
		return
	}
	if rawTo == "" || (req.Text == "" && req.FilePath == "" && req.ImagePath == "") {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "to/target and text or media file/image are required")
		return
	}
	attachmentsJSON, mediaItems, defaultBody, mediaErr := validateTeamMediaAttachments(r.Context(), coord, req.FilePath, req.ImagePath)
	if mediaErr != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", mediaErr.Error())
		return
	}
	effectiveText := firstNonEmptyTrimmed(req.Text, defaultBody)

	ref, err := ResolveTargetRef(r.Context(), coord.store, caller.Project.ID, rawTo, req.ThreadID, caller.Task)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		writeJSONError(w, status, "invalid_target", err.Error())
		return
	}

	if ref.Kind == TargetDirectRole {
		if strings.TrimSpace(ref.PeerRoleID) == strings.TrimSpace(caller.Role.ID) {
			writeJSONError(w, http.StatusBadRequest, "invalid_target", "cannot send direct message to yourself")
			return
		}
		targetMember, memErr := coord.store.GetProjectMember(r.Context(), caller.Project.ID, ref.PeerRoleID)
		if memErr != nil || targetMember.Status != MemberActive {
			writeJSONError(w, http.StatusForbidden, "member_inactive", "target role is not an active project member")
			return
		}
		dmTaskID := resolveInboxTaskBinding(r.Context(), coord.store, caller.Project.ID, ref.PeerRoleID, caller.Auth.TaskID)
		msg, _, enqErr := coord.store.EnqueueInbox(r.Context(), InboxMessage{
			DedupKey:        "peer:" + caller.Auth.RunID + ":" + NewID("m"),
			ProjectID:       caller.Project.ID,
			TaskID:          dmTaskID,
			TargetRoleID:    ref.PeerRoleID,
			FromActor:       "role:" + caller.Role.ID,
			Content:         effectiveText,
			AttachmentsJSON: attachmentsJSON,
		})
		if enqErr != nil {
			writeJSONError(w, http.StatusInternalServerError, "enqueue_failed", enqErr.Error())
			return
		}
		coord.Wake()
		writeJSONOK(w, map[string]any{"ok": true, "target": ref.Canonical, "inboxId": msg.ID})
		return
	}

	if caller.Auth.IsTemporaryHelper {
		writeJSONError(w, http.StatusForbidden, "forbidden", "temporary helpers cannot post directly to group, thread, or task workrooms")
		return
	}
	if strings.TrimSpace(caller.Role.GatewayID) == "" {
		writeJSONError(w, http.StatusBadRequest, "missing_gateway", "role has no configured gatewayId")
		return
	}
	if limitErr := validateFeishuMediaLimits(mediaItems); limitErr != nil {
		writeJSONError(w, http.StatusBadRequest, "media_too_large", limitErr.Error())
		return
	}
	if ref.Kind == TargetGroup && coord.HasDecisionAsked(caller.Auth.RunID) {
		writeJSONError(w, http.StatusConflict, "decision_already_posted", "本轮已向主群发出决策卡，禁止再往 #group 补发文本消息（避免卡先文字后倒挂刷屏）；请立即结束本轮等待人类拍板，或只往 #group:#N / dm:<role_id> 汇报。")
		return
	}

	if enforceWriteHold(r.Context(), w, coord, caller, "msg_send", ref.Canonical, false, req, minBaseline) {
		return
	}

	taskID := caller.Auth.TaskID
	if ref.TaskID != "" {
		taskID = ref.TaskID
	}
	savedMsg, _, appendErr := coord.store.AppendMessage(r.Context(), TeamMessage{
		ProjectID:       caller.Project.ID,
		Target:          ref.Canonical,
		SenderType:      "agent",
		SenderID:        caller.Role.ID,
		SenderName:      caller.Role.Name,
		Kind:            "chat",
		Body:            effectiveText,
		SourceMsgID:     ref.ThreadRootMsgID,
		TaskID:          taskID,
		AttachmentsJSON: attachmentsJSON,
	})
	if appendErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "message_save_failed", appendErr.Error())
		return
	}
	coord.ledger.RecordSeenForScope(caller.Project.ID, caller.Role.ID, callerLedgerScopeTaskID(caller), ref.Canonical, savedMsg.Seq)

	threadID := ""
	switch ref.Kind {
	case TargetThread:
		threadID = ref.ThreadRootMsgID
	case TargetWorkroom:
		threadID = strings.TrimSpace(ref.WorkroomCardID)
		if threadID == "" {
			threadID = strings.TrimSpace(ref.ThreadRootMsgID)
		}
	}
	mentionOpenID := ""
	mentionSuppressed := false
	if req.MentionOwner {
		if caller.Role.IsLeader {
			mentionOpenID = validFeishuOpenID(caller.Project.OwnerOpenID)
		} else {
			mentionSuppressed = true
		}
	}

	enqueuePrimary := func() (string, error) {
		if req.Text == "" {
			return "", nil
		}
		var (
			msgKind      OutboxMsgKind
			payloadBytes []byte
		)
		if useCard {
			msgKind = OutboxKindCard
			payloadBytes = []byte(marshalOutboxCardPayload(outboxCardPayload{
				TeamMsgID:     savedMsg.ID,
				Title:         firstNonEmptyTrimmed(req.Title, caller.Role.Name+" 汇报"),
				Subtitle:      req.Subtitle,
				Body:          req.Text,
				Theme:         firstNonEmptyTrimmed(req.Theme, "final"),
				RoleID:        caller.Role.ID,
				RoleName:      caller.Role.Name,
				TaskID:        taskID,
				MentionOpenID: mentionOpenID,
			}))
		} else {
			msgKind = OutboxKindText
			payloadMap := map[string]any{
				"text":      req.Text,
				"roleId":    caller.Role.ID,
				"taskId":    taskID,
				"target":    ref.Canonical,
				"teamMsgId": savedMsg.ID,
			}
			if mentionOpenID != "" {
				payloadMap["mentionOpenId"] = mentionOpenID
			}
			payloadBytes, _ = json.Marshal(payloadMap)
		}
		item, outErr := coord.store.EnqueueOutbox(r.Context(), OutboxItem{
			GatewayID:   caller.Role.GatewayID,
			ChatID:      caller.Project.ChatID,
			ThreadID:    threadID,
			MsgKind:     msgKind,
			PayloadJSON: string(payloadBytes),
		})
		if outErr != nil {
			return "", outErr
		}
		return item.ID, nil
	}

	var outboxIDs []string
	// Option A bottom-anchored delivery: when Leader posts a group summary card with
	// final media, send verified screenshot/package first so the card lands at bottom.
	if useCard && len(mediaItems) > 0 && ref.Kind == TargetGroup {
		mediaIDs, mediaOutErr := enqueueTeamOutboxAttachments(r.Context(), coord.store, caller, ref, threadID, taskID, savedMsg.ID, req.Text == "", mediaItems)
		if mediaOutErr != nil {
			writeJSONError(w, http.StatusInternalServerError, "outbox_failed", mediaOutErr.Error())
			return
		}
		outboxIDs = append(outboxIDs, mediaIDs...)
		if id, outErr := enqueuePrimary(); outErr != nil {
			writeJSONError(w, http.StatusInternalServerError, "outbox_failed", outErr.Error())
			return
		} else if id != "" {
			outboxIDs = append(outboxIDs, id)
		}
	} else {
		if id, outErr := enqueuePrimary(); outErr != nil {
			writeJSONError(w, http.StatusInternalServerError, "outbox_failed", outErr.Error())
			return
		} else if id != "" {
			outboxIDs = append(outboxIDs, id)
		}
		mediaIDs, mediaOutErr := enqueueTeamOutboxAttachments(r.Context(), coord.store, caller, ref, threadID, taskID, savedMsg.ID, req.Text == "", mediaItems)
		if mediaOutErr != nil {
			writeJSONError(w, http.StatusInternalServerError, "outbox_failed", mediaOutErr.Error())
			return
		}
		outboxIDs = append(outboxIDs, mediaIDs...)
	}
	if coord.outbox != nil {
		coord.outbox.Wake()
	}
	wakeTargetSubscribersAndMentions(r.Context(), coord, caller.Project, caller.Role, ref, savedMsg)
	resp := map[string]any{
		"ok":        true,
		"outboxId":  outboxIDs[0],
		"outboxIds": outboxIDs,
		"message":   savedMsg,
		"target":    ref.Canonical,
	}
	if mentionSuppressed {
		resp["mentionSuppressed"] = true
		resp["mentionHint"] = "中间过程消息默认不直接 @ 人类，请先向总负责人汇报，由总负责人在最终验收后统一汇总 @ 人类交付。"
	}
	if ref.Kind == TargetGroup && caller.Role.IsLeader && !coord.HasDecisionAsked(caller.Auth.RunID) {
		if looksLikeWaitingForHumanConfirmation(req.Title + "\n" + req.Subtitle + "\n" + req.Text) {
			coord.RecordConfirmationHint(caller.Auth.RunID)
			resp["confirmCardHint"] = "若你本轮要停下等待人类拍板/确认开工，请立刻调用 `teamctl decision ask` 发出带确认按钮与意见框的决策卡，不要只留纯文本让用户猜何时可回。"
		}
		if !useCard && len([]rune(req.Text)) >= 300 {
			resp["formatHint"] = "向主群发送长提案或分点计划时建议使用 `--card --title \"...\" --theme final` 渲染结构化卡片，手机端更清晰。"
		}
	}
	writeJSONOK(w, resp)
}

func wakeTargetSubscribersAndMentions(ctx context.Context, coord *Coordinator, project Project, sender Role, ref TargetRef, msg TeamMessage) {
	roles, _ := coord.store.ListRoles(ctx)
	mentioned := MentionedRoleIDs(msg.Body, roles)
	notifySet := map[string]bool{}
	for _, rid := range mentioned {
		if rid != "" {
			notifySet[rid] = true
		}
	}
	var taskOwnerID string
	var taskNumber int
	if ref.Kind == TargetWorkroom && ref.TaskID != "" {
		if t, err := coord.store.GetTask(ctx, ref.TaskID); err == nil {
			taskOwnerID = strings.TrimSpace(t.OwnerRoleID)
			taskNumber = t.TaskNumber
			if len(notifySet) == 0 && taskOwnerID != "" {
				notifySet[taskOwnerID] = true
			}
		}
	}
	woke := false
	senderLabel := firstNonEmptyTrimmed(sender.Name, sender.ID)
	for rid := range notifySet {
		if rid == "" || rid == sender.ID {
			continue
		}
		mem, err := coord.store.GetProjectMember(ctx, project.ID, rid)
		if err != nil || mem.Status != MemberActive {
			continue
		}
		inboxTaskID := ""
		content := FormatMessageEnvelope(msg)
		if ref.Kind == TargetWorkroom && ref.TaskID != "" {
			if rid == taskOwnerID {
				inboxTaskID = ref.TaskID
			} else if taskNumber > 0 {
				content = fmt.Sprintf("[任务工作间 #%d 协查通知（非当前负责人，请先只读查看并答复，勿直接抢占任务代码）]\n%s", taskNumber, content)
			}
		} else {
			inboxTaskID = resolveInboxTaskBinding(ctx, coord.store, project.ID, rid, ref.TaskID)
		}
		if coord.ScheduleAgentSteer(ctx, project.ID, rid, inboxTaskID, ref.Canonical, senderLabel) {
			continue
		}
		_, inserted, _ := coord.store.EnqueueInbox(ctx, InboxMessage{
			DedupKey:     fmt.Sprintf("msg:%s:%s", msg.ID, rid),
			ProjectID:    project.ID,
			TaskID:       inboxTaskID,
			TargetRoleID: rid,
			FromActor:    "role:" + sender.ID,
			SourceMsgID:  msg.ShortID,
			Content:      content,
		})
		if inserted {
			woke = true
		}
	}
	if woke {
		coord.Wake()
	}
}

func handleInboxCheck(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	view := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("view")))
	if view == "" {
		view = "all"
	}
	if view != "all" && view != "mentions" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "view must be 'all' or 'mentions'")
		return
	}
	summaries, err := coord.store.ListUnreadSummaries(r.Context(), caller.Project.ID, caller.Role.ID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "inbox_check_failed", err.Error())
		return
	}
	if view == "mentions" {
		summaries, err = filterMentionUnreadSummaries(r.Context(), coord.store, caller.Project.ID, caller.Role, summaries)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "inbox_check_failed", err.Error())
			return
		}
	}
	coord.RecordSteerConsumed(caller.Project.ID, caller.Role.ID, caller.Auth.TaskID, "")
	writeJSONOK(w, map[string]any{
		"ok":      true,
		"view":    view,
		"roleId":  caller.Role.ID,
		"unread":  summaries,
		"summary": FormatUnreadDigest(summaries),
	})
}

func handleMsgRead(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	q := r.URL.Query()
	rawTarget := strings.TrimSpace(q.Get("target"))
	if rawTarget == "" {
		rawTarget = "#group"
	}
	ref, err := ResolveTargetRef(r.Context(), coord.store, caller.Project.ID, rawTarget, "", caller.Task)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_target", err.Error())
		return
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	unreadOnly := q.Get("unread") == "1" || strings.EqualFold(q.Get("unread"), "true")
	includeSystem := q.Get("all") == "1" || strings.EqualFold(q.Get("all"), "true") || q.Get("include_system") == "1"
	var afterSeq, aroundSeq int64
	if unreadOnly {
		if cursor, cErr := coord.store.GetReadCursor(r.Context(), caller.Project.ID, caller.Role.ID, ref.Canonical); cErr == nil {
			afterSeq = cursor.LastReadSeq
		}
	}
	if around := strings.TrimSpace(q.Get("around")); around != "" {
		if m, mErr := coord.store.GetMessageByRef(r.Context(), caller.Project.ID, around); mErr == nil {
			aroundSeq = m.Seq
		}
	}
	msgs, err := coord.store.ListMessages(r.Context(), ListMessagesQuery{
		ProjectID: caller.Project.ID,
		Target:    ref.Canonical,
		AfterSeq:  afterSeq,
		AroundSeq: aroundSeq,
		Limit:     limit,
		ChatOnly:  !includeSystem && afterSeq > 0 && q.Get("include_system") == "0",
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "msg_read_failed", err.Error())
		return
	}
	maxBytes := 0
	if rawMax := strings.TrimSpace(q.Get("max_bytes")); rawMax != "" {
		if parsed, pErr := strconv.Atoi(rawMax); pErr == nil && parsed > 0 {
			maxBytes = parsed
		}
	} else if q.Get("compact") == "1" && aroundSeq == 0 {
		maxBytes = DefaultMsgReadMaxBytes
	}
	envelopes, truncated, omittedCount := applyMsgReadEnvelopeBudget(msgs, maxBytes)
	if len(envelopes) > 0 && aroundSeq == 0 {
		last := msgs[len(envelopes)-1]
		coord.ledger.RecordSeenForScope(caller.Project.ID, caller.Role.ID, callerLedgerScopeTaskID(caller), ref.Canonical, last.Seq)
		_ = coord.store.AdvanceReadCursor(r.Context(), caller.Project.ID, caller.Role.ID, ref.Canonical, last.Seq, last.ShortID)
	}
	coord.RecordSteerConsumed(caller.Project.ID, caller.Role.ID, caller.Auth.TaskID, ref.Canonical)
	resp := map[string]any{
		"ok":        true,
		"target":    ref.Canonical,
		"count":     len(envelopes),
		"envelopes": envelopes,
	}
	if truncated {
		resp["truncated"] = true
		if omittedCount > 0 {
			resp["omittedCount"] = omittedCount
		}
	}
	if q.Get("compact") != "1" {
		resp["messages"] = msgs
	}
	writeJSONOK(w, resp)
}

func handleMsgSearch(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	q := r.URL.Query()
	queryText := strings.TrimSpace(q.Get("q"))
	if queryText == "" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "query parameter q is required")
		return
	}
	target := strings.TrimSpace(q.Get("target"))
	if target != "" {
		ref, err := ResolveTargetRef(r.Context(), coord.store, caller.Project.ID, target, "", caller.Task)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_target", err.Error())
			return
		}
		target = ref.Canonical
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	msgs, err := coord.store.SearchMessages(r.Context(), caller.Project.ID, target, queryText, limit)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "msg_search_failed", err.Error())
		return
	}
	envelopes := make([]string, 0, len(msgs))
	for _, m := range msgs {
		envelopes = append(envelopes, FormatMessageEnvelope(m))
	}
	resp := map[string]any{
		"ok":        true,
		"query":     queryText,
		"count":     len(msgs),
		"envelopes": envelopes,
	}
	if q.Get("compact") != "1" {
		resp["messages"] = msgs
	}
	writeJSONOK(w, resp)
}

func handleChannelMembers(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	members, err := coord.store.ListProjectMembers(r.Context(), caller.Project.ID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "members_query_failed", err.Error())
		return
	}
	activeRuns, _ := coord.store.ListActiveRuns(r.Context(), caller.Project.ID)
	busyCounts := map[string]int{}
	for _, run := range activeRuns {
		busyCounts[run.RoleID]++
	}
	type memberView struct {
		RoleID            string       `json:"roleId"`
		Name              string       `json:"name"`
		Archetype         string       `json:"archetype,omitempty"`
		IsLeader          bool         `json:"isLeader"`
		ReviewerIsolation bool         `json:"reviewerIsolation,omitempty"`
		Specialties       string       `json:"specialties,omitempty"`
		MaxConcurrency    int          `json:"maxConcurrency"`
		Backend           string       `json:"backend"`
		Responsibilities  string       `json:"responsibilities"`
		Status            MemberStatus `json:"status"`
		Busy              bool         `json:"busy"`
		ActiveRunCount    int          `json:"activeRunCount"`
	}
	out := make([]memberView, 0, len(members))
	for _, m := range members {
		role, rErr := coord.store.GetRole(r.Context(), m.RoleID)
		if rErr != nil {
			continue
		}
		cnt := busyCounts[role.ID]
		out = append(out, memberView{
			RoleID:            role.ID,
			Name:              role.Name,
			Archetype:         role.Archetype,
			IsLeader:          role.IsLeader,
			ReviewerIsolation: role.ReviewerIsolation,
			Specialties:       role.Specialties,
			MaxConcurrency:    role.EffectiveMaxConcurrency(),
			Backend:           role.Backend,
			Responsibilities:  role.Responsibilities,
			Status:            m.Status,
			Busy:              cnt > 0,
			ActiveRunCount:    cnt,
		})
	}
	available := buildCandidateRoleViews(coord.buildCandidateRoles(r.Context(), caller.Project.ID))
	writeJSONOK(w, map[string]any{
		"ok":             true,
		"projectId":      caller.Project.ID,
		"members":        out,
		"availableRoles": available,
	})
}

func handleTargetFollow(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext, following bool) {
	var req struct {
		Target string `json:"target"`
		Task   string `json:"task"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	raw := strings.TrimSpace(req.Target)
	if raw == "" && strings.TrimSpace(req.Task) != "" {
		raw = "#group:#" + strings.TrimPrefix(strings.TrimSpace(req.Task), "#")
	}
	ref, err := ResolveTargetRef(r.Context(), coord.store, caller.Project.ID, raw, "", caller.Task)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_target", err.Error())
		return
	}
	if err := coord.store.SetTargetFollowing(r.Context(), caller.Project.ID, caller.Role.ID, ref.Canonical, following); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "follow_failed", err.Error())
		return
	}
	writeJSONOK(w, map[string]any{"ok": true, "target": ref.Canonical, "following": following})
}

func handleTaskList(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	q := r.URL.Query()
	status := strings.TrimSpace(q.Get("status"))
	owner := strings.TrimSpace(q.Get("owner"))
	if q.Get("mine") == "1" || strings.EqualFold(q.Get("mine"), "true") {
		owner = caller.Role.ID
	}
	tasks, err := coord.store.ListTasksFiltered(r.Context(), caller.Project.ID, status, owner)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "task_list_failed", err.Error())
		return
	}
	writeJSONOK(w, map[string]any{"ok": true, "tasks": tasks})
}

func handleTaskView(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	ref := strings.TrimSpace(r.URL.Query().Get("task"))
	if ref == "" {
		ref = strings.TrimSpace(r.URL.Query().Get("id"))
	}
	if ref == "" && caller.Task != nil {
		ref = caller.Task.ID
	}
	t, err := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, ref)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		writeJSONError(w, status, "task_not_found", err.Error())
		return
	}
	writeJSONOK(w, map[string]any{"ok": true, "task": t})
}

type taskCreatePayload struct {
	Title           string `json:"title"`
	Description     string `json:"description"`
	ToRoleID        string `json:"to_role_id"`
	Reason          string `json:"reason"`
	ParentTaskID    string `json:"parent_task_id"`
	BaseRef         string `json:"base_ref"`
	SourceMsgID     string `json:"source_msg_id"`
	ThreadRootMsgID string `json:"thread_root_msg_id"`
	SendDraft       string `json:"send_draft"`
	DiscardDraft    string `json:"discard_draft"`
}

type taskClaimPayload struct {
	Task         string `json:"task"`
	SendDraft    string `json:"send_draft"`
	DiscardDraft string `json:"discard_draft"`
}

func handleTaskCreate(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req taskCreatePayload
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	minBaseline, handled := resolveDraftRequest(w, coord.ledger, caller, "task_create", req.SendDraft, req.DiscardDraft, func(draftID string, saved taskCreatePayload) {
		req = saved
		req.SendDraft = draftID
	})
	if handled {
		return
	}

	if sourceRef := strings.TrimSpace(req.SourceMsgID); sourceRef != "" {
		tRef, tErr := resolveThreadRef(r.Context(), coord.store, caller.Project.ID, sourceRef, caller.Task)
		if tErr == nil {
			if enforceWriteHold(r.Context(), w, coord, caller, "task_create", tRef.Canonical, false, req, minBaseline) {
				return
			}
		}
	}

	baseRef, bErr := resolveOptionalBaseRef(r.Context(), coord.store, caller.Project.ID, req.BaseRef)
	if bErr != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_base_ref", bErr.Error())
		return
	}
	parentTaskID := resolveOptionalParentTaskID(r.Context(), coord.store, caller.Project.ID, req.ParentTaskID)
	task, inbox, err := coord.store.CreateTask(r.Context(), CreateTaskRequest{
		ProjectID:       caller.Project.ID,
		ParentTaskID:    parentTaskID,
		BaseRef:         baseRef,
		Title:           req.Title,
		Description:     req.Description,
		OwnerRoleID:     req.ToRoleID,
		AssigneeReason:  req.Reason,
		FromActor:       "role:" + caller.Role.ID,
		SourceMsgID:     req.SourceMsgID,
		ThreadRootMsgID: req.ThreadRootMsgID,
	})
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, task)
	if inbox != nil {
		coord.Wake()
	}
	resp := map[string]any{"ok": true, "task": task, "target": fmt.Sprintf("#group:#%d", task.TaskNumber)}
	if inbox != nil {
		resp["inboxId"] = inbox.ID
	}
	writeJSONOK(w, resp)
}

func handleTaskClaim(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req taskClaimPayload
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	minBaseline, handled := resolveDraftRequest(w, coord.ledger, caller, "task_claim", req.SendDraft, req.DiscardDraft, func(draftID string, saved taskClaimPayload) {
		if saved.Task != "" {
			req.Task = saved.Task
		}
		req.SendDraft = draftID
	})
	if handled {
		return
	}
	existing, err := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, req.Task)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	workroomTarget := fmt.Sprintf("#group:#%d", existing.TaskNumber)
	if enforceWriteHold(r.Context(), w, coord, caller, "task_claim", workroomTarget, true, req, minBaseline) {
		return
	}
	updated, canceledDecisions, err := coord.store.claimTaskWithCanceledDecisions(r.Context(), caller.Project.ID, req.Task, caller.Role.ID)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	_ = coord.StopTaskRunsForOtherRoles(r.Context(), caller.Project.ID, updated.ID, updated.OwnerRoleID, caller.Auth.RunID, "task_claimed")
	enqueueCanceledDecisionCardPatches(r.Context(), coord.store, coord.outbox, caller.Project.ChatID, caller.Role.GatewayID, canceledDecisions)
	_, _, _ = coord.store.AppendMessage(r.Context(), TeamMessage{
		ProjectID: caller.Project.ID, Target: workroomTarget,
		SenderType: "system", SenderID: caller.Role.ID, SenderName: caller.Role.Name,
		Kind: "system", Body: fmt.Sprintf("`%s` (%s) 认领了任务 #%d。", caller.Role.ID, caller.Role.Name, updated.TaskNumber), TaskID: updated.ID,
	})
	enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, updated)
	writeJSONOK(w, map[string]any{"ok": true, "task": updated, "target": workroomTarget})
}

func handleTaskUnclaim(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		Task string `json:"task"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	updated, canceledDecisions, err := coord.store.releaseTaskOwnerWithCanceledDecisions(r.Context(), caller.Project.ID, req.Task, caller.Role.ID, caller.Role.IsLeader, true, "unclaim")
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	_ = coord.StopTaskRunsForOtherRoles(r.Context(), caller.Project.ID, updated.ID, "", caller.Auth.RunID, "task_unclaimed")
	enqueueCanceledDecisionCardPatches(r.Context(), coord.store, coord.outbox, caller.Project.ChatID, caller.Role.GatewayID, canceledDecisions)
	workroomTarget := fmt.Sprintf("#group:#%d", updated.TaskNumber)
	unseen := collectAttachUnseen(r.Context(), coord.store, coord.ledger, caller, workroomTarget, true)
	enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, updated)
	resp := map[string]any{"ok": true, "task": updated}
	if unseen != nil {
		resp["freshness"] = unseen
	}
	writeJSONOK(w, resp)
}

type taskAssignPayload struct {
	Task         string `json:"task"`
	ToRoleID     string `json:"to_role_id"`
	Reason       string `json:"reason"`
	SendDraft    string `json:"send_draft"`
	DiscardDraft string `json:"discard_draft"`
}

func handleTaskAssign(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req taskAssignPayload
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	minBaseline, handled := resolveDraftRequest(w, coord.ledger, caller, "task_assign", req.SendDraft, req.DiscardDraft, func(draftID string, saved taskAssignPayload) {
		req = saved
		req.SendDraft = draftID
	})
	if handled {
		return
	}
	existing, err := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, req.Task)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	if !canCallerAssignTask(caller, req.ToRoleID) {
		writeJSONError(w, http.StatusForbidden, "forbidden", "普通成员不可绕过负责人直接转派给其他同事，请先执行 teamctl task update --status review 回报负责人，由负责人核对后统一转派。")
		return
	}
	workroomTarget := fmt.Sprintf("#group:#%d", existing.TaskNumber)
	if enforceWriteHold(r.Context(), w, coord, caller, "task_assign", workroomTarget, true, req, minBaseline) {
		return
	}
	updated, inbox, escalatedToLeader, canceledDecisions, err := executeTaskAssignWithArbitrationAndDecisions(r.Context(), coord, caller, existing, req)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	_ = coord.StopTaskRunsForOtherRoles(r.Context(), caller.Project.ID, updated.ID, updated.OwnerRoleID, caller.Auth.RunID, "task_reassigned")
	enqueueCanceledDecisionCardPatches(r.Context(), coord.store, coord.outbox, caller.Project.ChatID, caller.Role.GatewayID, canceledDecisions)
	_, _, _ = coord.store.AppendMessage(r.Context(), TeamMessage{
		ProjectID: caller.Project.ID, Target: workroomTarget,
		SenderType: "system", SenderID: caller.Role.ID, SenderName: caller.Role.Name,
		Kind: "system", Body: fmt.Sprintf("`%s` 将任务 #%d 交棒给 `%s`：%s", caller.Role.ID, updated.TaskNumber, updated.OwnerRoleID, updated.AssigneeReason), TaskID: updated.ID,
	})
	enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, updated)
	if inbox != nil {
		coord.Wake()
	}
	resp := map[string]any{"ok": true, "task": updated, "target": workroomTarget}
	if inbox != nil {
		resp["inboxId"] = inbox.ID
	}
	if escalatedToLeader {
		resp["escalatedToLeader"] = true
		resp["rejectCount"] = updated.RejectCount
	}
	writeJSONOK(w, resp)
}

func handleTaskAmend(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		Task        string `json:"task"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Restart     bool   `json:"restart"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	existing, err := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, req.Task)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = existing.Description
	}
	if desc == "" {
		desc = strings.TrimSpace(req.Title)
	}
	updated, err := coord.UpdateTaskSpec(r.Context(), UpdateTaskSpecRequest{
		TaskID:      existing.ID,
		Title:       req.Title,
		Description: desc,
		FromActor:   "role:" + caller.Role.ID,
		Restart:     req.Restart,
	})
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	workroomTarget := fmt.Sprintf("#group:#%d", updated.TaskNumber)
	unseen := collectAttachUnseen(r.Context(), coord.store, coord.ledger, caller, workroomTarget, true)
	enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, updated)
	resp := map[string]any{"ok": true, "task": updated}
	if unseen != nil {
		resp["freshness"] = unseen
	}
	writeJSONOK(w, resp)
}

func handleTaskReply(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		Task         string `json:"task"`
		Text         string `json:"text"`
		FilePath     string `json:"file"`
		ImagePath    string `json:"image"`
		SendDraft    string `json:"send_draft"`
		DiscardDraft string `json:"discard_draft"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(req.SendDraft) != "" || strings.TrimSpace(req.DiscardDraft) != "" {
		handleMsgSendUnified(w, r, coord, caller, msgSendPayload{
			SendDraft:    req.SendDraft,
			DiscardDraft: req.DiscardDraft,
		})
		return
	}
	taskRef := strings.TrimSpace(req.Task)
	if taskRef == "" && caller.Task != nil {
		taskRef = caller.Task.ID
	}
	t, err := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, taskRef)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	handleMsgSendUnified(w, r, coord, caller, msgSendPayload{
		Target:    fmt.Sprintf("#group:#%d", t.TaskNumber),
		Text:      req.Text,
		FilePath:  req.FilePath,
		ImagePath: req.ImagePath,
	})
}

func handleTaskRead(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	q := r.URL.Query()
	taskRef := strings.TrimSpace(q.Get("task"))
	if taskRef == "" && caller.Task != nil {
		taskRef = caller.Task.ID
	}
	t, err := coord.store.GetTaskByRef(r.Context(), caller.Project.ID, taskRef)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	cloned := r.Clone(r.Context())
	nq := cloned.URL.Query()
	nq.Set("target", fmt.Sprintf("#group:#%d", t.TaskNumber))
	cloned.URL.RawQuery = nq.Encode()
	handleMsgRead(w, cloned, coord, caller)
}

func writeTaskMutationErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrConflict):
		writeJSONError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, ErrInactiveMember), errors.Is(err, ErrInactiveProject), errors.Is(err, ErrForbidden):
		writeJSONError(w, http.StatusForbidden, "forbidden", err.Error())
	default:
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
	}
}

func writeJSONStatus(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
