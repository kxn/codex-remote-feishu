package team

import (
	"encoding/json"
	"net/http"
	"strings"
)

func handleDecisionAsk(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	var req struct {
		TaskID         string   `json:"task_id"`
		FromDecisionID string   `json:"from_decision_id"`
		DecisionKind   string   `json:"decision_kind"`
		Context        string   `json:"context"`
		Preview        string   `json:"preview"`
		Question       string   `json:"question"`
		Options        []string `json:"options"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if caller.Auth.IsTemporaryHelper {
		writeJSONError(w, http.StatusForbidden, "forbidden", "temporary helpers cannot ask blocking group decisions")
		return
	}

	fromDecisionID := strings.TrimSpace(req.FromDecisionID)
	leaderID := strings.TrimSpace(caller.Project.LeaderRoleID)
	isDistinctWorker := !caller.Role.IsLeader && leaderID != "" && leaderID != caller.Role.ID

	if isDistinctWorker {
		if fromDecisionID != "" {
			writeJSONError(w, http.StatusForbidden, "forbidden", "只有团队负责人可以使用 --from 将上报升级给人类")
			return
		}
		taskID, tErr := resolveOptionalTaskID(r.Context(), coord, caller, req.TaskID)
		if tErr != nil {
			writeTaskMutationErr(w, tErr)
			return
		}
		decisionKind := firstNonEmptyTrimmed(req.DecisionKind, "decision")
		optsBytes, _ := json.Marshal(req.Options)
		dec, inbox, deduped, err := coord.store.CreateLeaderEscalation(r.Context(), HumanDecision{
			ID:                NewID("dec"),
			ProjectID:         caller.Project.ID,
			TaskID:            taskID,
			RequestedByRoleID: caller.Role.ID,
			DecisionKind:      decisionKind,
			Context:           strings.TrimSpace(req.Context),
			Question:          strings.TrimSpace(req.Question),
			OptionsJSON:       string(optsBytes),
		}, leaderID, caller.Role.Name)
		if err != nil {
			writeTaskMutationErr(w, err)
			return
		}
		coord.RecordDecisionAsked(caller.Auth.RunID)
		if taskID != "" {
			if updatedTask, gErr := coord.store.GetTask(r.Context(), taskID); gErr == nil {
				enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, updatedTask)
			}
		}
		coord.NotifyStatusCard(caller.Project.ID, true)
		if inbox != nil {
			coord.Wake()
		}
		resp := map[string]any{
			"ok":        true,
			"escalated": true,
			"decision":  dec,
			"nextStep":  "已上报负责人裁定，请立即结束本轮等待负责人回复或放行，切勿越级继续操作。",
		}
		if deduped {
			resp["deduped"] = true
		}
		writeJSONOK(w, resp)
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
	var parentHop int
	if fromDecisionID != "" {
		parent, pErr := coord.store.GetDecision(r.Context(), fromDecisionID)
		if pErr != nil {
			writeTaskMutationErr(w, pErr)
			return
		}
		if parent.ProjectID != caller.Project.ID || parent.Status != DecisionPendingLeader || parent.EscalationHop >= MaxDecisionEscalationHops {
			writeJSONError(w, http.StatusBadRequest, "invalid_escalation_parent", "上报单不存在、已结单或已达到最大上报层级")
			return
		}
		if taskID == "" {
			taskID = parent.TaskID
		}
		parentHop = parent.EscalationHop + 1
	}

	decisionKind := firstNonEmptyTrimmed(req.DecisionKind, "decision")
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
		ParentDecisionID:  fromDecisionID,
		EscalationHop:     parentHop,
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

func handleDecisionResolve(w http.ResponseWriter, r *http.Request, coord *Coordinator, caller callerContext) {
	if !caller.Role.IsLeader && caller.Role.ID != strings.TrimSpace(caller.Project.LeaderRoleID) {
		writeJSONError(w, http.StatusForbidden, "forbidden", "只有团队负责人可以裁定成员上报")
		return
	}
	var req struct {
		ID         string `json:"id"`
		DecisionID string `json:"decision_id"`
		Decision   string `json:"decision"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	decID := firstNonEmptyTrimmed(req.DecisionID, req.ID)
	dec, inbox, err := coord.store.ResolveLeaderEscalation(r.Context(), decID, req.Decision, caller.Role.ID, caller.Role.Name)
	if err != nil {
		writeTaskMutationErr(w, err)
		return
	}
	if dec.TaskID != "" {
		if updatedTask, gErr := coord.store.GetTask(r.Context(), dec.TaskID); gErr == nil {
			enqueueTaskAnchorSync(r.Context(), coord, caller.Role.GatewayID, caller.Project, updatedTask)
		}
	}
	coord.NotifyStatusCard(caller.Project.ID, true)
	if inbox != nil {
		coord.Wake()
	}
	writeJSONOK(w, map[string]any{
		"ok":       true,
		"decision": dec,
	})
}
