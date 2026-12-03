package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"strings"
	"time"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkapplication "github.com/larksuite/oapi-sdk-go/v3/service/application/v6"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/cardkit"
	gatewaypkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/gateway"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	oversizedCardMessage          = "内容太多了，后面的内容已省略。"
	feishuPostTransportLimitBytes = 30_000
)

func (g *LiveGateway) Start(ctx context.Context, handler ActionHandler) error {
	g.refreshBotIdentity(ctx)
	inboundLane := gatewaypkg.NewSurfaceInboundLane(ctx, g.inboundEnv(), gatewayDispatcher(handler))
	dispatch := dispatcher.NewEventDispatcher("", "")
	dispatch.OnP2MessageReceiveV1(func(ctx context.Context, event *larkim.P2MessageReceiveV1) error {
		return gatewaypkg.HandleInboundMessageEvent(ctx, g.inboundEnv(), event, inboundLane, gatewayDispatcher(handler))
	})
	dispatch.OnP2MessageRecalledV1(func(ctx context.Context, event *larkim.P2MessageRecalledV1) error {
		return gatewaypkg.HandleInboundMessageRecalledEvent(ctx, g.inboundEnv(), event, inboundLane, gatewayDispatcher(handler))
	})
	dispatch.OnP2MessageReactionCreatedV1(func(ctx context.Context, event *larkim.P2MessageReactionCreatedV1) error {
		return gatewaypkg.HandleInboundMessageReactionCreatedEvent(ctx, g.inboundEnv(), event, inboundLane, gatewayDispatcher(handler))
	})
	dispatch.OnP2ChatMemberBotAddedV1(func(ctx context.Context, event *larkim.P2ChatMemberBotAddedV1) error {
		action, ok := gatewaypkg.ParseBotAddedToGroupEvent(g.inboundEnv(), event)
		if !ok {
			return nil
		}
		return handleGatewayEventAction(ctx, action, handler)
	})
	dispatch.OnP2ChatMemberBotDeletedV1(func(ctx context.Context, event *larkim.P2ChatMemberBotDeletedV1) error {
		action, ok := gatewaypkg.ParseBotRemovedFromGroupEvent(g.inboundEnv(), event)
		if !ok {
			return nil
		}
		return handleGatewayEventAction(ctx, action, handler)
	})
	dispatch.OnP2CardActionTrigger(func(ctx context.Context, event *larkcallback.CardActionTriggerEvent) (*larkcallback.CardActionTriggerResponse, error) {
		action, ok := gatewaypkg.ParseCardActionTriggerEvent(g.routingEnv(), event)
		if ok {
			return handleCardActionTrigger(ctx, action, handler)
		}
		return &larkcallback.CardActionTriggerResponse{}, nil
	})
	dispatch.OnP2BotMenuV6(func(ctx context.Context, event *larkapplication.P2BotMenuV6) error {
		action, ok := gatewaypkg.ParseMenuEvent(g.config.GatewayID, event)
		if !ok {
			return nil
		}
		return handleGatewayEventAction(ctx, action, handler)
	})
	return newGatewayWSRunner(g.config, dispatch, g.emitState).Run(ctx)
}

func (g *LiveGateway) refreshBotIdentity(ctx context.Context) {
	if g == nil || strings.TrimSpace(g.currentBotOpenID()) != "" {
		return
	}
	if strings.TrimSpace(g.config.AppID) == "" || strings.TrimSpace(g.config.AppSecret) == "" {
		return
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	info, err := GetBotInfo(lookupCtx, g.config)
	if err != nil {
		log.Printf("feishu bot identity lookup failed: gateway=%s err=%v", strings.TrimSpace(g.config.GatewayID), err)
		return
	}
	g.setBotOpenID(info.OpenID)
}

func handleGatewayEventAction(ctx context.Context, action control.Action, handler ActionHandler) error {
	if shouldAcknowledgeGatewayActionImmediately(action) {
		go handler(context.Background(), action)
		return nil
	}
	handler(ctx, action)
	return nil
}

func handleCardActionTrigger(ctx context.Context, action control.Action, handler ActionHandler) (*larkcallback.CardActionTriggerResponse, error) {
	if shouldAcknowledgeCardActionImmediately(action) {
		go handler(context.Background(), action)
		return &larkcallback.CardActionTriggerResponse{}, nil
	}
	if result := handler(ctx, action); result != nil {
		if response := callbackCardResponse(result); response != nil {
			return response, nil
		}
	}
	return &larkcallback.CardActionTriggerResponse{}, nil
}

func shouldAcknowledgeGatewayActionImmediately(action control.Action) bool {
	switch action.Kind {
	case control.ActionTextMessage,
		control.ActionImageMessage,
		control.ActionFileMessage,
		control.ActionReactionCreated,
		control.ActionMessageRecalled:
		return false
	default:
		// Command, menu, button and request-control actions do not currently rely
		// on a synchronous callback payload. Ack them immediately so long-running
		// control flows do not get redelivered by Feishu.
		return true
	}
}

func shouldAcknowledgeCardActionImmediately(action control.Action) bool {
	if control.SupportsFeishuSynchronousCurrentCardReplacement(action) {
		return false
	}
	return shouldAcknowledgeGatewayActionImmediately(action)
}

func callbackCardResponse(result *ActionResult) *larkcallback.CardActionTriggerResponse {
	if result == nil || result.ReplaceCurrentCard == nil {
		return nil
	}
	card := result.ReplaceCurrentCard
	if card.Kind != OperationSendCard {
		return nil
	}
	return &larkcallback.CardActionTriggerResponse{
		Card: &larkcallback.Card{
			// New-style card.action.trigger callback responses use `raw` for JSON cards.
			Type: "raw",
			Data: trimCardPayloadForInlineCallback(renderOperationCard(*card, cardEnvelopeV2)),
		},
	}
}

func (g *LiveGateway) SetStateHook(hook func(GatewayState, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stateHook = hook
}

func (g *LiveGateway) emitState(state GatewayState, err error) {
	g.mu.Lock()
	hook := g.stateHook
	g.mu.Unlock()
	if hook != nil {
		hook(state, err)
	}
}

func (g *LiveGateway) Apply(ctx context.Context, operations []Operation) error {
	for i := range operations {
		operation := &operations[i]
		if operation.GatewayID != "" && gatewaypkg.NormalizeGatewayID(operation.GatewayID) != g.config.GatewayID {
			return fmt.Errorf("gateway apply mismatch: operation gateway=%s gateway=%s", operation.GatewayID, g.config.GatewayID)
		}
		if err := g.applyOne(ctx, operation); err != nil {
			return err
		}
	}
	return nil
}

func (g *LiveGateway) applyOne(ctx context.Context, operation *Operation) error {
	switch operation.Kind {
	case OperationSendText:
		msgType, content, err := sendTextPayload(*operation)
		if err != nil {
			return err
		}
		receiveID, receiveIDType := operation.ReceiveID, operation.ReceiveIDType
		if receiveID == "" || receiveIDType == "" {
			receiveID, receiveIDType = gatewaypkg.ResolveReceiveTarget(operation.ChatID, "")
		}
		if receiveID == "" || receiveIDType == "" {
			return fmt.Errorf("send text failed: missing receive target")
		}
		if strings.TrimSpace(operation.ReplyToMessageID) != "" {
			if operation.ReplyInThread {
				fn := g.replyMessageInThreadFn
				if fn == nil {
					fn = g.replyMessageFn
				}
				resp, err := fn(ctx, operation.ReplyToMessageID, msgType, content)
				if err != nil {
					return err
				}
				if resp == nil {
					return fmt.Errorf("feishu reply in thread returned empty response")
				}
				if !resp.Success() {
					return newAPIError("im.v1.message.reply", resp.ApiResp, resp.CodeError)
				}
				if resp.Data != nil {
					operation.MessageID = xutil.StringValue(resp.Data.MessageId)
					g.recordSurfaceMessage(operation.MessageID, operation.SurfaceSessionID)
				}
				return nil
			}
			resp, err := g.replyMessageFn(ctx, operation.ReplyToMessageID, msgType, content)
			if err == nil && resp != nil && resp.Success() {
				if resp.Data != nil {
					operation.MessageID = xutil.StringValue(resp.Data.MessageId)
					g.recordSurfaceMessage(operation.MessageID, operation.SurfaceSessionID)
				}
				return nil
			}
			log.Printf(
				"feishu text reply fallback: surface=%s reply_to=%s err=%v code=%d msg=%s",
				operation.SurfaceSessionID,
				operation.ReplyToMessageID,
				err,
				replyRespCode(resp),
				replyRespMsg(resp),
			)
		}
		resp, err := g.createMessageFn(ctx, receiveIDType, receiveID, msgType, content)
		if err != nil {
			return err
		}
		if !resp.Success() {
			return newAPIError("im.v1.message.create", resp.ApiResp, resp.CodeError)
		}
		if resp.Data != nil {
			operation.MessageID = xutil.StringValue(resp.Data.MessageId)
			g.recordSurfaceMessage(operation.MessageID, operation.SurfaceSessionID)
		}
		return nil
	case OperationSendCard:
		card, err := json.Marshal(trimCardPayloadForMessageTransport(renderOperationCard(*operation, operation.effectiveCardEnvelope())))
		if err != nil {
			return err
		}
		receiveID, receiveIDType := operation.ReceiveID, operation.ReceiveIDType
		if receiveID == "" || receiveIDType == "" {
			receiveID, receiveIDType = gatewaypkg.ResolveReceiveTarget(operation.ChatID, "")
		}
		if receiveID == "" || receiveIDType == "" {
			return fmt.Errorf("send card failed: missing receive target")
		}
		if strings.TrimSpace(operation.ReplyToMessageID) != "" {
			if operation.ReplyInThread {
				fn := g.replyMessageInThreadFn
				if fn == nil {
					fn = g.replyMessageFn
				}
				resp, err := fn(ctx, operation.ReplyToMessageID, "interactive", string(card))
				if err != nil {
					return err
				}
				if resp == nil {
					return fmt.Errorf("feishu reply in thread returned empty response")
				}
				if !resp.Success() {
					return newAPIError("im.v1.message.reply", resp.ApiResp, resp.CodeError)
				}
				if resp.Data != nil {
					operation.MessageID = xutil.StringValue(resp.Data.MessageId)
					g.recordSurfaceMessage(operation.MessageID, operation.SurfaceSessionID)
				}
				return nil
			}
			resp, err := g.replyMessageFn(ctx, operation.ReplyToMessageID, "interactive", string(card))
			if err == nil && resp != nil && resp.Success() {
				if resp.Data != nil {
					operation.MessageID = xutil.StringValue(resp.Data.MessageId)
					g.recordSurfaceMessage(operation.MessageID, operation.SurfaceSessionID)
				}
				return nil
			}
			log.Printf(
				"feishu reply fallback: surface=%s reply_to=%s err=%v code=%d msg=%s",
				operation.SurfaceSessionID,
				operation.ReplyToMessageID,
				err,
				replyRespCode(resp),
				replyRespMsg(resp),
			)
		}
		resp, err := g.createMessageFn(ctx, receiveIDType, receiveID, "interactive", string(card))
		if err != nil {
			return err
		}
		if !resp.Success() {
			return newAPIError("im.v1.message.create", resp.ApiResp, resp.CodeError)
		}
		if resp.Data != nil {
			operation.MessageID = xutil.StringValue(resp.Data.MessageId)
			g.recordSurfaceMessage(operation.MessageID, operation.SurfaceSessionID)
		}
		return nil
	case OperationUpdateCard:
		messageID := strings.TrimSpace(operation.MessageID)
		if messageID == "" {
			return fmt.Errorf("update card failed: missing message id")
		}
		updateContext := fmt.Sprintf(
			"surface=%s chat=%s message=%s title=%q",
			strings.TrimSpace(operation.SurfaceSessionID),
			strings.TrimSpace(operation.ChatID),
			messageID,
			strings.TrimSpace(operation.CardTitle),
		)
		card, err := json.Marshal(trimCardPayloadForMessageTransport(renderOperationCard(*operation, operation.effectiveCardEnvelope())))
		if err != nil {
			return err
		}
		resp, err := g.patchMessageFn(ctx, messageID, string(card))
		if err != nil {
			return fmt.Errorf("update card failed: %s: %w", updateContext, err)
		}
		if !resp.Success() {
			return fmt.Errorf("update card failed: %s: %w", updateContext, newAPIError("im.v1.message.patch", resp.ApiResp, resp.CodeError))
		}
		return nil
	case OperationSendImage:
		receiveID, receiveIDType := operation.ReceiveID, operation.ReceiveIDType
		if receiveID == "" || receiveIDType == "" {
			receiveID, receiveIDType = gatewaypkg.ResolveReceiveTarget(operation.ChatID, "")
		}
		if receiveID == "" || receiveIDType == "" {
			return fmt.Errorf("send image failed: missing receive target")
		}
		imageKey, err := g.uploadOperationImage(ctx, *operation)
		if err != nil {
			return err
		}
		body, _ := json.Marshal(map[string]string{"image_key": imageKey})
		if strings.TrimSpace(operation.ReplyToMessageID) != "" {
			resp, err := g.replyMessageFn(ctx, operation.ReplyToMessageID, "image", string(body))
			if err == nil && resp != nil && resp.Success() {
				if resp.Data != nil {
					operation.MessageID = xutil.StringValue(resp.Data.MessageId)
					g.recordSurfaceMessage(operation.MessageID, operation.SurfaceSessionID)
				}
				return nil
			}
			log.Printf(
				"feishu image reply fallback: surface=%s reply_to=%s err=%v code=%d msg=%s",
				operation.SurfaceSessionID,
				operation.ReplyToMessageID,
				err,
				replyRespCode(resp),
				replyRespMsg(resp),
			)
		}
		resp, err := g.createMessageFn(ctx, receiveIDType, receiveID, "image", string(body))
		if err != nil {
			return err
		}
		if !resp.Success() {
			return newAPIError("im.v1.message.create", resp.ApiResp, resp.CodeError)
		}
		if resp.Data != nil {
			operation.MessageID = xutil.StringValue(resp.Data.MessageId)
			g.recordSurfaceMessage(operation.MessageID, operation.SurfaceSessionID)
		}
		return nil
	case OperationDeleteMessage:
		if strings.TrimSpace(operation.MessageID) == "" {
			return nil
		}
		resp, err := g.deleteMessageFn(ctx, operation.MessageID)
		if err != nil {
			if resp != nil && ignoredMissingMessageDeleteError(resp.Code, resp.Msg) {
				g.mu.Lock()
				delete(g.messages, operation.MessageID)
				g.mu.Unlock()
				return nil
			}
			return err
		}
		g.mu.Lock()
		delete(g.messages, operation.MessageID)
		g.mu.Unlock()
		return nil
	case OperationAddReaction:
		if operation.MessageID == "" {
			return nil
		}
		resp, err := g.createReactionFn(ctx, operation.MessageID, operation.EmojiType)
		if err != nil {
			if resp != nil && ignoredMissingReactionCreateError(resp.Code, resp.Msg) {
				return nil
			}
			return err
		}
		g.mu.Lock()
		if resp.Data != nil && resp.Data.ReactionId != nil {
			g.reactions[reactionKey(operation.MessageID, operation.EmojiType)] = *resp.Data.ReactionId
		}
		g.mu.Unlock()
		return nil
	case OperationRemoveReaction:
		g.mu.Lock()
		reactionID := g.reactions[reactionKey(operation.MessageID, operation.EmojiType)]
		g.mu.Unlock()
		if reactionID == "" {
			return nil
		}
		resp, err := g.deleteReactionFn(ctx, operation.MessageID, reactionID)
		if err != nil {
			if resp != nil && ignoredMissingReactionDeleteError(resp.Code, resp.Msg) {
				g.mu.Lock()
				delete(g.reactions, reactionKey(operation.MessageID, operation.EmojiType))
				g.mu.Unlock()
				return nil
			}
			return err
		}
		g.mu.Lock()
		delete(g.reactions, reactionKey(operation.MessageID, operation.EmojiType))
		g.mu.Unlock()
		return nil
	default:
		return nil
	}
}

func sendTextPayload(operation Operation) (string, string, error) {
	attentionUserID := strings.TrimSpace(operation.AttentionUserID)
	if operation.TextMarkdown {
		var rows [][]feishuPostNode
		if attentionUserID != "" {
			rows = append(rows, []feishuPostNode{{Tag: "at", UserID: attentionUserID}})
		}
		rows = append(rows, []feishuPostNode{{Tag: "md", Text: operation.Text}})
		body, err := json.Marshal(feishuLocalizedPostContent{ZhCN: feishuPostContent{Content: rows}})
		if err != nil {
			return "", "", err
		}
		wireBody, err := json.Marshal(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(xutil.FirstNonEmpty(operation.ReceiveID, operation.ChatID)).
			MsgType("post").Content(string(body)).Build())
		if err != nil {
			return "", "", err
		}
		if len(wireBody) <= feishuPostTransportLimitBytes {
			return "post", string(body), nil
		}
		// Post has a 30 KB limit; keep the original text transport for larger output.
		text := operation.Text
		if attentionUserID != "" {
			text = "<at user_id=\"" + html.EscapeString(attentionUserID) + "\"></at>\n" + text
		}
		body, err = json.Marshal(feishuTextContent{Text: text})
		return "text", string(body), err
	}
	text := strings.TrimSpace(operation.Text)
	if attentionUserID == "" {
		if text == "" {
			return "text", `{"text":""}`, nil
		}
		body, err := json.Marshal(feishuTextContent{Text: text})
		if err != nil {
			return "", "", err
		}
		return "text", string(body), nil
	}
	nodes := []feishuPostNode{
		{
			Tag:    "at",
			UserID: attentionUserID,
		},
	}
	if text != "" {
		nodes = append(nodes, feishuPostNode{
			Tag:  "text",
			Text: "\n" + text,
		})
	}
	post := feishuLocalizedPostContent{
		ZhCN: feishuPostContent{
			Content: [][]feishuPostNode{nodes},
		},
	}
	body, err := json.Marshal(post)
	if err != nil {
		return "", "", err
	}
	return "post", string(body), nil
}

func trimCardPayloadForInlineCallback(payload map[string]any) map[string]any {
	return trimCardPayloadWithMeasure(payload, feishuInlineCallbackTransportFits)
}

func trimCardPayloadForMessageTransport(payload map[string]any) map[string]any {
	return trimCardPayloadWithMeasure(payload, feishuInteractiveMessageTransportFits)
}

func trimCardPayloadWithMeasure(payload map[string]any, fits func(map[string]any) bool) map[string]any {
	if len(payload) == 0 || fits == nil || fits(payload) {
		return payload
	}
	elements, path, ok := extractCardPayloadElements(payload)
	if !ok {
		return payload
	}
	blocks := partitionCardPayloadBlocks(elements)
	if len(blocks) == 0 {
		return payload
	}
	makeCandidate := func(keep int) map[string]any {
		candidate := cardkit.CloneMap(payload)
		trimmed := flattenCardPayloadBlocks(trimTrailingHeaderBlocks(blocks[:keep]))
		trimmed = append(trimmed, map[string]any{
			"tag":     "markdown",
			"content": oversizedCardMessage,
		})
		setCardPayloadElements(candidate, path, trimmed)
		return candidate
	}
	lo, hi := 0, len(blocks)-1
	var best map[string]any
	for lo <= hi {
		mid := lo + (hi-lo)/2
		candidate := makeCandidate(mid)
		if fits(candidate) {
			best = candidate
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best != nil {
		return best
	}
	return payload
}

type cardPayloadBlock struct {
	Elements []map[string]any
}

func partitionCardPayloadBlocks(elements []map[string]any) []cardPayloadBlock {
	blocks := make([]cardPayloadBlock, 0, len(elements))
	current := make([]map[string]any, 0, 2)
	flush := func() {
		if len(current) == 0 {
			return
		}
		block := cardPayloadBlock{Elements: make([]map[string]any, 0, len(current))}
		for _, element := range current {
			block.Elements = append(block.Elements, cardkit.CloneMap(element))
		}
		blocks = append(blocks, block)
		current = nil
	}
	for _, element := range elements {
		switch {
		case isCardSectionHeaderElement(element):
			flush()
			current = append(current, cardkit.CloneMap(element))
		case startsNewCardPayloadBlock(current, element):
			flush()
			current = append(current, cardkit.CloneMap(element))
		default:
			current = append(current, cardkit.CloneMap(element))
		}
	}
	flush()
	return blocks
}

func startsNewCardPayloadBlock(current []map[string]any, next map[string]any) bool {
	if len(current) == 0 {
		return true
	}
	if isCardSectionHeaderElement(next) {
		return true
	}
	tag := strings.TrimSpace(cardkit.StringValue(next["tag"]))
	if tag == "" {
		return false
	}
	if tag != "markdown" {
		return true
	}
	first := current[0]
	firstTag := strings.TrimSpace(cardkit.StringValue(first["tag"]))
	if firstTag == "" {
		return false
	}
	if firstTag != "markdown" {
		return false
	}
	if isCardSectionHeaderElement(first) {
		return false
	}
	return true
}

func trimTrailingHeaderBlocks(blocks []cardPayloadBlock) []cardPayloadBlock {
	trimmed := blocks
	for len(trimmed) > 0 && isHeaderOnlyCardPayloadBlock(trimmed[len(trimmed)-1]) {
		trimmed = trimmed[:len(trimmed)-1]
	}
	return trimmed
}

func isHeaderOnlyCardPayloadBlock(block cardPayloadBlock) bool {
	return len(block.Elements) == 1 && isCardSectionHeaderElement(block.Elements[0])
}

func flattenCardPayloadBlocks(blocks []cardPayloadBlock) []map[string]any {
	total := 0
	for _, block := range blocks {
		total += len(block.Elements)
	}
	elements := make([]map[string]any, 0, total)
	for _, block := range blocks {
		for _, element := range block.Elements {
			elements = append(elements, cardkit.CloneMap(element))
		}
	}
	return elements
}

func isCardSectionHeaderElement(element map[string]any) bool {
	if strings.TrimSpace(cardkit.StringValue(element["tag"])) != "markdown" {
		return false
	}
	content := strings.TrimSpace(cardkit.StringValue(element["content"]))
	if content == "" || strings.Contains(content, "\n") {
		return false
	}
	return strings.HasPrefix(content, "**") && strings.HasSuffix(content, "**")
}

func extractCardPayloadElements(payload map[string]any) ([]map[string]any, string, bool) {
	if body, _ := payload["body"].(map[string]any); len(body) != 0 {
		if elements, ok := cardPayloadElementsSlice(body["elements"]); ok {
			return elements, "body.elements", true
		}
	}
	if elements, ok := cardPayloadElementsSlice(payload["elements"]); ok {
		return elements, "elements", true
	}
	return nil, "", false
}

func cardPayloadElementsSlice(raw any) ([]map[string]any, bool) {
	switch typed := raw.(type) {
	case []map[string]any:
		return typed, true
	case []any:
		elements := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			element, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			elements = append(elements, element)
		}
		return elements, true
	default:
		return nil, false
	}
}

func setCardPayloadElements(payload map[string]any, path string, elements []map[string]any) {
	cloned := make([]map[string]any, 0, len(elements))
	for _, element := range elements {
		cloned = append(cloned, cardkit.CloneMap(element))
	}
	switch path {
	case "body.elements":
		body, _ := payload["body"].(map[string]any)
		if len(body) == 0 {
			body = map[string]any{}
		} else {
			body = cardkit.CloneMap(body)
		}
		body["elements"] = cloned
		payload["body"] = body
	case "elements":
		payload["elements"] = cloned
	}
}
