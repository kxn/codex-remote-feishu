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
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/cardkit"
	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
)

// FeishuOutboxClient delivers projected Feishu card/text operations.
// If it also implements feishu.IMFileSender / feishu.IMImageSender, OutboxKindFile / OutboxKindImage items are sent directly.
type FeishuOutboxClient interface {
	Apply(ctx context.Context, operations []feishu.Operation) error
}

type FeishuOutboxSender struct {
	client                  FeishuOutboxClient
	previewer               previewpkg.FinalBlockPreviewService
	remotePreviewStager     RemotePreviewStager
	exchangeMediaResolver   ExchangeMediaResolver
	exchangePreviewResolver ExchangePreviewResolver
	store                   *Store
	workspaces              *WorkspaceManager
	previewTimeout          time.Duration
	secondChanceTimeout     time.Duration
	applyTimeout            time.Duration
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
		if strings.HasPrefix(path, "exchange://") && s.exchangeMediaResolver != nil {
			stagedPath, cleanup, rErr := s.exchangeMediaResolver(ctx, path)
			if rErr != nil {
				return "", false, rErr
			}
			if cleanup != nil {
				defer cleanup()
			}
			path = stagedPath
		}
		replyTo, inThread := resolveOutboxReplyTarget(item)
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
				ReplyToMessageID: replyTo,
				ReplyInThread:    inThread,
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
			ReplyToMessageID: replyTo,
			ReplyInThread:    inThread,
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
	if item.MsgKind == OutboxKindCard && s.store != nil {
		var meta struct {
			DecisionID string `json:"decisionId"`
		}
		if json.Unmarshal([]byte(item.PayloadJSON), &meta) == nil && strings.TrimSpace(meta.DecisionID) != "" {
			if dec, dErr := s.store.GetDecision(ctx, meta.DecisionID); dErr == nil && dec.Status != DecisionPending {
				return "", false, nil
			}
		}
	}
	var (
		previewPrep teamCardPreviewPreparation
		opForPatch  feishu.Operation
	)
	if (op.Kind == feishu.OperationSendCard || op.Kind == feishu.OperationUpdateCard) && strings.TrimSpace(op.CardBody) != "" {
		previewPrep = s.prepareCardBodyForSend(ctx, item, &op)
		if previewPrep.rewriteErr != nil {
			opForPatch = feishu.CloneOperationForCardMutation(op)
		}
	}
	ops := []feishu.Operation{op}
	if err := s.client.Apply(ctx, ops); err != nil {
		return "", ClassifyFeishuOutboxError(err), err
	}
	externalMsgID := strings.TrimSpace(ops[0].MessageID)
	if previewPrep.shouldScheduleSecondChance(opForPatch, externalMsgID) {
		go s.runSecondChanceCardPreviewPatch(previewPrep, opForPatch, externalMsgID)
	}
	return externalMsgID, false, nil
}

type outboxCardPayload struct {
	TeamMsgID      string   `json:"teamMsgId,omitempty"`
	MessageID      string   `json:"messageId,omitempty"`
	DecisionID     string   `json:"decisionId,omitempty"`
	DecisionKind   string   `json:"decisionKind,omitempty"`
	Context        string   `json:"context,omitempty"`
	Preview        string   `json:"preview,omitempty"`
	ArtifactID     string   `json:"artifactId,omitempty"`
	ArtifactKind   string   `json:"kind,omitempty"`
	Version        int      `json:"version,omitempty"`
	Summary        string   `json:"summary,omitempty"`
	URL            string   `json:"url,omitempty"`
	DocToken       string   `json:"docToken,omitempty"`
	Question       string   `json:"question,omitempty"`
	Options        []string `json:"options,omitempty"`
	Decision       string   `json:"decision,omitempty"`
	DecidedBy      string   `json:"decidedBy,omitempty"`
	TaskID         string   `json:"taskId,omitempty"`
	RoleID         string   `json:"roleId,omitempty"`
	RoleName       string   `json:"roleName,omitempty"`
	MentionOpenID  string   `json:"mentionOpenId,omitempty"`
	WorkroomTaskID string   `json:"workroomTaskId,omitempty"`
	TaskNumber     int      `json:"taskNumber,omitempty"`
	Status         string   `json:"status,omitempty"`
	OwnerRoleID    string   `json:"ownerRoleId,omitempty"`
	OwnerName      string   `json:"ownerName,omitempty"`
	AssigneeReason string   `json:"assigneeReason,omitempty"`
	SpecVersion    int      `json:"specVersion,omitempty"`
	ResultSummary  string   `json:"resultSummary,omitempty"`
	Title          string   `json:"title,omitempty"`
	Subtitle       string   `json:"subtitle,omitempty"`
	Body           string   `json:"body,omitempty"`
	Theme          string   `json:"theme,omitempty"`
}

func (p outboxCardPayload) decisionSpec(gatewayID, surfaceID, chatID string) DecisionCardSpec {
	return DecisionCardSpec{
		GatewayID:        gatewayID,
		SurfaceSessionID: surfaceID,
		ChatID:           chatID,
		MessageID:        p.MessageID,
		DecisionID:       p.DecisionID,
		DecisionKind:     p.DecisionKind,
		Context:          p.Context,
		Preview:          p.Preview,
		TaskID:           p.TaskID,
		TaskNumber:       p.TaskNumber,
		RoleID:           p.RoleID,
		RoleName:         p.RoleName,
		MentionOpenID:    p.MentionOpenID,
		Question:         p.Question,
		Options:          p.Options,
	}
}

func (p outboxCardPayload) taskAnchorSpec(gatewayID, surfaceID, chatID string) TaskAnchorCardSpec {
	return TaskAnchorCardSpec{
		GatewayID:        gatewayID,
		SurfaceSessionID: surfaceID,
		ChatID:           chatID,
		MessageID:        p.MessageID,
		TaskID:           p.WorkroomTaskID,
		TaskNumber:       p.TaskNumber,
		Title:            p.Title,
		Status:           p.Status,
		OwnerRoleID:      p.OwnerRoleID,
		OwnerName:        p.OwnerName,
		AssigneeReason:   p.AssigneeReason,
		SpecVersion:      p.SpecVersion,
		ResultSummary:    p.ResultSummary,
	}
}

func marshalOutboxCardPayload(p outboxCardPayload) string {
	raw, _ := json.Marshal(p)
	return string(raw)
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
			AttentionUserID:  extractOutboxMentionOpenID(item.PayloadJSON),
		}
		applyOutboxThreadRouting(&op, item)
		return op, nil

	case OutboxKindCard:
		var payload outboxCardPayload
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
				TaskNumber:       payload.TaskNumber,
				RoleID:           payload.RoleID,
				RoleName:         payload.RoleName,
				MentionOpenID:    payload.MentionOpenID,
				Title:            payload.Title,
				Kind:             payload.ArtifactKind,
				Version:          payload.Version,
				Summary:          payload.Summary,
				URL:              payload.URL,
				DocToken:         payload.DocToken,
			})
		case strings.TrimSpace(payload.DecisionID) != "":
			op = BuildDecisionCardOperation(payload.decisionSpec(item.GatewayID, surfaceID, item.ChatID))
		case strings.TrimSpace(payload.WorkroomTaskID) != "":
			op = BuildTaskAnchorCardOperation(payload.taskAnchorSpec(item.GatewayID, surfaceID, item.ChatID), false)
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
				CardThemeKey:     firstNonEmptyTrimmed(payload.Theme, "final"),
				CardUpdateMulti:  true,
				AttentionUserID:  validFeishuOpenID(payload.MentionOpenID),
			}
		}
		applyOutboxThreadRouting(&op, item)
		return op, nil

	case OutboxKindUpdateCard:
		var payload outboxCardPayload
		if err := json.Unmarshal([]byte(item.PayloadJSON), &payload); err != nil {
			return feishu.Operation{}, fmt.Errorf("decode update_card payload: %w", err)
		}
		if strings.TrimSpace(payload.MessageID) == "" {
			return feishu.Operation{}, fmt.Errorf("missing messageId for update_card outbox %s", item.ID)
		}
		if strings.TrimSpace(payload.WorkroomTaskID) != "" {
			return BuildTaskAnchorCardOperation(payload.taskAnchorSpec(item.GatewayID, surfaceID, item.ChatID), true), nil
		}
		return BuildResolvedDecisionCardOperation(payload.decisionSpec(item.GatewayID, surfaceID, item.ChatID), payload.Decision, payload.DecidedBy, true), nil

	default:
		return feishu.Operation{}, fmt.Errorf("unsupported outbox kind %q", item.MsgKind)
	}
}

func resolveOutboxReplyTarget(item OutboxItem) (replyTo string, inThread bool) {
	if threadID := strings.TrimSpace(item.ThreadID); threadID != "" {
		return threadID, true
	}
	if reply := strings.TrimSpace(item.ReplyToMsgID); reply != "" {
		return reply, false
	}
	return "", false
}

func applyOutboxThreadRouting(op *feishu.Operation, item OutboxItem) {
	if op == nil {
		return
	}
	if replyTo, inThread := resolveOutboxReplyTarget(item); replyTo != "" {
		op.ReplyToMessageID = replyTo
		op.ReplyInThread = inThread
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

func extractOutboxMentionOpenID(rawJSON string) string {
	var payload struct {
		MentionOpenID string `json:"mentionOpenId"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &payload); err != nil {
		return ""
	}
	return validFeishuOpenID(payload.MentionOpenID)
}

func validFeishuOpenID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "ou_") {
		return ""
	}
	return trimmed
}

func formatCardTaskRef(taskNumber int, taskID string) string {
	if taskNumber > 0 {
		return fmt.Sprintf("#%d", taskNumber)
	}
	return strings.TrimSpace(taskID)
}

func truncateCardMarkdown(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if maxRunes <= 0 || trimmed == "" {
		return trimmed
	}
	runes := []rune(trimmed)
	if len(runes) <= maxRunes {
		return trimmed
	}
	return strings.TrimRight(string(runes[:maxRunes-1]), "\n ") + "\n…"
}

type DecisionCardSpec struct {
	GatewayID        string
	SurfaceSessionID string
	ChatID           string
	MessageID        string
	DecisionID       string
	DecisionKind     string
	Context          string
	Preview          string
	TaskID           string
	TaskNumber       int
	RoleID           string
	RoleName         string
	MentionOpenID    string
	Question         string
	Options          []string
}

func BuildDecisionCardOperation(spec DecisionCardSpec) feishu.Operation {
	surfaceID := strings.TrimSpace(spec.SurfaceSessionID)
	if surfaceID == "" {
		surfaceID = groupSurfaceSessionID(spec.GatewayID, spec.ChatID)
	}
	var bodyLines []string
	roleLabel := firstNonEmptyTrimmed(spec.RoleName, spec.RoleID)
	taskLabel := formatCardTaskRef(spec.TaskNumber, spec.TaskID)
	if roleLabel != "" || taskLabel != "" {
		meta := make([]string, 0, 2)
		if roleLabel != "" {
			meta = append(meta, "发起角色：`"+roleLabel+"`")
		}
		if taskLabel != "" {
			meta = append(meta, "任务：`"+taskLabel+"`")
		}
		bodyLines = append(bodyLines, strings.Join(meta, "  |  "))
	}
	bodyLines = append(bodyLines, strings.TrimSpace(spec.Question))
	if ctxText := truncateCardMarkdown(spec.Context, 3500); ctxText != "" {
		bodyLines = append(bodyLines, ctxText)
	}
	if prev := strings.TrimSpace(spec.Preview); prev != "" {
		bodyLines = append(bodyLines, "**待发送/执行内容预览（确认前零发送 `sent=0`）**：\n```text\n"+prev+"\n```")
	}

	decisionKind := strings.TrimSpace(spec.DecisionKind)
	options := spec.Options
	if len(options) == 0 {
		switch decisionKind {
		case "external_commit":
			options = []string{"确认执行", "取消"}
		case "artifact_review":
			options = []string{"验收通过"}
		default:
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
	if decisionKind != "artifact_review" {
		if commentForm := buildDecisionCommentFormElement(spec.DecisionID, surfaceID); len(commentForm) > 0 {
			elements = append(elements, map[string]any{"tag": "hr"}, commentForm)
		}
	}
	cardTitle := "需要确认决策"
	cardSub := "点击选项、填写补充意见，或直接在群底回复"
	cardTheme := "approval"
	switch decisionKind {
	case "external_commit":
		cardTitle = "外部操作确认（确认前不会发送）"
		cardSub = "请核对预览内容后点击确认、填意见，或直接在群底回复"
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
		AttentionUserID:  validFeishuOpenID(spec.MentionOpenID),
	}
}

func buildDecisionCommentFormElement(decisionID, surfaceID string) map[string]any {
	input := map[string]any{
		"tag":         "input",
		"name":        "comment",
		"input_type":  "multiline_text",
		"rows":        2,
		"auto_resize": true,
		"max_rows":    4,
		"width":       "fill",
		"placeholder": cardkit.PlainText("选项不合适？在此输入你的补充或新方案..."),
	}
	submitBtn := map[string]any{
		"tag":              "button",
		"name":             "decision_comment_submit",
		"type":             "default",
		"text":             cardkit.PlainText("提交补充意见"),
		"disabled":         false,
		"form_action_type": "submit",
		"behaviors": []map[string]any{{
			"type": "callback",
			"value": map[string]any{
				frontstagecontract.CardActionPayloadKeyKind:             frontstagecontract.CardActionKindTeamDecision,
				frontstagecontract.CardActionPayloadKeyDecisionID:       decisionID,
				frontstagecontract.CardActionPayloadKeySurfaceSessionID: surfaceID,
			},
		}},
	}
	buttonRow := cardkit.ButtonGroupElement([]map[string]any{submitBtn})
	if len(buttonRow) == 0 {
		return nil
	}
	return map[string]any{
		"tag":      "form",
		"name":     sanitizeDecisionFormName(decisionID),
		"elements": []map[string]any{input, buttonRow},
	}
}

func sanitizeDecisionFormName(decisionID string) string {
	trimmed := strings.TrimSpace(decisionID)
	if trimmed == "" {
		return "decision_comment_form"
	}
	var b strings.Builder
	b.WriteString("decision_comment_form_")
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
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
	cardTitle := "✅ 已确认"
	cardTheme := "success"
	who := strings.TrimSpace(decidedBy)
	if who == "system:superseded" || who == "system:canceled" {
		if who == "system:canceled" {
			cardTitle = "⚪ 已取消"
		} else {
			cardTitle = "⚪ 已被新方案取代"
		}
		cardTheme = "info"
		fmt.Fprintf(&b, "**状态**：%s", strings.TrimSpace(decisionText))
	} else {
		fmt.Fprintf(&b, "**已选决定**：%s", strings.TrimSpace(decisionText))
		if who != "" {
			fmt.Fprintf(&b, "\n\n确认人：`%s`", who)
		}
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
		CardTitle:        cardTitle,
		CardBody:         b.String(),
		CardThemeKey:     cardTheme,
		CardUpdateMulti:  true,
	}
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
