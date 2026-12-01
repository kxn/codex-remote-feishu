package team

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

const decisionReplyDedupTTL = 10 * time.Minute

func resolveDecisionCardPatchGateway(ctx context.Context, store *Store, dec HumanDecision, fallbackGatewayID string) string {
	if store != nil && strings.TrimSpace(dec.CardMsgID) != "" {
		if gwID, err := store.GetOutboxGatewayByExternalMsgID(ctx, dec.CardMsgID); err == nil && strings.TrimSpace(gwID) != "" {
			return strings.TrimSpace(gwID)
		}
	}
	if store != nil && strings.TrimSpace(dec.RequestedByRoleID) != "" {
		if role, err := store.GetRole(ctx, dec.RequestedByRoleID); err == nil && strings.TrimSpace(role.GatewayID) != "" {
			return strings.TrimSpace(role.GatewayID)
		}
	}
	return strings.TrimSpace(fallbackGatewayID)
}

func enqueueResolvedDecisionCardPatch(
	ctx context.Context,
	store *Store,
	outbox *OutboxWorker,
	projectChatID, fallbackGatewayID string,
	dec HumanDecision,
) {
	if store == nil || strings.TrimSpace(projectChatID) == "" || strings.TrimSpace(dec.CardMsgID) == "" {
		return
	}
	gwID := resolveDecisionCardPatchGateway(ctx, store, dec, fallbackGatewayID)
	if gwID == "" {
		return
	}
	_, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: gwID,
		ChatID:    strings.TrimSpace(projectChatID),
		MsgKind:   OutboxKindUpdateCard,
		PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{
			MessageID:  dec.CardMsgID,
			DecisionID: dec.ID,
			Question:   dec.Question,
			Decision:   dec.Decision,
			DecidedBy:  dec.DecidedBy,
			TaskID:     dec.TaskID,
			RoleID:     dec.RequestedByRoleID,
		}),
	})
	if err == nil && outbox != nil {
		outbox.Wake()
	}
}

func supersedePendingProjectDecisions(
	ctx context.Context,
	coord *Coordinator,
	project Project,
	keepDecisionID, fallbackGatewayID string,
) {
	if coord == nil || coord.store == nil || strings.TrimSpace(project.ID) == "" {
		return
	}
	superseded, err := coord.store.SupersedePendingProjectDecisions(ctx, project.ID, keepDecisionID, "已被新的决策卡取代", "system:superseded")
	if err != nil || len(superseded) == 0 {
		return
	}
	for _, oldDec := range superseded {
		enqueueResolvedDecisionCardPatch(ctx, coord.store, coord.outbox, project.ChatID, fallbackGatewayID, oldDec)
	}
}

func (g *GroupIngress) isDecisionReplyHandledLocked(projectID, msgID string, now time.Time) bool {
	if len(g.resolvedReplyMsgs) == 0 {
		return false
	}
	for k, seenAt := range g.resolvedReplyMsgs {
		if now.Sub(seenAt) > decisionReplyDedupTTL {
			delete(g.resolvedReplyMsgs, k)
		}
	}
	if strings.TrimSpace(msgID) == "" {
		return false
	}
	_, ok := g.resolvedReplyMsgs[projectID+"\x00"+msgID]
	return ok
}

func (g *GroupIngress) markDecisionReplyHandledLocked(projectID, msgID string, now time.Time) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return
	}
	if g.resolvedReplyMsgs == nil {
		g.resolvedReplyMsgs = map[string]time.Time{}
	}
	g.resolvedReplyMsgs[projectID+"\x00"+msgID] = now
}

func decisionMatchesGatewayMention(ctx context.Context, store *Store, gatewayID string, dec HumanDecision, mentionedOpenIDs []string) bool {
	if len(mentionedOpenIDs) == 0 {
		return true
	}
	if store == nil || strings.TrimSpace(gatewayID) == "" || strings.TrimSpace(dec.RequestedByRoleID) == "" {
		return false
	}
	gwRole, err := store.GetRoleByGatewayID(ctx, gatewayID)
	if err != nil || strings.TrimSpace(gwRole.ID) != strings.TrimSpace(dec.RequestedByRoleID) {
		return false
	}
	expectedOpenID := strings.TrimSpace(gwRole.BotOpenID)
	if expectedOpenID == "" {
		return false
	}
	return slices.Contains(mentionedOpenIDs, expectedOpenID)
}

func (g *GroupIngress) resolveDecisionFromMessage(
	ctx context.Context,
	project Project,
	action control.Action,
	dec HumanDecision,
	replyText, attachmentsJSON string,
	now time.Time,
) bool {
	resolved, err := g.coord.ResolveDecision(ctx, dec.ID, replyText, userActorLabel(action.ActorUserID))
	if err != nil {
		return false
	}
	msgID := strings.TrimSpace(action.MessageID)
	effectiveMsgID := msgID
	if effectiveMsgID == "" {
		effectiveMsgID = NewID("inmsg")
	}
	recordInboundFeishuMessage(ctx, g.store, project, action, effectiveMsgID, replyText, attachmentsJSON, resolved.TaskID)
	g.markDecisionReplyHandledLocked(project.ID, msgID, now)
	var outbox *OutboxWorker
	if g.coord != nil {
		outbox = g.coord.outbox
	}
	enqueueResolvedDecisionCardPatch(ctx, g.store, outbox, project.ChatID, action.GatewayID, resolved)
	return true
}

func (g *GroupIngress) tryResolveDecisionReply(ctx context.Context, project Project, action control.Action, replyText, attachmentsJSON string) bool {
	if g == nil || g.store == nil || g.coord == nil {
		return false
	}
	g.decisionReplyMu.Lock()
	defer g.decisionReplyMu.Unlock()

	now := time.Now().UTC()
	msgID := strings.TrimSpace(action.MessageID)
	if g.isDecisionReplyHandledLocked(project.ID, msgID, now) {
		return true
	}

	candidates := candidateReplyMessageIDs(action)
	if len(candidates) > 0 {
		for _, candID := range candidates {
			dec, err := g.store.FindPendingDecisionByCardMsgID(ctx, project.ID, candID)
			if err != nil {
				continue
			}
			return g.resolveDecisionFromMessage(ctx, project, action, dec, replyText, attachmentsJSON, now)
		}
		// Never hijack replies targeting non-decision threads or workroom cards.
		return false
	}

	// Plain bottom-of-group text resolves the latest pending blocking decision when not addressed elsewhere.
	if action.Kind != control.ActionTextMessage || project.Status == ProjectPaused || strings.TrimSpace(replyText) == "" {
		return false
	}
	pending, err := g.store.ListPendingDecisions(ctx, project.ID)
	if err != nil || len(pending) == 0 {
		return false
	}
	var mentionedOpenIDs []string
	if action.Inbound != nil {
		mentionedOpenIDs = action.Inbound.MentionedOpenIDs
	}
	var target *HumanDecision
	for i := len(pending) - 1; i >= 0; i-- {
		if strings.TrimSpace(pending[i].DecisionKind) == "artifact_review" {
			continue
		}
		if len(mentionedOpenIDs) > 0 && !decisionMatchesGatewayMention(ctx, g.store, action.GatewayID, pending[i], mentionedOpenIDs) {
			continue
		}
		target = &pending[i]
		break
	}
	if target == nil {
		return false
	}
	if looksLikeClarificationQuestion(replyText, target.OptionsJSON) {
		return false
	}
	return g.resolveDecisionFromMessage(ctx, project, action, *target, replyText, attachmentsJSON, now)
}
