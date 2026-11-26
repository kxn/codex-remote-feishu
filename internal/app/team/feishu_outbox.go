package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/cardkit"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
)

// FeishuOutboxClient delivers projected Feishu card/text operations.
// If it also implements feishu.IMFileSender / feishu.IMImageSender, OutboxKindFile / OutboxKindImage items are sent directly.
type FeishuOutboxClient interface {
	Apply(ctx context.Context, operations []feishu.Operation) error
}

type FeishuOutboxSender struct {
	client FeishuOutboxClient
}

func NewFeishuOutboxSender(client FeishuOutboxClient) *FeishuOutboxSender {
	return &FeishuOutboxSender{client: client}
}

func groupSurfaceSessionID(gatewayID, chatID string) string {
	gatewayID = strings.TrimSpace(gatewayID)
	chatID = strings.TrimSpace(chatID)
	if gatewayID == "" || chatID == "" {
		return ""
	}
	return feishuidentity.SurfaceRef{
		Platform:  feishuidentity.PlatformFeishu,
		GatewayID: gatewayID,
		ScopeKind: feishuidentity.ScopeKindChat,
		ScopeID:   chatID,
	}.SurfaceID()
}

func extractOutboxMediaPath(item OutboxItem) (string, error) {
	var payload struct {
		LocalPath string `json:"localPath"`
		Path      string `json:"path"`
		FilePath  string `json:"filePath"`
		ImagePath string `json:"imagePath"`
	}
	_ = json.Unmarshal([]byte(item.PayloadJSON), &payload)
	for _, cand := range []string{payload.LocalPath, payload.Path, payload.FilePath, payload.ImagePath} {
		if p := strings.TrimSpace(cand); p != "" {
			return p, nil
		}
	}
	return "", fmt.Errorf("missing media path on outbox item %s", item.ID)
}

func (s *FeishuOutboxSender) Send(ctx context.Context, item OutboxItem) (string, bool, error) {
	if s == nil || s.client == nil {
		return "", false, fmt.Errorf("feishu outbox client is not configured")
	}
	if strings.TrimSpace(item.GatewayID) == "" || strings.TrimSpace(item.ChatID) == "" {
		return "", false, fmt.Errorf("missing gateway_id or chat_id on outbox item %s", item.ID)
	}
	surfaceID := groupSurfaceSessionID(item.GatewayID, item.ChatID)

	if item.MsgKind == OutboxKindFile || item.MsgKind == OutboxKindImage {
		path, err := extractOutboxMediaPath(item)
		if err != nil {
			return "", false, err
		}
		if item.MsgKind == OutboxKindImage {
			imageSender, ok := s.client.(feishu.IMImageSender)
			if !ok {
				return "", false, fmt.Errorf("feishu client does not support image sending")
			}
			res, err := imageSender.SendIMImage(ctx, feishu.IMImageSendRequest{
				GatewayID:        item.GatewayID,
				SurfaceSessionID: surfaceID,
				ChatID:           item.ChatID,
				Path:             path,
			})
			if err != nil {
				return "", ClassifyFeishuOutboxError(err), err
			}
			return strings.TrimSpace(res.MessageID), false, nil
		}
		fileSender, ok := s.client.(feishu.IMFileSender)
		if !ok {
			return "", false, fmt.Errorf("feishu client does not support file sending")
		}
		res, err := fileSender.SendIMFile(ctx, feishu.IMFileSendRequest{
			GatewayID:        item.GatewayID,
			SurfaceSessionID: surfaceID,
			ChatID:           item.ChatID,
			Path:             path,
		})
		if err != nil {
			return "", ClassifyFeishuOutboxError(err), err
		}
		return strings.TrimSpace(res.MessageID), false, nil
	}

	op, err := buildOutboxOperation(item, surfaceID)
	if err != nil {
		return "", false, err
	}
	ops := []feishu.Operation{op}
	if err := s.client.Apply(ctx, ops); err != nil {
		return "", ClassifyFeishuOutboxError(err), err
	}
	return strings.TrimSpace(ops[0].MessageID), false, nil
}

func buildOutboxOperation(item OutboxItem, surfaceID string) (feishu.Operation, error) {
	switch item.MsgKind {
	case OutboxKindText:
		text := formatOutboxTextPayload(item.PayloadJSON)
		if text == "" {
			return feishu.Operation{}, fmt.Errorf("empty text outbox payload on %s", item.ID)
		}
		op := feishu.Operation{
			Kind:             feishu.OperationSendText,
			GatewayID:        item.GatewayID,
			SurfaceSessionID: surfaceID,
			ReceiveID:        item.ChatID,
			ReceiveIDType:    "chat_id",
			ChatID:           item.ChatID,
			Text:             text,
		}
		applyOutboxThreadRouting(&op, item)
		return op, nil

	case OutboxKindCard:
		var payload struct {
			DecisionID     string   `json:"decisionId"`
			DecisionKind   string   `json:"decisionKind"`
			Preview        string   `json:"preview"`
			ArtifactID     string   `json:"artifactId"`
			ArtifactKind   string   `json:"kind"`
			Version        int      `json:"version"`
			Summary        string   `json:"summary"`
			URL            string   `json:"url"`
			DocToken       string   `json:"docToken"`
			Question       string   `json:"question"`
			Options        []string `json:"options"`
			TaskID         string   `json:"taskId"`
			RoleID         string   `json:"roleId"`
			WorkroomTaskID string   `json:"workroomTaskId"`
			TaskNumber     int      `json:"taskNumber"`
			Status         string   `json:"status"`
			OwnerRoleID    string   `json:"ownerRoleId"`
			OwnerName      string   `json:"ownerName"`
			AssigneeReason string   `json:"assigneeReason"`
			SpecVersion    int      `json:"specVersion"`
			ResultSummary  string   `json:"resultSummary"`
			Title          string   `json:"title"`
			Subtitle       string   `json:"subtitle"`
			Body           string   `json:"body"`
		}
		if err := json.Unmarshal([]byte(item.PayloadJSON), &payload); err != nil {
			return feishu.Operation{}, fmt.Errorf("decode card payload: %w", err)
		}
		var op feishu.Operation
		switch {
		case strings.TrimSpace(payload.ArtifactID) != "":
			op = BuildArtifactCardOperation(ArtifactCardSpec{
				GatewayID:        item.GatewayID,
				SurfaceSessionID: surfaceID,
				ChatID:           item.ChatID,
				ArtifactID:       payload.ArtifactID,
				DecisionID:       payload.DecisionID,
				TaskID:           payload.TaskID,
				RoleID:           payload.RoleID,
				Title:            payload.Title,
				Kind:             payload.ArtifactKind,
				Version:          payload.Version,
				Summary:          payload.Summary,
				URL:              payload.URL,
				DocToken:         payload.DocToken,
			})
		case strings.TrimSpace(payload.DecisionID) != "":
			op = BuildDecisionCardOperation(DecisionCardSpec{
				GatewayID:        item.GatewayID,
				SurfaceSessionID: surfaceID,
				ChatID:           item.ChatID,
				DecisionID:       payload.DecisionID,
				DecisionKind:     payload.DecisionKind,
				Preview:          payload.Preview,
				TaskID:           payload.TaskID,
				RoleID:           payload.RoleID,
				Question:         payload.Question,
				Options:          payload.Options,
			})
		case strings.TrimSpace(payload.WorkroomTaskID) != "":
			op = BuildTaskAnchorCardOperation(TaskAnchorCardSpec{
				GatewayID:        item.GatewayID,
				SurfaceSessionID: surfaceID,
				ChatID:           item.ChatID,
				TaskID:           payload.WorkroomTaskID,
				TaskNumber:       payload.TaskNumber,
				Title:            payload.Title,
				Status:           payload.Status,
				OwnerRoleID:      payload.OwnerRoleID,
				OwnerName:        payload.OwnerName,
				AssigneeReason:   payload.AssigneeReason,
				SpecVersion:      payload.SpecVersion,
				ResultSummary:    payload.ResultSummary,
			}, false)
		default:
			title := strings.TrimSpace(payload.Title)
			if title == "" {
				title = "团队通知"
			}
			op = feishu.Operation{
				Kind:             feishu.OperationSendCard,
				GatewayID:        item.GatewayID,
				SurfaceSessionID: surfaceID,
				ReceiveID:        item.ChatID,
				ReceiveIDType:    "chat_id",
				ChatID:           item.ChatID,
				CardTitle:        title,
				CardSubtitle:     strings.TrimSpace(payload.Subtitle),
				CardBody:         strings.TrimSpace(payload.Body),
				CardThemeKey:     "info",
				CardUpdateMulti:  true,
			}
		}
		applyOutboxThreadRouting(&op, item)
		return op, nil

	case OutboxKindUpdateCard:
		var payload struct {
			MessageID      string `json:"messageId"`
			DecisionID     string `json:"decisionId"`
			Question       string `json:"question"`
			Decision       string `json:"decision"`
			DecidedBy      string `json:"decidedBy"`
			TaskID         string `json:"taskId"`
			RoleID         string `json:"roleId"`
			WorkroomTaskID string `json:"workroomTaskId"`
			TaskNumber     int    `json:"taskNumber"`
			Title          string `json:"title"`
			Status         string `json:"status"`
			OwnerRoleID    string `json:"ownerRoleId"`
			OwnerName      string `json:"ownerName"`
			AssigneeReason string `json:"assigneeReason"`
			SpecVersion    int    `json:"specVersion"`
			ResultSummary  string `json:"resultSummary"`
		}
		if err := json.Unmarshal([]byte(item.PayloadJSON), &payload); err != nil {
			return feishu.Operation{}, fmt.Errorf("decode update_card payload: %w", err)
		}
		if strings.TrimSpace(payload.MessageID) == "" {
			return feishu.Operation{}, fmt.Errorf("missing messageId for update_card outbox %s", item.ID)
		}
		if strings.TrimSpace(payload.WorkroomTaskID) != "" {
			return BuildTaskAnchorCardOperation(TaskAnchorCardSpec{
				GatewayID:        item.GatewayID,
				SurfaceSessionID: surfaceID,
				ChatID:           item.ChatID,
				MessageID:        payload.MessageID,
				TaskID:           payload.WorkroomTaskID,
				TaskNumber:       payload.TaskNumber,
				Title:            payload.Title,
				Status:           payload.Status,
				OwnerRoleID:      payload.OwnerRoleID,
				OwnerName:        payload.OwnerName,
				AssigneeReason:   payload.AssigneeReason,
				SpecVersion:      payload.SpecVersion,
				ResultSummary:    payload.ResultSummary,
			}, true), nil
		}
		op := BuildResolvedDecisionCardOperation(DecisionCardSpec{
			GatewayID:        item.GatewayID,
			SurfaceSessionID: surfaceID,
			ChatID:           item.ChatID,
			MessageID:        payload.MessageID,
			DecisionID:       payload.DecisionID,
			TaskID:           payload.TaskID,
			RoleID:           payload.RoleID,
			Question:         payload.Question,
		}, payload.Decision, payload.DecidedBy, true)
		return op, nil

	default:
		return feishu.Operation{}, fmt.Errorf("unsupported outbox kind %q", item.MsgKind)
	}
}

func applyOutboxThreadRouting(op *feishu.Operation, item OutboxItem) {
	if op == nil {
		return
	}
	if threadID := strings.TrimSpace(item.ThreadID); threadID != "" {
		op.ReplyToMessageID = threadID
		op.ReplyInThread = true
		return
	}
	if replyTo := strings.TrimSpace(item.ReplyToMsgID); replyTo != "" {
		op.ReplyToMessageID = replyTo
	}
}

func formatOutboxTextPayload(rawJSON string) string {
	var payload struct {
		Text       string `json:"text"`
		ArtifactID string `json:"artifactId"`
		Title      string `json:"title"`
		Version    int    `json:"version"`
		Summary    string `json:"summary"`
		URL        string `json:"url"`
		DocToken   string `json:"docToken"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &payload); err != nil {
		return ""
	}
	if text := strings.TrimSpace(payload.Text); text != "" {
		return text
	}
	if strings.TrimSpace(payload.Title) == "" && strings.TrimSpace(payload.ArtifactID) == "" {
		return ""
	}
	var b strings.Builder
	title := strings.TrimSpace(payload.Title)
	if title == "" {
		title = payload.ArtifactID
	}
	if payload.Version > 0 {
		fmt.Fprintf(&b, "[交付物] %s (v%d)", title, payload.Version)
	} else {
		fmt.Fprintf(&b, "[交付物] %s", title)
	}
	if summary := strings.TrimSpace(payload.Summary); summary != "" {
		fmt.Fprintf(&b, "\n%s", summary)
	}
	if u := strings.TrimSpace(payload.URL); u != "" {
		fmt.Fprintf(&b, "\n文档链接: %s", u)
	} else if tok := strings.TrimSpace(payload.DocToken); tok != "" {
		fmt.Fprintf(&b, "\n文档 Token: %s", tok)
	}
	return b.String()
}

type DecisionCardSpec struct {
	GatewayID        string
	SurfaceSessionID string
	ChatID           string
	MessageID        string
	DecisionID       string
	DecisionKind     string
	Preview          string
	TaskID           string
	RoleID           string
	Question         string
	Options          []string
}

func BuildDecisionCardOperation(spec DecisionCardSpec) feishu.Operation {
	surfaceID := strings.TrimSpace(spec.SurfaceSessionID)
	if surfaceID == "" {
		surfaceID = groupSurfaceSessionID(spec.GatewayID, spec.ChatID)
	}
	var bodyLines []string
	if spec.RoleID != "" || spec.TaskID != "" {
		meta := make([]string, 0, 2)
		if spec.RoleID != "" {
			meta = append(meta, "发起角色：`"+spec.RoleID+"`")
		}
		if spec.TaskID != "" {
			meta = append(meta, "任务：`"+spec.TaskID+"`")
		}
		bodyLines = append(bodyLines, strings.Join(meta, "  |  "))
	}
	bodyLines = append(bodyLines, strings.TrimSpace(spec.Question))
	if prev := strings.TrimSpace(spec.Preview); prev != "" {
		bodyLines = append(bodyLines, "**待发送/执行内容预览（确认前零发送 `sent=0`）**：\n```text\n"+prev+"\n```")
	}

	options := spec.Options
	if len(options) == 0 {
		if strings.TrimSpace(spec.DecisionKind) == "external_commit" {
			options = []string{"确认执行", "取消"}
		} else if strings.TrimSpace(spec.DecisionKind) == "artifact_review" {
			options = []string{"验收通过"}
		} else {
			options = []string{"同意推进", "暂缓/需调整"}
		}
	}
	buttons := make([]map[string]any, 0, len(options))
	for i, opt := range options {
		opt = strings.TrimSpace(opt)
		if opt == "" {
			continue
		}
		btnType := "default"
		if i == 0 {
			btnType = "primary"
		}
		callbackValue := map[string]any{
			frontstagecontract.CardActionPayloadKeyKind:             frontstagecontract.CardActionKindTeamDecision,
			frontstagecontract.CardActionPayloadKeyDecisionID:       spec.DecisionID,
			frontstagecontract.CardActionPayloadKeyOptionID:         opt,
			frontstagecontract.CardActionPayloadKeySurfaceSessionID: surfaceID,
		}
		buttons = append(buttons, map[string]any{
			"tag":  "button",
			"type": btnType,
			"text": cardkit.PlainText(opt),
			"behaviors": []map[string]any{{
				"type":  "callback",
				"value": callbackValue,
			}},
		})
	}
	var elements []map[string]any
	if group := cardkit.ButtonGroupElement(buttons); len(group) > 0 {
		elements = append(elements, group)
	}
	cardTitle := "需要确认决策"
	cardSub := "点击按钮或直接回复本消息"
	cardTheme := "approval"
	switch strings.TrimSpace(spec.DecisionKind) {
	case "external_commit":
		cardTitle = "外部操作确认（确认前不会发送）"
		cardSub = "请核对预览内容后点击确认执行或回复调整建议"
		cardTheme = "warn"
	case "artifact_review":
		cardTitle = "交付物待验收"
		cardSub = "点击「验收通过」或直接回复本卡片提出修改意见"
	}
	return feishu.Operation{
		Kind:             feishu.OperationSendCard,
		GatewayID:        spec.GatewayID,
		SurfaceSessionID: surfaceID,
		ReceiveID:        spec.ChatID,
		ReceiveIDType:    "chat_id",
		ChatID:           spec.ChatID,
		CardTitle:        cardTitle,
		CardSubtitle:     cardSub,
		CardBody:         strings.Join(bodyLines, "\n\n"),
		CardThemeKey:     cardTheme,
		CardElements:     elements,
		CardUpdateMulti:  true,
	}
}

func BuildResolvedDecisionCardOperation(spec DecisionCardSpec, decisionText, decidedBy string, asUpdate bool) feishu.Operation {
	surfaceID := strings.TrimSpace(spec.SurfaceSessionID)
	if surfaceID == "" {
		surfaceID = groupSurfaceSessionID(spec.GatewayID, spec.ChatID)
	}
	var b strings.Builder
	if q := strings.TrimSpace(spec.Question); q != "" {
		fmt.Fprintf(&b, "**问题**：%s\n\n", q)
	}
	fmt.Fprintf(&b, "**已选决定**：%s", strings.TrimSpace(decisionText))
	if who := strings.TrimSpace(decidedBy); who != "" {
		fmt.Fprintf(&b, "\n\n确认人：`%s`", who)
	}
	kind := feishu.OperationSendCard
	if asUpdate {
		kind = feishu.OperationUpdateCard
	}
	return feishu.Operation{
		Kind:             kind,
		GatewayID:        spec.GatewayID,
		SurfaceSessionID: surfaceID,
		ReceiveID:        spec.ChatID,
		ReceiveIDType:    "chat_id",
		ChatID:           spec.ChatID,
		MessageID:        spec.MessageID,
		CardTitle:        "✅ 已确认",
		CardBody:         b.String(),
		CardThemeKey:     "success",
		CardUpdateMulti:  true,
	}
}

// NewDecisionCardSentHook persists card_msg_id back into human_decisions once
// the outbox worker has delivered the decision card to Feishu (and composes
// task workroom card ID + message ID persistence).
func NewDecisionCardSentHook(store *Store) func(context.Context, OutboxItem, string) {
	return NewTeamOutboxSentHook(store)
}

func ClassifyFeishuOutboxError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := feishu.ExtractPermissionGap(err); ok {
		return false
	}
	if _, ok := feishu.ExtractRateLimit(err); ok {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		if apiErr.Code == 230429 || apiErr.Code == 99991400 ||
			apiErr.StatusCode == http.StatusTooManyRequests ||
			apiErr.StatusCode == http.StatusRequestTimeout ||
			apiErr.StatusCode >= 500 {
			return true
		}
		if apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 {
			return false
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "230429") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "broken pipe") ||
		strings.Contains(lower, "temporarily unavailable")
}
