package daemon

import (
	"context"
	"log"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func isPromptPredictionCommand(kind agentproto.CommandKind) bool {
	return kind == agentproto.CommandThreadPredictionRequest || kind == agentproto.CommandThreadPredictionCancel
}

type finalSuggestionCardSnapshot struct {
	GatewayID        string
	SurfaceSessionID string
	ChatID           string
	InstanceID       string
	ThreadID         string
	TurnID           string
	MessageID        string
	BaseOp           feishu.Operation
}

func (a *App) recordFinalSuggestionCardLocked(surfaceID string, block render.Block, op feishu.Operation) {
	if a == nil {
		return
	}
	surfaceID = strings.TrimSpace(surfaceID)
	messageID := strings.TrimSpace(op.MessageID)
	if surfaceID == "" || messageID == "" || strings.TrimSpace(block.ThreadID) == "" || strings.TrimSpace(block.TurnID) == "" {
		return
	}
	if a.finalSuggestionCards == nil {
		a.finalSuggestionCards = map[string]*finalSuggestionCardSnapshot{}
	}
	baseOp := feishu.CloneOperationForCardMutation(op)
	baseOp.Kind = feishu.OperationSendCard
	baseOp.CardUpdateMulti = true
	a.finalSuggestionCards[surfaceID] = &finalSuggestionCardSnapshot{
		GatewayID:        strings.TrimSpace(op.GatewayID),
		SurfaceSessionID: surfaceID,
		ChatID:           strings.TrimSpace(op.ChatID),
		InstanceID:       strings.TrimSpace(block.InstanceID),
		ThreadID:         strings.TrimSpace(block.ThreadID),
		TurnID:           strings.TrimSpace(block.TurnID),
		MessageID:        messageID,
		BaseOp:           baseOp,
	}
}

func lastFinalSendCard(operations []feishu.Operation) (feishu.Operation, bool) {
	for i := len(operations) - 1; i >= 0; i-- {
		if operations[i].Kind != feishu.OperationSendCard {
			continue
		}
		if strings.TrimSpace(operations[i].MessageID) == "" {
			continue
		}
		return operations[i], true
	}
	return feishu.Operation{}, false
}

func (a *App) maybeApplyFinalSuggestionAnchor(ctx context.Context, event eventcontract.Event, operations []feishu.Operation, appLocked bool) {
	if a == nil || a.service == nil {
		return
	}
	blockPayload, ok := blockPayloadFromEvent(event)
	if event.Kind != eventcontract.KindBlockCommitted || !ok || !blockPayload.Block.Final {
		return
	}
	lastOp, found := lastFinalSendCard(operations)
	if !found {
		return
	}
	if !appLocked {
		a.mu.Lock()
		defer a.mu.Unlock()
	}
	a.recordFinalSuggestionCardLocked(event.SurfaceSessionID, blockPayload.Block, lastOp)
	followup := a.service.RecordPromptSuggestionAnchor(
		event.SurfaceSessionID,
		blockPayload.Block.InstanceID,
		blockPayload.Block.ThreadID,
		blockPayload.Block.TurnID,
		lastOp.MessageID,
	)
	for _, ev := range followup {
		ev = ev.Normalized()
		if ev.Kind == eventcontract.KindPromptSuggestionUpdated {
			a.handlePromptSuggestionUpdatedLocked(ctx, ev)
		}
	}
}

func (a *App) buildPromptSuggestionPatchedOpLocked(surfaceID string, view control.PromptSuggestionView) (feishu.Operation, bool) {
	if a == nil {
		return feishu.Operation{}, false
	}
	surfaceID = strings.TrimSpace(surfaceID)
	messageID := strings.TrimSpace(view.MessageID)
	if surfaceID == "" || messageID == "" || a.finalSuggestionCards == nil {
		return feishu.Operation{}, false
	}
	snap := a.finalSuggestionCards[surfaceID]
	if snap == nil || strings.TrimSpace(snap.MessageID) != messageID {
		return feishu.Operation{}, false
	}
	if strings.TrimSpace(view.ThreadID) != "" && strings.TrimSpace(snap.ThreadID) != strings.TrimSpace(view.ThreadID) {
		return feishu.Operation{}, false
	}
	if strings.TrimSpace(view.SourceTurnID) != "" && strings.TrimSpace(snap.TurnID) != strings.TrimSpace(view.SourceTurnID) {
		return feishu.Operation{}, false
	}

	op := feishu.CloneOperationForCardMutation(snap.BaseOp)
	op.CardUpdateMulti = true
	op.SurfaceSessionID = surfaceID
	op.GatewayID = strings.TrimSpace(xutil.FirstNonEmpty(op.GatewayID, snap.GatewayID))
	op.ChatID = strings.TrimSpace(xutil.FirstNonEmpty(op.ChatID, snap.ChatID))

	if view.Clear {
		if strings.TrimSpace(view.SubmittedText) != "" {
			if footer := feishu.BuildPromptSuggestionSubmittedFooterElements(view.SubmittedText); len(footer) != 0 {
				withFooter := feishu.CloneOperationForCardMutation(op)
				withFooter.CardElements = append(withFooter.CardElements, footer...)
				feishu.InvalidateOperationCard(&withFooter)
				if feishu.OperationCardFitsMessageTransport(withFooter) {
					op = withFooter
				}
			}
		}
		feishu.InvalidateOperationCard(&op)
		return op, true
	}

	resolved := control.PromptSuggestionView{
		InstanceID:   xutil.FirstNonEmpty(view.InstanceID, snap.InstanceID),
		ThreadID:     xutil.FirstNonEmpty(view.ThreadID, snap.ThreadID),
		SourceTurnID: xutil.FirstNonEmpty(view.SourceTurnID, snap.TurnID),
		MessageID:    messageID,
		Text:         view.Text,
		Editing:      view.Editing,
	}
	formElems := feishu.BuildPromptSuggestionElements(resolved, a.daemonLifecycleID)
	if len(formElems) == 0 {
		return feishu.Operation{}, false
	}
	op.CardElements = append(op.CardElements, formElems...)
	feishu.InvalidateOperationCard(&op)
	if !feishu.OperationCardFitsMessageTransport(op) {
		log.Printf("prompt suggestion skipped: surface=%s message=%s reason=card_transport_budget_exceeded", surfaceID, messageID)
		return feishu.Operation{}, false
	}
	return op, true
}

func (a *App) buildPromptSuggestionInlineReplacementLocked(event eventcontract.Event) *feishu.ActionResult {
	if a == nil || event.PromptSuggestion == nil {
		return nil
	}
	op, ok := a.buildPromptSuggestionPatchedOpLocked(event.SurfaceSessionID, *event.PromptSuggestion)
	if !ok {
		return nil
	}
	op.Kind = feishu.OperationSendCard
	op.MessageID = ""
	op.ReplyToMessageID = ""
	return &feishu.ActionResult{ReplaceCurrentCard: &op}
}

func (a *App) handlePromptSuggestionUpdatedLocked(ctx context.Context, event eventcontract.Event) {
	if a == nil || event.PromptSuggestion == nil {
		return
	}
	view := *event.PromptSuggestion
	messageID := strings.TrimSpace(view.MessageID)
	if messageID == "" {
		return
	}
	op, ok := a.buildPromptSuggestionPatchedOpLocked(event.SurfaceSessionID, view)
	if !ok {
		return
	}
	op.Kind = feishu.OperationUpdateCard
	op.MessageID = messageID
	op.ReplyToMessageID = ""
	if strings.TrimSpace(op.GatewayID) == "" {
		op.GatewayID = strings.TrimSpace(xutil.FirstNonEmpty(event.GatewayID, a.service.SurfaceGatewayID(event.SurfaceSessionID)))
	}
	gateway := a.gateway
	applyCtx, applyCancel := a.newTimeoutContext(ctx, a.gatewayApplyTimeout)
	a.mu.Unlock()
	err := gateway.Apply(applyCtx, []feishu.Operation{op})
	a.mu.Lock()
	applyCancel()
	if err != nil {
		_ = a.observeFeishuPermissionError(op.GatewayID, err)
		log.Printf("prompt suggestion card update failed: surface=%s message=%s err=%v", event.SurfaceSessionID, messageID, err)
	}
}

func (a *App) syncSecondChanceFinalSuggestionCardLocked(job secondChanceFinalPatchJob, messageID string, op feishu.Operation) feishu.Operation {
	if a == nil || strings.TrimSpace(messageID) == "" || a.finalSuggestionCards == nil {
		return op
	}
	surfaceID := strings.TrimSpace(job.SurfaceSessionID)
	snap := a.finalSuggestionCards[surfaceID]
	if snap == nil || strings.TrimSpace(snap.MessageID) != strings.TrimSpace(messageID) {
		return op
	}

	baseOp := feishu.CloneOperationForCardMutation(op)
	baseOp.Kind = feishu.OperationSendCard
	baseOp.MessageID = strings.TrimSpace(messageID)
	baseOp.ReplyToMessageID = ""
	baseOp.CardUpdateMulti = true
	baseOp.SurfaceSessionID = surfaceID
	baseOp.GatewayID = strings.TrimSpace(xutil.FirstNonEmpty(baseOp.GatewayID, job.GatewayID, snap.GatewayID))
	baseOp.ChatID = strings.TrimSpace(xutil.FirstNonEmpty(baseOp.ChatID, job.ChatID, snap.ChatID))
	snap.BaseOp = baseOp

	if a.service == nil {
		return op
	}
	view, ok := a.service.ActivePromptSuggestion(surfaceID)
	if !ok {
		return op
	}
	if strings.TrimSpace(view.MessageID) != "" && strings.TrimSpace(view.MessageID) != strings.TrimSpace(messageID) {
		return op
	}
	resolved := control.PromptSuggestionView{
		InstanceID:   xutil.FirstNonEmpty(view.InstanceID, snap.InstanceID),
		ThreadID:     xutil.FirstNonEmpty(view.ThreadID, snap.ThreadID),
		SourceTurnID: xutil.FirstNonEmpty(view.SourceTurnID, snap.TurnID),
		MessageID:    strings.TrimSpace(messageID),
		Text:         view.Text,
		Editing:      view.Editing,
	}
	formElems := feishu.BuildPromptSuggestionElements(resolved, a.daemonLifecycleID)
	if len(formElems) == 0 {
		return op
	}
	withForm := feishu.CloneOperationForCardMutation(op)
	withForm.Kind = feishu.OperationUpdateCard
	withForm.MessageID = strings.TrimSpace(messageID)
	withForm.ReplyToMessageID = ""
	withForm.CardUpdateMulti = true
	withForm.CardElements = append(withForm.CardElements, formElems...)
	feishu.InvalidateOperationCard(&withForm)
	if !feishu.OperationCardFitsMessageTransport(withForm) {
		return op
	}
	return withForm
}
