package team

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type TaskAnchorCardSpec struct {
	GatewayID        string `json:"gatewayId,omitempty"`
	SurfaceSessionID string `json:"surfaceSessionId,omitempty"`
	ChatID           string `json:"chatId,omitempty"`
	MessageID        string `json:"messageId,omitempty"`
	TaskID           string `json:"workroomTaskId"`
	TaskNumber       int    `json:"taskNumber"`
	Title            string `json:"title"`
	Status           string `json:"status"`
	OwnerRoleID      string `json:"ownerRoleId,omitempty"`
	OwnerName        string `json:"ownerName,omitempty"`
	AssigneeReason   string `json:"assigneeReason,omitempty"`
	SpecVersion      int    `json:"specVersion,omitempty"`
	ResultSummary    string `json:"resultSummary,omitempty"`
}

func BuildTaskAnchorCardOperation(spec TaskAnchorCardSpec, asUpdate bool) feishu.Operation {
	surfaceID := strings.TrimSpace(spec.SurfaceSessionID)
	if surfaceID == "" {
		surfaceID = groupSurfaceSessionID(spec.GatewayID, spec.ChatID)
	}
	ownerLabel := strings.TrimSpace(spec.OwnerName)
	if ownerLabel == "" {
		ownerLabel = strings.TrimSpace(spec.OwnerRoleID)
	}
	if ownerLabel == "" {
		ownerLabel = "待认领"
	}

	var lines []string
	lines = append(lines, fmt.Sprintf("**状态**：%s  |  **负责人**：%s  |  **版本**：v%d",
		taskStatusDisplay(TaskStatus(spec.Status)), ownerLabel, maxInt(spec.SpecVersion, 1)))
	if reason := strings.TrimSpace(spec.AssigneeReason); reason != "" {
		lines = append(lines, "**交棒说明**："+reason)
	}
	if summary := strings.TrimSpace(spec.ResultSummary); summary != "" {
		lines = append(lines, "**最新结论**："+compactLine(summary, 280))
	}
	lines = append(lines, fmt.Sprintf("💬 在本卡片下回复即进入任务工作间 `#group:#%d`（过程讨论不刷屏主群）。", spec.TaskNumber))

	kind := feishu.OperationSendCard
	if asUpdate {
		kind = feishu.OperationUpdateCard
	}
	theme := "info"
	switch TaskStatus(spec.Status) {
	case TaskDone:
		theme = "success"
	case TaskFailed, TaskCanceled:
		theme = "danger"
	case TaskWaitingHuman, TaskReview:
		theme = "approval"
	case TaskRunning:
		theme = "active"
	}

	return feishu.Operation{
		Kind:             kind,
		GatewayID:        spec.GatewayID,
		SurfaceSessionID: surfaceID,
		ReceiveID:        spec.ChatID,
		ReceiveIDType:    "chat_id",
		ChatID:           spec.ChatID,
		MessageID:        spec.MessageID,
		CardTitle:        fmt.Sprintf("任务 #%d · %s", spec.TaskNumber, strings.TrimSpace(spec.Title)),
		CardSubtitle:     fmt.Sprintf("#group:#%d", spec.TaskNumber),
		CardBody:         strings.Join(lines, "\n\n"),
		CardThemeKey:     theme,
		CardUpdateMulti:  true,
	}
}

func taskStatusDisplay(status TaskStatus) string {
	switch status {
	case TaskPending:
		return "待认领 / 待执行"
	case TaskRunning:
		return "进行中"
	case TaskReview:
		return "待验收"
	case TaskWaitingHuman:
		return "等待人类拍板"
	case TaskDone:
		return "已完成"
	case TaskFailed:
		return "失败"
	case TaskCanceled:
		return "已取消"
	default:
		return string(status)
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// NewTeamOutboxSentHook persists external Feishu message IDs for decisions,
// task anchor workroom cards, and team_messages records once sent.
func NewTeamOutboxSentHook(store *Store) func(context.Context, OutboxItem, string) {
	return func(ctx context.Context, item OutboxItem, externalMsgID string) {
		externalMsgID = strings.TrimSpace(externalMsgID)
		if store == nil || externalMsgID == "" {
			return
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(item.PayloadJSON), &payload); err != nil {
			return
		}
		if decID, _ := payload["decisionId"].(string); strings.TrimSpace(decID) != "" {
			_ = store.UpdateDecisionCardMsgID(ctx, decID, externalMsgID)
		}
		if taskID, _ := payload["workroomTaskId"].(string); strings.TrimSpace(taskID) != "" && item.MsgKind == OutboxKindCard {
			_ = store.UpdateTaskWorkroomCardMsgID(ctx, taskID, externalMsgID)
		}
		if msgID, _ := payload["teamMsgId"].(string); strings.TrimSpace(msgID) != "" {
			_ = store.UpdateMessageFeishuID(ctx, msgID, externalMsgID)
		}
	}
}

// NewTeamOutboxFailedHook surfaces permanent delivery failures for blocking human
// decision cards and media attachments by falling back to a plain-text prompt so
// waiting tasks or failed deliveries do not disappear silently.
func NewTeamOutboxFailedHook(store *Store) func(context.Context, OutboxItem, string) {
	return func(ctx context.Context, item OutboxItem, errMsg string) {
		if store == nil || strings.TrimSpace(item.ChatID) == "" || strings.TrimSpace(item.GatewayID) == "" {
			return
		}
		if item.MsgKind == OutboxKindFile || item.MsgKind == OutboxKindImage {
			var mediaPayload struct {
				Path      string `json:"path"`
				LocalPath string `json:"localPath"`
				TaskID    string `json:"taskId"`
				RoleID    string `json:"roleId"`
			}
			_ = json.Unmarshal([]byte(item.PayloadJSON), &mediaPayload)
			label := firstNonEmptyTrimmed(mediaPayload.LocalPath, mediaPayload.Path)
			if base := filepath.Base(label); base != "" && base != "." {
				label = base
			}
			kindLabel := "文件"
			if item.MsgKind == OutboxKindImage {
				kindLabel = "图片"
			}
			fallbackPayload, _ := json.Marshal(map[string]any{
				"text":   fmt.Sprintf("⚠️ %s投递失败（%s）：%s", kindLabel, firstNonEmptyTrimmed(label, "附件"), firstNonEmptyTrimmed(errMsg, "发送失败")),
				"taskId": mediaPayload.TaskID,
				"roleId": mediaPayload.RoleID,
			})
			_, _ = store.EnqueueOutbox(ctx, OutboxItem{
				GatewayID:   item.GatewayID,
				ChatID:      item.ChatID,
				ThreadID:    item.ThreadID,
				MsgKind:     OutboxKindText,
				PayloadJSON: string(fallbackPayload),
			})
			return
		}
		if item.MsgKind != OutboxKindCard {
			return
		}
		var payload outboxCardPayload
		if err := json.Unmarshal([]byte(item.PayloadJSON), &payload); err != nil {
			return
		}
		decID := strings.TrimSpace(payload.DecisionID)
		if decID == "" {
			return
		}
		dec, err := store.GetDecision(ctx, decID)
		if err != nil || dec.Status != DecisionPending || dec.DecisionKind == "artifact_review" {
			return
		}
		var body strings.Builder
		fmt.Fprintf(&body, "⚠️ 决策卡片投递失败（%s），请直接在群里文字回复决定：\n", firstNonEmptyTrimmed(errMsg, "发送失败"))
		if q := strings.TrimSpace(dec.Question); q != "" {
			fmt.Fprintf(&body, "问题：%s", q)
		}
		if len(payload.Options) > 0 {
			fmt.Fprintf(&body, "\n可选项：%s", strings.Join(payload.Options, " / "))
		}
		fallbackPayload, _ := json.Marshal(map[string]any{
			"text":   body.String(),
			"taskId": dec.TaskID,
			"roleId": payload.RoleID,
		})
		_, _ = store.EnqueueOutbox(ctx, OutboxItem{
			GatewayID:   item.GatewayID,
			ChatID:      item.ChatID,
			ThreadID:    item.ThreadID,
			MsgKind:     OutboxKindText,
			PayloadJSON: string(fallbackPayload),
		})
	}
}

func enqueueTaskAnchorSync(ctx context.Context, coord *Coordinator, fallbackGatewayID string, project Project, task Task) {
	if coord == nil || coord.store == nil || strings.TrimSpace(project.ChatID) == "" || task.TaskNumber <= 0 {
		return
	}
	coord.NotifyStatusCard(project.ID, true)
	gatewayID := ""
	// PATCH /im/v1/messages/{id} fails with 230001 if sent by a different bot
	// than the creator. Prefer the original card author, then Leader's gateway.
	if msgID := strings.TrimSpace(task.WorkroomCardMsgID); msgID != "" {
		if authorGW, err := coord.store.GetOutboxGatewayByExternalMsgID(ctx, msgID); err == nil && authorGW != "" {
			gatewayID = authorGW
		}
	}
	if gatewayID == "" && project.LeaderRoleID != "" {
		if leader, err := coord.store.GetRole(ctx, project.LeaderRoleID); err == nil {
			gatewayID = strings.TrimSpace(leader.GatewayID)
		}
	}
	if gatewayID == "" {
		gatewayID = strings.TrimSpace(fallbackGatewayID)
	}
	ownerName := ""
	if task.OwnerRoleID != "" {
		if r, err := coord.store.GetRole(ctx, task.OwnerRoleID); err == nil {
			ownerName = r.Name
			if gatewayID == "" {
				gatewayID = strings.TrimSpace(r.GatewayID)
			}
		}
	}
	if gatewayID == "" {
		return
	}
	spec := TaskAnchorCardSpec{
		MessageID:      strings.TrimSpace(task.WorkroomCardMsgID),
		TaskID:         task.ID,
		TaskNumber:     task.TaskNumber,
		Title:          task.Title,
		Status:         string(task.Status),
		OwnerRoleID:    task.OwnerRoleID,
		OwnerName:      ownerName,
		AssigneeReason: task.AssigneeReason,
		SpecVersion:    task.SpecVersion,
		ResultSummary:  task.ResultSummary,
	}
	msgKind := OutboxKindCard
	threadID := strings.TrimSpace(task.ThreadRootMsgID)
	if strings.TrimSpace(task.WorkroomCardMsgID) != "" {
		msgKind = OutboxKindUpdateCard
		threadID = ""
	}
	payloadBytes, _ := json.Marshal(spec)
	if msgKind == OutboxKindCard {
		if handled, err := coord.store.UpsertOrDedupePendingWorkroomAnchor(ctx, gatewayID, project.ChatID, threadID, task.ID, string(payloadBytes)); err == nil && handled {
			if coord.outbox != nil {
				coord.outbox.Wake()
			}
			return
		}
	}
	if _, err := coord.store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID:   gatewayID,
		ChatID:      project.ChatID,
		ThreadID:    threadID,
		MsgKind:     msgKind,
		PayloadJSON: string(payloadBytes),
	}); err == nil && coord.outbox != nil {
		coord.outbox.Wake()
	}
}

func recordInboundFeishuMessage(
	ctx context.Context,
	store *Store,
	project Project,
	action control.Action,
	msgID, content, attachmentsJSON, resolvedTaskID string,
) (TeamMessage, string) {
	if store == nil || strings.TrimSpace(content) == "" {
		return TeamMessage{}, "#group"
	}
	target := "#group"
	sourceMsgID := ""
	taskID := strings.TrimSpace(resolvedTaskID)

	for _, cid := range candidateReplyMessageIDs(action) {
		if t, err := store.FindTaskByWorkroomCardMsgID(ctx, project.ID, cid); err == nil && t.TaskNumber > 0 {
			target = fmt.Sprintf("#group:#%d", t.TaskNumber)
			if taskID == "" {
				taskID = t.ID
			}
			sourceMsgID = cid
			break
		}
	}
	if target == "#group" {
		rootCandidate := ""
		if action.Inbound != nil {
			rootCandidate = strings.TrimSpace(action.Inbound.RootMessageID)
			if rootCandidate == "" {
				rootCandidate = strings.TrimSpace(action.Inbound.ParentMessageID)
			}
			if rootCandidate == "" {
				rootCandidate = strings.TrimSpace(action.Inbound.ThreadID)
			}
		}
		if rootCandidate == "" {
			rootCandidate = strings.TrimSpace(action.TargetMessageID)
		}
		if rootCandidate != "" && rootCandidate != msgID {
			sourceMsgID = rootCandidate
			if rootMsg, err := store.GetMessageByRef(ctx, project.ID, rootCandidate); err == nil {
				if rootMsg.Target != "#group" && rootMsg.Target != "" {
					target = rootMsg.Target
				} else if rootMsg.ShortID != "" {
					target = "#group:" + rootMsg.ShortID
				}
			} else if t, tErr := store.FindTaskByThreadRoot(ctx, project.ID, rootCandidate); tErr == nil && t.TaskNumber > 0 {
				target = fmt.Sprintf("#group:#%d", t.TaskNumber)
				if taskID == "" {
					taskID = t.ID
				}
			}
		}
	}

	senderID := strings.TrimSpace(action.ActorUserID)
	if senderID == "" {
		senderID = "human"
	}
	saved, _, err := store.AppendMessage(ctx, TeamMessage{
		ProjectID:       project.ID,
		Target:          target,
		SenderType:      "human",
		SenderID:        senderID,
		Kind:            "chat",
		Body:            content,
		FeishuMsgID:     msgID,
		SourceMsgID:     sourceMsgID,
		TaskID:          taskID,
		AttachmentsJSON: attachmentsJSON,
	})
	if err != nil {
		return TeamMessage{}, target
	}
	return saved, saved.Target
}
