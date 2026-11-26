package orchestrator

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func isTeamPromptSuggestionScope(surfaceID, instanceID string) bool {
	return strings.HasPrefix(strings.TrimSpace(surfaceID), "team-") ||
		strings.HasPrefix(strings.TrimSpace(instanceID), "team-")
}

func promptSuggestionBackendSupported(inst *state.InstanceRecord) bool {
	if inst == nil {
		return false
	}
	switch state.EffectiveInstanceBackend(inst) {
	case agentproto.BackendClaude, agentproto.BackendCodex:
		return true
	default:
		return false
	}
}

func (s *Service) surfaceEligibleForPromptSuggestion(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, threadID string) bool {
	if s == nil || surface == nil || inst == nil || !inst.Online {
		return false
	}
	if isTeamPromptSuggestionScope(surface.SurfaceSessionID, inst.InstanceID) {
		return false
	}
	if !promptSuggestionBackendSupported(inst) {
		return false
	}
	if strings.TrimSpace(surface.AttachedInstanceID) != strings.TrimSpace(inst.InstanceID) {
		return false
	}
	threadID = strings.TrimSpace(threadID)
	if threadID == "" || strings.TrimSpace(surface.SelectedThreadID) != threadID {
		return false
	}
	if strings.TrimSpace(inst.ActiveTurnID) != "" ||
		strings.TrimSpace(surface.ActiveQueueItemID) != "" ||
		len(surface.QueuedQueueItemIDs) != 0 ||
		surface.Abandoning ||
		s.surfaceHasPendingSteer(surface) ||
		surface.ReviewSession != nil ||
		s.activePlanProposal(surface) != nil ||
		surface.ActiveRequestCapture != nil ||
		blockingPendingRequest(surface) != nil {
		return false
	}
	return true
}

func promptSuggestionUpdatedEvent(surface *state.SurfaceConsoleRecord, view control.PromptSuggestionView, inlineReplace bool) eventcontract.Event {
	event := eventcontract.Event{
		Kind:                     eventcontract.KindPromptSuggestionUpdated,
		GatewayID:                surface.GatewayID,
		SurfaceSessionID:         surface.SurfaceSessionID,
		InlineReplaceCurrentCard: inlineReplace,
		PromptSuggestion:         &view,
	}
	return event
}

func (s *Service) maybeRequestPromptSuggestionAfterTurn(surface *state.SurfaceConsoleRecord, instanceID, threadID, turnID string, completedNormally bool) []eventcontract.Event {
	if !completedNormally {
		return nil
	}
	instanceID = strings.TrimSpace(instanceID)
	threadID = strings.TrimSpace(threadID)
	turnID = strings.TrimSpace(turnID)
	if instanceID == "" || threadID == "" || turnID == "" {
		return nil
	}
	inst := s.root.Instances[instanceID]
	if !s.surfaceEligibleForPromptSuggestion(surface, inst, threadID) {
		return nil
	}
	if state.EffectiveInstanceBackend(inst) != agentproto.BackendCodex || !inst.Capabilities.PromptPrediction {
		return nil
	}

	existingMessageID := ""
	existingText := ""
	if rec := surface.PromptSuggestion; rec != nil && !rec.Submitted &&
		strings.TrimSpace(rec.InstanceID) == instanceID &&
		strings.TrimSpace(rec.ThreadID) == threadID &&
		strings.TrimSpace(rec.SourceTurnID) == turnID {
		existingMessageID = strings.TrimSpace(rec.MessageID)
		existingText = strings.TrimSpace(rec.SuggestionText)
	}
	surface.PromptSuggestion = &state.PromptSuggestionRecord{
		InstanceID:       instanceID,
		ThreadID:         threadID,
		SourceTurnID:     turnID,
		MessageID:        existingMessageID,
		SuggestionText:   existingText,
		PendingCodexTurn: turnID,
		CreatedAt:        s.now().UTC(),
	}

	return []eventcontract.Event{{
		Kind:             eventcontract.KindAgentCommand,
		SurfaceSessionID: surface.SurfaceSessionID,
		Command: &agentproto.Command{
			Kind: agentproto.CommandThreadPredictionRequest,
			Origin: agentproto.Origin{
				Surface: surface.SurfaceSessionID,
				UserID:  surface.ActorUserID,
				ChatID:  surface.ChatID,
			},
			Target: agentproto.Target{
				ThreadID: threadID,
				TurnID:   turnID,
			},
		},
	}}
}

func (s *Service) RecordPromptSuggestionAnchor(surfaceID, instanceID, threadID, turnID, messageID string) []eventcontract.Event {
	if s == nil {
		return nil
	}
	surface := s.root.Surfaces[strings.TrimSpace(surfaceID)]
	if surface == nil {
		return nil
	}
	instanceID = strings.TrimSpace(xutil.FirstNonEmpty(instanceID, surface.AttachedInstanceID))
	threadID = strings.TrimSpace(threadID)
	turnID = strings.TrimSpace(turnID)
	messageID = strings.TrimSpace(messageID)
	if instanceID == "" || threadID == "" || turnID == "" || messageID == "" {
		return nil
	}
	inst := s.root.Instances[instanceID]
	if isTeamPromptSuggestionScope(surface.SurfaceSessionID, instanceID) || !promptSuggestionBackendSupported(inst) {
		return nil
	}

	rec := surface.PromptSuggestion
	if rec != nil && !rec.Submitted &&
		strings.TrimSpace(rec.InstanceID) == instanceID &&
		strings.TrimSpace(rec.ThreadID) == threadID &&
		strings.TrimSpace(rec.SourceTurnID) == turnID {
		rec.MessageID = messageID
		if strings.TrimSpace(rec.SuggestionText) != "" && s.surfaceEligibleForPromptSuggestion(surface, inst, threadID) {
			return []eventcontract.Event{promptSuggestionUpdatedEvent(surface, control.PromptSuggestionView{
				InstanceID:   instanceID,
				ThreadID:     threadID,
				SourceTurnID: turnID,
				MessageID:    messageID,
				Text:         rec.SuggestionText,
			}, false)}
		}
		return nil
	}

	surface.PromptSuggestion = &state.PromptSuggestionRecord{
		InstanceID:   instanceID,
		ThreadID:     threadID,
		SourceTurnID: turnID,
		MessageID:    messageID,
		CreatedAt:    s.now().UTC(),
	}
	return nil
}

func (s *Service) promptSuggestionTargetSurfaces(instanceID string, event agentproto.Event) []*state.SurfaceConsoleRecord {
	instanceID = strings.TrimSpace(instanceID)
	threadID := strings.TrimSpace(event.ThreadID)
	if instanceID == "" || threadID == "" {
		return nil
	}
	if initiatorSurfaceID := strings.TrimSpace(event.Initiator.SurfaceSessionID); initiatorSurfaceID != "" {
		if surface := s.root.Surfaces[initiatorSurfaceID]; surface != nil {
			if strings.TrimSpace(surface.AttachedInstanceID) == instanceID {
				return []*state.SurfaceConsoleRecord{surface}
			}
		}
		return nil
	}
	var matches []*state.SurfaceConsoleRecord
	for _, surface := range s.findAttachedSurfaces(instanceID) {
		if strings.TrimSpace(surface.SelectedThreadID) == threadID {
			matches = append(matches, surface)
		}
	}
	return matches
}

func (s *Service) promptSuggestionTurnTargetSurface(instanceID, threadID, turnID string, remoteSurface *state.SurfaceConsoleRecord) *state.SurfaceConsoleRecord {
	if remoteSurface != nil {
		return remoteSurface
	}
	if surface := s.turnSurface(instanceID, threadID, turnID); surface != nil {
		return surface
	}
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil
	}
	for _, surface := range s.findAttachedSurfaces(instanceID) {
		if strings.TrimSpace(surface.SelectedThreadID) == threadID {
			return surface
		}
	}
	return nil
}

func (s *Service) applyPromptSuggestionEvent(instanceID string, event agentproto.Event) []eventcontract.Event {
	if s == nil {
		return nil
	}
	instanceID = strings.TrimSpace(instanceID)
	threadID := strings.TrimSpace(event.ThreadID)
	sourceTurnID := ""
	rawText := ""
	if event.PromptSuggestion != nil {
		sourceTurnID = strings.TrimSpace(event.PromptSuggestion.SourceTurnID)
		rawText = event.PromptSuggestion.Text
	}
	if sourceTurnID == "" {
		sourceTurnID = strings.TrimSpace(event.TurnID)
	}
	text := agentproto.NormalizePromptSuggestionText(rawText)
	inst := s.root.Instances[instanceID]
	if inst == nil || threadID == "" || sourceTurnID == "" {
		return nil
	}

	var events []eventcontract.Event
	for _, surface := range s.promptSuggestionTargetSurfaces(instanceID, event) {
		rec := surface.PromptSuggestion
		if rec != nil && strings.TrimSpace(rec.InstanceID) == instanceID && strings.TrimSpace(rec.ThreadID) == threadID {
			if strings.TrimSpace(rec.SourceTurnID) != "" && strings.TrimSpace(rec.SourceTurnID) != sourceTurnID {
				continue
			}
			if rec.Submitted {
				continue
			}
			rec.PendingCodexTurn = ""
		}
		if text == "" {
			continue
		}
		if !s.surfaceEligibleForPromptSuggestion(surface, inst, threadID) {
			continue
		}

		messageID := ""
		if rec != nil && strings.TrimSpace(rec.InstanceID) == instanceID && strings.TrimSpace(rec.ThreadID) == threadID && strings.TrimSpace(rec.SourceTurnID) == sourceTurnID {
			messageID = strings.TrimSpace(rec.MessageID)
		}
		if messageID == "" {
			if fc := s.LookupFinalCard(surface.SurfaceSessionID, instanceID, threadID, sourceTurnID, "", ""); fc != nil {
				messageID = strings.TrimSpace(fc.MessageID)
			}
		}

		surface.PromptSuggestion = &state.PromptSuggestionRecord{
			InstanceID:     instanceID,
			ThreadID:       threadID,
			SourceTurnID:   sourceTurnID,
			MessageID:      messageID,
			SuggestionText: text,
			CreatedAt:      s.now().UTC(),
		}
		if messageID == "" {
			continue
		}
		events = append(events, promptSuggestionUpdatedEvent(surface, control.PromptSuggestionView{
			InstanceID:   instanceID,
			ThreadID:     threadID,
			SourceTurnID: sourceTurnID,
			MessageID:    messageID,
			Text:         text,
		}, false))
	}
	return events
}

func (s *Service) clearPromptSuggestion(surface *state.SurfaceConsoleRecord, emitCancel bool) []eventcontract.Event {
	if s == nil || surface == nil || surface.PromptSuggestion == nil {
		return nil
	}
	rec := surface.PromptSuggestion
	surface.PromptSuggestion = nil

	var events []eventcontract.Event
	if !rec.Submitted && strings.TrimSpace(rec.MessageID) != "" && strings.TrimSpace(rec.SuggestionText) != "" {
		events = append(events, promptSuggestionUpdatedEvent(surface, control.PromptSuggestionView{
			InstanceID:   rec.InstanceID,
			ThreadID:     rec.ThreadID,
			SourceTurnID: rec.SourceTurnID,
			MessageID:    rec.MessageID,
			Clear:        true,
		}, false))
	}
	if emitCancel && strings.TrimSpace(rec.PendingCodexTurn) != "" && strings.TrimSpace(rec.ThreadID) != "" {
		inst := s.root.Instances[strings.TrimSpace(xutil.FirstNonEmpty(rec.InstanceID, surface.AttachedInstanceID))]
		if inst != nil && inst.Online && state.EffectiveInstanceBackend(inst) == agentproto.BackendCodex && inst.Capabilities.PromptPrediction {
			events = append(events, eventcontract.Event{
				Kind:             eventcontract.KindAgentCommand,
				SurfaceSessionID: surface.SurfaceSessionID,
				Command: &agentproto.Command{
					Kind: agentproto.CommandThreadPredictionCancel,
					Origin: agentproto.Origin{
						Surface: surface.SurfaceSessionID,
						UserID:  surface.ActorUserID,
						ChatID:  surface.ChatID,
					},
					Target: agentproto.Target{
						ThreadID: strings.TrimSpace(rec.ThreadID),
						TurnID:   strings.TrimSpace(rec.PendingCodexTurn),
					},
				},
			})
		}
	}
	return events
}

func (s *Service) clearPromptSuggestionForTurnStart(instanceID, threadID string) []eventcontract.Event {
	if s == nil {
		return nil
	}
	instanceID = strings.TrimSpace(instanceID)
	threadID = strings.TrimSpace(threadID)
	if instanceID == "" {
		return nil
	}
	var events []eventcontract.Event
	for _, surface := range s.root.Surfaces {
		if surface == nil || surface.PromptSuggestion == nil {
			continue
		}
		rec := surface.PromptSuggestion
		matchesInstance := strings.TrimSpace(rec.InstanceID) == instanceID || strings.TrimSpace(surface.AttachedInstanceID) == instanceID
		if !matchesInstance {
			continue
		}
		if threadID != "" && strings.TrimSpace(rec.ThreadID) != "" && strings.TrimSpace(rec.ThreadID) != threadID {
			continue
		}
		events = append(events, s.clearPromptSuggestion(surface, false)...)
	}
	return events
}

func (s *Service) handleSubmitPromptSuggestion(surface *state.SurfaceConsoleRecord, action control.Action) []eventcontract.Event {
	if s == nil || surface == nil {
		return nil
	}
	rec := surface.PromptSuggestion
	if rec == nil || rec.Submitted || strings.TrimSpace(rec.SuggestionText) == "" {
		return notice(surface, "prompt_suggestion_stale", "这条建议已失效，请直接发送新消息。")
	}
	actionThreadID := strings.TrimSpace(action.ThreadID)
	actionTurnID := strings.TrimSpace(action.TurnID)
	actionInstanceID := strings.TrimSpace(action.InstanceID)
	actionMessageID := strings.TrimSpace(action.MessageID)
	if actionThreadID == "" || actionTurnID == "" ||
		actionThreadID != strings.TrimSpace(rec.ThreadID) ||
		actionTurnID != strings.TrimSpace(rec.SourceTurnID) ||
		(actionInstanceID != "" && actionInstanceID != strings.TrimSpace(rec.InstanceID)) ||
		(strings.TrimSpace(rec.MessageID) != "" && actionMessageID != "" && strings.TrimSpace(rec.MessageID) != actionMessageID) ||
		strings.TrimSpace(surface.AttachedInstanceID) != strings.TrimSpace(rec.InstanceID) ||
		strings.TrimSpace(surface.SelectedThreadID) != strings.TrimSpace(rec.ThreadID) {
		return notice(surface, "prompt_suggestion_stale", "这条建议已失效，请直接发送新消息。")
	}

	messageID := strings.TrimSpace(xutil.FirstNonEmpty(rec.MessageID, action.MessageID))
	optionID := strings.TrimSpace(action.OptionID)
	switch optionID {
	case frontstagecontract.PromptSuggestionOptionEdit:
		rec.Editing = true
		ev := promptSuggestionUpdatedEvent(surface, control.PromptSuggestionView{
			InstanceID:   rec.InstanceID,
			ThreadID:     rec.ThreadID,
			SourceTurnID: rec.SourceTurnID,
			MessageID:    messageID,
			Text:         rec.SuggestionText,
			Editing:      true,
		}, true)
		if strings.TrimSpace(action.GatewayID) != "" {
			ev.GatewayID = strings.TrimSpace(action.GatewayID)
		}
		return []eventcontract.Event{ev}
	case frontstagecontract.PromptSuggestionOptionCancel:
		rec.Editing = false
		ev := promptSuggestionUpdatedEvent(surface, control.PromptSuggestionView{
			InstanceID:   rec.InstanceID,
			ThreadID:     rec.ThreadID,
			SourceTurnID: rec.SourceTurnID,
			MessageID:    messageID,
			Text:         rec.SuggestionText,
			Editing:      false,
		}, true)
		if strings.TrimSpace(action.GatewayID) != "" {
			ev.GatewayID = strings.TrimSpace(action.GatewayID)
		}
		return []eventcontract.Event{ev}
	}

	var submitText string
	if optionID == frontstagecontract.PromptSuggestionOptionSend {
		submitText = strings.TrimSpace(rec.SuggestionText)
	} else {
		rawInput := strings.TrimSpace(action.Text)
		if action.PromptSuggestionInputPresent {
			submitText = rawInput
		} else if rawInput != "" {
			submitText = rawInput
		} else {
			submitText = strings.TrimSpace(rec.SuggestionText)
		}
	}
	if submitText == "" {
		return notice(surface, "prompt_suggestion_empty", "提示词内容为空，未发送；请填写内容或直接发送消息。")
	}

	if blocked := s.blockFeishuRoomNoWorkspaceDataPlane(surface, action); blocked != nil {
		return blocked
	}
	if surface.ActiveRequestCapture != nil {
		return notice(surface, "request_capture_waiting_text", "当前正在等待反馈文本，请先处理当前反馈卡片。")
	}
	if pending := blockingPendingRequest(surface); pending != nil {
		return notice(surface, "request_pending", pendingRequestNoticeText(pending))
	}
	if surface.ReviewSession != nil {
		return notice(surface, "review_session_active", "当前处于审阅会话中，请先在审阅卡片中处理或结束审阅。")
	}
	inst := s.root.Instances[strings.TrimSpace(surface.AttachedInstanceID)]
	if inst == nil || !inst.Online {
		return notice(surface, "not_attached", s.notAttachedText(surface))
	}
	if blocked := s.blockFeishuRoomActiveDispatch(surface); blocked != nil {
		return blocked
	}

	rec.Submitted = true
	surface.PromptSuggestion = nil

	clearEvent := promptSuggestionUpdatedEvent(surface, control.PromptSuggestionView{
		InstanceID:    rec.InstanceID,
		ThreadID:      rec.ThreadID,
		SourceTurnID:  rec.SourceTurnID,
		MessageID:     messageID,
		Clear:         true,
		SubmittedText: submitText,
	}, true)
	if strings.TrimSpace(action.GatewayID) != "" {
		clearEvent.GatewayID = strings.TrimSpace(action.GatewayID)
	}

	textAction := control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        action.GatewayID,
		SurfaceSessionID: surface.SurfaceSessionID,
		ChatID:           action.ChatID,
		ActorUserID:      action.ActorUserID,
		MessageID:        "",
		Text:             submitText,
		Inbound:          action.Inbound,
	}
	return append([]eventcontract.Event{clearEvent}, s.handleText(surface, textAction)...)
}

func (s *Service) ActivePromptSuggestion(surfaceID string) (control.PromptSuggestionView, bool) {
	if s == nil {
		return control.PromptSuggestionView{}, false
	}
	surface := s.root.Surfaces[strings.TrimSpace(surfaceID)]
	if surface == nil || surface.PromptSuggestion == nil {
		return control.PromptSuggestionView{}, false
	}
	rec := surface.PromptSuggestion
	if rec.Submitted || strings.TrimSpace(rec.SuggestionText) == "" {
		return control.PromptSuggestionView{}, false
	}
	return control.PromptSuggestionView{
		InstanceID:   strings.TrimSpace(rec.InstanceID),
		ThreadID:     strings.TrimSpace(rec.ThreadID),
		SourceTurnID: strings.TrimSpace(rec.SourceTurnID),
		MessageID:    strings.TrimSpace(rec.MessageID),
		Text:         strings.TrimSpace(rec.SuggestionText),
		Editing:      rec.Editing,
	}, true
}
